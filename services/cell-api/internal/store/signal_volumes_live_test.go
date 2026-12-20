//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The logs and metrics of a slice read for some environments only
// (SignalVolumesIn) against a real ClickHouse: in those environments they
// count exactly what EnvironmentsIn counts, with a descendant condition
// whose walk now gathers only the traces of the logs read, and nothing is
// read or returned for any other environment. Needs a server it may
// create a database on.
//
//	SIGNALENV_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestSignalVolumesLive -v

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

func TestSignalVolumesLive(t *testing.T) {
	addr := os.Getenv("SIGNALENV_PROBE_CH")
	if addr == "" {
		t.Skip("set SIGNALENV_PROBE_CH")
	}
	ctx := context.Background()
	admin, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}})
	if err != nil {
		t.Fatal(err)
	}
	db := "signalenv_probe_" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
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
	const api, worker = "api", "worker"
	now := time.Now().UTC()
	env := func(e string) map[string]string { return map[string]string{"deployment.environment.name": e} }

	// Two traces: full-sync (the slice, from the api span down) and other.
	sb, err := conn.PrepareBatch(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, ParentSpanId, SpanName, ServiceName, ResourceAttributes, SpanAttributes, StatusCode, OrganizationId)`)
	if err != nil {
		t.Fatal(err)
	}
	for i, sp := range []struct{ trace, id, parent, svc, route string }{
		{"sync", "r", "", api, "full-sync"},
		{"sync", "w", "r", worker, ""},
		{"other", "r", "", api, "other"},
		{"other", "w", "r", worker, ""},
	} {
		attrs := map[string]string{}
		if sp.route != "" {
			attrs["http.route"] = sp.route
		}
		if err := sb.Append(now.Add(-time.Duration(10-i)*time.Second), sp.trace, sp.id, sp.parent, "op", sp.svc, env("production"), attrs, "Ok", "p"); err != nil {
			t.Fatal(err)
		}
	}
	if err := sb.Send(); err != nil {
		t.Fatal(err)
	}
	// The worker's logs, in environments its spans do not name.
	lb, err := conn.PrepareBatch(ctx, `INSERT INTO logs (Timestamp, TraceId, SpanId, ServiceName, Body, ResourceAttributes, LogAttributes, OrganizationId)`)
	if err != nil {
		t.Fatal(err)
	}
	for i, l := range []struct{ trace, span, env string }{
		{"sync", "w", "production"}, // the slice, where its messages are
		{"sync", "w", "staging"},    // the slice, logged elsewhere
		{"sync", "w", "staging"},
		{"other", "w", "staging"}, // not the slice
		{"other", "w", "qa"},      // not the slice either
	} {
		if err := lb.Append(now.Add(-time.Duration(5-i)*time.Second), l.trace, l.span, worker, "x", env(l.env), map[string]string{}, "p"); err != nil {
			t.Fatal(err)
		}
	}
	if err := lb.Send(); err != nil {
		t.Fatal(err)
	}
	// The api's metrics: a point carries no span, and the condition on a
	// key it does not carry does not take it away (relaxableFilter).
	if err := conn.Exec(ctx, `INSERT INTO metrics (Timestamp, MetricName, MetricType, ServiceName, Value, ResourceAttributes, MetricAttributes, OrganizationId) VALUES
		(?, 'queue.depth', 'gauge', ?, 1, ?, map(), 'p'), (?, 'queue.depth', 'gauge', ?, 2, ?, map(), 'p')`,
		now.Add(-3*time.Second), api, env("perf"), now.Add(-2*time.Second), api, env("production")); err != nil {
		t.Fatal(err)
	}

	from, to := now.Add(-time.Minute), now.Add(time.Minute)
	members := []string{api, worker}
	groups := [][]LogAttrFilter{{
		{Key: serviceNameAttrKey, Op: AttrOpEq, Value: api, Descendants: true},
		{Key: "http.route", Op: AttrOpEq, Value: "full-sync", Descendants: true},
	}}

	all, err := s.EnvironmentsIn(ctx, members, groups, from, to)
	if err != nil {
		t.Fatal(err)
	}
	every := map[string]EnvironmentVolume{}
	for _, v := range all {
		every[v.Environment] = v
	}
	if every["staging"].LogRecords != 2 || every["production"].LogRecords != 1 || every["qa"].LogRecords != 0 ||
		every["perf"].MetricRows != 1 || every["production"].MetricRows != 1 {
		t.Fatalf("every environment: %+v", every)
	}

	for _, c := range []struct {
		name string
		envs []string
		want map[string][2]uint64 // logs, metric rows
	}{
		{"the others", []string{"staging", "qa", "perf"}, map[string][2]uint64{"staging": {2, 0}, "perf": {0, 1}}},
		{"one", []string{"staging"}, map[string][2]uint64{"staging": {2, 0}}},
		{"all of them", []string{"production", "staging", "qa", "perf"}, map[string][2]uint64{
			"production": {every["production"].LogRecords, every["production"].MetricRows},
			"staging":    {2, 0}, "perf": {0, 1},
		}},
		{"none", nil, map[string][2]uint64{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			vols, err := s.SignalVolumesIn(ctx, members, groups, from, to, c.envs)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string][2]uint64{}
			for _, v := range vols {
				got[v.Environment] = [2]uint64{v.LogRecords, v.MetricRows}
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
			for e, w := range c.want {
				if got[e] != w {
					t.Errorf("%q: got %v, want %v", e, got[e], w)
				}
			}
		})
	}

	// With no conditions the members' whole logs and metrics count.
	vols, err := s.SignalVolumesIn(ctx, members, nil, from, to, []string{"staging", "qa"})
	if err != nil {
		t.Fatal(err)
	}
	if len(vols) != 2 || vols[0].Environment != "qa" || vols[0].LogRecords != 1 || vols[1].LogRecords != 3 || vols[1].MetricRows != 0 {
		t.Errorf("no conditions: %+v", vols)
	}
}
