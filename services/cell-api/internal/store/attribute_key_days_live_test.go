//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0

// The attribute-key job's read: keys per service, environment and day,
// counted in one range and seen in a wider one, narrowed to an
// integration's own spans or to the hours spans arrived late in, without
// reading the maps' values. Run against a local ClickHouse:
//
//	ROLLUP_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  -run TestAttributeKeyDaysLive ./services/cell-api/internal/store/
package store

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
)

func TestAttributeKeyDaysLive(t *testing.T) {
	addr := os.Getenv("ROLLUP_PROBE_CH")
	if addr == "" {
		t.Skip("set ROLLUP_PROBE_CH")
	}
	ctx := context.Background()
	admin, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}})
	if err != nil {
		t.Fatal(err)
	}
	db := "attrkeydays_probe_" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := admin.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Exec(context.Background(), "DROP DATABASE "+db) })
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: db}})
	if err != nil {
		t.Fatal(err)
	}
	if err := imclickhouse.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	s := New(conn)
	const org = "11111111-2222-3333-4444-555555555555"
	octx := imclickhouse.WithOrgFilter(ctx, org)

	big := strings.Repeat("x", 4096)
	// Midday, so an hour either side stays on the same day.
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour)
	yesterday := now.Add(-24 * time.Hour)
	insert := func(at time.Time, n int, svc, env string, span map[string]string) {
		t.Helper()
		batch, err := conn.PrepareBatch(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, SpanName, ServiceName, OrganizationId, SpanAttributes, ResourceAttributes)`)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < n; i++ {
			res := map[string]string{"service.name": svc, "process.command_args": big}
			if env != "" {
				res["deployment.environment.name"] = env
			}
			if err := batch.Append(at.Add(time.Duration(i)*time.Second), fmt.Sprintf("%s-%d-%d-%d", svc, at.Unix(), len(span), i), fmt.Sprintf("s%d", i), "work", svc, org, span, res); err != nil {
				t.Fatal(err)
			}
		}
		if err := batch.Send(); err != nil {
			t.Fatal(err)
		}
	}
	insert(now.Add(-time.Hour), 30, "node-red", "prod", map[string]string{"flow": "orders", "order.id": "1"})
	insert(now.Add(-time.Hour), 5, "node-red", "prod", map[string]string{"flow": "invoices", "invoice.id": "9"})
	insert(now.Add(-time.Hour), 4, "node-red", "staging", map[string]string{"flow": "orders", "debug": "1"})
	insert(yesterday, 6, "node-red", "prod", map[string]string{"flow": "orders", "order.id": "1"})
	insert(now.Add(-3*time.Hour), 2, "other", "", map[string]string{"secret.key": "nope"})

	type id struct{ svc, env, day, source, key string }
	read := func(c context.Context, rd AttributeKeyRead) map[id]AttributeKeyDay {
		t.Helper()
		rows, err := s.AttributeKeyDays(c, rd)
		if err != nil {
			t.Fatal(err)
		}
		out := map[id]AttributeKeyDay{}
		for _, r := range rows {
			out[id{r.ServiceName, r.Environment, r.Day.Format("01-02"), r.Source, r.Key}] = r
		}
		return out
	}
	d0, d1 := now.Format("01-02"), yesterday.Format("01-02")
	from, to := yesterday.Add(-time.Hour), now

	// Every service, both maps, per environment and day, all counted.
	all := read(octx, AttributeKeyRead{From: from, To: to, CountFrom: from, CountTo: to})
	for k, want := range map[id]uint64{
		{"node-red", "prod", d0, "span", "order.id"}:                        30,
		{"node-red", "prod", d0, "span", "flow"}:                            35,
		{"node-red", "prod", d1, "span", "order.id"}:                        6,
		{"node-red", "staging", d0, "span", "debug"}:                        4,
		{"node-red", "prod", d0, "resource", "process.command_args"}:        35,
		{"node-red", "prod", d0, "resource", "deployment.environment.name"}: 35,
		{"other", "", d0, "span", "secret.key"}:                             2,
	} {
		if got := all[k].Spans; got != want {
			t.Errorf("%v: %d spans, want %d", k, got, want)
		}
	}
	if seen := all[id{"node-red", "prod", d0, "span", "order.id"}].LastSeen; !seen.Equal(now.Add(-time.Hour).Add(29 * time.Second)) {
		t.Errorf("order.id last seen %s, want the newest span", seen)
	}

	// Counted only from CountFrom: yesterday's keys are seen, not counted.
	part := read(octx, AttributeKeyRead{From: from, To: to, CountFrom: now.Add(-2 * time.Hour), CountTo: to})
	if r, ok := part[id{"node-red", "prod", d1, "span", "order.id"}]; !ok || r.Spans != 0 {
		t.Errorf("yesterday's order.id: %+v (present %v), want seen with no spans", r, ok)
	}
	if got := part[id{"node-red", "prod", d0, "span", "order.id"}].Spans; got != 30 {
		t.Errorf("today's order.id counted %d, want 30", got)
	}

	// An integration's own spans: one flow of a shared service.
	orders := &IntegrationSlice{Key: "orders", Services: []string{"node-red"}, Groups: [][]LogAttrFilter{{{Key: "flow", Op: AttrOpEq, Value: "orders"}}}}
	sl := read(octx, AttributeKeyRead{Slice: orders, From: from, To: to, CountFrom: from, CountTo: to})
	if got := sl[id{"node-red", "prod", d0, "span", "order.id"}].Spans; got != 30 {
		t.Errorf("orders slice order.id %d, want 30", got)
	}
	for k := range sl {
		if k.key == "invoice.id" || k.key == "secret.key" {
			t.Errorf("the orders slice offered %v, another flow's or service's key", k)
		}
	}

	// The hours spans arrived late in, for the services that sent them.
	late := read(octx, AttributeKeyRead{Services: []string{"node-red"}, Hours: []time.Time{yesterday}, From: yesterday, To: yesterday.Add(time.Hour), CountFrom: yesterday, CountTo: yesterday})
	if len(late) == 0 {
		t.Fatal("the late hour read nothing")
	}
	for k, r := range late {
		if k.day != d1 || k.svc != "node-red" || r.Spans != 0 {
			t.Errorf("late re-read row %v %+v, want yesterday's node-red keys, uncounted", k, r)
		}
	}

	// The keys are read without the values.
	tagged := imclickhouse.WithQueryTag(octx, "attrkeydays-probe")
	read(tagged, AttributeKeyRead{From: from, To: to, CountFrom: from, CountTo: to})
	whole := imclickhouse.WithQueryTag(octx, "attrkeydays-probe-whole")
	rows, err := conn.Query(whole, `SELECT count() FROM (SELECT arrayJoin(mapKeys(ResourceAttributes)) FROM traces)`)
	if err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if err := admin.Exec(ctx, "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	var keysRead, wholeRead uint64
	if err := admin.QueryRow(ctx, `SELECT sumIf(read_bytes, log_comment = 'attrkeydays-probe'), sumIf(read_bytes, log_comment = 'attrkeydays-probe-whole') FROM system.query_log WHERE type = 'QueryFinish' AND current_database = ? AND event_time > now() - INTERVAL 10 MINUTE`, db).Scan(&keysRead, &wholeRead); err != nil {
		t.Fatal(err)
	}
	if wholeRead == 0 || keysRead*4 > wholeRead {
		t.Errorf("reading the keys read %d bytes, the whole maps %d: the values are being read", keysRead, wholeRead)
	}

	// Another org reads nothing of this one's.
	other := imclickhouse.WithOrgFilter(ctx, "99999999-2222-3333-4444-555555555555")
	if got := read(other, AttributeKeyRead{From: from, To: to, CountFrom: from, CountTo: to}); len(got) != 0 {
		t.Errorf("another org got this org's keys: %v", got)
	}
}
