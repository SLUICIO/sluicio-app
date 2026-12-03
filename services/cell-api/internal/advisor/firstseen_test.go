// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package advisor

import (
	"testing"
	"time"
)

// The supply only sees the window, so its earliest time is never before
// the window's start and alone it quarantines everything. What the
// register remembers is what lets an old metric be judged at all.
func TestFirstSeenRegisterLiftsTheQuarantine(t *testing.T) {
	from, to := testWindow()
	inWindow := from.Add(time.Minute) // all the supply query can ever see
	busy := MetricSupply{
		Name: "queue.depth", Rows: 100_000, Series: 4,
		Services: []string{"orders-api"}, FirstSeen: inWindow,
		EstBytesPerDay: 500_000,
	}
	in := TelemetryInput{From: from, To: to, Demand: demandWith(nil, nil)}

	unknown := []MetricSupply{busy}
	applyFirstSeen(&FirstSeenSet{at: map[seenKey]time.Time{}}, unknown, nil, nil, nil)
	if got := evalUnusedMetrics(in, unknown); len(got) != 0 {
		t.Fatalf("a metric the register has never seen before the window must stay quarantined; got %d findings", len(got))
	}

	remembered := []MetricSupply{busy}
	set := &FirstSeenSet{at: map[seenKey]time.Time{
		{seenMetric, "", "queue.depth"}: from.Add(-40 * 24 * time.Hour),
	}}
	applyFirstSeen(set, remembered, nil, nil, nil)
	if got := evalUnusedMetrics(in, remembered); len(got) != 1 {
		t.Fatalf("a metric on record since before the window should be judged; got %d findings", len(got))
	}
}

func TestApplyFirstSeenKeepsTheEarliestAndRecordsWhatWasSeen(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	older, newer := now.Add(-50*24*time.Hour), now.Add(-time.Hour)
	set := &FirstSeenSet{at: map[seenKey]time.Time{
		{seenMetric, "", "queue.depth"}:             older,
		{seenLog, "orders-api", "5"}:                older,
		{seenAttribute, "orders-api", "debug.blob"}: older,
		// The register can hold a later time than the supply saw (an
		// entry recorded after a gap): the supply's earlier one wins.
		{seenSpan, "orders-api", "poll"}: now,
	}}
	metrics := []MetricSupply{{Name: "queue.depth", FirstSeen: newer}, {Name: "brand.new", FirstSeen: newer}}
	streams := []LogStreamSupply{{Service: "orders-api", SeverityNumber: 5, FirstSeen: newer}}
	attrs := []SpanAttrSupply{{Service: "orders-api", Key: "debug.blob", FirstSeen: newer}}
	names := []SpanNameSupply{
		{Service: "orders-api", Name: "poll", Spans: 5_000, EstBytesPerDay: 2 * minAttrBytesPerDay, FirstSeen: newer},
		// A name T7 could never suggest (here, one span carrying a file
		// name) is not recorded: such names would grow without bound.
		{Service: "orders-api", Name: "deliver INV_00042.pdf", Spans: 1, EstBytesPerDay: 300, FirstSeen: newer},
	}

	rows := applyFirstSeen(set, metrics, streams, attrs, names)

	for _, c := range []struct {
		what      string
		got, want time.Time
	}{
		{"metric on record", metrics[0].FirstSeen, older},
		{"metric not on record", metrics[1].FirstSeen, newer},
		{"log band", streams[0].FirstSeen, older},
		{"attribute", attrs[0].FirstSeen, older},
		{"span name", names[0].FirstSeen, newer},
	} {
		if !c.got.Equal(c.want) {
			t.Errorf("%s: first seen %v, want %v", c.what, c.got, c.want)
		}
	}
	// What is recorded is what this evaluation saw, never the register's
	// own time read back, so a write can only ever add evidence.
	if len(rows) != 5 {
		t.Fatalf("recorded %d rows, want one per supply row T7 could judge (5)", len(rows))
	}
	if rows[4].key.key != "poll" {
		t.Errorf("recorded span %q, want only %q", rows[4].key.key, "poll")
	}
	for _, r := range rows {
		if !r.at.Equal(newer) {
			t.Errorf("recorded %v for %v, want the supply's %v", r.at, r.key, newer)
		}
	}
	if rows[2].key != (seenKey{seenLog, "orders-api", "5"}) {
		t.Errorf("a log stream is recorded by service and band, got %v", rows[2].key)
	}
}

func TestFirstSeenWithoutARegisterIsTheSupply(t *testing.T) {
	seen := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	var set *FirstSeenSet
	if got := set.earliest(seenMetric, "", "m", seen); !got.Equal(seen) {
		t.Fatalf("got %v, want the supply's %v", got, seen)
	}
}
