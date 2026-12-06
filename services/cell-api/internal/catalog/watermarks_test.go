// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The passes' watermarks outlive a restart: a reconciler that loads them
// reads only what arrived since, where one without them starts full.

package catalog

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
)

type memMarks map[string]time.Time

func (m memMarks) LoadWatermarks(context.Context, uuid.UUID) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	for k, v := range m {
		out[k] = v
	}
	return out, nil
}

func (m memMarks) SaveWatermark(_ context.Context, _ uuid.UUID, pass string, at time.Time) error {
	m[pass] = at
	return nil
}

func TestRestartCarriesOnFromStoredMarks(t *testing.T) {
	now := time.Now().UTC()
	stored := memMarks{
		markDiscovery: now.Add(-time.Minute), markFullDiscovery: now.Add(-time.Hour),
		markAttrs: now.Add(-time.Minute), markFacets: now.Add(-5 * time.Minute), markFullFacets: now.Add(-time.Hour),
	}
	r := &Reconciler{window: 90 * 24 * time.Hour, Watermarks: stored, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	r.loadMarks(context.Background())
	if from, full := r.discoveryFrom(now); full || !from.Equal(now.Add(-time.Minute-discoveryOverlap)) {
		t.Errorf("discovery after a restart from %s full=%v, want the stored mark minus the overlap", from, full)
	}
	if from, partial := r.facetFrom(now, 14*24*time.Hour); !partial || !from.Equal(now.Add(-5*time.Minute-discoveryOverlap)) {
		t.Errorf("facet pass after a restart from %s partial=%v, want the stored mark minus the overlap", from, partial)
	}
	if r.attrDue(now) {
		t.Error("attribute snapshot due a minute after the stored one")
	}

	// A pass saves its mark.
	r.saveMark(context.Background(), markDiscovery, now)
	if !stored[markDiscovery].Equal(now) {
		t.Errorf("saved discovery mark %s, want %s", stored[markDiscovery], now)
	}
}

func TestNoStoredMarksStartsFull(t *testing.T) {
	r := &Reconciler{window: 90 * 24 * time.Hour, Watermarks: memMarks{}, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	r.loadMarks(context.Background())
	if _, full := r.discoveryFrom(time.Now()); !full {
		t.Error("discovery with no stored marks did not start full")
	}
}
