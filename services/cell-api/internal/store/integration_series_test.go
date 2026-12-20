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

// A sparkline's buckets fall on round times, a minute or five apart below
// a day and whole hours from there, whole units of the rollup each window
// reads, so the dashboard can name the bucket under the pointer.
func TestSparklineGrid(t *testing.T) {
	to := time.Date(2026, 12, 4, 21, 7, 13, 0, time.UTC)
	for _, c := range []struct {
		window time.Duration
		step   time.Duration
		start  time.Time
		n      int
	}{
		{5 * time.Minute, time.Minute, time.Date(2026, 12, 4, 21, 2, 0, 0, time.UTC), 6},
		{15 * time.Minute, time.Minute, time.Date(2026, 12, 4, 20, 52, 0, 0, time.UTC), 16},
		{30 * time.Minute, time.Minute, time.Date(2026, 12, 4, 20, 37, 0, 0, time.UTC), 31},
		{time.Hour, 5 * time.Minute, time.Date(2026, 12, 4, 20, 5, 0, 0, time.UTC), 13},
		{12 * time.Hour, 5 * time.Minute, time.Date(2026, 12, 4, 9, 5, 0, 0, time.UTC), 145},
		{24 * time.Hour, time.Hour, time.Date(2026, 12, 3, 21, 0, 0, 0, time.UTC), 25},
		{48 * time.Hour, time.Hour, time.Date(2026, 12, 2, 21, 0, 0, 0, time.UTC), 49},
		{7 * 24 * time.Hour, 6 * time.Hour, time.Date(2026, 11, 27, 18, 0, 0, 0, time.UTC), 29},
		{30 * 24 * time.Hour, 6 * time.Hour, time.Date(2026, 11, 4, 18, 0, 0, 0, time.UTC), 121},
	} {
		g := SparklineGrid(to.Add(-c.window), to)
		if g.Step != c.step || !g.Start.Equal(c.start) || g.N != c.n {
			t.Errorf("%s: step %s from %s, %d buckets; want %s from %s, %d", c.window, g.Step, g.Start, g.N, c.step, c.start, c.n)
		}
		if g.Start.After(to.Add(-c.window)) || !g.Start.Add(time.Duration(g.N)*g.Step).After(to) {
			t.Errorf("%s: buckets %s + %d x %s do not cover the window", c.window, g.Start, g.N, g.Step)
		}
		if grain, ok := grainFor(c.window); ok && g.Step%grain.unit != 0 {
			t.Errorf("%s: step %s is not whole %s rollup units", c.window, g.Step, grain.unit)
		}
	}
	// A window ending on a bucket's start has no empty bucket after it.
	if g := SparklineGrid(to.Truncate(time.Hour).Add(-time.Hour), to.Truncate(time.Hour)); g.N != 12 {
		t.Errorf("a whole hour: %d buckets, want 12", g.N)
	}
	g := SparklineGrid(to.Add(-time.Hour), to)
	for _, c := range []struct {
		at   time.Time
		want int
	}{
		{g.Start.Add(-time.Minute), 0},
		{g.Start.Add(4 * time.Minute), 0},
		{g.Start.Add(5 * time.Minute), 1},
		{to, 12},
		{to.Add(time.Hour), 12},
	} {
		if got := g.index(c.at); got != c.want {
			t.Errorf("index(%s) = %d, want %d", c.at.Format("15:04"), got, c.want)
		}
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

// The traffic graph has finer buckets than a card's line, few enough to
// tell apart and whole units of the rollup its window is read from.
func TestTrafficGrid(t *testing.T) {
	to := time.Date(2026, 12, 4, 21, 7, 13, 0, time.UTC)
	for _, c := range []struct {
		window, step time.Duration
		n            int
	}{
		{5 * time.Minute, time.Minute, 6},
		{time.Hour, time.Minute, 61},
		{6 * time.Hour, 5 * time.Minute, 73},
		{12 * time.Hour, 15 * time.Minute, 49},
		{24 * time.Hour, time.Hour, 25},
		{72 * time.Hour, time.Hour, 73},
		{7 * 24 * time.Hour, 3 * time.Hour, 57},
		{14 * 24 * time.Hour, 6 * time.Hour, 57},
		{30 * 24 * time.Hour, 12 * time.Hour, 61},
	} {
		g := TrafficGrid(to.Add(-c.window), to)
		if g.Step != c.step || g.N != c.n || !g.Failed {
			t.Errorf("%s: %d buckets of %s (failed %v), want %d of %s", c.window, g.N, g.Step, g.Failed, c.n, c.step)
		}
		if grain, ok := grainFor(c.window); ok && g.Step%grain.unit != 0 {
			t.Errorf("%s: step %s is not whole %s rollup units", c.window, g.Step, grain.unit)
		}
		if z := g.Zero(); len(z.Series) != g.N || len(z.Failed) != g.N {
			t.Errorf("%s: an empty graph has %d and %d buckets, want %d", c.window, len(z.Series), len(z.Failed), g.N)
		}
	}
}
