// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// A service whose first spans arrive with old timestamps (a long job's
// root span exported when it ends, a collector replaying its buffer) is
// found by the next incremental pass, not the next full one: the days
// that took telemetry late are read whole, a couple a pass.

package catalog

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

type lateSource struct {
	late  []time.Time
	reads [][2]time.Time
}

func (f *lateSource) DiscoverServices(_ context.Context, from, to time.Time) ([]store.ServiceDiscovery, error) {
	f.reads = append(f.reads, [2]time.Time{from, to})
	return []store.ServiceDiscovery{{ServiceName: "svc-" + from.Format("0102"), FirstSeen: from, LastSeen: from}}, nil
}
func (f *lateSource) DiscoverServiceResourceAttributes(context.Context, time.Time, time.Time) ([]store.ServiceAttribute, error) {
	return nil, nil
}
func (f *lateSource) DistinctAttributeKeys(context.Context, time.Time, time.Time, int) ([]store.AttributeKeysRow, error) {
	return nil, nil
}
func (f *lateSource) LateDays(_ context.Context, _, _ time.Time) ([]time.Time, error) {
	out := f.late
	f.late = nil
	return out, nil
}

func TestLateDaysAreReadWholeAFewAPass(t *testing.T) {
	day := func(n int) time.Time { return time.Date(2026, 12, n, 0, 0, 0, 0, time.UTC) }
	src := &lateSource{late: []time.Time{day(4), day(2), day(3)}}
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	r := &Reconciler{clickhouse: src, logger: slog.New(slog.NewTextHandler(io.Discard, nil)), lastDiscovery: now.Add(-30 * time.Second)}

	got, err := r.readLateDays(context.Background(), now.Add(-30*time.Second-discoveryOverlap))
	if err != nil {
		t.Fatal(err)
	}
	// The two oldest first, each a whole day.
	if len(src.reads) != 2 || !src.reads[0][0].Equal(day(2)) || !src.reads[0][1].Equal(day(3)) || !src.reads[1][0].Equal(day(3)) {
		t.Fatalf("read %v", src.reads)
	}
	if len(got) != 2 || got[0].ServiceName != "svc-1202" {
		t.Fatalf("found %+v", got)
	}
	// The third waits for the next pass, even when no new late day comes.
	src.reads = nil
	if _, err := r.readLateDays(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if len(src.reads) != 1 || !src.reads[0][0].Equal(day(4)) {
		t.Fatalf("second pass read %v, want the remaining late day", src.reads)
	}
	src.reads = nil
	if _, err := r.readLateDays(context.Background(), now); err != nil || len(src.reads) != 0 {
		t.Fatalf("nothing late left, yet read %v (err %v)", src.reads, err)
	}
}

// The overlap names the same days pass after pass; none may wait for the
// older ones to go quiet.
func TestLateDaysTakeTurns(t *testing.T) {
	day := func(n int) time.Time { return time.Date(2026, 12, n, 0, 0, 0, 0, time.UTC) }
	src := &lateSource{}
	r := &Reconciler{clickhouse: src, logger: slog.New(slog.NewTextHandler(io.Discard, nil)), lastDiscovery: day(8)}
	for range 3 {
		src.late = []time.Time{day(2), day(3), day(4), day(5), day(6)}
		if _, err := r.readLateDays(context.Background(), day(8)); err != nil {
			t.Fatal(err)
		}
	}
	read := map[time.Time]bool{}
	for _, rd := range src.reads {
		read[rd[0]] = true
	}
	if len(read) != 5 {
		t.Errorf("three passes of two read %d of the five days: %v", len(read), src.reads)
	}
}
