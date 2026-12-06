//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The open-error read is stored whole days plus a fresh read of yesterday
// and today (recentErrorStats). Against a real ClickHouse its answer must
// equal one scan over the whole window, with errors spread over the days.
//
//	ERRHIST_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestErrorHistoryLive -v

package store

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

func TestErrorHistoryLive(t *testing.T) {
	addr := os.Getenv("ERRHIST_PROBE_CH")
	if addr == "" {
		t.Skip("set ERRHIST_PROBE_CH")
	}
	ctx := context.Background()
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: "telemetry"}})
	if err != nil {
		t.Fatal(err)
	}
	s := New(conn)
	run := time.Now().UnixNano()
	svc := fmt.Sprintf("errhist-%d", run)
	now := time.Now().UTC()
	ages := []time.Duration{10 * 24 * time.Hour, 3 * 24 * time.Hour, 30 * time.Hour, time.Hour}
	batch, err := conn.PrepareBatch(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, SpanName, ServiceName, StatusCode, OrganizationId)`)
	if err != nil {
		t.Fatal(err)
	}
	for i, age := range ages {
		if err := batch.Append(now.Add(-age), fmt.Sprintf("errhist-%d-%d", run, i), "s", "op", svc, "Error", "errhist-probe"); err != nil {
			t.Fatal(err)
		}
	}
	// An Ok span is never counted.
	if err := batch.Append(now.Add(-2*time.Hour), fmt.Sprintf("errhist-%d-ok", run), "s", "op", svc, "Ok", "errhist-probe"); err != nil {
		t.Fatal(err)
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}

	check := func(name string, stats []ServiceErrorStat) {
		t.Helper()
		for _, st := range stats {
			if st.ServiceName != svc {
				continue
			}
			if st.ErrorTraces != uint64(len(ages)) {
				t.Errorf("%s: %d error traces, want %d", name, st.ErrorTraces, len(ages))
			}
			if d := st.FirstErrorAt.Sub(now.Add(-ages[0])); d > time.Second || d < -time.Second {
				t.Errorf("%s: first error at %s, want %s", name, st.FirstErrorAt, now.Add(-ages[0]))
			}
			if d := st.LastErrorAt.Sub(now.Add(-ages[len(ages)-1])); d > time.Second || d < -time.Second {
				t.Errorf("%s: last error at %s, want %s", name, st.LastErrorAt, now.Add(-ages[len(ages)-1]))
			}
			if st.SampleTraceID != fmt.Sprintf("errhist-%d-%d", run, len(ages)-1) {
				t.Errorf("%s: sample %q is not the newest error", name, st.SampleTraceID)
			}
			return
		}
		t.Errorf("%s: %s missing", name, svc)
	}
	all, err := s.RecentErrorTraceStats(ctx, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	check("all services", all)
	scoped, err := s.RecentErrorTraceStatsScoped(ctx, IntegrationSlice{Key: "errhist-" + svc, Services: []string{svc}}, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	check("scoped", scoped)
	// A second read within the day reuses the stored days and agrees.
	s.errorStats = errorStatsCache{}
	again, err := s.RecentErrorTraceStatsScoped(ctx, IntegrationSlice{Key: "errhist-" + svc, Services: []string{svc}}, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	check("scoped, from stored days", again)
}
