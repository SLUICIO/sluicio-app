//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// LateDays against a real ClickHouse: a span written now with a
// timestamp thirty hours back marks its day as having taken telemetry
// late; a day nobody wrote to is not marked. Needs a migrated telemetry
// database.
//
//	LATEDAYS_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestLateDaysLive -v

package store

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

func TestLateDaysLive(t *testing.T) {
	addr := os.Getenv("LATEDAYS_PROBE_CH")
	if addr == "" {
		t.Skip("set LATEDAYS_PROBE_CH")
	}
	ctx := context.Background()
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: "telemetry"}})
	if err != nil {
		t.Fatal(err)
	}
	s := New(conn)
	now := time.Now().UTC()
	since := now.Add(-2 * time.Second)
	late := now.Add(-30 * time.Hour)
	if err := conn.Exec(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, SpanName, ServiceName, StatusCode, OrganizationId)
		VALUES (?, 'late-probe', 's', 'op', 'late-probe-svc', 'Ok', 'o')`, late); err != nil {
		t.Fatal(err)
	}
	days, err := s.LateDays(ctx, since, now.Truncate(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	want := late.Truncate(24 * time.Hour)
	found := false
	for _, d := range days {
		if d.Equal(want) {
			found = true
		}
		if !d.Before(now.Truncate(24 * time.Hour)) {
			t.Errorf("a day not before the window was returned: %s", d)
		}
	}
	if !found {
		t.Errorf("the day of a span written late (%s) is not in %v", want, days)
	}
	// Nothing written since a moment from now.
	if days, err := s.LateDays(ctx, time.Now().Add(time.Hour), now.Truncate(24*time.Hour)); err != nil || len(days) != 0 {
		t.Errorf("late days with nothing written since: %v (err %v)", days, err)
	}
}
