// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Command seed-load writes a month of telemetry for a load test: an
// estate of integrations shaped like a customer cell's (estate.go), at a
// volume you choose, straight into ClickHouse with the row types and the
// insert cell-ingest itself uses, so a month of tens of millions of spans
// takes minutes rather than the hours OTLP would. It also writes the
// configuration that reads the estate (setup.go), for load-driver to
// apply through the API.
//
//	go run ./services/cell-ingest/cmd/seed-load -spans 6000000 -truncate -setup-out setup.json
//	go run ./services/cell-ingest/cmd/seed-load -no-backfill -follow   # live traffic only
//
// The default ClickHouse is the load-test stack's (deploy/loadtest, port
// 19000), never the development cell's 9000: a load estate in a cell
// someone works in buries their own telemetry.
//
// The same -seed, -integrations and -spans give the same estate and the
// same rows, apart from where "now" falls.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
	"github.com/sluicio/sluicio-app/services/cell-ingest/internal/ingest"
)

// defaultOrg is the organization a single-tenant cell reads, the one
// cell-ingest stamps anonymous telemetry with.
const defaultOrg = "00000000-0000-0000-0000-000000000001"

// batchSpans is how many spans go into one insert. With customer-sized
// attribute maps 50,000 took 513 MiB an insert, and two writers beside
// the merges overran a ClickHouse held to 3 GB.
const batchSpans = 10_000

type config struct {
	spans          int
	days           int
	integrations   int
	seed           uint64
	envKey         string
	metricInterval time.Duration
	workers        int
	lean           bool
	logsPerSpan    float64
}

