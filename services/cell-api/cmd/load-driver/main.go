// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Command load-driver configures a load-test cell and puts users on it
// (deploy/loadtest/README.md).
//
//	load-driver setup -setup setup.json            # environment key, integrations, rules, dashboard
//	load-driver run -users 5 -duration 10m -dashboard-env production -out step.json
//	load-driver warm                                # fill the per-day caches before a step
//
// setup applies what seed-load wrote: the environment setting, then the
// configuration bundle, and waits until ClickHouse has finished
// recomputing the environment columns. -reset deletes the cell's
// integrations and dashboards first, to change how many there are.
//
// run simulates users who keep the dashboard and an integration page open
// (scenario.go) and reports, per endpoint, p50, p95, p99 and max, and from
// ClickHouse the CPU seconds, bytes read and the costliest queries of the
// step. -users 0 measures the cell with nobody reading it: the background
// work of alert rules, completion rules and the facet pass.
//
// It signs in as the seed administrator every fresh cell ships with
// (admin@sluicio.local / admin, e2e/README.md); the defaults point at the
// load-test stack, never at a development cell.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: load-driver setup|run [flags]")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	switch os.Args[1] {
	case "setup":
		setupCmd(ctx, os.Args[2:])
	case "run":
		runCmd(ctx, os.Args[2:])
	case "warm":
		warmCmd(ctx, os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		os.Exit(2)
	}
}

type common struct {
	api, ch, email, password string
}

func commonFlags(fs *flag.FlagSet) *common {
	c := &common{}
	fs.StringVar(&c.api, "api", "http://127.0.0.1:18081", "cell-api of the load-test stack")
	fs.StringVar(&c.ch, "clickhouse", "http://127.0.0.1:18123", "ClickHouse HTTP endpoint of the load-test stack")
	fs.StringVar(&c.email, "email", "admin@sluicio.local", "user to sign in as")
	fs.StringVar(&c.password, "password", "admin", "password (the seed administrator's by default)")
	return c
}

