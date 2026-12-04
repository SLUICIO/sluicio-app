// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package main

import (
	"testing"
	"time"
)

func TestFillReadsLikeTheFrontend(t *testing.T) {
	got := fill("/api/v1/integrations/{id}/flow?range={range}{env}", "abc", "1h", []string{"production", "test"})
	want := "/api/v1/integrations/abc/flow?range=1h&env=production&env=test"
	if got != want {
		t.Errorf("got %s", got)
	}
	if got := fill("/x?range={range}{env}", "", "24h", nil); got != "/x?range=24h" {
		t.Errorf("no environment reads them all: %s", got)
	}
}

func TestBatchesOfTen(t *testing.T) {
	ids := make([]string, 23)
	b := batches(ids, statsBatch)
	if len(b) != 3 || len(b[0]) != 10 || len(b[2]) != 3 {
		t.Errorf("batches %d: %d, %d", len(b), len(b[0]), len(b[len(b)-1]))
	}
	if len(batches(nil, 10)) != 0 {
		t.Error("no integrations, no batches")
	}
}

func TestSummary(t *testing.T) {
	r := newRecorder()
	for i := 1; i <= 100; i++ {
		r.add("a", time.Duration(i)*time.Millisecond, 200, nil)
	}
	r.add("a", 0, 504, nil)
	s := r.summary()
	if len(s) != 1 {
		t.Fatalf("%d endpoints", len(s))
	}
	a := s[0]
	if a.Count != 100 || a.Errors != 1 || a.Codes[504] != 1 || a.P50 != 50 || a.P95 != 95 || a.P99 != 99 || a.Max != 100 {
		t.Errorf("%+v", a)
	}
}

func TestParseMem(t *testing.T) {
	used, limit := parseMem("584.6MB / 3.221GB")
	if used < 557 || used > 558 || limit < 3071 || limit > 3072 {
		t.Errorf("%f of %f MiB", used, limit)
	}
	if u, l := parseMem(""); u != 0 || l != 0 {
		t.Error("no reading is zero")
	}
}

func TestOverlaps(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	bg := []interval{{Job: "facet pass", Start: t0.Add(10 * time.Second), End: t0.Add(20 * time.Second)}}
	timeline := []request{
		{Endpoint: "dashboard stats batch", Start: t0, Ms: 100},                              // before it
		{Endpoint: "dashboard stats batch", Start: t0.Add(9900 * time.Millisecond), Ms: 500}, // runs into it
		{Endpoint: "dashboard stats batch", Start: t0.Add(15 * time.Second), Ms: 900},        // inside it
		{Endpoint: "dashboard stats batch", Start: t0.Add(20 * time.Second), Ms: 120},        // after it
	}
	o := overlaps(timeline, bg)
	if len(o) != 1 {
		t.Fatalf("%d endpoints", len(o))
	}
	got := o[0]
	if got.Overlapped != 2 || got.Clear != 2 || got.OverlapP95 != 900 || got.ClearP95 != 120 || got.ByJobP50["facet pass"] != 500 {
		t.Errorf("%+v", got)
	}
}