func main() {
	var cfg config
	addr := flag.String("clickhouse", "127.0.0.1:19000", "ClickHouse native endpoint of the load-test stack")
	flag.IntVar(&cfg.spans, "spans", 6_000_000, "spans to write over the whole window")
	flag.IntVar(&cfg.days, "days", 30, "days of history, ending now")
	flag.IntVar(&cfg.integrations, "integrations", 60, "integrations in the estate")
	seed := flag.Uint64("seed", 1, "estate and data seed")
	flag.StringVar(&cfg.envKey, "env-key", "environment", "resource attribute that carries the environment (environment, or deployment.environment.name for OpenTelemetry's own)")
	flag.DurationVar(&cfg.metricInterval, "metric-interval", 10*time.Minute, "scrape interval of the metrics")
	flag.IntVar(&cfg.workers, "workers", 2, "days written at the same time")
	attrs := flag.String("attrs", "wide", "span attribute maps: wide (~650 B a row, like the Voice cell) or lean (the flow's own attributes only, like Maxbo's ~70 B a span on disk)")
	flag.Float64Var(&cfg.logsPerSpan, "logs-per-span", 0, "application log lines per span beside the spans' own (Maxbo: ~2.9)")
	flat := flag.Bool("flat", false, "every hour and every day carries the same traffic, so what the last hour holds does not depend on when the estate is written (the nightly gate)")
	truncate := flag.Bool("truncate", false, "empty traces, logs and metrics first")
	noBackfill := flag.Bool("no-backfill", false, "write no history")
	follow := flag.Bool("follow", false, "after the history, keep writing live traffic at the same rate until interrupted")
	setupOut := flag.String("setup-out", "", "write the configuration (bundle and environment setting) to this file")
	dataSeed := flag.Uint64("data-seed", 0, "seed of the rows, apart from the estate's (0 = -seed); a different one appends new traces to an estate already written")
	var oc otlpConfig
	flag.StringVar(&oc.base, "otlp", "", "with -follow: send live traffic to this cell-ingest over OTLP/HTTP (http://127.0.0.1:14318) instead of into ClickHouse")
	flag.Float64Var(&oc.spanRate, "span-rate", 0, "with -otlp: spans per second (0 = the history's average rate)")
	flag.Float64Var(&oc.logRate, "log-rate", 0, "with -otlp: log lines per second beyond the spans' own")
	flag.IntVar(&oc.series, "series", 0, "with -otlp: metric series, each reporting once per -metric-every")
	flag.DurationVar(&oc.metricEvery, "metric-every", time.Minute, "with -otlp: how often each metric series reports")
	flag.IntVar(&oc.collectors, "collectors", 4, "with -otlp: collectors sending, one request per signal per second each")
	flag.StringVar(&oc.statsPath, "stats", "", "with -otlp: write the sender's counters here every ten seconds")
	flag.Parse()
	if *flat {
		flatten()
	}
	cfg.seed = *seed
	cfg.lean = *attrs == "lean"
	est := buildEstate(cfg.integrations, cfg.seed)
	if *dataSeed != 0 {
		cfg.seed = *dataSeed
	}
	if *setupOut != "" {
		b, _ := json.MarshalIndent(buildSetup(est, cfg.envKey, cfg.days), "", "  ")
		if err := os.WriteFile(*setupOut, b, 0o644); err != nil {
			log.Fatalf("write setup: %v", err)
		}
		log.Printf("setup written to %s: %d integrations", *setupOut, len(est.integrations()))
	}
	if *noBackfill && !*follow {
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if oc.base != "" && *noBackfill && *follow {
		if oc.spanRate == 0 {
			oc.spanRate = float64(cfg.spans) / float64(cfg.days*86400)
		}
		otlpLive(ctx, est, cfg, oc)
		return
	}
	conn, err := imclickhouse.Open(ctx, imclickhouse.Config{Endpoint: *addr, Database: "telemetry"})
	if err != nil {
		log.Fatalf("clickhouse: %v", err)
	}
	defer conn.Close()
	store := ingest.NewStore(conn)

	if *truncate {
		for _, t := range []string{"traces", "logs", "metrics"} {
			if err := conn.Exec(ctx, "TRUNCATE TABLE "+t); err != nil {
				log.Fatalf("truncate %s: %v", t, err)
			}
		}
	}

	end := time.Now().UTC().Truncate(time.Minute)
	if !*noBackfill {
		backfill(ctx, store, est, cfg, end)
	}
	if *follow {
		live(ctx, store, est, cfg, end)
	}
}

// window is the first instant of history: midnight days-1 days ago, so
// the oldest partition is inside a 30-day retention and is not dropped
// while the test runs.
func window(end time.Time, days int) time.Time {
	return end.Truncate(24*time.Hour).AddDate(0, 0, -(days - 1))
}

// hourWeight is a working day's shape: quiet nights, a morning peak.
var hourWeight = [24]float64{
	0.3, 0.25, 0.2, 0.2, 0.25, 0.4, 0.8, 1.4, 1.9, 2.0, 1.9, 1.7,
	1.5, 1.7, 1.8, 1.7, 1.5, 1.2, 0.9, 0.7, 0.6, 0.5, 0.4, 0.35,
}

var hourWeightSum = func() float64 {
	var s float64
	for _, w := range hourWeight {
		s += w
	}
	return s
}()

// weekendWeight is a Saturday's or Sunday's traffic against a weekday's.
var weekendWeight = 0.4

// flatten gives every hour and day the same weight. A gate that budgets
// bytes read per page compares runs made at any hour on any day; with the
// working day's shape, the last hour a page reads holds ten times more
// traffic at nine on a Monday than at three on a Sunday.
func flatten() {
	for h := range hourWeight {
		hourWeight[h] = 1
	}
	hourWeightSum = float64(len(hourWeight))
	weekendWeight = 1
}

func dayWeight(d time.Time) float64 {
	if wd := d.Weekday(); wd == time.Saturday || wd == time.Sunday {
		return weekendWeight
	}
	return 1
}

// plan is how many traces each day gets, in proportion to its weight and
// to how much of it has passed by end.
func plan(cfg config, est estate, end time.Time) (days []time.Time, traces []int) {
	start := window(end, cfg.days)
	var total float64
	var weights []float64
	for d := start; d.Before(end); d = d.AddDate(0, 0, 1) {
		w := dayWeight(d) * passed(d, end)
		days, weights = append(days, d), append(weights, w)
		total += w
	}
	all := float64(cfg.spans) / est.avgSpansPerTrace()
	for _, w := range weights {
		traces = append(traces, int(math.Round(all*w/total)))
	}
	return days, traces
}

// passed is the share of day d's weighted hours that lie before end.
func passed(d, end time.Time) float64 {
	var have, all float64
	for h, w := range hourWeight {
		all += w
		if d.Add(time.Duration(h+1) * time.Hour).Before(end.Add(time.Nanosecond)) {
			have += w
		} else if t := d.Add(time.Duration(h) * time.Hour); t.Before(end) {
			have += w * float64(end.Sub(t)) / float64(time.Hour)
		}
	}
	return have / all
}

// startIn draws a start time on day d before end, following hourWeight.
func startIn(rng *rand.Rand, d, end time.Time) time.Time {
	for {
		x := rng.Float64() * hourWeightSum
		h := 0
		for ; h < 23 && x >= hourWeight[h]; h++ {
			x -= hourWeight[h]
		}
		t := d.Add(time.Duration(h)*time.Hour + time.Duration(rng.Int64N(int64(time.Hour))))
		if t.Before(end) {
			return t
		}
	}
}

func backfill(ctx context.Context, store *ingest.Store, est estate, cfg config, end time.Time) {
	days, traces := plan(cfg, est, end)
	var spans, logs, metrics atomic.Int64
	began := time.Now()
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < cfg.workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				s, l, m, err := writeDay(ctx, store, est, cfg, days[i], end, traces[i], uint64(i))
				if err != nil {
					log.Fatalf("day %s: %v", days[i].Format("2006-01-02"), err)
				}
				spans.Add(int64(s))
				logs.Add(int64(l))
				metrics.Add(int64(m))
				log.Printf("%s: %d traces, %d spans, %d logs, %d metric points", days[i].Format("2006-01-02"), traces[i], s, l, m)
			}
		}()
	}
	for i := range days {
		select {
		case jobs <- i:
		case <-ctx.Done():
		}
	}
	close(jobs)
	wg.Wait()
	el := time.Since(began)
	log.Printf("backfill: %d spans, %d logs, %d metric points over %d days in %s (%.0f spans/s)",
		spans.Load(), logs.Load(), metrics.Load(), len(days), el.Round(time.Second), float64(spans.Load())/el.Seconds())
}

