//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0

// Where each service ran, as the catalog reconciler reads it (#49). Run
// against a local ClickHouse:
//
//	ROLLUP_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  -run TestDiscoverServicesPerEnvironmentLive ./services/cell-api/internal/store/
package store

import (
	"context"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
)

func TestDiscoverServicesPerEnvironmentLive(t *testing.T) {
	addr := os.Getenv("ROLLUP_PROBE_CH")
	if addr == "" {
		t.Skip("set ROLLUP_PROBE_CH")
	}
	ctx := context.Background()
	admin, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}})
	if err != nil {
		t.Fatal(err)
	}
	db := "discover_probe_" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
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
	const org = "11111111-2222-3333-4444-555555555555"
	now := time.Now().UTC().Truncate(time.Second)
	insert := func(svc, env string, ages ...time.Duration) {
		t.Helper()
		res := map[string]string{"service.name": svc}
		if env != "" {
			res["deployment.environment.name"] = env
		}
		for _, age := range ages {
			if err := conn.Exec(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, SpanName, ServiceName, OrganizationId, ResourceAttributes) VALUES (?, ?, 's', 'work', ?, ?, ?)`,
				now.Add(-age), svc+env+age.String(), svc, org, res); err != nil {
				t.Fatal(err)
			}
		}
	}
	insert("orders", "production", 50*time.Minute, 10*time.Minute)
	insert("orders", "test", 5*time.Minute)
	insert("unlabelled", "", 20*time.Minute)
	insert("old", "production", 3*time.Hour)
	// A service that only logs is discovered with its environment too.
	if err := conn.Exec(ctx, `INSERT INTO logs (Timestamp, ServiceName, OrganizationId, Body, ResourceAttributes) VALUES (?, 'logger', ?, 'hello', ?)`,
		now.Add(-time.Minute), org, map[string]string{"deployment.environment": "staging"}); err != nil {
		t.Fatal(err)
	}

	got, err := New(conn).DiscoverServices(imclickhouse.WithOrgFilter(ctx, org), now.Add(-time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, d := range got {
		rows = append(rows, d.ServiceName+"/"+d.Environment+" "+now.Sub(d.FirstSeen).String()+" "+now.Sub(d.LastSeen).String())
	}
	sort.Strings(rows)
	want := []string{
		"logger/staging 1m0s 1m0s",
		"orders/production 50m0s 10m0s",
		"orders/test 5m0s 5m0s",
		"unlabelled/ 20m0s 20m0s",
	}
	if strings.Join(rows, "\n") != strings.Join(want, "\n") {
		t.Errorf("discovered:\n%s\nwant:\n%s", strings.Join(rows, "\n"), strings.Join(want, "\n"))
	}
}
