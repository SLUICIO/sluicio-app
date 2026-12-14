// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package servicetypes

import (
	"slices"
	"testing"
)

// Worker fires on ABSENT I/O, so a facet pass over a quarter hour may
// store it for a service that does its I/O at night. Read back, the
// stored Worker gives way to any stored I/O facet.
func TestWorkerGivesWayToStoredIO(t *testing.T) {
	r := NewRegistry()
	bySlug := map[string]ServiceFacet{}
	for _, f := range r.All() {
		bySlug[f.Slug] = f
	}
	worker, ok := bySlug["worker"]
	if !ok || !worker.WholeWindow {
		t.Fatal("no whole-window worker facet in the registry")
	}
	var io []string
	for _, f := range r.All() {
		if f.IsIO() {
			io = append(io, f.Slug)
			if f.WholeWindow {
				t.Errorf("%s is both I/O and whole-window", f.Slug)
			}
		}
	}
	if len(io) < 10 {
		t.Fatalf("only %d I/O facets recognised: %v", len(io), io)
	}
	slugs := func(fs []ServiceFacet) []string {
		out := []string{}
		for _, f := range fs {
			out = append(out, f.Slug)
		}
		return out
	}
	core := bySlug["core"]
	if got := slugs(WithoutContradicted([]ServiceFacet{core, worker})); !slices.Equal(got, []string{"core", "worker"}) {
		t.Errorf("no I/O stored: %v, want the worker kept", got)
	}
	for _, s := range io {
		if got := slugs(WithoutContradicted([]ServiceFacet{worker, core, bySlug[s]})); !slices.Equal(got, []string{"core", s}) {
			t.Errorf("with %s stored: %v, want the worker dropped", s, got)
		}
	}
}
