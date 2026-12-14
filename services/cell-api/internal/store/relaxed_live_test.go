//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// A member condition on a span-only attribute against a real ClickHouse.
// The member's spans carry pipeline.name and its metric points never do;
// read through `service.name = svc AND pipeline.name exists`, the member's
// metrics used to be empty in every environment. They are read now, per
// environment, while a shared service whose points carry the splitting
// key is still split, a reader shown only split points of a shared service
// sees none of the unsplit ones, and a log with
// a trace is still decided by its span.
//
//	RELAXED_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestRelaxedMemberConditionsLive -v

package store

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

func TestRelaxedMemberConditionsLive(t *testing.T) {
	addr := os.Getenv("RELAXED_PROBE_CH")
	if addr == "" {
		t.Skip("set RELAXED_PROBE_CH")
	}
	ctx := context.Background()
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: "telemetry"}})
	if err != nil {
		t.Fatal(err)
	}
	s := New(conn)
	run := time.Now().UnixNano()
	now := time.Now().UTC()
	from, to := now.Add(-time.Minute), now.Add(time.Minute)
	at := now.Add(-10 * time.Second)
	svc := fmt.Sprintf("relaxed-svc-%d", run)
	shared := fmt.Sprintf("relaxed-shared-%d", run)
	const metric = "app.queue.depth"

	mb, err := conn.PrepareBatch(ctx, "INSERT INTO metrics (Timestamp, MetricName, MetricType, ServiceName, Value, ResourceAttributes, MetricAttributes, OrganizationId)")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []struct {
		svc, env, flow string
		v              float64
	}{
		{svc, "production", "", 5},
		{svc, "test", "", 700},
		{shared, "production", "f1", 10},
		{shared, "production", "f2", 20},
		{shared, "production", "", 1000}, // unsplit
	} {
		attrs := map[string]string{}
		if p.flow != "" {
			attrs["flow.id"] = p.flow
		}
		if err := mb.Append(at, metric, "gauge", p.svc, p.v, map[string]string{"deployment.environment": p.env}, attrs, "relaxed-probe"); err != nil {
			t.Fatal(err)
		}
	}
	if err := mb.Send(); err != nil {
		t.Fatal(err)
	}

	// One flow trace (its root carries pipeline.name, its child does not)
	// and one run-level trace without it.
	flow, runLevel := fmt.Sprintf("%032x", run), fmt.Sprintf("%031xf", run)
	tb, err := conn.PrepareBatch(ctx, "INSERT INTO traces (Timestamp, TraceId, SpanId, ParentSpanId, SpanName, ServiceName, ResourceAttributes, SpanAttributes, OrganizationId)")
	if err != nil {
		t.Fatal(err)
	}
	for _, sp := range []struct {
		trace, span, parent string
		attrs               map[string]string
	}{
		{flow, "0000000000000001", "", map[string]string{"pipeline.name": "orders"}},
		{flow, "0000000000000002", "0000000000000001", map[string]string{}},
		{runLevel, "0000000000000003", "", map[string]string{}},
	} {
		if err := tb.Append(at, sp.trace, sp.span, sp.parent, "step", svc, map[string]string{"deployment.environment": "production"}, sp.attrs, "relaxed-probe"); err != nil {
			t.Fatal(err)
		}
	}
	if err := tb.Send(); err != nil {
		t.Fatal(err)
	}
	lb, err := conn.PrepareBatch(ctx, "INSERT INTO logs (Timestamp, TraceId, SpanId, ServiceName, Body, ResourceAttributes, LogAttributes, OrganizationId)")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []struct{ trace, span, body string }{
		{flow, "0000000000000002", "in the flow"},
		{runLevel, "0000000000000003", "in the run-level trace"},
		{"", "", "no trace at all"},
	} {
		if err := lb.Append(at, l.trace, l.span, svc, l.body, map[string]string{"deployment.environment": "production"}, map[string]string{}, "relaxed-probe"); err != nil {
			t.Fatal(err)
		}
	}
	if err := lb.Send(); err != nil {
		t.Fatal(err)
	}

	member := func(splitOnly bool) [][]LogAttrFilter {
		return [][]LogAttrFilter{{
			{Key: "service.name", Op: AttrOpEq, Value: svc, SplitOnly: splitOnly},
			{Key: "pipeline.name", Op: AttrOpExists, Descendants: true, SplitOnly: splitOnly},
		}}
	}
	read := func(svcs []string, groups [][]LogAttrFilter) (float64, uint64) {
		t.Helper()
		v, n, err := s.MetricAggregate(ctx, metric, nil, "sum", from, to, svcs, groups)
		if err != nil {
			t.Fatal(err)
		}
		return v, n
	}
	if v, n := read([]string{svc}, WithEnvironment(member(false), "production")); n != 1 || v != 5 {
		t.Errorf("production: want the member's point (5), got %v over %d", v, n)
	}
	if v, n := read([]string{svc}, WithEnvironment(member(false), "test")); n != 1 || v != 700 {
		t.Errorf("test: want 700, got %v over %d", v, n)
	}
	if _, n := read([]string{svc}, member(true)); n != 0 {
		t.Errorf("split only: no point carries pipeline.name, want nothing, got %d points", n)
	}
	cat, err := s.MetricCatalog(ctx, MetricCatalogParams{ServiceIn: []string{svc}, From: from, To: to, AttrGroups: member(false)})
	if err != nil {
		t.Fatal(err)
	}
	if len(cat) != 1 || cat[0].MetricName != metric {
		t.Errorf("the member's metric belongs in the integration's catalog: %+v", cat)
	}
	// Whether a quiet integration carried metrics reads the same rows as
	// its catalog: the member's point through the relaxed group, none
	// where the conditions exclude every point.
	if found, err := s.AnyMetricPoint(ctx, MetricCatalogParams{ServiceIn: []string{svc}, From: from, To: to, AttrGroups: member(false)}); err != nil || !found {
		t.Errorf("any metric point through the relaxed group: %v (%v), want true", found, err)
	}
	if found, err := s.AnyMetricPoint(ctx, MetricCatalogParams{ServiceIn: []string{svc}, From: from, To: to, AttrGroups: member(true)}); err != nil || found {
		t.Errorf("any metric point, split only: %v (%v), want false", found, err)
	}
	// For everyone, a shared service split by a key its points carry: the
	// f1 point, and the unsplit point, which belongs to every integration
	// on the service; never the f2 point.
	split := [][]LogAttrFilter{{{Key: "service.name", Op: AttrOpEq, Value: shared}, {Key: "flow.id", Op: AttrOpEq, Value: "f1"}}}
	if v, n := read([]string{shared}, split); n != 2 || v != 10+1000 {
		t.Errorf("a shared service split by a key its points carry: want f1 and the unsplit point (1010), got %v over %d", v, n)
	}
	// Split only, with a span-only condition beside the split key: the f1
	// point carries flow.id and is read although it lacks pipeline.name;
	// the unsplit point of the shared service is not.
	splitOnly := [][]LogAttrFilter{{
		{Key: "service.name", Op: AttrOpEq, Value: shared, SplitOnly: true},
		{Key: "pipeline.name", Op: AttrOpExists, SplitOnly: true},
		{Key: "flow.id", Op: AttrOpEq, Value: "f1", SplitOnly: true},
	}}
	if v, n := read([]string{shared}, splitOnly); n != 1 || v != 10 {
		t.Errorf("split only on a shared service: want f1 alone (10), got %v over %d", v, n)
	}

	// What a check that reads nothing is told: the points exist on the
	// service, and a value no point has keeps none.
	if in, on, err := s.MetricPresence(ctx, metric, []string{svc}, member(false), from, to); err != nil || in != 2 || on != 2 {
		t.Errorf("presence through the relaxed group: %d of %d (%v), want 2 of 2", in, on, err)
	}
	if in, on, err := s.MetricPresence(ctx, metric, []string{shared}, [][]LogAttrFilter{{{Key: "flow.id", Op: AttrOpEq, Value: "f9", SplitOnly: true}}}, from, to); err != nil || in != 0 || on != 3 {
		t.Errorf("presence with conditions that exclude every point: %d of %d (%v), want 0 of 3", in, on, err)
	}
	if in, on, err := s.MetricPresence(ctx, "never.reported", []string{svc}, member(false), from, to); err != nil || in != 0 || on != 0 {
		t.Errorf("presence of a metric nobody reports: %d of %d (%v)", in, on, err)
	}

	logs, err := s.SearchLogs(ctx, LogQueryParams{ServiceIn: []string{svc}, From: from, To: to, AttrGroups: member(false), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, l := range logs {
		got[l.Body] = true
	}
	if !got["in the flow"] || !got["no trace at all"] || got["in the run-level trace"] || len(logs) != 2 {
		t.Errorf("logs: want the flow's and the traceless one, not the run-level trace's; got %v", got)
	}
}
