// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestFillReadsLikeTheFrontend(t *testing.T) {
	got := fill("/api/v1/integrations/{id}/flow?range={range}{env}", "abc", "1h", []string{"production", "test"})
	want := "/api/v1/integrations/abc/flow?range=1h&env=production&env=test"
	if got != want {
		t.Errorf("got %s", got)
	}
	if got := fill("/x?range={range}{env}", "", "24h", nil); got != "/x?range=24h" {
		t.Errorf("no environment reads them all: %s", got)
	}
}

func TestBatchesOfTen(t *testing.T) {
	ids := make([]string, 23)
	b := batches(ids, statsBatch)
	if len(b) != 3 || len(b[0]) != 10 || len(b[2]) != 3 {
		t.Errorf("batches %d: %d, %d", len(b), len(b[0]), len(b[len(b)-1]))
	}
	if len(batches(nil, 10)) != 0 {
		t.Error("no integrations, no batches")
	}
}

func TestSummary(t *testing.T) {
	r := newRecorder()
	for i := 1; i <= 100; i++ {
		r.add("a", time.Duration(i)*time.Millisecond, 200, nil)
	}
	r.add("a", 0, 504, nil)
	s := r.summary()
	if len(s) != 1 {
		t.Fatalf("%d endpoints", len(s))
	}
	a := s[0]
	if a.Count != 100 || a.Errors != 1 || a.Codes[504] != 1 || a.P50 != 50 || a.P95 != 95 || a.P99 != 99 || a.Max != 100 {
		t.Errorf("%+v", a)
	}
}

func TestParseMem(t *testing.T) {
	used, limit := parseMem("584.6MB / 3.221GB")
	if used < 557 || used > 558 || limit < 3071 || limit > 3072 {
		t.Errorf("%f of %f MiB", used, limit)
	}
	if u, l := parseMem(""); u != 0 || l != 0 {
		t.Error("no reading is zero")
	}
}

func TestOverlaps(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	bg := []interval{{Job: "facet pass", Start: t0.Add(10 * time.Second), End: t0.Add(20 * time.Second)}}
	timeline := []request{
		{Endpoint: "dashboard stats batch", Start: t0, Ms: 100},                              // before it
		{Endpoint: "dashboard stats batch", Start: t0.Add(9900 * time.Millisecond), Ms: 500}, // runs into it
		{Endpoint: "dashboard stats batch", Start: t0.Add(15 * time.Second), Ms: 900},        // inside it
		{Endpoint: "dashboard stats batch", Start: t0.Add(20 * time.Second), Ms: 120},        // after it
	}
	o := overlaps(timeline, bg)
	if len(o) != 1 {
		t.Fatalf("%d endpoints", len(o))
	}
	got := o[0]
	if got.Overlapped != 2 || got.Clear != 2 || got.OverlapP95 != 900 || got.ClearP95 != 120 || got.ByJobP50["facet pass"] != 500 {
		t.Errorf("%+v", got)
	}
}

func TestJudge(t *testing.T) {
	lim := limits{dashboardP95: 3 * time.Second, pageP95: 2 * time.Second, maxLag: 30 * time.Second}
	r := result{Seconds: 300, Endpoints: []endpointStats{
		{Endpoint: "dashboard pass", Count: 100, P95: 2500},
		{Endpoint: "integration", Count: 100, P95: 2100},
	}}
	lag := map[string][]float64{"traces": {1, 1, 2, 2, 3, 3}}
	parts := []partsSample{{Total: 100, MaxInOne: 20}, {Total: 120, MaxInOne: 25}}
	runs := map[string]time.Duration{"facet pass (15 min)": 4 * time.Minute}
	v := judge(r, lim, lag, parts, nil, nil, nil, nil, nil, nil, runs)
	if v.Pass || len(v.Failed) != 1 || v.Failed[0] != "integration page p95" {
		t.Fatalf("only the page is over its limit: %+v", v)
	}

	// Lag that grows past the limit, a memory error and an OOM kill.
	lag["traces"] = []float64{1, 2, 10, 20, 40, 60}
	v = judge(r, lim, lag, parts, nil, nil, nil, map[string]int{"Select 241": 2},
		map[string]containerState{"ch": {Running: true}}, map[string]containerState{"ch": {Restarts: 1, OOMKilled: true, Running: true}}, runs)
	failed := strings.Join(v.Failed, ",")
	for _, want := range []string{"ingest lag traces", "ClickHouse memory"} {
		if !strings.Contains(failed, want) {
			t.Errorf("%s should fail: %s", want, failed)
		}
	}

	// A sender that delivers well under what it was asked is ingest
	// falling behind.
	behind := &ingestStats{Requests: 100, Points: 150_000, PointRate: 800}
	if v := judge(r, lim, nil, parts, behind, nil, nil, nil, nil, nil, runs); !strings.Contains(strings.Join(v.Failed, ","), "ingest rate") {
		t.Errorf("500 of 800 points/s delivered keeps up? %+v", v.Failed)
	}

	// A clock that jumped is not ingest lag, but it spoils the step.
	skew := map[string][]float64{"logs": {-1860, -1860, -1860, 0.1, 0.2, 0.2, 0.3}}
	v = judge(r, lim, skew, parts, nil, nil, nil, nil, nil, nil, runs)
	failed = strings.Join(v.Failed, ",")
	if !strings.Contains(failed, "clocks agree") || strings.Contains(failed, "ingest lag logs") {
		t.Errorf("a clock jump is named as such, not as lag: %s", failed)
	}

	// A criterion the baseline already breaks is not judged.
	lim.skip = map[string]bool{"integration page p95": true}
	if v := judge(r, lim, nil, parts, nil, nil, nil, nil, nil, nil, map[string]time.Duration{}); !v.Pass {
		t.Errorf("a skipped criterion decides nothing: %+v", v.Failed)
	}
	lim.skip = nil

	// A background job that overran its interval.
	runs["alert engine: error rules (1 min)"] = 90 * time.Second
	v = judge(r, lim, nil, nil, nil, nil, nil, nil, nil, nil, runs)
	if !strings.Contains(strings.Join(v.Failed, ","), "background jobs in time") {
		t.Errorf("an alert pass of 90 s overruns its minute: %+v", v.Failed)
	}
}

