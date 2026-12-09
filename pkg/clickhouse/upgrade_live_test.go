//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Reads across a schema upgrade, against a real ClickHouse: rows written
// before a migration must stay readable through the columns it adds.
// 0009 shipped without this test and failed every read of ExceptionType
// over a window reaching data written before it (fixed by 0011).
//
//	UPGRADE_PROBE_CH=localhost:9000 go test -tags liveprobe ./pkg/clickhouse/ -run TestReadsAcrossUpgrade -v
//
// Needs an EMPTY server: it creates and drops its own database.

package clickhouse

import (
	"context"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

func TestReadsAcrossUpgrade(t *testing.T) {
	addr := os.Getenv("UPGRADE_PROBE_CH")
	if addr == "" {
		t.Skip("set UPGRADE_PROBE_CH")
	}
	ctx := context.Background()
	admin, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}})
	if err != nil {
		t.Fatal(err)
	}
	db := "upgrade_probe_" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := admin.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Exec(context.Background(), "DROP DATABASE "+db) })
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: db}})
	if err != nil {
		t.Fatal(err)
	}

	if err := conn.Exec(ctx, `CREATE TABLE schema_migrations (version String, applied_at DateTime DEFAULT now()) ENGINE = MergeTree() ORDER BY version`); err != nil {
		t.Fatal(err)
	}
	entries, _ := fs.ReadDir(embeddedMigrations, "migrations")
	var files []string
	for _, e := range entries {
		files = append(files, e.Name())
	}
	sort.Strings(files)
	apply := func(name string) {
		t.Helper()
		body, err := fs.ReadFile(embeddedMigrations, path.Join("migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := applyMigration(ctx, conn, strings.TrimSuffix(name, ".sql"), string(body)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}

	// The schema as of v0.11.175, a row written then, then every later
	// migration: the order an upgraded cell went through.
	i := 0
	for ; i < len(files) && files[i] < "0009"; i++ {
		apply(files[i])
	}
	if err := conn.Exec(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, SpanName, ServiceName, StatusCode, OrganizationId)
		VALUES (now64(9), 'old', 's', 'op', 'svc', 'Error', 'o')`); err != nil {
		t.Fatal(err)
	}
	// A span that names its environment on the record only, read through
	// the column 0013 materializes from it.
	if err := conn.Exec(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, SpanName, ServiceName, StatusCode, OrganizationId, SpanAttributes)
		VALUES (now64(9), 'old-env', 's', 'op', 'svc', 'Ok', 'o', map('deployment.environment', 'staging'))`); err != nil {
		t.Fatal(err)
	}
	for ; i < len(files) && files[i] < "0017"; i++ {
		apply(files[i])
	}
	// Rollup rows written before 0017 added the newest error per service.
	for _, q := range []string{
		`INSERT INTO integration_hourly (OrganizationId, IntegrationId, Definition, Environment, Hour, Spans, BuiltAt) VALUES ('o', 'i', 'd', '', toStartOfHour(now()), 1, now64(3))`,
		`INSERT INTO integration_minutely (OrganizationId, IntegrationId, Definition, Environment, Minute, Spans, BuiltAt) VALUES ('o', 'i', 'd', '', toStartOfMinute(now()), 1, now64(3))`,
	} {
		if err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for ; i < len(files); i++ {
		apply(files[i])
	}

	// Read the way cell-api's open errors read them: no errors, no failure.
	var rolledErrs uint64
	if err := conn.QueryRow(ctx, `
		SELECT count() FROM (
		    SELECT ServiceErrors AS m FROM integration_hourly FINAL WHERE IntegrationId = 'i'
		    UNION ALL SELECT ServiceErrors AS m FROM integration_minutely FINAL WHERE IntegrationId = 'i'
		) ARRAY JOIN mapKeys(m) AS svc, mapValues(m) AS at`).Scan(&rolledErrs); err != nil {
		t.Fatalf("old rollup rows are unreadable through ServiceErrors: %v", err)
	}
	if rolledErrs != 0 {
		t.Errorf("old rollup rows read as %d errors", rolledErrs)
	}
	// 0019 copied them into tables with a finer index.
	for _, table := range []string{"integration_hourly", "integration_minutely"} {
		var n uint64
		var engine string
		if err := conn.QueryRow(ctx, "SELECT (SELECT count() FROM "+table+" WHERE IntegrationId = 'i'), (SELECT engine_full FROM system.tables WHERE database = currentDatabase() AND name = '"+table+"')").Scan(&n, &engine); err != nil {
			t.Fatal(err)
		}
		if n != 1 || !strings.Contains(engine, "index_granularity = 256") {
			t.Errorf("%s after 0019: %d rows, engine %s", table, n, engine)
		}
	}
	// And the way the member list (0018) and the flow graph (0020) read
	// them: empty, no failure.
	var members, memberErrs map[string]uint64
	if err := conn.QueryRow(ctx, `
		SELECT uniqMapMerge(t), uniqMapMerge(e) FROM (
		    SELECT MemberTraces AS t, EdgeTraces AS e FROM integration_hourly FINAL WHERE IntegrationId = 'i'
		    UNION ALL SELECT MemberTraces AS t, EdgeTraces AS e FROM integration_minutely FINAL WHERE IntegrationId = 'i'
		)`).Scan(&members, &memberErrs); err != nil {
		t.Fatalf("old rollup rows are unreadable through MemberTraces: %v", err)
	}
	if len(members) != 0 || len(memberErrs) != 0 {
		t.Errorf("old rollup rows read as members %v, %v", members, memberErrs)
	}
	// And the way the remembered flow (0023) reads hand-offs: none.
	var links uint64
	if err := conn.QueryRow(ctx, `
		SELECT count() FROM (SELECT LinkTraces FROM integration_hourly FINAL WHERE IntegrationId = 'i')
		ARRAY JOIN mapKeys(finalizeAggregation(LinkTraces)) AS edge`).Scan(&links); err != nil {
		t.Fatalf("old rollup rows are unreadable through LinkTraces: %v", err)
	}
	if links != 0 {
		t.Errorf("old rollup rows read as %d hand-offs", links)
	}

	var typ, msg, env string
	if err := conn.QueryRow(ctx, `SELECT ExceptionType, ExceptionMessage, Environment FROM traces WHERE TraceId = 'old'`).Scan(&typ, &msg, &env); err != nil {
		t.Fatalf("an old row is unreadable through the new columns: %v", err)
	}
	if typ != "" || msg != "" || env != "" {
		t.Errorf("old row: %q %q %q", typ, msg, env)
	}
	var recEnv string
	if err := conn.QueryRow(ctx, `SELECT RecordEnvironment FROM traces WHERE TraceId = 'old-env'`).Scan(&recEnv); err != nil {
		t.Fatalf("an old row is unreadable through RecordEnvironment: %v", err)
	}
	if recEnv != "staging" {
		t.Errorf("old row's record environment: %q", recEnv)
	}
	// The collector a row came through (0021): an old row has none, in
	// every table that carries it.
	for _, table := range []string{"traces", "logs", "metrics"} {
		var n uint64
		if err := conn.QueryRow(ctx, `SELECT count() FROM `+table+` WHERE CollectorId != ''`).Scan(&n); err != nil {
			t.Fatalf("%s: CollectorId is unreadable across the upgrade: %v", table, err)
		}
		if n != 0 {
			t.Errorf("%s: %d rows read with a collector they never had", table, n)
		}
	}
	var collector string
	if err := conn.QueryRow(ctx, `SELECT CollectorId FROM traces WHERE TraceId = 'old'`).Scan(&collector); err != nil || collector != "" {
		t.Errorf("old row's collector: %q %v", collector, err)
	}
}
