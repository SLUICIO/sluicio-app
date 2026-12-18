//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The schema topology's reads (#53) against a real ClickHouse: a trace
// comes whole, with the hour before and the spans without a message type; a
// link is followed into another trace; and a message id is matched across
// services within the window.
//
//	SCHEMA_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestSchemaFlowLive -v

package store

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

func TestSchemaFlowLive(t *testing.T) {
	addr := os.Getenv("SCHEMA_PROBE_CH")
	if addr == "" {
		t.Skip("set SCHEMA_PROBE_CH")
	}
	ctx := context.Background()
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: "telemetry"}})
	if err != nil {
		t.Fatal(err)
	}
	s := New(conn)
	run := time.Now().UnixNano()
	typeKey := fmt.Sprintf("probe.%d.type", run)
	svc := func(n string) string { return fmt.Sprintf("sf-%s-%d", n, run) }
	trace := func(n int) string { return fmt.Sprintf("sf%030d", run+int64(n)) }
	hour := time.Now().UTC().Truncate(time.Hour)

	batch, err := conn.PrepareBatch(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, ParentSpanId, SpanName, SpanKind, ServiceName, ResourceAttributes, SpanAttributes, OrganizationId, LinkTraceIds, LinkSpanIds)`)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct {
		at                          time.Duration
		trace                       int
		span, parent, service, kind string
		attrs                       map[string]string
		linkTraces, linkSpans       []string
	}{
		// Received just before the hour, sent in it, with a plain span between.
		{-time.Minute, 1, "a", "", "shop", "Consumer", map[string]string{typeKey: "placed"}, nil, nil},
		{-time.Second, 1, "b", "a", "shop", "Internal", map[string]string{}, nil, nil},
		{time.Second, 1, "c", "b", "shop", "Producer", map[string]string{typeKey: "created", "messaging.destination.name": "orders", "messaging.message.id": fmt.Sprint("m", run)}, nil, nil},
		// Another trace, joined by a link.
		{2 * time.Second, 2, "d", "", "erp", "Consumer", map[string]string{typeKey: "created", "messaging.destination.name": "tmp-1", "messaging.destination.temporary": "true"}, []string{trace(1)}, []string{"c"}},
		// And one only the message id joins.
		{3 * time.Second, 3, "e", "", "mail", "Consumer", map[string]string{typeKey: "created", "messaging.message_id": fmt.Sprint("m", run)}, nil, nil},
		// A trace without a message type on a sending or receiving span.
		{4 * time.Second, 4, "f", "", "shop", "Internal", map[string]string{typeKey: "noise"}, nil, nil},
	} {
		if err := batch.Append(hour.Add(r.at), trace(r.trace), r.span, r.parent, "x", r.kind, svc(r.service), map[string]string{"deployment.environment.name": "prod"}, r.attrs, "schema-probe", r.linkTraces, r.linkSpans); err != nil {
			t.Fatal(err)
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}
	attrs := []SchemaAttribute{{Key: typeKey, Kinds: SchemaSpanKinds}}

	var traces []string
	err = s.SchemaSpans(ctx, attrs, hour, hour.Add(time.Hour), func(spans []SchemaSpan) error {
		var parts []string
		for i, sp := range spans {
			if i > 0 && sp.Parent != spans[i-1].Span {
				t.Errorf("a parent does not match: %+v", sp)
			}
			parts = append(parts, fmt.Sprintf("%s %s %s/%s/%s %v", strings.Split(sp.ServiceName, "-")[1], sp.SpanKind, sp.Value, sp.Environment, sp.Destination, sp.LinkSpans))
		}
		traces = append(traces, strings.Join(parts, " | "))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(traces)
	if want := []string{
		"erp consumer created/prod/ [c]",
		"mail consumer created/prod/ []",
		"shop consumer placed/prod/ [] | shop internal // [] | shop producer created/prod/orders []",
	}; !slices.Equal(traces, want) {
		t.Errorf("traces\n got %q\nwant %q", traces, want)
	}

	linked, err := s.LinkedSchemaSpans(ctx, attrs, []string{trace(1)}, hour.Add(-24*time.Hour), hour.Add(time.Hour))
	if err != nil || len(linked) != 2 {
		t.Fatalf("linked: %+v, %v", linked, err)
	}

	services := []string{svc("shop"), svc("erp"), svc("mail")}
	ids, err := s.SchemaIDMatches(ctx, attrs, services, hour, hour.Add(time.Hour), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0].Sent.ServiceName != svc("shop") || ids[0].Received.ServiceName != svc("mail") || !ids[0].Hour.Equal(hour) || ids[0].Matches != 1 {
		t.Errorf("id matches: %+v", ids)
	}
	if ids, err := s.SchemaIDMatches(ctx, attrs, services, hour, hour.Add(time.Hour), time.Second); err != nil || len(ids) != 0 {
		t.Errorf("outside the window: %+v, %v", ids, err)
	}
}