func setupCmd(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	c := commonFlags(fs)
	path := fs.String("setup", "setup.json", "the file seed-load -setup-out wrote")
	reset := fs.Bool("reset", false, "delete every integration and dashboard first")
	_ = fs.Parse(args)

	raw, err := os.ReadFile(*path)
	if err != nil {
		log.Fatal(err)
	}
	var doc struct {
		Bundle               json.RawMessage `json:"bundle"`
		TelemetryEnvironment json.RawMessage `json:"telemetry_environment"`
		Retention            json.RawMessage `json:"retention"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		log.Fatal(err)
	}
	cl := newClient(c.api, newRecorder())
	if err := cl.login(ctx, c.email, c.password); err != nil {
		log.Fatalf("sign in: %v", err)
	}
	if *reset {
		resetCell(ctx, cl)
	}
	if _, err := cl.do(ctx, http.MethodPut, "/api/v1/cell-settings/telemetry-environment", doc.TelemetryEnvironment, nil); err != nil {
		log.Fatalf("environment setting: %v", err)
	}
	if len(doc.Retention) > 0 {
		// Past the free cap this needs a licence with long retention.
		if _, err := cl.do(ctx, http.MethodPatch, "/api/v1/cell-settings/retention", doc.Retention, nil); err != nil {
			log.Fatalf("retention: %v (past 14 days it needs a licensed cell)", err)
		}
	}
	var report map[string]any
	if _, err := cl.do(ctx, http.MethodPost, "/api/v1/settings/config-import?mode=replace", doc.Bundle, &report); err != nil {
		log.Fatalf("import: %v", err)
	}
	if s, ok := report["sections"].(map[string]any); ok {
		for name, v := range s {
			b, _ := json.Marshal(v)
			log.Printf("import %s: %s", name, b)
		}
	}
	ch := newCH(c.ch)
	var keep struct {
		Traces int `json:"traces_days"`
	}
	if len(doc.Retention) > 0 && json.Unmarshal(doc.Retention, &keep) == nil && keep.Traces > 0 {
		// The enforcer applies retention as a table TTL in the background;
		// rows written before it would be dropped at the old one.
		want := fmt.Sprintf("toIntervalDay(%d)", keep.Traces)
		for {
			ttl, err := ch.tracesTTL(ctx)
			if err != nil {
				log.Fatalf("ttl: %v", err)
			}
			if strings.Contains(ttl, want) {
				break
			}
			log.Printf("waiting for the retention to reach the table (%s)", ttl)
			if !sleep(ctx, 5*time.Second) {
				return
			}
		}
	}
	for {
		n, err := ch.pendingMutations(ctx)
		if err != nil {
			log.Fatalf("mutations: %v", err)
		}
		if n == 0 {
			break
		}
		log.Printf("waiting for %d ClickHouse mutations (environment columns)", n)
		if !sleep(ctx, 5*time.Second) {
			return
		}
	}
	log.Print("setup done")
}

func resetCell(ctx context.Context, cl *apiClient) {
	var list struct {
		Integrations []struct {
			ID string `json:"id"`
		} `json:"integrations"`
	}
	if _, err := cl.do(ctx, http.MethodGet, "/api/v1/integrations?range=1h&stats=defer&env=", nil, &list); err != nil {
		log.Fatalf("list integrations: %v", err)
	}
	for _, in := range list.Integrations {
		if _, err := cl.do(ctx, http.MethodDelete, "/api/v1/integrations/"+in.ID, nil, nil); err != nil {
			log.Fatalf("delete integration: %v", err)
		}
	}
	var dashboards []struct {
		ID string `json:"id"`
	}
	if _, err := cl.do(ctx, http.MethodGet, "/api/v1/dashboards", nil, &dashboards); err == nil {
		for _, d := range dashboards {
			_, _ = cl.do(ctx, http.MethodDelete, "/api/v1/dashboards/"+d.ID, nil, nil)
		}
	}
	log.Printf("reset: deleted %d integrations, %d dashboards", len(list.Integrations), len(dashboards))
}

// warmCmd reads what a cell keeps per day once for every integration: the
// open-error history (store.errorHistoryCache) is read in full the first
// time a scope is asked for after a restart or after midnight UTC, and
// once a day after that. A step measures the cell in its steady state,
// so the one-time read happens here, not inside a step.
func warmCmd(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("warm", flag.ExitOnError)
	c := commonFlags(fs)
	window := fs.String("range", "1h", "time window of the pages")
	pageEnv := fs.String("page-env", "production", "environments the integration page reads")
	_ = fs.Parse(args)
	cl := newClient(c.api, newRecorder())
	if err := cl.login(ctx, c.email, c.password); err != nil {
		log.Fatalf("sign in: %v", err)
	}
	var list struct {
		Integrations []struct {
			ID string `json:"id"`
		} `json:"integrations"`
	}
	if _, err := cl.do(ctx, http.MethodGet, "/api/v1/integrations?range=1h&stats=defer&env=", nil, &list); err != nil {
		log.Fatalf("list integrations: %v", err)
	}
	start := time.Now()
	envs := splitEnvs(*pageEnv)
	_, _ = cl.do(ctx, http.MethodGet, "/api/v1/errors?range=1h", nil, nil)
	failed := 0
	for _, in := range list.Integrations {
		if _, err := cl.do(ctx, http.MethodGet, fill("/api/v1/integrations/{id}?range={range}{env}", in.ID, *window, envs), nil, nil); err != nil {
			failed++
		}
	}
	log.Printf("warm: read %d integrations in %s (%d failed)", len(list.Integrations), time.Since(start).Round(time.Second), failed)
}

// result is one step, written as JSON for the report.
type result struct {
	Label     string               `json:"label"`
	Users     int                  `json:"users"`
	DashEnvs  []string             `json:"dashboard_env"`
	PageEnvs  []string             `json:"page_env"`
	Window    string               `json:"range"`
	DashRange string               `json:"dashboard_range,omitempty"`
	Started   time.Time            `json:"started"`
	Seconds   float64              `json:"seconds"`
	Volume    volume               `json:"volume"`
	Endpoints []endpointStats      `json:"endpoints"`
	CH        stepCost             `json:"clickhouse"`
	Load      []containerLoad      `json:"containers"`
	Jobs      []jobCost            `json:"jobs"`
	Overlap   []overlapStats       `json:"overlap"`
	Timeline  []request            `json:"timeline"`
	Verdict   verdict              `json:"verdict"`
	Ingest    *ingestStats         `json:"ingest,omitempty"`
	Parts     []partsSample        `json:"parts"`
	Lag       map[string][]float64 `json:"ingest_lag_seconds"`
	Runs      map[string]string    `json:"background_longest_run"`
	// Reads is what one request of each endpoint cost ClickHouse, from
	// the reads cell-api tagged with its route; Background the untagged.
	Reads      []readCost     `json:"page_reads"`
	Background backgroundCost `json:"background_reads"`
}

func runCmd(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	c := commonFlags(fs)
	users := fs.Int("users", 1, "simulated users; 0 measures the idle cell")
	duration := fs.Duration("duration", 10*time.Minute, "length of the step")
	dashEnv := fs.String("dashboard-env", "", "environments the dashboard reads, comma separated; empty reads them all, as a new dashboard does")
	pageEnv := fs.String("page-env", "production", "environments the integration page reads; production is what a page opens on")
	window := fs.String("range", "1h", "time window of the pages")
	dashWindow := fs.String("dashboard-range", "", "time window of the dashboard, when it differs from -range (24h, 7d)")
	label := fs.String("label", "", "name of the step in the output")
	out := fs.String("out", "", "write the result as JSON here")
	runtime := fs.String("runtime", "podman", "container runtime to sample stats from")
	containers := fs.String("containers", "sluicio-load-clickhouse-1,sluicio-load-cell-api-1,sluicio-load-cell-ingest-1,sluicio-load-postgres-1", "containers whose CPU, memory, restarts and OOM kills are watched during the step")
	ingestPath := fs.String("ingest-stats", "", "the live OTLP sender's counters (seed-load -stats), to judge ingest by")
	var lim limits
	fs.DurationVar(&lim.dashboardP95, "max-dashboard-p95", 3*time.Second, "a whole dashboard pass at p95 must be faster than this")
	fs.DurationVar(&lim.pageP95, "max-page-p95", 2*time.Second, "an integration page's detail at p95 must be faster than this")
	fs.DurationVar(&lim.maxLag, "max-ingest-lag", 30*time.Second, "ingest lag must stay under this")
	metricsTab := fs.Bool("metrics-tab", false, "each user also opens the integration's Metrics tab and one metric's chart when moving to another integration")
	tabs := fs.Bool("tabs", false, "each user also opens the integration's Messages, Logs and Errors tabs when moving to another integration")
	skip := fs.String("skip", "", "criteria to record but not judge, comma separated: those a ramp's baseline already breaks")
	skipPages := fs.Bool("skip-pages", false, "record the page criteria but judge only ingest, memory, merges and background jobs: where ingest itself stops")
	budgetPath := fs.String("budget", "", "also hold each page read to the ClickHouse bytes and CPU per request in this file (deploy/loadtest/gate-budget.json)")
	_ = fs.Parse(args)
	var bud *budget
	if *budgetPath != "" {
		var err error
		if bud, err = readBudget(*budgetPath); err != nil {
			log.Fatal(err)
		}
	}
	lim.skip = map[string]bool{}
	if *skipPages {
		lim.skip["dashboard p95"], lim.skip["integration page p95"], lim.skip["page errors"] = true, true, true
	}
	for _, n := range strings.Split(*skip, ",") {
		if n = strings.TrimSpace(n); n != "" {
			lim.skip[n] = true
		}
	}

	dashEnvs, pageEnvs := splitEnvs(*dashEnv), splitEnvs(*pageEnv)
	if *label == "" {
		*label = fmt.Sprintf("%d users, dashboard env=%s, page env=%s", *users, *dashEnv, *pageEnv)
	}
	ch := newCH(c.ch)
	vol, err := ch.volume(ctx)
	if err != nil {
		log.Fatalf("clickhouse: %v", err)
	}

	rec := newRecorder()
	admin := newClient(c.api, rec)
	if err := admin.login(ctx, c.email, c.password); err != nil {
		log.Fatalf("sign in: %v", err)
	}
	var list struct {
		Integrations []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"integrations"`
	}
	if _, err := admin.do(ctx, http.MethodGet, "/api/v1/integrations?range=1h&stats=defer&env=", nil, &list); err != nil {
		log.Fatalf("list integrations: %v", err)
	}
	ids := make([]string, len(list.Integrations))
	names := map[string]string{}
	for i, in := range list.Integrations {
		ids[i] = in.ID
		names[in.ID] = in.Name
	}
	if len(ids) == 0 && *users > 0 {
		log.Fatal("no integrations: run setup first")
	}

	cpu0, err := ch.serverCPU(ctx)
	if err != nil {
		log.Fatalf("clickhouse: %v", err)
	}
	ev0, _ := ch.serverEvents(ctx)
	watched := splitEnvs(*containers)
	before := map[string]containerState{}
	for _, n := range watched {
		if st, err := inspect(*runtime, n); err == nil {
			before[n] = st
		}
	}
	var ingest0 *ingestStats
	if *ingestPath != "" {
		ingest0, _ = readIngestStats(*ingestPath)
	}
	started := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, *duration)
	defer cancel()
	loads := sampleContainers(runCtx, *runtime, watched, 5*time.Second)
	smp := ch.sample(runCtx, 15*time.Second)
	var wg sync.WaitGroup
	for n := 0; n < *users; n++ {
		cl := newClient(c.api, rec)
		if err := cl.login(ctx, c.email, c.password); err != nil {
			log.Fatalf("sign in user %d: %v", n, err)
		}
		dw := *dashWindow
		if dw == "" {
			dw = *window
		}
		u := &user{n: n, c: cl, window: *window, dashWindow: dw, dashEnvs: dashEnvs, pageEnvs: pageEnvs, ids: ids, names: names, metricsTab: *metricsTab, tabs: *tabs}
		// Users arrive over the first refresh interval, not all at once.
		delay := time.Duration(n) * refreshEvery / time.Duration(max(*users, 1))
		// Two tabs, each with its own app shell.
		wg.Add(4)
		go func() { defer wg.Done(); sleep(runCtx, delay); u.dashboard(runCtx) }()
		go func() { defer wg.Done(); sleep(runCtx, delay+refreshEvery/2); u.page(runCtx) }()
		go func() { defer wg.Done(); sleep(runCtx, delay); u.shell(runCtx) }()
		go func() { defer wg.Done(); sleep(runCtx, delay+shellEvery/2); u.shell(runCtx) }()
	}
	log.Printf("%s: %d users for %s over %d integrations (%d spans)", *label, *users, *duration, len(ids), vol.Spans)
	<-runCtx.Done()
	wg.Wait()
	ended := time.Now()

	cpu1, err := ch.serverCPU(context.Background())
	if err != nil {
		log.Fatalf("clickhouse: %v", err)
	}
	cost, err := ch.cost(context.Background(), started, ended)
	if err != nil {
		log.Fatalf("query log: %v", err)
	}
	cost.ServerCPUSeconds = round1(cpu1 - cpu0)
	jobs, err := ch.jobs(context.Background(), started, ended)
	if err != nil {
		log.Fatalf("jobs: %v", err)
	}
	bg, err := ch.backgroundIntervals(context.Background(), started, ended)
	if err != nil {
		log.Fatalf("background: %v", err)
	}
	ev1, _ := ch.serverEvents(context.Background())
	after := map[string]containerState{}
	for _, n := range watched {
		if st, err := inspect(*runtime, n); err == nil {
			after[n] = st
		}
	}
	var ingestDelta *ingestStats
	if ingest0 != nil {
		if ingest1, err := readIngestStats(*ingestPath); err == nil {
			d := ingest1.minus(*ingest0)
			ingestDelta = &d
		}
	}
	fails, _ := ch.failures(context.Background(), started, ended)
	runs, err := ch.longestRuns(context.Background(), started, ended)
	if err != nil {
		log.Printf("background runs: %v", err)
	}
	smp.mu.Lock()
	lag, parts := smp.lag, smp.parts
	smp.mu.Unlock()
	res := result{
		Label: *label, Users: *users, DashEnvs: dashEnvs, PageEnvs: pageEnvs, Window: *window, DashRange: *dashWindow, Started: started,
		Seconds: ended.Sub(started).Seconds(), Volume: vol, Endpoints: rec.summary(), CH: cost, Load: loads(), Timeline: rec.timeline,
		Jobs: jobs, Overlap: overlaps(rec.timeline, bg),
		Ingest: ingestDelta, Parts: parts, Lag: lag, Runs: map[string]string{},
	}
	for j, d := range runs {
		res.Runs[j] = d.Round(time.Second).String()
	}
	res.Reads, res.Background, err = ch.readCosts(context.Background(), started, ended, res.Endpoints)
	if err != nil {
		log.Fatalf("page reads: %v", err)
	}
	var extra []check
	if bud != nil {
		extra = budgetChecks(bud, res.Reads, res.Background)
	}
	res.Verdict = judge(res, lim, lag, parts, ingestDelta, ev0, ev1, fails, before, after, runs, extra...)
	printResult(res)
	if *out != "" {
		b, _ := json.MarshalIndent(res, "", "  ")
		if err := os.WriteFile(*out, b, 0o644); err != nil {
			log.Fatal(err)
		}
	}
	if !res.Verdict.Pass {
		os.Exit(3)
	}
}

