// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// A load test is only as good as the likeness of its estate, so the
// shape is asserted rather than described: the mix of integration kinds,
// that every trace is one tree across services in one environment, that
// the shared services carry what tells their flows apart, that the hub's
// children do not (so only include-descendants brings them in), and that
// errors, delays and lost messages happen at the rates the estate
// promises.

package main

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/sluicio/sluicio-app/services/cell-ingest/internal/ingest"
)

func TestEstateShape(t *testing.T) {
	est := buildEstate(60, 1)
	again := buildEstate(60, 1)
	a, _ := json.Marshal(est)
	b, _ := json.Marshal(again)
	if string(a) != string(b) {
		t.Fatal("the same seed must give the same estate")
	}

	kinds := map[flowKind]int{}
	slugs := map[string]bool{}
	var weight float64
	for _, f := range est.Flows {
		kinds[f.Kind]++
		weight += f.Weight
		if slugs[f.Slug] {
			t.Fatalf("slug %s twice", f.Slug)
		}
		slugs[f.Slug] = true
		if len(f.Hops) < 2 || len(f.Hops) > 5 {
			t.Errorf("%s: %d hops", f.Slug, len(f.Hops))
		}
	}
	want := map[flowKind]int{kindChain: 36, kindShared: 12, kindDescendants: 6, kindPrefix: 6, kindPlatform: 1}
	for k, n := range want {
		if kinds[k] != n {
			t.Errorf("%s: %d flows, want %d", k, kinds[k], n)
		}
	}
	if math.Abs(weight-1) > 1e-9 {
		t.Errorf("weights sum to %f", weight)
	}
	if n := len(est.integrations()); n != 60 {
		t.Errorf("%d integrations", n)
	}
	// Skewed: the heaviest flow carries many times the lightest.
	lo, hi := 1.0, 0.0
	for _, f := range est.integrations() {
		lo, hi = math.Min(lo, f.Weight), math.Max(hi, f.Weight)
	}
	if hi/lo < 10 {
		t.Errorf("volume is not skewed: %f to %f", lo, hi)
	}
}

func TestEstateTraces(t *testing.T) {
	est := buildEstate(60, 1)
	envs, _ := envSetup("environment")
	g := newGen(est, 7, defaultOrg, "environment", envs)
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	var traces, failed, delayed, lost, spans, mapBytes int
	envSeen := map[string]int{}
	for i := 0; i < 20000; i++ {
		f := est.Flows[est.pick(g.rng)]
		rows := g.trace(f, start, nil)
		traces++

		ids := map[string]ingest.SpanRow{}
		env := map[string]bool{}
		for _, r := range rows {
			spans++
			mapBytes += storedMapBytes(r.SpanAttributes)
			ids[r.SpanID] = r
			env[r.ResourceAttributes["environment"]] = true
			if r.OrganizationID != defaultOrg {
				t.Fatalf("org %q", r.OrganizationID)
			}
			if _, ok := r.ResourceAttributes["deployment.environment.name"]; ok {
				t.Fatal("the custom key estate must not carry OpenTelemetry's key")
			}
		}
		if len(env) != 1 {
			t.Fatalf("a trace runs in one environment: %v", env)
		}
		for e := range env {
			envSeen[e]++
		}

		roots, isErr := 0, false
		services := map[string]bool{}
		for _, r := range rows {
			services[r.ServiceName] = true
			if r.TraceID != rows[0].TraceID {
				t.Fatal("one trace id per trace")
			}
			if r.ParentSpanID == "" {
				roots++
				if r.ServiceName != f.Hops[0].Service {
					t.Fatalf("%s: root in %s", f.Slug, r.ServiceName)
				}
				continue
			}
			p, ok := ids[r.ParentSpanID]
			if !ok {
				t.Fatalf("%s: span %s has no parent in the trace", f.Slug, r.SpanName)
			}
			if p.ServiceName != r.ServiceName && r.SpanKind != "Consumer" && r.SpanKind != "Server" && r.SpanKind != "Internal" {
				t.Fatalf("%s: a %s span crosses services", f.Slug, r.SpanKind)
			}
			if r.StatusCode == "Error" {
				isErr = true
				if len(r.EventsName) != 1 || r.EventsName[0] != "exception" || r.EventsAttributes[0]["exception.type"] == "" {
					t.Fatalf("a failed span carries its exception: %+v", r.EventsName)
				}
			}
			switch r.ServiceName {
			case esbGateway, esbRouter:
				if r.SpanAttributes["integration.flow"] == "" && (r.SpanKind == "Consumer" || r.SpanName == "route") {
					t.Fatalf("ESB entry spans say which flow they carry")
				}
			case b2bTranslator:
				if _, ok := r.SpanAttributes["http.route"]; ok {
					t.Fatal("the translator must not carry the route: only include-descendants reaches it")
				}
			case b2bHub:
				if r.SpanKind == "Server" && r.SpanAttributes["http.route"] != f.FlowKey {
					t.Fatalf("the hub's entry span carries its flow's route: %q", r.SpanAttributes["http.route"])
				}
			}
		}
		if roots != 1 {
			t.Fatalf("%s: %d roots", f.Slug, roots)
		}
		if isErr {
			failed++
		} else if !services[f.Hops[len(f.Hops)-1].Service] {
			lost++
		}
		// A delayed hand-off: some span starts minutes after the root.
		for _, r := range rows {
			if r.Timestamp.Sub(start) >= 5*time.Minute {
				delayed++
				break
			}
		}
		if f.Kind == kindDescendants && !isErr && len(rows) > 0 {
			// The translator hangs under the hub's partner span.
			for _, r := range rows {
				if r.ServiceName == b2bTranslator && r.SpanName == "translate" && ids[r.ParentSpanID].ServiceName != b2bHub {
					t.Fatal("the translator is a child of the hub")
				}
			}
		}
	}
	share := func(n int) float64 { return float64(n) / float64(traces) }
	// Customer cells carry span attribute maps of about 650 bytes a row
	// (system.columns, data_uncompressed_bytes over rows). This estimate
	// reads 779 where ClickHouse measured 642 for the same estate, so the
	// band is on the estimate.
	if avg := mapBytes / spans; avg < 720 || avg > 840 {
		t.Errorf("span attribute maps average %d bytes a row", avg)
	}
	if s := share(failed); s < 0.008 || s > 0.04 {
		t.Errorf("failed traces %.3f", s)
	}
	if s := share(lost); s < 0.001 || s > 0.01 {
		t.Errorf("lost messages %.4f", s)
	}
	if s := share(delayed); s < 0.01 || s > 0.03 {
		t.Errorf("delayed traces %.3f", s)
	}
	if s := share(envSeen["prd"]); s < 0.82 || s > 0.88 {
		t.Errorf("production share %.3f", s)
	}
	if envSeen["acc"] == 0 || envSeen["test"] == 0 {
		t.Errorf("every environment is seen: %v", envSeen)
	}
}

