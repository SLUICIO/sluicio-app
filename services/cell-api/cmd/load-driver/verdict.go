// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Whether a step held, against what "the cell breaks" means here:
//
//   - the dashboard is complete (a whole pass) in under 3 s at p95;
//   - an integration page's detail answers in under 2 s at p95;
//   - ingest keeps up: no growing lag, no rejected or retried batches, no
//     delayed or rejected inserts (too many parts);
//   - ClickHouse stays within its memory: no MEMORY_LIMIT_EXCEEDED, no
//     container OOM kill or restart;
//   - merges keep up: the active parts do not keep growing;
//   - background jobs finish within their own interval.
//
// The run's exit code says it (3 = a criterion failed), so a ramp can
// bisect on it, and the result names which one failed first.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

type check struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Limit  string `json:"limit"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail,omitempty"`
	// Skipped: broken already at the ramp's baseline, so recorded but
	// not what this step is judged on.
	Skipped bool `json:"skipped,omitempty"`
}

type verdict struct {
	Pass   bool     `json:"pass"`
	Failed []string `json:"failed,omitempty"`
	Checks []check  `json:"checks"`
}

type limits struct {
	dashboardP95 time.Duration
	pageP95      time.Duration
	maxLag       time.Duration
	skip         map[string]bool
}

// sampler watches ingest lag and part counts while the step runs.
type sampler struct {
	mu    sync.Mutex
	lag   map[string][]float64 // table -> lag in seconds, in order
	parts []partsSample
}

type partsSample struct {
	At       time.Time `json:"at"`
	Total    int       `json:"total"`
	MaxInOne int       `json:"max_in_one_partition"`
}

func (c chClient) sample(ctx context.Context, every time.Duration) *sampler {
	s := &sampler{lag: map[string][]float64{}}
	go func() {
		for {
			for _, t := range []string{"traces", "logs", "metrics"} {
				var rows []struct {
					Lag *float64 `json:"lag"`
				}
				q := fmt.Sprintf(`SELECT if(count() = 0, NULL, dateDiff('millisecond', max(Timestamp), now64(3)) / 1e3) AS lag
					FROM telemetry.%s WHERE ServiceName = '%s' AND Timestamp > now() - INTERVAL 15 MINUTE`, t, "loadgen-heartbeat")
				if c.query(ctx, q, &rows) == nil && len(rows) == 1 && rows[0].Lag != nil {
					s.mu.Lock()
					s.lag[t] = append(s.lag[t], *rows[0].Lag)
					s.mu.Unlock()
				}
			}
			var p []struct {
				Total    int `json:"total"`
				MaxInOne int `json:"max_in_one"`
			}
			if c.query(ctx, `SELECT sum(c) AS total, max(c) AS max_in_one FROM (
					SELECT table, partition, count() AS c FROM system.parts
					WHERE database = 'telemetry' AND active GROUP BY table, partition)`, &p) == nil && len(p) == 1 {
				s.mu.Lock()
				s.parts = append(s.parts, partsSample{time.Now(), p[0].Total, p[0].MaxInOne})
				s.mu.Unlock()
			}
			if !sleep(ctx, every) {
				return
			}
		}
	}()
	return s
}

// containerState is a container's restart count and whether it was OOM
// killed, from the runtime.
type containerState struct {
	Restarts  int
	OOMKilled bool
	Running   bool
}

func inspect(runtime, name string) (containerState, error) {
	out, err := exec.Command(runtime, "inspect", "-f", "{{.RestartCount}} {{.State.OOMKilled}} {{.State.Running}}", name).Output()
	if err != nil {
		return containerState{}, err
	}
	var st containerState
	_, err = fmt.Sscanf(strings.TrimSpace(string(out)), "%d %t %t", &st.Restarts, &st.OOMKilled, &st.Running)
	return st, err
}