// writeDay writes day d's traces, their logs and the day's metrics.
func writeDay(ctx context.Context, store *ingest.Store, est estate, cfg config, d, end time.Time, n int, day uint64) (int, int, int, error) {
	envs, _ := envSetup(cfg.envKey)
	g := newGen(est, cfg.seed<<20|day, defaultOrg, cfg.envKey, envs)
	g.lean = cfg.lean
	var spans, logs, metrics int
	buf := make([]ingest.SpanRow, 0, batchSpans+64)
	var lbuf []ingest.LogRow
	flush := func() error {
		if len(buf) == 0 {
			return nil
		}
		if err := retry(ctx, func() error { return store.InsertSpans(ctx, buf) }); err != nil {
			return err
		}
		lbuf = g.logs(buf, lbuf[:0])
		lbuf = append(lbuf, g.extraLogsBeside(buf, int(float64(len(buf))*cfg.logsPerSpan))...)
		if err := retry(ctx, func() error { return store.InsertLogs(ctx, lbuf) }); err != nil {
			return err
		}
		spans += len(buf)
		logs += len(lbuf)
		buf = buf[:0]
		return nil
	}
	for i := 0; i < n; i++ {
		f := est.Flows[est.pick(g.rng)]
		buf = g.trace(f, startIn(g.rng, d, end), buf)
		if len(buf) >= batchSpans {
			if err := flush(); err != nil {
				return 0, 0, 0, err
			}
		}
	}
	if err := flush(); err != nil {
		return 0, 0, 0, err
	}

	// Metrics of the production services, one scrape per interval.
	services := est.services()
	var mbuf []ingest.MetricRow
	for t := d; t.Before(d.Add(24*time.Hour)) && t.Before(end); t = t.Add(cfg.metricInterval) {
		mbuf = g.metrics(services, envs[0].Value, t, d, mbuf)
		if len(mbuf) >= batchSpans {
			if err := retry(ctx, func() error { return store.InsertMetrics(ctx, mbuf) }); err != nil {
				return 0, 0, 0, err
			}
			metrics += len(mbuf)
			mbuf = mbuf[:0]
		}
	}
	if len(mbuf) > 0 {
		if err := retry(ctx, func() error { return store.InsertMetrics(ctx, mbuf) }); err != nil {
			return 0, 0, 0, err
		}
		metrics += len(mbuf)
	}
	return spans, logs, metrics, nil
}

// retry repeats an insert ClickHouse refused for want of memory or for
// too many parts, as a collector's retry would, after a pause that lets
// the merges catch up. A ClickHouse held to 3 GB refuses a backfill now
// and then while its merges of map-heavy parts run, and the insert of one
// block either lands whole or not at all, so trying again is safe.
func retry(ctx context.Context, insert func() error) error {
	var err error
	for attempt := 1; attempt <= 10; attempt++ {
		if err = insert(); err == nil {
			return nil
		}
		msg := err.Error()
		if !strings.Contains(msg, "code: 241") && !strings.Contains(msg, "code: 252") {
			return err
		}
		log.Printf("insert refused (%s), retrying in %ds", strings.SplitN(msg, ",", 2)[0], 5*attempt)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(5*attempt) * time.Second):
		}
	}
	return err
}

// live writes traffic as it happens, every ten seconds, at the average
// rate of the history, so the last hour a dashboard reads stays full
// while a load test runs. Metrics are scraped at their interval.
func live(ctx context.Context, store *ingest.Store, est estate, cfg config, from time.Time) {
	envs, _ := envSetup(cfg.envKey)
	g := newGen(est, cfg.seed<<20|0xfffff, defaultOrg, cfg.envKey, envs)
	perSecond := float64(cfg.spans) / est.avgSpansPerTrace() / float64(cfg.days*86400)
	log.Printf("live: %.1f traces/s", perSecond)
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	last, lastScrape, carry := from, from, 0.0
	services := est.services()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			now = now.UTC()
			want := perSecond*now.Sub(last).Seconds() + carry
			n := int(want)
			carry = want - float64(n)
			var buf []ingest.SpanRow
			for i := 0; i < n; i++ {
				f := est.Flows[est.pick(g.rng)]
				at := last.Add(time.Duration(g.rng.Int64N(int64(now.Sub(last)))))
				buf = g.trace(f, at, buf)
			}
			// A delayed hand-off lands in the future; keep it, as a
			// late span would arrive.
			if err := store.InsertSpans(ctx, buf); err != nil {
				log.Printf("live spans: %v", err)
			}
			if err := store.InsertLogs(ctx, g.logs(buf, nil)); err != nil {
				log.Printf("live logs: %v", err)
			}
			if now.Sub(lastScrape) >= cfg.metricInterval {
				if err := store.InsertMetrics(ctx, g.metrics(services, envs[0].Value, now, from, nil)); err != nil {
					log.Printf("live metrics: %v", err)
				}
				lastScrape = now
			}
			last = now
			fmt.Fprintf(os.Stderr, ".")
		}
	}
}
