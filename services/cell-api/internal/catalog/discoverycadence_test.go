// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Discovery used to read the whole ninety-day window on every 30-second
// tick to recompute first and last seen, which the catalog upsert
// already keeps (LEAST / GREATEST). On a 2-CPU cell at 40M spans that
// was 1.5-2 GiB a tick. A tick now reads from the previous one.

package catalog

import (
	"testing"
	"time"
)

func TestDiscoveryStartsWithAFullPass(t *testing.T) {
	now := time.Now()
	r := &Reconciler{window: 90 * 24 * time.Hour}
	from, full := r.discoveryFrom(now)
	if !full || !from.Equal(now.Add(-90*24*time.Hour)) {
		t.Fatalf("first pass from %s full=%v, want the whole window", from, full)
	}
}

func TestDiscoveryReadsOnlySinceThePreviousPass(t *testing.T) {
	now := time.Now()
	r := &Reconciler{window: 90 * 24 * time.Hour, lastDiscovery: now, lastFullDiscovery: now}
	from, full := r.discoveryFrom(now.Add(30 * time.Second))
	if full {
		t.Fatal("a tick 30s after a full pass read the whole window again")
	}
	if want := now.Add(-discoveryOverlap); !from.Equal(want) {
		t.Fatalf("from = %s, want the previous pass minus the overlap (%s)", from, want)
	}
}

// Spans can land with timestamps older than the overlap (a collector
// flushing a buffer after an outage); the periodic full pass is what
// still finds a service that only ever arrives that way.
func TestDiscoveryReturnsToAFullPassPeriodically(t *testing.T) {
	now := time.Now()
	r := &Reconciler{window: 90 * 24 * time.Hour, lastDiscovery: now, lastFullDiscovery: now}
	if _, full := r.discoveryFrom(now.Add(6*time.Hour - time.Second)); full {
		t.Error("full pass ran before the default six hours")
	}
	if _, full := r.discoveryFrom(now.Add(6 * time.Hour)); !full {
		t.Error("no full pass after six hours")
	}
	r.FullDiscoveryEvery = time.Hour
	if _, full := r.discoveryFrom(now.Add(time.Hour)); !full {
		t.Error("configured full-pass interval ignored")
	}
}

// A reconciler stalled for longer than the window must not read past it.
func TestDiscoveryNeverReadsPastTheWindow(t *testing.T) {
	now := time.Now()
	r := &Reconciler{window: time.Hour, FullDiscoveryEvery: 1000 * time.Hour, lastDiscovery: now.Add(-3 * time.Hour), lastFullDiscovery: now.Add(-3 * time.Hour)}
	from, _ := r.discoveryFrom(now)
	if from.Before(now.Add(-time.Hour)) {
		t.Fatalf("from = %s, earlier than the window", from)
	}
}

// The facet pass profiled fourteen days every 15 minutes, then every six
// hours. Only the first pass profiles the evidence window now; every
// later one reads what arrived since the previous, however long ago the
// first was, and never more than the evidence window.
func TestFacetPassReadsOnlyWhatArrivedAfterTheFirst(t *testing.T) {
	now := time.Now()
	evidence := 14 * 24 * time.Hour
	r := &Reconciler{}
	if from := r.facetFrom(now, evidence); !from.Equal(now.Add(-evidence)) {
		t.Fatalf("first pass from %s, want the whole evidence window", from)
	}
	r.lastFacetPass = now
	for _, later := range []time.Duration{15 * time.Minute, 6 * time.Hour, 3 * 24 * time.Hour} {
		if from := r.facetFrom(now.Add(later), evidence); !from.Equal(now.Add(-discoveryOverlap)) {
			t.Errorf("%s later: from %s, want since the previous pass", later, from)
		}
	}
	if from := r.facetFrom(now.Add(30*24*time.Hour), evidence); !from.Equal(now.Add(30*24*time.Hour - evidence)) {
		t.Errorf("a month later: from %s, want no more than the evidence window", from)
	}
}
