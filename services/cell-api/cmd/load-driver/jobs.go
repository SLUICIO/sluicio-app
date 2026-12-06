// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Which job sent each ClickHouse query of a step, and whether the reads a
// person waits on were slower while a background job ran beside them.
//
// cell-api does not tag its queries, so they are told apart by shape: a
// fragment of SQL only that reader writes (the functions are named beside
// each class). Some shapes are read both by pages and by a background
// loop (the open-error scan, the environment listing, the service list);
// those classes say so, and only the background-only ones count as
// "background" in the overlap analysis. The query text is as sent, with
// its line breaks, so the fragments match across whitespace.

package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

type jobClass struct {
	Name       string
	Match      string // ClickHouse condition on query
	Background bool   // sent only by a background loop
}

var jobClasses = []jobClass{
	// internal/rollup: every integration's traffic per hour into
	// integration_hourly, the closing hours and history a day at a time.
	{"hourly rollups", `query_kind = 'Insert' AND position(query, 'integration_hourly') > 0`, true},
	// catalog.Reconciler, every FacetInterval (15 min), 14 days:
	// store.IntegrationProfile and the service profile.
	{"facet pass (15 min)", `position(query, 'AS io_facets') > 0`, true},
	// catalog.Reconciler AttrInterval: DiscoverServiceResourceAttributes.
	{"resource-attribute snapshot (15 min)", `match(query, 'ARRAY JOIN\\s+ResourceAttributes\\s+AS\\s+kv')`, true},
	// catalog.Reconciler every 30 s over 90 days: DiscoverServices.
	{"catalog: discover services (30 s)", `position(query, 'AS FirstSeen') > 0`, true},
	// catalog.Reconciler: DistinctAttributeKeys.
	{"catalog: attribute keys", `match(query, 'AS source') AND match(query, 'mapKeys\\(SpanAttributes\\)')`, true},
	// tracecompletion.Evaluator every 30 s, and the integration page's
	// completion status, which asks the same question.
	{"completion evaluator (30 s) + page status", `match(query, 'AS has_start|s0_0_has')`, false},
	// alerting.Engine trace_error rules (the TraceErrorQuery adapter).
	{"alert engine: error rules (1 min)", `match(query, 'uniqExactIf\\(TraceId, StatusCode = .Error.\\)\\)\\s+FROM traces\\s+WHERE Timestamp')`, true},
	// RecentErrorTraceStats over 30 days: errornotify.Notifier and the
	// errors feed every shell polls (shared 15 s cache).
	{"open-error scan (notifier + errors feed)", `match(query, 'AS errs,\\s+min\\(Timestamp\\)\\s+AS first_at')`, false},
	// EnvironmentsIn: the alert engine's environment lister and
	// /integrations/{id}/environments, /environments.
	{"environment listing (alert engine + pages)", `match(query, '^\\s*SELECT\\s+(ServiceName, )?transform\\(lower\\(coalesce')`, false},
	// ListServices: /services and integration reads.
	{"service list (pages + background)", `position(query, 'AS TraceCount') > 0`, false},
}

func classExpr() string {
	var b strings.Builder
	b.WriteString("multiIf(")
	for _, c := range jobClasses {
		fmt.Fprintf(&b, "%s, '%s', ", c.Match, c.Name)
	}
	b.WriteString("'other (page reads)')")
	return b.String()
}

type jobCost struct {
	Job          string  `json:"job"`
	Queries      int     `json:"queries"`
	CPUSeconds   float64 `json:"cpu_seconds"`
	CPUPerHour   float64 `json:"cpu_seconds_per_hour"`
	ReadGiB      float64 `json:"read_gib"`
	P95ms        float64 `json:"p95_ms"`
	MaxMs        float64 `json:"max_ms"`
	MaxReadMiBQ  float64 `json:"max_read_mib_per_query"`
	SharedOrPage bool    `json:"shared_or_page,omitempty"`
}