// Every endpoint a user reads is joined to the route cell-api tags its
// reads with; a missing one would leave that endpoint out of the gate.
func TestEveryRecordedReadHasItsRoute(t *testing.T) {
	want := map[string]string{
		"integration":           "GET /api/v1/integrations/{id}",
		"integration flow":      "GET /api/v1/integrations/{id}/flow",
		"dashboard list":        "GET /api/v1/integrations",
		"dashboard stats batch": "GET /api/v1/integrations/stats",
		"shell errors":          "GET /api/v1/errors",
		"metrics chart":         "GET /api/v1/metric-series",
	}
	for label, route := range want {
		if routes[label] != route {
			t.Errorf("%s: route %q, want %q", label, routes[label], route)
		}
	}
	for _, list := range [][]pageRead{integrationPage, dashboardSide, shellPoll} {
		for _, r := range list {
			if routes[r.Label] == "" {
				t.Errorf("%s has no route", r.Label)
			}
		}
	}
}

func TestBudgetChecks(t *testing.T) {
	var b budget
	if err := json.Unmarshal([]byte(`{"endpoints": {"integration": {"read_mib": 2, "cpu_ms": 50}, "integration flow": {"read_mib": 1, "cpu_ms": 0}, "shell errors": {"read_mib": 1, "cpu_ms": 10}},
		"background_steady_read_mib_per_minute": 5}`), &b); err != nil {
		t.Fatal(err)
	}
	costs := []readCost{
		costOf("integration", "GET /api/v1/integrations/{id}", 10, routeRow{Queries: 30, Bytes: 15 << 20, CPU: 400}),
		costOf("integration flow", "GET /api/v1/integrations/{id}/flow", 10, routeRow{}),
	}
	got := map[string]check{}
	for _, c := range budgetChecks(&b, costs, backgroundCost{SteadyReadMiBPerMin: 6}) {
		got[c.Name] = c
	}
	if c := got["reads: integration"]; !c.Pass {
		t.Errorf("1.5 MiB and 40 ms a request is inside 2 MiB and 50 ms: %+v", c)
	}
	if c := got["reads: integration flow"]; c.Pass {
		t.Errorf("an endpoint with no tagged reads passed: %+v", c)
	}
	if c := got["reads: shell errors"]; c.Pass || c.Value != "not asked" {
		t.Errorf("an endpoint never asked passed: %+v", c)
	}
	if c := got["reads: background"]; c.Pass {
		t.Errorf("6 MiB a minute passed a budget of 5: %+v", c)
	}
	b.Endpoints["integration"] = endpointBudget{ReadMiB: 1, CPUms: 50}
	for _, c := range budgetChecks(&b, costs, backgroundCost{}) {
		if c.Name == "reads: integration" && c.Pass {
			t.Errorf("1.5 MiB a request passed a budget of 1: %+v", c)
		}
	}
}

func TestParseStatsOfEitherRuntime(t *testing.T) {
	podman := parseStats([]byte(`[{"name": "a", "mem_usage": "1MB / 2MB"}]`))
	docker := parseStats([]byte("{\"Name\":\"a\",\"MemUsage\":\"1MiB / 2MiB\"}\n{\"Name\":\"b\",\"MemUsage\":\"1MiB / 2MiB\"}\n"))
	if len(podman) != 1 || len(docker) != 2 || docker[1]["Name"] != "b" {
		t.Errorf("podman %v, docker %v", podman, docker)
	}
}