// serverEvents are cumulative ClickHouse counters that matter to ingest.
func (c chClient) serverEvents(ctx context.Context) (map[string]float64, error) {
	var rows []struct {
		Event string  `json:"event"`
		Value float64 `json:"value"`
	}
	err := c.query(ctx, `SELECT event, toFloat64(value) AS value FROM system.events
		WHERE event IN ('DelayedInserts', 'RejectedInserts', 'FailedInsertQuery', 'FailedSelectQuery')`, &rows)
	m := map[string]float64{}
	for _, r := range rows {
		m[r.Event] = r.Value
	}
	return m, err
}

// failures counts failed queries of the window by error code, inserts
// included.
func (c chClient) failures(ctx context.Context, from, to time.Time) (map[string]int, error) {
	var rows []struct {
		Code  int    `json:"code"`
		Kind  string `json:"kind"`
		Count int    `json:"count"`
	}
	err := c.query(ctx, fmt.Sprintf(`SELECT exception_code AS code, query_kind AS kind, count() AS count FROM system.query_log
		WHERE event_time >= '%s' AND event_time < '%s' AND type IN ('ExceptionBeforeStart','ExceptionWhileProcessing')
		  AND has(databases, 'telemetry') GROUP BY code, kind`, chTime(from), chTime(to)), &rows)
	m := map[string]int{}
	for _, r := range rows {
		m[fmt.Sprintf("%s %d", r.Kind, r.Code)] += r.Count
	}
	return m, err
}

// jobInterval is how often each background job is meant to run, and how
// far apart two of its queries may be and still be the same run.
var jobInterval = map[string]struct{ every, gap time.Duration }{
	"facet pass (15 min)":                  {15 * time.Minute, time.Minute},
	"resource-attribute snapshot (15 min)": {15 * time.Minute, time.Minute},
	"catalog: discover services (30 s)":    {30 * time.Second, 10 * time.Second},
	"alert engine: error rules (1 min)":    {time.Minute, 20 * time.Second},
}

// longestRuns is, per background job, its longest run in the window: its
// queries chained while each starts within the gap of the last ending.
func (c chClient) longestRuns(ctx context.Context, from, to time.Time) (map[string]time.Duration, error) {
	var conds []string
	for _, j := range jobClasses {
		if _, ok := jobInterval[j.Name]; ok {
			conds = append(conds, "("+j.Match+")")
		}
	}
	var rows []struct {
		Job   string  `json:"job"`
		Start float64 `json:"start"`
		Ms    float64 `json:"ms"`
	}
	err := c.query(ctx, fmt.Sprintf(`
		SELECT %s AS job, toUnixTimestamp64Micro(query_start_time_microseconds) / 1e6 AS start, query_duration_ms AS ms
		FROM system.query_log
		WHERE event_time >= '%s' AND event_time < '%s' AND type = 'QueryFinish' AND %s AND (%s)
		ORDER BY start`, classExpr(), chTime(from), chTime(to), telemetryReads, strings.Join(conds, " OR ")), &rows)
	if err != nil {
		return nil, err
	}
	type run struct{ start, end float64 }
	cur := map[string]*run{}
	longest := map[string]time.Duration{}
	for _, r := range rows {
		gap := jobInterval[r.Job].gap.Seconds()
		end := r.Start + r.Ms/1e3
		x := cur[r.Job]
		if x == nil || r.Start > x.end+gap {
			x = &run{r.Start, end}
			cur[r.Job] = x
		}
		x.end = max(x.end, end)
		if d := time.Duration((x.end - x.start) * float64(time.Second)); d > longest[r.Job] {
			longest[r.Job] = d
		}
	}
	return longest, nil
}

