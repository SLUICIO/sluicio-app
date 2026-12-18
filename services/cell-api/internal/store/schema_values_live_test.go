//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The message-type read (#52) against a real ClickHouse: the first
// attribute that applies to a span counts, its limits on service and kind
// hold, an integration's slice reads its own spans only, and an attribute
// at its limit is read for the values it already has.
//
//	SCHEMA_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestSchemaValuesLive -v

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

func TestSchemaValuesLive(t *testing.T) {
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
	// Keys of this run's own, so other telemetry in the cell is not read.
	typeKey, eventKey := fmt.Sprintf("probe.%d.type", run), fmt.Sprintf("probe.%d.event", run)
	shop, erp := fmt.Sprintf("sv-shop-%d", run), fmt.Sprintf("sv-erp-%d", run)
	now := time.Now().UTC().Truncate(time.Second)

	batch, err := conn.PrepareBatch(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, SpanName, SpanKind, ServiceName, ResourceAttributes, SpanAttributes, OrganizationId)`)
	if err != nil {
		t.Fatal(err)
	}
	for i, row := range []struct {
		svc, kind, env string
		attrs          map[string]string
	}{
		{shop, "Producer", "prod", map[string]string{typeKey: "order.created", "flow": "a"}},
		{shop, "Producer", "prod", map[string]string{typeKey: " order.created ", "flow": "a"}},
		{shop, "Producer", "test", map[string]string{typeKey: "order.cancelled", "flow": "b"}},
		{erp, "Consumer", "prod", map[string]string{typeKey: "order.created", eventKey: "ignored-second"}},
		{erp, "Client", "prod", map[string]string{typeKey: "INSERT", eventKey: "erp.written"}},
		{erp, "Unspecified", "", map[string]string{eventKey: "it's \\ odd"}},
		{erp, "Consumer", "prod", map[string]string{typeKey: strings.Repeat("x", MaxSchemaValueLen+1)}},
		{erp, "Consumer", "prod", map[string]string{typeKey: ""}},
	} {
		res := map[string]string{}
		if row.env != "" {
			res["deployment.environment.name"] = row.env
		}
		if err := batch.Append(now.Add(-time.Minute+time.Duration(i)*time.Second), fmt.Sprintf("sv%030d", run+int64(i)), fmt.Sprint(i), "x", row.kind, row.svc, res, row.attrs, "schema-probe"); err != nil {
			t.Fatal(err)
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}

	read := func(sl *IntegrationSlice, attrs ...SchemaAttribute) []string {
		t.Helper()
		rows, err := s.SchemaValues(ctx, attrs, sl, now.Add(-time.Hour), now)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, r := range rows {
			attr := "type"
			if r.Attribute == eventKey {
				attr = "event"
			}
			svc := "shop"
			if r.ServiceName == erp {
				svc = "erp"
			}
			out = append(out, fmt.Sprintf("%s=%s %s %s %s %d", attr, r.Value, svc, r.SpanKind, r.Environment, r.Spans))
		}
		slices.Sort(out)
		return out
	}
	want := func(what string, got []string, want ...string) {
		t.Helper()
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", what, got, want)
		}
	}
	queue := SchemaAttribute{Key: typeKey, Kinds: []string{"consumer", "producer"}}
	event := SchemaAttribute{Key: eventKey, Kinds: SchemaSpanKinds}

	want("a queue's two ends, then any span that names an event", read(nil, queue, event),
		"type=order.created shop producer prod 2", "type=order.cancelled shop producer test 1",
		"type=order.created erp consumer prod 1", "event=erp.written erp client prod 1", `event=it's \ odd erp internal  1`)
	want("limited to one service", read(nil, SchemaAttribute{Key: typeKey, Kinds: SchemaSpanKinds, Services: []string{erp}}),
		"type=order.created erp consumer prod 1", "type=INSERT erp client prod 1")
	want("at its limit, only what it has", read(nil, SchemaAttribute{Key: typeKey, Kinds: queue.Kinds, OnlyValues: []string{"order.cancelled"}}),
		"type=order.cancelled shop producer test 1")
	want("at its limit with nothing followed", read(nil, SchemaAttribute{Key: typeKey, Kinds: queue.Kinds, OnlyValues: []string{}}))
	want("an integration's own spans", read(&IntegrationSlice{Services: []string{shop}, Groups: [][]LogAttrFilter{{{Key: "flow", Op: AttrOpEq, Value: "b"}}}}, queue),
		"type=order.cancelled shop producer test 1")

	rows, err := s.SchemaValues(ctx, []SchemaAttribute{queue}, &IntegrationSlice{Services: []string{shop}}, now.Add(-time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	if r := rows[0]; !r.FirstSeenAt.Equal(now.Add(-time.Minute)) || !r.LastSeenAt.Equal(now.Add(-59*time.Second)) {
		t.Errorf("seen %v to %v", r.FirstSeenAt, r.LastSeenAt)
	}
}
