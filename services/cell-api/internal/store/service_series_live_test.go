//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// ServiceStatsSeries against a real ClickHouse: every bucket holds the
// traces of its own time, the last one included, and together they are
// the service's traces in the window. Needs a migrated telemetry
// database.
//
//	SERVICE_SERIES_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestServiceStatsSeriesLive -v

package store

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

func TestServiceStatsSeriesLive(t *testing.T) {
	addr := os.Getenv("SERVICE_SERIES_PROBE_CH")
	if addr == "" {
		t.Skip("set SERVICE_SERIES_PROBE_CH")
	}
	ctx := context.Background()
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: "telemetry"}})
	if err != nil {
		t.Fatal(err)
	}
	s := New(conn)
	svc := fmt.Sprintf("service-series-%d", time.Now().UnixNano())
	// A window off the round times, so its first and last bucket are cut.
	to := time.Now().UTC().Truncate(time.Hour).Add(-58 * time.Minute)
	for _, w := range []struct {
		window, step time.Duration
	}{{time.Hour, 5 * time.Minute}, {24 * time.Hour, time.Hour}, {7 * 24 * time.Hour, 6 * time.Hour}} {
		name := fmt.Sprintf("%s-%s", svc, w.window)
		from := to.Add(-w.window)
		// Two in the last bucket, one in the one before it, one failed at
		// the start, and one just outside.
		for i, at := range []time.Time{to.Add(-time.Second), to.Add(-2 * time.Second), to.Truncate(w.step).Add(-time.Second), from.Add(time.Second), to.Add(time.Second)} {
			status := "Ok"
			if i == 3 {
				status = "Error"
			}
			if err := conn.Exec(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, SpanName, ServiceName, StatusCode, DurationNs, OrganizationId)
				VALUES (?, ?, 's', 'op', ?, ?, 2000000, 'o')`, at, fmt.Sprintf("%s-%d", name, i), name, status); err != nil {
				t.Fatal(err)
			}
		}
		got, err := s.ServiceStatsSeries(ctx, name, from, to)
		if err != nil {
			t.Fatal(err)
		}
		n := got.Grid.N
		if got.Grid.Step != w.step || len(got.Traces) != n || len(got.P95Ms) != n {
			t.Fatalf("%s: grid %+v with %d buckets", w.window, got.Grid, len(got.Traces))
		}
		sum := 0
		for _, v := range got.Traces {
			sum += v
		}
		if got.Traces[n-1] != 2 || got.Traces[n-2] != 1 || got.Traces[0] != 1 || sum != 4 {
			t.Errorf("%s: buckets %v, want 1 first, then 1 and 2 last", w.window, got.Traces)
		}
		if got.ErrorRate[0] != 1 || got.ErrorRate[n-1] != 0 || got.P95Ms[n-1] != 2 {
			t.Errorf("%s: error rate %v, p95 %v", w.window, got.ErrorRate, got.P95Ms)
		}
	}
}
