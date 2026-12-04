// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"testing"
	"time"
)

// A card's numbers answer every reader until the TTL, as copies, and are
// read again after it.
func TestSeriesCache(t *testing.T) {
	var c seriesCache
	now := time.Date(2026, 12, 4, 21, 0, 0, 0, time.UTC)
	c.store("k", SeriesStat{Series: []int{1, 2}, P95Ms: 80, Samples: 9}, seriesTTL, now)
	got, ok := c.lookup("k", now.Add(seriesTTL-time.Second))
	if !ok || got.P95Ms != 80 || got.Samples != 9 || len(got.Series) != 2 {
		t.Fatalf("within the TTL: %+v, %v", got, ok)
	}
	got.Series[0] = 99
	if again, _ := c.lookup("k", now); again.Series[0] != 1 {
		t.Error("a reader's copy changed the shared answer")
	}
	if _, ok := c.lookup("k", now.Add(seriesTTL)); ok {
		t.Error("answered after the TTL")
	}
	if _, ok := c.lookup("other", now); ok {
		t.Error("answered another key")
	}
}

// Buckets split the window evenly and start on a whole width from the
// epoch, as toStartOfInterval does.
func TestSeriesBuckets(t *testing.T) {
	to := time.Date(2026, 12, 4, 21, 7, 13, 0, time.UTC)
	step, start := seriesBuckets(to.Add(-time.Hour), to, 24)
	if step != 150 || start%150 != 0 || start > to.Add(-time.Hour).Unix() || to.Add(-time.Hour).Unix()-start >= 150 {
		t.Errorf("1h: step %d, start %d", step, start)
	}
	if step, _ := seriesBuckets(to.Add(-10*time.Second), to, 24); step != 1 {
		t.Errorf("a window shorter than its buckets: step %d, want 1", step)
	}
}

// Long windows are kept longer, within bounds.
func TestSharedReadTTL(t *testing.T) {
	for _, c := range []struct {
		window, want time.Duration
	}{
		{5 * time.Minute, 15 * time.Second},
		{time.Hour, 15 * time.Second},
		{24 * time.Hour, 6 * time.Minute},
		{7 * 24 * time.Hour, 10 * time.Minute},
		{30 * 24 * time.Hour, 10 * time.Minute},
	} {
		if got := sharedReadTTL(c.window); got != c.want {
			t.Errorf("%s: %s, want %s", c.window, got, c.want)
		}
	}
}
