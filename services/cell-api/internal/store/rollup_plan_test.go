// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"testing"
	"time"
)

// Every instant of a window is read from exactly one row range, or from
// spans, and nothing outside it is.
func TestPlanRollups(t *testing.T) {
	t.Cleanup(func() { rollupCoverageMap.Store(nil); minuteCoverageMap.Store(nil) })
	now := time.Date(2026, 12, 20, 15, 5, 30, 0, time.UTC)
	at := func(day, hour, min int) time.Time { return time.Date(2026, 12, day, hour, min, 0, 0, time.UTC) }
	SetRollupCoverage(map[string]RollupCoverage{"i": {Definition: "d", From: at(1, 0, 0), Until: at(20, 14, 0)}})
	SetMinuteRollupCoverage(map[string]RollupCoverage{"i": {Definition: "d", From: at(19, 15, 5), Until: at(20, 15, 5)}})
	for _, c := range []struct {
		name       string
		from, to   time.Time
		start, end time.Time
		parts      int
		live       bool
	}{
		{"last hour", now.Add(-time.Hour), now, at(20, 14, 5), at(20, 15, 5), 1, false},
		{"last day, to the minute at both ends", now.Add(-24 * time.Hour), now, at(19, 15, 5), at(20, 15, 5), 3, false},
		{"last week, from the hour", now.Add(-7 * 24 * time.Hour), now, at(13, 15, 0), at(20, 15, 5), 2, false},
		{"a day that ended on the hour", at(17, 14, 0), at(18, 14, 0), at(17, 14, 0), at(18, 14, 0), 1, false},
		{"a day that ended within the last", at(19, 9, 0), at(20, 9, 20), at(19, 9, 0), at(20, 9, 20), 2, false},
		{"a day that ended before the minutes begin", at(17, 14, 0), at(18, 14, 20), at(17, 14, 0), at(18, 14, 0), 1, true},
	} {
		g, _ := grainFor(c.to.Sub(c.from))
		p, ok := planRollups(g, "i", "d", c.from, c.to)
		if !ok {
			t.Errorf("%s: not read from the rollups", c.name)
			continue
		}
		pos := c.start
		for _, part := range p.parts {
			if !part.from.Equal(pos) || !part.until.After(part.from) {
				t.Errorf("%s: part %s to %s, want from %s", c.name, part.from, part.until, pos)
			}
			pos = part.until
		}
		if !pos.Equal(c.end) || len(p.parts) != c.parts || !p.start.Equal(c.start) {
			t.Errorf("%s: %d parts from %s to %s, want %d from %s to %s", c.name, len(p.parts), p.start, pos, c.parts, c.start, c.end)
		}
		if (p.live != nil) != c.live || c.live && (!p.live.From.Equal(c.end) || !p.live.To.Equal(c.to)) {
			t.Errorf("%s: left to spans %+v", c.name, p.live)
		}
	}
	if _, ok := planRollups(hourGrain, "i", "other", now.Add(-24*time.Hour), now); ok {
		t.Error("another definition was read")
	}
}

// Two chosen days, and the last 24 hours, are three answers; two readers of
// the last 24 hours share one.
func TestSharedWindowKey(t *testing.T) {
	now := time.Date(2026, 12, 20, 15, 5, 30, 0, time.UTC)
	key := func(to time.Time) string { return sharedWindowKey(to.Add(-24*time.Hour), to, now) }
	if key(now) != key(now.Add(-10*time.Second)) {
		t.Error("two readers of the last day do not share")
	}
	if key(now) == key(now.Add(-48*time.Hour)) || key(now.Add(-48*time.Hour)) == key(now.Add(-72*time.Hour)) {
		t.Error("a chosen day shares another's answer")
	}
}