func printResult(r result) {
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintf(os.Stdout, "\n%s: %.0fs, %d spans (%d in the last hour)\n", r.Label, r.Seconds, r.Volume.Spans, uint64(r.Volume.SpansPerHr))
	fmt.Fprintln(w, "endpoint\tcount\terrors\tp50 ms\tp95 ms\tp99 ms\tmax ms\t")
	for _, e := range r.Endpoints {
		fmt.Fprintf(w, "%s\t%d\t%d\t%.0f\t%.0f\t%.0f\t%.0f\t\n", e.Endpoint, e.Count, e.Errors, e.P50, e.P95, e.P99, e.Max)
	}
	w.Flush()
	ch := r.CH
	fmt.Printf("\nClickHouse: %.1f CPU s server-wide (%.2f cores), %.1f CPU s in %d reads (%d failed), %.2f GiB read, peak query memory %.0f MiB\n",
		ch.ServerCPUSeconds, ch.ServerCPUSeconds/r.Seconds, ch.QueryCPUSeconds, ch.Queries, ch.Failed, ch.ReadBytes/(1<<30), ch.PeakMemory/(1<<20))
	for _, q := range ch.Top {
		fmt.Printf("  %5.1f%%  %6.1f CPU s  %5d x  p95 %6.0f ms  %8.1f MiB/q  %s\n",
			q.CPUShare, q.CPUSeconds, q.Count, q.P95ms, q.ReadBytes/float64(max(q.Count, 1))/(1<<20), trim(q.Sample, 140))
	}
	fmt.Println("\nClickHouse reads by job (shared: also read by pages):")
	for _, j := range r.Jobs {
		shared := ""
		if j.SharedOrPage {
			shared = " (shared)"
		}
		fmt.Printf("  %-44s %6d q  %7.1f CPU s  %7.1f CPU s/h  %7.1f GiB  p95 %6.0f ms  max %6.0f ms%s\n", j.Job, j.Queries, j.CPUSeconds, j.CPUPerHour, j.ReadGiB, j.P95ms, j.MaxMs, shared)
	}
	fmt.Println("\nClickHouse per request, from the reads cell-api tagged with the route:")
	for _, c := range r.Reads {
		fmt.Printf("  %-32s %5d req  %6d q  %8.2f MiB/req  %10.0f rows/req  %7.1f ms CPU/req\n", c.Endpoint, c.Requests, c.Queries, c.ReadMiBPerRequest, c.RowsPerRequest, c.CPUmsPerRequest)
	}
	fmt.Printf("  %-32s %6d q  %8.2f MiB/min (%.2f without the 15-minute and hourly jobs)  %.1f CPU s\n", "background (untagged)", r.Background.Queries, r.Background.ReadMiBPerMin, r.Background.SteadyReadMiBPerMin, r.Background.CPUSeconds)
	if len(r.Overlap) > 0 {
		fmt.Println("\nWhile a background job ran beside it (p50 / p95 ms):")
		for _, o := range r.Overlap {
			fmt.Printf("  %-26s overlapped %4d: %6.0f / %6.0f   clear %4d: %6.0f / %6.0f\n", o.Endpoint, o.Overlapped, o.OverlapP50, o.OverlapP95, o.Clear, o.ClearP50, o.ClearP95)
		}
	}
	for _, l := range r.Load {
		fmt.Printf("  container %s: CPU avg %.0f%% max %.0f%% (100%% = one core), memory max %.0f of %.0f MiB\n", l.Name, l.CPUAvgPct, l.CPUMaxPct, l.MemMaxMiB, l.MemLimitMB)
	}
	fmt.Println()
	for _, c := range r.Verdict.Checks {
		mark := "ok  "
		if !c.Pass {
			mark = "FAIL"
		}
		if c.Skipped {
			mark = "skip"
		}
		detail := ""
		if c.Detail != "" {
			detail = " - " + c.Detail
		}
		fmt.Printf("  %s %-24s %s (limit: %s)%s\n", mark, c.Name, c.Value, c.Limit, detail)
	}
	if r.Verdict.Pass {
		fmt.Println("VERDICT: holds")
	} else {
		fmt.Printf("VERDICT: breaks (%s)\n", strings.Join(r.Verdict.Failed, ", "))
	}
	for _, f := range ch.FailedSamples {
		fmt.Printf("  failed: %s\n", trim(f, 300))
	}
}

func splitEnvs(s string) []string {
	var out []string
	for _, e := range strings.Split(s, ",") {
		if e = strings.TrimSpace(e); e != "" {
			out = append(out, e)
		}
	}
	return out
}

func trim(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