func judge(r result, lim limits, lag map[string][]float64, parts []partsSample, ingestDelta *ingestStats, ev0, ev1 map[string]float64,
	fails map[string]int, before, after map[string]containerState, runs map[string]time.Duration, extra ...check) verdict {
	var v verdict
	add := func(c check) { v.Checks = append(v.Checks, c) }
	ms := func(d time.Duration) string { return fmt.Sprintf("%.0f ms", float64(d)/float64(time.Millisecond)) }

	if e := findEndpoint(r, "dashboard pass"); e != nil {
		add(check{Name: "dashboard p95", Value: fmt.Sprintf("%.0f ms", e.P95), Limit: ms(lim.dashboardP95), Pass: e.P95 < float64(lim.dashboardP95/time.Millisecond)})
	}
	if e := findEndpoint(r, "integration"); e != nil {
		add(check{Name: "integration page p95", Value: fmt.Sprintf("%.0f ms", e.P95), Limit: ms(lim.pageP95), Pass: e.P95 < float64(lim.pageP95/time.Millisecond)})
	}
	var reqs, errs int
	for _, e := range r.Endpoints {
		reqs += e.Count + e.Errors
		errs += e.Errors
	}
	if reqs > 0 {
		add(check{Name: "page errors", Value: fmt.Sprintf("%d of %d", errs, reqs), Limit: "under 1%", Pass: float64(errs) < 0.01*float64(reqs)})
	}

	// Ingest lag: the heartbeat's delay at the end, and whether it grew.
	for _, t := range []string{"traces", "logs", "metrics"} {
		xs := lag[t]
		if len(xs) < 3 {
			continue
		}
		// A heartbeat newer than ClickHouse's clock is a clock that jumped
		// (the container VM's clock falls behind when the host sleeps), not
		// ingest. The step cannot judge lag then: drop those samples and
		// say so.
		skewed := 0
		kept := xs[:0:0]
		for _, x := range xs {
			if x < -5 {
				skewed++
				continue
			}
			kept = append(kept, x)
		}
		if skewed > 0 {
			add(check{Name: "clocks agree", Value: fmt.Sprintf("%d of %d %s lag samples ahead of ClickHouse's clock", skewed, len(xs), t),
				Limit: "none: the host and ClickHouse share a clock", Pass: false, Detail: "the step is not valid, run it again"})
		}
		xs = kept
		if len(xs) < 3 {
			continue
		}
		third := len(xs) / 3
		early, late := mean(xs[:third]), mean(xs[len(xs)-third:])
		last := xs[len(xs)-1]
		ok := last < lim.maxLag.Seconds() && late < early+lim.maxLag.Seconds()/2
		add(check{Name: "ingest lag " + t, Value: fmt.Sprintf("%.1f s (first third %.1f s, last third %.1f s)", last, early, late),
			Limit: fmt.Sprintf("under %.0f s, not growing", lim.maxLag.Seconds()), Pass: ok})
	}
	if ingestDelta != nil {
		bad := ingestDelta.Rejected + ingestDelta.Retried + ingestDelta.Failed
		add(check{Name: "ingest batches", Value: fmt.Sprintf("%d rejected, %d retried, %d failed of %d; %d waiting at the end", ingestDelta.Rejected, ingestDelta.Retried, ingestDelta.Failed, ingestDelta.Requests, ingestDelta.Queue),
			Limit: "none", Pass: bad == 0})
		// Delivered against asked, per signal: a sender whose requests
		// queue because the cell answers slowly delivers less than it was
		// asked to, which is ingest falling behind as surely as a reject.
		// Logs are asked beyond the spans' own lines, so they are compared
		// only when extra lines were asked for.
		dur := r.Seconds
		spans, logs, points := float64(ingestDelta.Spans)/dur, float64(ingestDelta.Logs)/dur, float64(ingestDelta.Points)/dur
		keeps := (ingestDelta.SpanRate < 10 || spans >= 0.9*ingestDelta.SpanRate) &&
			(ingestDelta.LogRate == 0 || logs >= 0.9*ingestDelta.LogRate) &&
			(ingestDelta.PointRate == 0 || points >= 0.9*ingestDelta.PointRate)
		add(check{Name: "ingest rate", Value: fmt.Sprintf("%.0f spans/s, %.0f logs/s, %.0f points/s delivered", spans, logs, points),
			Limit: fmt.Sprintf("90%% of %.0f spans/s, %.0f extra logs/s, %.0f points/s asked", ingestDelta.SpanRate, ingestDelta.LogRate, ingestDelta.PointRate), Pass: keeps})
	}
	delayed := ev1["DelayedInserts"] - ev0["DelayedInserts"]
	rejected := ev1["RejectedInserts"] - ev0["RejectedInserts"]
	failedInserts := ev1["FailedInsertQuery"] - ev0["FailedInsertQuery"]
	add(check{Name: "ClickHouse inserts", Value: fmt.Sprintf("%.0f delayed, %.0f rejected, %.0f failed", delayed, rejected, failedInserts), Limit: "none", Pass: delayed+rejected+failedInserts == 0})

	// Memory.
	mem := 0
	var codes []string
	for k, n := range fails {
		codes = append(codes, fmt.Sprintf("%s: %d", k, n))
		if strings.HasSuffix(k, " 241") {
			mem += n
		}
	}
	sort.Strings(codes)
	oom := ""
	for name, a := range after {
		b := before[name]
		if a.OOMKilled || a.Restarts > b.Restarts || !a.Running {
			oom += fmt.Sprintf("%s: restarts %d->%d, oom %t, running %t; ", name, b.Restarts, a.Restarts, a.OOMKilled, a.Running)
		}
	}
	add(check{Name: "ClickHouse memory", Value: fmt.Sprintf("%d MEMORY_LIMIT_EXCEEDED", mem), Limit: "none, and no OOM kill or restart",
		Pass: mem == 0 && oom == "", Detail: strings.TrimSpace(oom + strings.Join(codes, ", "))})

	// Merges: the active parts at the end against the start of the step.
	if len(parts) >= 2 {
		first, last := parts[0], parts[len(parts)-1]
		peak := 0
		for _, p := range parts {
			peak = max(peak, p.MaxInOne)
		}
		grew := float64(last.Total) > 1.5*float64(first.Total) && last.Total-first.Total > 100
		add(check{Name: "merges keep up", Value: fmt.Sprintf("%d -> %d active parts, at most %d in one partition", first.Total, last.Total, peak),
			Limit: "not growing by half and 100, under 300 in a partition", Pass: !grew && peak < 300})
	}

	// Background jobs.
	var slow []string
	var all []string
	for job, d := range runs {
		every := jobInterval[job].every
		all = append(all, fmt.Sprintf("%s %s", job, d.Round(time.Second)))
		if d > every {
			slow = append(slow, fmt.Sprintf("%s ran %s of its %s", job, d.Round(time.Second), every))
		}
	}
	sort.Strings(all)
	add(check{Name: "background jobs in time", Value: strings.Join(all, "; "), Limit: "each run shorter than its interval", Pass: len(slow) == 0, Detail: strings.Join(slow, "; ")})
	v.Checks = append(v.Checks, extra...)

	v.Pass = true
	for i := range v.Checks {
		c := &v.Checks[i]
		if lim.skip[c.Name] {
			c.Skipped = true
			continue
		}
		if !c.Pass {
			v.Pass = false
			v.Failed = append(v.Failed, c.Name)
		}
	}
	return v
}

