//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// A gated integration's message count against a real ClickHouse: only
// traces with a start span are counted, and the list's shared read
// answers every reader of the same window until its TTL while the
// integration's own page reads the spans again.
//
//	GATED_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestGatedCountsSharedLive -v

package store

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

func TestGatedCountsSharedLive(t *testing.T) {
	addr := os.Getenv("GATED_PROBE_CH")
	if addr == "" {
		t.Skip("set GATED_PROBE_CH")
	}
	ctx := context.Background()
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: "telemetry"}})
	if err != nil {
		t.Fatal(err)
	}
	s := New(conn)
	run := time.Now().UnixNano()
	svc := fmt.Sprintf("gatedprobe-%d", run)
	now := time.Now().UTC()
	from, to := now.Add(-time.Hour), now.Add(time.Minute)

	write := func(spans ...[3]string) {
		t.Helper()
		b, err := conn.PrepareBatch(ctx, "INSERT INTO traces (Timestamp, TraceId, SpanId, SpanName, ServiceName, StatusCode, OrganizationId)")
		if err != nil {
			t.Fatal(err)
		}
		for i, sp := range spans {
			if err := b.Append(now.Add(-time.Minute), fmt.Sprintf("%s-%d", sp[0], run), fmt.Sprintf("s%d", i), sp[1], svc, sp[2], "gatedprobe"); err != nil {
				t.Fatal(err)
			}
		}
		if err := b.Send(); err != nil {
			t.Fatal(err)
		}
	}
	// Two messages, one of them failed further in; a trace without the
	// start span is not a message.
	write(
		[3]string{"ok", "Start", "Ok"}, [3]string{"ok", "load", "Ok"},
		[3]string{"failed", "Start", "Ok"}, [3]string{"failed", "load", "Error"},
		[3]string{"stray", "load", "Error"},
	)
	svcs, start := []string{svc}, []string{"Start"}
	total, errored, err := s.DistinctTraceCountsGatedShared(ctx, svcs, start, from, to, nil)
	if err != nil || total != 2 || errored != 1 {
		t.Fatalf("gated counts: %d messages, %d failed (%v), want 2 and 1", total, errored, err)
	}

	// A third message: the list keeps its answer until the TTL, the
	// integration's page sees it at once.
	write([3]string{"late", "Start", "Ok"})
	if total, _, err := s.DistinctTraceCountsGatedShared(ctx, svcs, start, from, to, nil); err != nil || total != 2 {
		t.Errorf("shared read within the TTL: %d (%v), want the shared 2", total, err)
	}
	if total, _, err := s.DistinctTraceCountsGated(ctx, svcs, start, from, to, nil); err != nil || total != 3 {
		t.Errorf("unshared read: %d (%v), want 3", total, err)
	}
	// Another gate is another question, never answered from the first.
	if total, errored, err := s.DistinctTraceCountsGatedShared(ctx, svcs, []string{"load"}, from, to, nil); err != nil || total != 3 || errored != 2 {
		t.Errorf("another start span: %d messages, %d failed (%v), want 3 and 2", total, errored, err)
	}
}
