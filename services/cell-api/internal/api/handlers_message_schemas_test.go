// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package api

import (
	"testing"
	"time"
)

// A filter on a late step makes that step the row's time, while the message
// started before it: reading from the row's time lost its earlier steps.
func TestMessageStart(t *testing.T) {
	row := time.Now().Add(-time.Hour)
	if got := messageStart(row); !got.Equal(row.Add(-time.Hour)) {
		t.Errorf("reads from %v, want an hour before %v", got, row)
	}
	floor := time.Now().Add(-45 * 24 * time.Hour)
	for _, from := range []time.Time{{}, floor.AddDate(-1, 0, 0)} {
		if got := messageStart(from); got.Before(floor.Add(-time.Minute)) || got.After(floor.Add(time.Minute)) {
			t.Errorf("from %v reads from %v, want the longest window", from, got)
		}
	}
}
