//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The incremental evaluator against a real ClickHouse: messages that
// complete at once, one stage late, or never, plus traffic of other
// services, over nine minutes. The state advanced tick by tick must end
// where one full scan at the last tick lands: the same counts and the
// same delayed messages.
//
//	SUBTREE_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/tracecompletion/ -run TestIncrementalLive -v

package tracecompletion

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
)

func TestIncrementalLive(t *testing.T) {
	addr := os.Getenv("SUBTREE_PROBE_CH")
	if addr == "" {
		t.Skip("set SUBTREE_PROBE_CH")
	}
	ctx := context.Background()
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: "telemetry"}})
	if err != nil {
		t.Fatal(err)
	}
	run := time.Now().UnixNano()
	svc, other := fmt.Sprintf("tcinc-%d", run), fmt.Sprintf("tcinc-other-%d", run)
	end := time.Now().UTC().Truncate(time.Second)
	begin := end.Add(-9 * time.Minute)

	batch, err := conn.PrepareBatch(ctx, "INSERT INTO traces (Timestamp, TraceId, SpanId, SpanName, ServiceName, OrganizationId)")
	if err != nil {
		t.Fatal(err)
	}
	add := func(trace, name string, ts time.Time) {
		if ts.After(end) {
			return
		}
		if err := batch.Append(ts, trace, fmt.Sprintf("%s-%s", name, ts.Format("150405.000")), name, svc, "tcinc"); err != nil {
			t.Fatal(err)
		}
	}
	// A message starts every 7 seconds. Every fifth never reaches its
	// second stage; every third reaches it three minutes late (delayed,
	// then complete); the rest complete in seconds.
	n := 0
	for ts := begin.Add(time.Second); ts.Before(end); ts = ts.Add(7 * time.Second) {
		trace := fmt.Sprintf("tcinc%011d%016d", run%100000000000, n)
		add(trace, "start", ts)
		add(trace, "a", ts.Add(2*time.Second))
		switch {
		case n%5 == 0:
		case n%3 == 0:
			add(trace, "b", ts.Add(3*time.Minute))
		default:
			add(trace, "b", ts.Add(4*time.Second))
		}
		// Noise the rule must ignore.
		if err := batch.Append(ts, trace+"x", "n", "start", other, "tcinc"); err != nil {
			t.Fatal(err)
		}
		n++
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}

	gated := RuleSpec{Kind: "trace_completion", StartSpanName: "start", Stages: []Stage{
		{Spans: []SpanMatch{{SpanName: "a"}}, TimeoutSeconds: 30},
		{Spans: []SpanMatch{{SpanName: "b"}}, TimeoutSeconds: 60},
	}, LookbackSeconds: 600}
	// The legacy shape: no start span, the clock runs from the trace's
	// first span.
	ungated := RuleSpec{Kind: "trace_completion", ClosingSpanNames: []string{"b"}, TimeoutSeconds: 60, LookbackSeconds: 600}
	for name, spec := range map[string]RuleSpec{"gated": gated, "ungated": ungated} {
		t.Run(name, func(t *testing.T) {
			checkIncremental(t, ctx, conn, spec, []string{svc}, begin, end, n)
		})
	}
}

func checkIncremental(t *testing.T, ctx context.Context, conn clickhouse.Conn, spec RuleSpec, services []string, begin, end time.Time, n int) {
	var err error
	spec.Normalize()
	if err := spec.Validate(); err != nil {
		t.Fatal(err)
	}
	rule := Rule{ID: uuid.New(), Name: "inc", Spec: spec}
	mem := newMemStates()
	e := &Evaluator{ch: conn, state: mem, logger: slog.New(slog.NewTextHandler(io.Discard, nil)), interval: 30 * time.Second}
	def := ruleDefinition(rule, services)

	// The first tick rebuilds; the rest advance, every 30 seconds.
	var delayed []TraceClassification
	if delayed, err = e.rebuild(ctx, rule, services, def, begin); err != nil {
		t.Fatal(err)
	}
	for now := begin.Add(30 * time.Second); !now.After(end); now = now.Add(30 * time.Second) {
		if delayed, err = e.advance(ctx, rule, services, e.states[rule.ID], now); err != nil {
			t.Fatal(err)
		}
	}
	last := e.states[rule.ID].progress.ScannedUntil

	got, err := mem.storedCounts(ctx, rule.ID, last.Add(-spec.Lookback()))
	if err != nil {
		t.Fatal(err)
	}
	wantDelayed, want, err := e.scanAndBucket(ctx, rule, services, last, last.Add(-spec.Lookback()), last)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("advanced to %+v, a full scan gives %+v", got, want)
	}
	if want.Delayed == 0 || want.Completed == 0 || want.Pending == 0 {
		t.Errorf("the probe should leave messages in every state: %+v", want)
	}
	ids := func(cs []TraceClassification) []string {
		out := make([]string, 0, len(cs))
		for _, c := range cs {
			out = append(out, fmt.Sprintf("%s#%d", c.TraceID, c.DelayedStage))
		}
		sort.Strings(out)
		return out
	}
	if a, b := ids(delayed), ids(wantDelayed); fmt.Sprint(a) != fmt.Sprint(b) {
		t.Errorf("delayed after the last tick %v, a full scan %v", a, b)
	}
	t.Logf("%d messages: %+v", n, got)
}
