// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package main

import (
	"testing"
	"time"

	"github.com/sluicio/sluicio-app/services/cell-ingest/internal/ingest"
)

// The live traffic must land as the history does: what cell-ingest makes
// of the generator's OTLP is the row the generator started from.
func TestOTLPRoundTrip(t *testing.T) {
	est := buildEstate(60, 1)
	envs, _ := envSetup("environment")
	g := newGen(est, 5, defaultOrg, "environment", envs)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	var rows []ingest.SpanRow
	for i := 0; i < 200; i++ {
		rows = g.trace(est.Flows[est.pick(g.rng)], now, rows)
	}
	got := ingest.ConvertRequest(spansRequest(rows).ResourceSpans)
	if len(got) != len(rows) {
		t.Fatalf("%d spans in, %d out", len(rows), len(got))
	}
	byID := map[string]ingest.SpanRow{}
	for _, r := range got {
		byID[r.SpanID] = r
	}
	for _, want := range rows {
		r, ok := byID[want.SpanID]
		if !ok {
			t.Fatalf("span %s lost", want.SpanID)
		}
		if r.TraceID != want.TraceID || r.ParentSpanID != want.ParentSpanID || r.SpanKind != want.SpanKind ||
			r.ServiceName != want.ServiceName || r.StatusCode != want.StatusCode || !r.Timestamp.Equal(want.Timestamp) ||
			r.DurationNs != want.DurationNs || len(r.SpanAttributes) != len(want.SpanAttributes) ||
			r.ResourceAttributes["environment"] != want.ResourceAttributes["environment"] || len(r.EventsName) != len(want.EventsName) {
			t.Fatalf("span %s changed on the way:\n got %+v\nwant %+v", want.SpanID, r, want)
		}
	}
}

func TestSeriesCount(t *testing.T) {
	est := buildEstate(60, 1)
	s := newSeries(est, 5000, "prd")
	seen := map[string]bool{}
	for _, x := range s {
		seen[x.service+"|"+x.name+"|"+x.instance] = true
	}
	if len(seen) != 5000 {
		t.Errorf("%d distinct series, want 5000", len(seen))
	}
}
