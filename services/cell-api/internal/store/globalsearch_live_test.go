//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The reads behind the top-bar search, against a real ClickHouse under
// service names of their own.
//
//	SUBTREE_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestGlobalSearchReadsLive -v

package store

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	ch "github.com/sluicio/sluicio-app/pkg/clickhouse"
)

func TestGlobalSearchReadsLive(t *testing.T) {
	addr := os.Getenv("SUBTREE_PROBE_CH")
	if addr == "" {
		t.Skip("set SUBTREE_PROBE_CH")
	}
	base := context.Background()
	conn, err := ch.Open(base, ch.Config{Endpoint: addr})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	s := &Store{conn: conn}
	// An organization of its own, so no real one sees the probe's rows.
	org := "eeeeeeee-0000-0000-0000-000000005ea7"
	ctx := ch.WithOrgFilter(base, org)
	run := time.Now().UnixNano()
	a, b := fmt.Sprintf("gsprobe-a-%d", run), fmt.Sprintf("gsprobe-b-%d", run)
	now := time.Now().UTC()
	span := func(trace, id, svc, name, order string, at time.Time) {
		t.Helper()
		if err := conn.Exec(base, `INSERT INTO traces (Timestamp, TraceId, SpanId, ServiceName, SpanName, SpanAttributes, OrganizationId)
			VALUES (?, ?, ?, ?, ?, map('order.id', ?), ?)`, at, fmt.Sprintf("%s%d", trace, run), id, svc, name, order, org); err != nil {
			t.Fatal(err)
		}
	}
	needle := fmt.Sprintf("ORD-%d", run)
	span("old", "1", a, "receive", needle, now.Add(-time.Hour))
	span("new", "1", a, "receive", needle, now.Add(-2*time.Minute))
	span("new", "2", a, "deliver", needle, now.Add(-time.Minute))
	span("sib", "1", b, "receive", needle, now.Add(-time.Minute))
	span("not", "1", a, "receive", "other", now)
	from := now.Add(-24 * time.Hour)

	got, err := s.FindMessages(ctx, needle, from, now.Add(time.Minute), 10, []string{a}, "(SpanAttributes['order.id'] != ?)", []any{"other"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].SpanName != "deliver" || got[0].Service != a || !got[0].At.After(got[1].At) {
		t.Fatalf("want the two messages of %s, the latest first and named by its latest match: %+v", a, got)
	}

	for _, m := range []string{"gsprobe.depth", "queue.gsprobe"} {
		if err := conn.Exec(base, `INSERT INTO metrics (Timestamp, ServiceName, MetricName, MetricType, Value, OrganizationId) VALUES (?, ?, ?, 'gauge', 1, ?)`, now, a, m, org); err != nil {
			t.Fatal(err)
		}
	}
	names, err := s.FindMetricNames(ctx, "GSprobe", from, now.Add(time.Minute), 10, []string{a})
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 || names[0].Name != "gsprobe.depth" || names[0].Type != "gauge" {
		t.Fatalf("want the name that begins with the query first: %+v", names)
	}
	if none, err := s.FindMetricNames(ctx, "gsprobe", from, now.Add(time.Minute), 10, []string{b}); err != nil || len(none) != 0 {
		t.Fatalf("another service's metrics: %+v, %v", none, err)
	}
}
