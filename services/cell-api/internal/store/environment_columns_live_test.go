//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// #47 against a real ClickHouse: a configured environment key is
// materialized, stored data is recomputed when the key changes, and reads
// use the columns only once that is done. Needs a server it may create a
// database on.
//
//	ENVCOLS_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestEnvironmentColumnsLive -v

package store

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
)

func TestEnvironmentColumnsLive(t *testing.T) {
	addr := os.Getenv("ENVCOLS_PROBE_CH")
	if addr == "" {
		t.Skip("set ENVCOLS_PROBE_CH")
	}
	t.Cleanup(func() {
		SetEnvironmentConfig(EnvironmentConfig{})
		envColumnsKey.Store(nil)
	})
	ctx := context.Background()
	admin, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}})
	if err != nil {
		t.Fatal(err)
	}
	db := "envcols_probe_" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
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

	// Written before any key is configured: the columns hold nothing yet.
	now := time.Now().UTC()
	for _, r := range []struct {
		trace     string
		res, span map[string]string
	}{
		{"res", map[string]string{"env": "prd", "stage": "blue"}, map[string]string{}},
		{"rec", map[string]string{}, map[string]string{"env": "test", "stage": "green"}},
		{"otel", map[string]string{"deployment.environment.name": "qa"}, map[string]string{}},
	} {
		if err := conn.Exec(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, SpanName, ServiceName, ResourceAttributes, SpanAttributes, OrganizationId)
			VALUES (?, ?, 's', 'op', 'svc', ?, ?, 'o')`, now, r.trace, r.res, r.span); err != nil {
			t.Fatal(err)
		}
	}
	envOf := func() map[string]string {
		t.Helper()
		rows, err := conn.Query(ctx, `SELECT TraceId, `+EnvironmentExprIn(SpansPrimaryMap)+` FROM traces`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var id, env string
			if err := rows.Scan(&id, &env); err != nil {
				t.Fatal(err)
			}
			out[id] = env
		}
		return out
	}
	syncUntilReady := func() {
		t.Helper()
		deadline := time.Now().Add(60 * time.Second)
		for {
			ok, err := s.SyncEnvironmentColumns(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if ok {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("environment columns never became ready")
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	check := func(want map[string]string) {
		t.Helper()
		got := envOf()
		for id, w := range want {
			if got[id] != w {
				t.Errorf("%s: environment %q, want %q (expr %s)", id, got[id], w, EnvironmentExprIn(SpansPrimaryMap))
			}
		}
	}

	SetEnvironmentConfig(EnvironmentConfig{Key: "env"})
	// Before the sync, reads go to the maps and are already right.
	if strings.Contains(EnvironmentExprIn(SpansPrimaryMap), keyResourceEnvColumn) {
		t.Fatal("columns read before they hold the key")
	}
	check(map[string]string{"res": "prd", "rec": "test", "otel": "qa"})
	syncUntilReady()
	if !strings.Contains(EnvironmentExprIn(SpansPrimaryMap), keyResourceEnvColumn) {
		t.Fatal("columns not read once they hold the key")
	}
	// Recomputed for the rows stored before the key was set.
	check(map[string]string{"res": "prd", "rec": "test", "otel": "qa"})
	var stored string
	if err := conn.QueryRow(ctx, `SELECT KeyResourceEnvironment FROM traces WHERE TraceId = 'res'`).Scan(&stored); err != nil || stored != "prd" {
		t.Fatalf("stored column: %q %v", stored, err)
	}

	// A key change: maps at once, columns again after the recompute.
	SetEnvironmentConfig(EnvironmentConfig{Key: "stage"})
	if strings.Contains(EnvironmentExprIn(SpansPrimaryMap), keyResourceEnvColumn) {
		t.Fatal("columns read for a key they do not hold")
	}
	check(map[string]string{"res": "blue", "rec": "green", "otel": "qa"})
	syncUntilReady()
	check(map[string]string{"res": "blue", "rec": "green", "otel": "qa"})

	// Written after: materialized at insert.
	if err := conn.Exec(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, SpanName, ServiceName, ResourceAttributes, SpanAttributes, OrganizationId)
		VALUES (?, 'new', 's', 'op', 'svc', map('stage', 'red'), map(), 'o')`, now); err != nil {
		t.Fatal(err)
	}
	check(map[string]string{"new": "red"})

	// No key: nothing to sync, and the columns are not read.
	SetEnvironmentConfig(EnvironmentConfig{})
	if ok, err := s.SyncEnvironmentColumns(ctx); ok || err != nil {
		t.Fatalf("no key: %v %v", ok, err)
	}
	check(map[string]string{"otel": "qa", "res": ""})
}
