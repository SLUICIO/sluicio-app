// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package servicetypes

import "testing"

// Worker fires on ABSENT I/O. A partial facet pass sees a quarter hour,
// and a service that does its I/O at night would be stored as a worker
// for the whole retention. Only the full pass may decide it.
func TestWorkerIsDecidedOnlyOverTheWholeWindow(t *testing.T) {
	r := NewRegistry()
	found := false
	for _, f := range r.All() {
		if f.Slug == "worker" {
			found = true
			if !f.WholeWindow {
				t.Error("worker is decided by partial passes")
			}
		}
	}
	if !found {
		t.Fatal("no worker facet in the registry")
	}
}