func TestOpenTelemetryKey(t *testing.T) {
	est := buildEstate(10, 1)
	envs, te := envSetup("deployment.environment.name")
	if te.Key != "" || len(te.Aliases) != 0 {
		t.Errorf("OpenTelemetry's key needs no setting: %+v", te)
	}
	g := newGen(est, 1, defaultOrg, "deployment.environment.name", envs)
	rows := g.trace(est.Flows[0], time.Now(), nil)
	if v := rows[0].ResourceAttributes["deployment.environment.name"]; v != "production" && v != "acceptance" && v != "test" {
		t.Errorf("environment %q", v)
	}
}

func TestPlanHitsTheSpanTarget(t *testing.T) {
	est := buildEstate(60, 1)
	cfg := config{spans: 6_000_000, days: 30, integrations: 60, seed: 1, envKey: "environment"}
	end := time.Date(2026, 12, 4, 14, 30, 0, 0, time.UTC)
	days, traces := plan(cfg, est, end)
	if len(days) != 30 || !days[0].Equal(time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("window %s, %d days", days[0], len(days))
	}
	total := 0
	for _, n := range traces {
		total += n
	}
	if got := float64(total) * est.avgSpansPerTrace(); math.Abs(got-6e6)/6e6 > 0.01 {
		t.Errorf("planned %.0f spans", got)
	}
	// Measured, not assumed: the generator lands near the plan (errors
	// and lost messages stop traces early, so a little under).
	envs, _ := envSetup(cfg.envKey)
	g := newGen(est, 3, defaultOrg, cfg.envKey, envs)
	var spans int
	for i := 0; i < 20000; i++ {
		spans += len(g.trace(est.Flows[est.pick(g.rng)], end, nil))
	}
	if ratio := float64(spans) / (20000 * est.avgSpansPerTrace()); ratio < 0.95 || ratio > 1.01 {
		t.Errorf("generated %.3f of the planned spans per trace", ratio)
	}
	if p := passed(days[0], end); p != 1 {
		t.Errorf("a past day has fully passed: %f", p)
	}
	if p := passed(days[29], end); p <= 0 || p >= 1 {
		t.Errorf("today has partly passed: %f", p)
	}
}

