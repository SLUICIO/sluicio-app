//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// IntegrationSeries reads every card's sparkline and p95 in one query with
// ClickHouse's -Resample combinator. Against the dev data, its answer must
// equal the two per-integration queries it replaces, for slices with and
// without conditions and for short and long windows.
//
//	SERIES_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestIntegrationSeriesLive -v

package store

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

func TestIntegrationSeriesLive(t *testing.T) {
	addr := os.Getenv("SERIES_PROBE_CH")
	if addr == "" {
		t.Skip("set SERIES_PROBE_CH")
	}
	ctx := context.Background()
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: "telemetry"}})
	if err != nil {
		t.Fatal(err)
	}
	s := New(conn)
	var top []string
	rows, err := conn.Query(ctx, `SELECT ServiceName FROM traces WHERE Timestamp >= now() - INTERVAL 1 DAY GROUP BY ServiceName ORDER BY count() DESC LIMIT 3`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		top = append(top, n)
	}
	rows.Close()
	if len(top) < 2 {
		t.Skip("the dev data has no traffic in the last day")
	}
	slices := []IntegrationSlice{
		{Key: "plain", Services: top[:2]},
		{Key: "descendants", Services: top, Groups: [][]LogAttrFilter{{
			{Key: serviceNameAttrKey, Op: AttrOpEq, Value: top[0], Descendants: true},
		}}},
		{Key: "attr", Services: top[:1], Groups: [][]LogAttrFilter{{
			{Key: serviceNameAttrKey, Op: AttrOpEq, Value: top[0]},
			{Key: EnvironmentAttrKey, Op: AttrOpNotExists},
		}}},
		{Key: "empty"},
	}
	for _, window := range []time.Duration{5 * time.Minute, time.Hour, 24 * time.Hour} {
		to := time.Now().UTC().Truncate(time.Second)
		from := to.Add(-window)
		s.series = seriesCache{}
		got, err := s.IntegrationSeries(ctx, slices, from, to)
		if err != nil {
			t.Fatalf("%s: %v", window, err)
		}
		for _, sl := range slices {
			want, err := s.IntegrationTrafficSeries(ctx, sl.Services, from, to, SparklineGrid(from, to), sl.Groups)
			if err != nil {
				t.Fatal(err)
			}
			g := got[sl.Key]
			if grid := SparklineGrid(from, to); g.Grid != grid || len(g.Series) != grid.N {
				t.Fatalf("%s %s: %d buckets on %+v, want %+v", window, sl.Key, len(g.Series), g.Grid, grid)
			}
			for i := range want {
				if g.Series[i] != want[i] {
					t.Errorf("%s %s: series %v, want %v", window, sl.Key, g.Series, want)
					break
				}
			}
			if len(sl.Services) == 0 {
				continue
			}
			_, samples, err := s.LatencyMsForServices(ctx, sl.Services, 0.95, from, to, sl.Groups)
			if err != nil {
				t.Fatal(err)
			}
			if g.Samples != samples {
				t.Errorf("%s %s: p95 over %d spans, want %d", window, sl.Key, g.Samples, samples)
			}
			// Checked by rank, not by value: the dev data's durations jump
			// from 71 ms to 964 ms right at the 95th percentile, so a p95
			// a hair off in rank is far off in milliseconds.
			if samples > 0 {
				if r := rankOf(t, conn, sl, from, to, g.P95Ms); r < 0.94 || r > 0.96 {
					t.Errorf("%s %s: p95 %.1f ms sits at rank %.4f", window, sl.Key, g.P95Ms, r)
				}
			}
		}
	}
	// A second read within the TTL comes from the shared answer.
	to := time.Now().UTC()
	if _, err := s.IntegrationSeries(ctx, slices[:1], to.Add(-time.Hour), to); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.series.lookup(func() string {
		g := SparklineGrid(to.Add(-time.Hour), to)
		return fmt.Sprintf("0||1h0m0s|%d|%d|plain|", g.Start.Unix(), g.N) + `"` + top[0] + `\x00` + top[1] + `"` + "|null"
	}(), time.Now()); !ok {
		t.Error("the read was not shared")
	}
}

func rankOf(t *testing.T, conn clickhouse.Conn, sl IntegrationSlice, from, to time.Time, ms float64) float64 {
	t.Helper()
	args := []any{ms, from, to}
	in := ""
	for i, n := range sl.Services {
		if i > 0 {
			in += ","
		}
		in += "?"
		args = append(args, n)
	}
	sliceSQL, sliceArgs := checkSliceClause(sl.Groups, from, to)
	args = append(args, sliceArgs...)
	var r float64
	if err := conn.QueryRow(context.Background(), `SELECT countIf(DurationNs / 1e6 <= ?) / count() FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ? AND ServiceName IN (`+in+`)`+sliceSQL, args...).Scan(&r); err != nil {
		t.Fatal(err)
	}
	return r
}

// The shared card counts equal a live read, are answered from the shared
// read within its lifetime, and a changed clear-errors watermark reads
// afresh rather than waiting for it to expire.
func TestSliceTraceStatsSharedLive(t *testing.T) {
	addr := os.Getenv("SERIES_PROBE_CH")
	if addr == "" {
		t.Skip("set SERIES_PROBE_CH")
	}
	ctx := context.Background()
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: "telemetry"}})
	if err != nil {
		t.Fatal(err)
	}
	s := New(conn)
	var svc string
	if err := conn.QueryRow(ctx, `SELECT ServiceName FROM traces WHERE Timestamp >= now() - INTERVAL 1 DAY AND StatusCode = 'Error' GROUP BY ServiceName ORDER BY count() DESC LIMIT 1`).Scan(&svc); err != nil {
		t.Skip("the dev data has no errors in the last day")
	}
	to := time.Now().UTC()
	q := SliceQuery{From: to.Add(-24 * time.Hour), To: to}
	slices := []IntegrationSlice{{Key: "one", Services: []string{svc}}}
	live, err := s.SliceTraceStats(ctx, slices, q)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := s.SliceTraceStatsShared(ctx, slices, q)
	if err != nil {
		t.Fatal(err)
	}
	if shared["one"] != live["one"] || live["one"].OpenErrorTraces == 0 {
		t.Fatalf("shared %+v, live %+v", shared["one"], live["one"])
	}
	// Clearing the service's errors now: a new key, read at once, and the
	// open errors are gone.
	q.AckedUntil = map[string]time.Time{svc: to}
	cleared, err := s.SliceTraceStatsShared(ctx, slices, q)
	if err != nil {
		t.Fatal(err)
	}
	if cleared["one"].OpenErrorTraces != 0 || cleared["one"].ErrorTraces != live["one"].ErrorTraces {
		t.Errorf("after clearing: %+v", cleared["one"])
	}
}