func (c chClient) jobs(ctx context.Context, from, to time.Time) ([]jobCost, error) {
	var rows []jobCost
	err := c.query(ctx, fmt.Sprintf(`
		SELECT %s AS job, count() AS queries,
		       sum(ProfileEvents['UserTimeMicroseconds'] + ProfileEvents['SystemTimeMicroseconds']) / 1e6 AS cpu_seconds,
		       sum(read_bytes) / pow(2, 30) AS read_gib,
		       quantile(0.95)(query_duration_ms) AS p95_ms, max(query_duration_ms) AS max_ms,
		       max(read_bytes) / pow(2, 20) AS max_read_mib_per_query
		FROM system.query_log
		WHERE event_time >= '%s' AND event_time < '%s' AND type = 'QueryFinish' AND %s
		GROUP BY job ORDER BY cpu_seconds DESC`, classExpr(), chTime(from), chTime(to), telemetryReads), &rows)
	hours := to.Sub(from).Hours()
	bg := map[string]bool{}
	for _, c := range jobClasses {
		bg[c.Name] = c.Background
	}
	for i := range rows {
		r := &rows[i]
		r.CPUSeconds, r.ReadGiB, r.P95ms = round1(r.CPUSeconds), round1(r.ReadGiB), round1(r.P95ms)
		r.MaxReadMiBQ = round1(r.MaxReadMiBQ)
		if hours > 0 {
			r.CPUPerHour = round1(r.CPUSeconds / hours)
		}
		r.SharedOrPage = !bg[r.Job]
	}
	return rows, err
}

// interval is when one background query ran.
type interval struct {
	Job   string    `json:"job"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// backgroundIntervals are the background-only queries of the window that
// ran long enough to matter to a page (100 ms and up).
func (c chClient) backgroundIntervals(ctx context.Context, from, to time.Time) ([]interval, error) {
	var conds []string
	for _, j := range jobClasses {
		if j.Background {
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
		WHERE event_time >= '%s' AND event_time < '%s' AND type = 'QueryFinish' AND %s
		  AND query_duration_ms >= 100 AND (%s)`, classExpr(), chTime(from), chTime(to), telemetryReads, strings.Join(conds, " OR ")), &rows)
	out := make([]interval, 0, len(rows))
	for _, r := range rows {
		s := time.UnixMicro(int64(r.Start * 1e6))
		out = append(out, interval{r.Job, s, s.Add(time.Duration(r.Ms * float64(time.Millisecond)))})
	}
	return out, err
}

// overlapStats compares an endpoint's latency while a background job ran
// with its latency while none did.
type overlapStats struct {
	Endpoint   string             `json:"endpoint"`
	Overlapped int                `json:"overlapped"`
	Clear      int                `json:"clear"`
	OverlapP50 float64            `json:"overlap_p50_ms"`
	OverlapP95 float64            `json:"overlap_p95_ms"`
	ClearP50   float64            `json:"clear_p50_ms"`
	ClearP95   float64            `json:"clear_p95_ms"`
	ByJobP50   map[string]float64 `json:"overlap_p50_by_job_ms,omitempty"`
}

func overlaps(timeline []request, bg []interval) []overlapStats {
	type acc struct {
		over, clear []float64
		byJob       map[string][]float64
	}
	per := map[string]*acc{}
	for _, r := range timeline {
		a := per[r.Endpoint]
		if a == nil {
			a = &acc{byJob: map[string][]float64{}}
			per[r.Endpoint] = a
		}
		end := r.Start.Add(time.Duration(r.Ms * float64(time.Millisecond)))
		hit := map[string]bool{}
		for _, b := range bg {
			if b.Start.Before(end) && r.Start.Before(b.End) {
				hit[b.Job] = true
			}
		}
		if len(hit) == 0 {
			a.clear = append(a.clear, r.Ms)
			continue
		}
		a.over = append(a.over, r.Ms)
		for j := range hit {
			a.byJob[j] = append(a.byJob[j], r.Ms)
		}
	}
	var out []overlapStats
	for name, a := range per {
		sort.Float64s(a.over)
		sort.Float64s(a.clear)
		o := overlapStats{Endpoint: name, Overlapped: len(a.over), Clear: len(a.clear),
			OverlapP50: quantile(a.over, 0.5), OverlapP95: quantile(a.over, 0.95),
			ClearP50: quantile(a.clear, 0.5), ClearP95: quantile(a.clear, 0.95), ByJobP50: map[string]float64{}}
		for j, v := range a.byJob {
			sort.Float64s(v)
			o.ByJobP50[j] = quantile(v, 0.5)
		}
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Endpoint < out[j].Endpoint })
	return out
}