func TestSetupSelectsTheEstate(t *testing.T) {
	est := buildEstate(60, 1)
	doc := buildSetup(est, "environment", 30)
	if doc.TelemetryEnvironment.Key != "environment" || doc.TelemetryEnvironment.Aliases["prd"] != "production" {
		t.Errorf("environment setting %+v", doc.TelemetryEnvironment)
	}
	ints := doc.Bundle.Sections.Integrations
	if len(ints) != 60 {
		t.Fatalf("%d integrations", len(ints))
	}
	slugs := map[string]bool{}
	services := est.services()
	desc, conds, completion := 0, 0, 0
	for i, in := range ints {
		slugs[in.Slug] = true
		f := est.Flows[i]
		for _, m := range in.Matchers {
			if m.IncludeDescendants {
				desc++
			}
			if m.Attribute != "service.name" {
				conds++
			}
			if m.Operator == "prefix" {
				// The prefix selects this flow's services and nothing else.
				for _, s := range services {
					inFlow := false
					for _, h := range f.Hops {
						inFlow = inFlow || h.Service == s
					}
					if strings.HasPrefix(s, m.Value) != inFlow {
						t.Errorf("%s: prefix %q and service %s", in.Slug, m.Value, s)
					}
				}
			}
		}
	}
	if desc != 6 || conds != 6+24 {
		t.Errorf("%d include-descendants matchers, %d attribute conditions", desc, conds)
	}
	for _, r := range doc.Bundle.Sections.AlertRules {
		if !slugs[r.Integration] {
			t.Errorf("rule %s names %s", r.Name, r.Integration)
		}
		if r.RuleSpec["kind"] == "trace_completion" {
			completion++
		}
	}
	if completion < 8 {
		t.Errorf("%d completion rules", completion)
	}
	if d := doc.Bundle.Sections.Dashboards; len(d) != 1 || len(d[0].Items) != 60 {
		t.Errorf("one dashboard of every integration: %+v", d)
	}
}

// storedMapBytes is roughly what a row's Map(LowCardinality(String),
// String) holds uncompressed: each value with its 8-byte offset and a
// dictionary index for the key.
func storedMapBytes(m map[string]string) int {
	n := 8 // the row's offset into the map
	for _, v := range m {
		n += len(v) + 8 + 2
	}
	return n
}

// A lean estate keeps each flow's own attributes and nothing else, and
// writes the asked log lines beside its spans: a cell like Maxbo's.
func TestLeanEstateWithLogs(t *testing.T) {
	est := buildEstate(32, 1)
	envs, _ := envSetup("environment")
	g := newGen(est, 2, defaultOrg, "environment", envs)
	g.lean = true
	var spans []ingest.SpanRow
	for i := 0; i < 2000; i++ {
		spans = g.trace(est.Flows[est.pick(g.rng)], time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC), spans)
	}
	var bytes int
	for _, s := range spans {
		bytes += storedMapBytes(s.SpanAttributes)
		if _, ok := s.SpanAttributes["app.payload.sha256"]; ok {
			t.Fatal("a lean span carries none of the common attributes")
		}
	}
	if avg := bytes / len(spans); avg > 250 {
		t.Errorf("lean maps average %d bytes a row", avg)
	}
	logs := g.extraLogsBeside(spans, int(float64(len(spans))*2.9))
	if len(logs) != int(float64(len(spans))*2.9) {
		t.Errorf("%d log lines for %d spans", len(logs), len(spans))
	}
}

// The cell keeps as many days as the history: a month needs a licence,
// the nightly gate's week does not.
func TestSetupKeepsTheHistory(t *testing.T) {
	est := buildEstate(8, 1)
	for _, days := range []int{7, 30} {
		r := buildSetup(est, "environment", days).Retention
		if r["traces_days"] != days || r["logs_days"] != days || r["metrics_days"] != days {
			t.Errorf("%d days of history keep %v", days, r)
		}
	}
}

// With -flat a Sunday carries what a Monday does and today has its share
// by the hour, so the last hour a page reads holds the same traffic
// whenever the estate is written.
func TestFlatShapeEvensDaysAndHours(t *testing.T) {
	hw, hs, ww := hourWeight, hourWeightSum, weekendWeight
	t.Cleanup(func() { hourWeight, hourWeightSum, weekendWeight = hw, hs, ww })
	flatten()
	est := buildEstate(32, 1)
	cfg := config{spans: 1_000_000, days: 7, integrations: 32, seed: 1}
	// Sunday 6 December 2026, a quarter of the way through the day.
	end := time.Date(2026, 12, 6, 6, 0, 0, 0, time.UTC)
	days, traces := plan(cfg, est, end)
	if len(days) != 7 {
		t.Fatalf("%d days", len(days))
	}
	for i := 1; i < 6; i++ {
		if traces[i] != traces[0] {
			t.Errorf("day %s has %d traces, day %s %d", days[i].Weekday(), traces[i], days[0].Weekday(), traces[0])
		}
	}
	if today := float64(traces[6]) / float64(traces[0]); math.Abs(today-0.25) > 0.01 {
		t.Errorf("six hours of today hold %.3f of a day", today)
	}
}