func findEndpoint(r result, name string) *endpointStats {
	for i := range r.Endpoints {
		if r.Endpoints[i].Endpoint == name && r.Endpoints[i].Count > 0 {
			return &r.Endpoints[i]
		}
	}
	return nil
}

func mean(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	var s float64
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

func readIngestStats(path string) (*ingestStats, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s ingestStats
	return &s, json.Unmarshal(b, &s)
}

// ingestStats mirrors seed-load's counters (otlp.go).
type ingestStats struct {
	At         time.Time `json:"at"`
	Spans      int64     `json:"spans"`
	Logs       int64     `json:"logs"`
	Points     int64     `json:"points"`
	Requests   int64     `json:"requests"`
	Rejected   int64     `json:"rejected"`
	Retried    int64     `json:"retried"`
	Failed     int64     `json:"failed"`
	SpanRate   float64   `json:"target_span_rate"`
	LogRate    float64   `json:"target_log_rate"`
	Series     int       `json:"series"`
	PointRate  float64   `json:"target_point_rate"`
	Collectors int       `json:"collectors"`
	Queue      int       `json:"pending_requests"`
}

func (a ingestStats) minus(b ingestStats) ingestStats {
	a.Spans -= b.Spans
	a.Logs -= b.Logs
	a.Points -= b.Points
	a.Requests -= b.Requests
	a.Rejected -= b.Rejected
	a.Retried -= b.Retried
	a.Failed -= b.Failed
	return a
}
