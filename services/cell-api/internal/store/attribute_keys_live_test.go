//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0

// An integration's attribute names, read from the maps' keys only and
// shared between readers. Run against a local ClickHouse:
//
//	ROLLUP_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  -run TestAttributeKeysLive ./services/cell-api/internal/store/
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

func TestAttributeKeysLive(t *testing.T) {
	addr := os.Getenv("ROLLUP_PROBE_CH")
	if addr == "" {
		t.Skip("set ROLLUP_PROBE_CH")
	}
	ctx := context.Background()
	admin, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}})
	if err != nil {
		t.Fatal(err)
	}
	db := "attrkeys_probe_" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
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

	// Two services of an integration, a third outside it. Every span
	// carries a large resource attribute value, as real resources do
	// (command lines, host descriptions): the read must not pay for it.
	big := strings.Repeat("x", 4096)
	now := time.Now().UTC()
	insert := func(n int, svc string, span map[string]string) {
		t.Helper()
		batch, err := conn.PrepareBatch(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, SpanName, ServiceName, OrganizationId, SpanAttributes, ResourceAttributes)`)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < n; i++ {
			if err := batch.Append(now.Add(-time.Duration(i+1)*time.Minute), fmt.Sprintf("%s-%d-%d", svc, len(span), i), fmt.Sprintf("s%d", i), "work", svc, org,
				span, map[string]string{"service.name": svc, "process.command_args": big}); err != nil {
				t.Fatal(err)
			}
		}
		if err := batch.Send(); err != nil {
			t.Fatal(err)
		}
	}
	insert(30, "extractor", map[string]string{"order.id": "1", "flow": "orders"})
	insert(10, "loader", map[string]string{"order.id": "1", "file.name": "a.csv", "flow": "orders"})
	insert(5, "loader", map[string]string{"flow": "invoices", "invoice.id": "9"})
	insert(20, "elsewhere", map[string]string{"secret.key": "nope"})

	from, to := now.Add(-24*time.Hour), now
	uses := func(rows []AttributeKeysRow) map[string]uint64 {
		out := map[string]uint64{}
		for _, r := range rows {
			out[r.Source+":"+r.Key] = r.UseCount
		}
		return out
	}
	members := []string{"extractor", "loader"}

	got := uses(must(t)(s.distinctAttributeKeysScoped(octx, members, from, to, 0, nil)))
	for k, want := range map[string]uint64{"span:order.id": 40, "span:flow": 45, "span:file.name": 10, "span:invoice.id": 5, "resource:service.name": 45, "resource:process.command_args": 45} {
		if got[k] != want {
			t.Errorf("%s: %d uses, want %d (all: %v)", k, got[k], want, got)
		}
	}
	if _, ok := got["span:secret.key"]; ok {
		t.Errorf("a key of a service outside the integration was offered: %v", got)
	}

	// The integration's conditions narrow the keys to its own slice.
	orders := [][]LogAttrFilter{{{Key: "flow", Op: "eq", Value: "orders"}}}
	got = uses(must(t)(s.distinctAttributeKeysScoped(octx, members, from, to, 0, orders)))
	if got["span:order.id"] != 40 || got["span:invoice.id"] != 0 {
		t.Errorf("with flow=orders: %v, want order.id 40 and no invoice.id", got)
	}

	// The keys are read without the values. The same answer through
	// mapKeys reads the 4 KiB resource values too; the read must be a
	// small fraction of that.
	tagged := imclickhouse.WithQueryTag(octx, "attrkeys-probe-keys")
	must(t)(s.distinctAttributeKeysScoped(tagged, members, from, to, 0, nil))
	whole := imclickhouse.WithQueryTag(octx, "attrkeys-probe-whole")
	rows, err := conn.Query(whole, `SELECT count() FROM (SELECT arrayJoin(mapKeys(ResourceAttributes)) FROM traces WHERE ServiceName IN ('extractor', 'loader'))`)
	if err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if err := admin.Exec(ctx, "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	var keysRead, wholeRead uint64
	if err := admin.QueryRow(ctx, `SELECT sumIf(read_bytes, log_comment = 'attrkeys-probe-keys'), sumIf(read_bytes, log_comment = 'attrkeys-probe-whole') FROM system.query_log WHERE type = 'QueryFinish' AND current_database = ? AND event_time > now() - INTERVAL 10 MINUTE`, db).Scan(&keysRead, &wholeRead); err != nil {
		t.Fatal(err)
	}
	if wholeRead == 0 || keysRead*4 > wholeRead {
		t.Errorf("reading the keys read %d bytes, the whole maps %d: the values are being read", keysRead, wholeRead)
	}

	// Shared: a second reader of the same slice and window length gets
	// the first answer; a new key shows once the entry expires, and at
	// once to an unshared read.
	first := uses(must(t)(s.DistinctAttributeKeysScoped(octx, members, from, to, 0, nil)))
	insert(3, "extractor", map[string]string{"late.key": "1"})
	if got := uses(must(t)(s.DistinctAttributeKeysScoped(octx, []string{"loader", "extractor"}, from, to, 0, nil))); got["span:late.key"] != 0 || got["span:order.id"] != first["span:order.id"] {
		t.Errorf("the shared read was not shared: %v", got)
	}
	if got := uses(must(t)(s.distinctAttributeKeysScoped(octx, members, from, to, 0, nil))); got["span:late.key"] != 3 {
		t.Errorf("the unshared read misses the new key: %v", got)
	}
	// Other conditions, another org: each its own answer.
	if got := uses(must(t)(s.DistinctAttributeKeysScoped(octx, members, from, to, 0, orders))); got["span:invoice.id"] != 0 || got["span:late.key"] != 0 {
		t.Errorf("conditions shared another answer: %v", got)
	}
	other := imclickhouse.WithOrgFilter(ctx, "99999999-2222-3333-4444-555555555555")
	if got := must(t)(s.DistinctAttributeKeysScoped(other, members, from, to, 0, nil)); len(got) != 0 {
		t.Errorf("another org got this org's keys: %v", got)
	}
}

func must(t *testing.T) func([]AttributeKeysRow, error) []AttributeKeysRow {
	return func(rows []AttributeKeysRow, err error) []AttributeKeysRow {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
}
