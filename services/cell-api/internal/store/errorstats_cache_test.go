// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// One scan answers every reader of the same key until the TTL, and a
// new one is read after it: ten open tabs cost one scan, not ten.
func TestErrorStatsCacheSharesOneScanPerTTL(t *testing.T) {
	var c errorStatsCache
	clock := &fakeClock{now: time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)}
	var reads atomic.Int32
	read := func() ([]ServiceErrorStat, error) {
		reads.Add(1)
		return []ServiceErrorStat{{ServiceName: "orders", ErrorTraces: 3}}, nil
	}
	for i := 0; i < 10; i++ {
		got, err := c.get("k", clock.Now, read)
		if err != nil || len(got) != 1 || got[0].ErrorTraces != 3 {
			t.Fatalf("get = %v, %v", got, err)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("reads within the TTL = %d, want 1", n)
	}
	clock.Add(openErrorStatsTTL)
	if _, err := c.get("k", clock.Now, read); err != nil {
		t.Fatal(err)
	}
	if n := reads.Load(); n != 2 {
		t.Fatalf("reads after the TTL = %d, want 2", n)
	}
}

// Readers asking at the same moment wait for the one scan in flight
// rather than each starting their own.
func TestErrorStatsCacheCoalescesConcurrentReaders(t *testing.T) {
	var c errorStatsCache
	clock := &fakeClock{now: time.Now()}
	var reads atomic.Int32
	release := make(chan struct{})
	read := func() ([]ServiceErrorStat, error) {
		reads.Add(1)
		<-release
		return []ServiceErrorStat{{ServiceName: "orders"}}, nil
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.get("k", clock.Now, read); err != nil {
				t.Error(err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := reads.Load(); n != 1 {
		t.Fatalf("concurrent reads = %d, want 1", n)
	}
}

// Keys never share an answer: one organization's or environment's
// errors are not handed to another.
func TestErrorStatsCacheKeepsKeysApart(t *testing.T) {
	var c errorStatsCache
	clock := &fakeClock{now: time.Now()}
	a, _ := c.get("org-a", clock.Now, func() ([]ServiceErrorStat, error) {
		return []ServiceErrorStat{{ServiceName: "a"}}, nil
	})
	b, _ := c.get("org-b", clock.Now, func() ([]ServiceErrorStat, error) {
		return []ServiceErrorStat{{ServiceName: "b"}}, nil
	})
	if a[0].ServiceName != "a" || b[0].ServiceName != "b" {
		t.Fatalf("answers crossed keys: %v %v", a, b)
	}
}

// A failed scan is not kept: the next reader tries again rather than
// seeing "no errors" until the TTL runs out.
func TestErrorStatsCacheDoesNotKeepFailures(t *testing.T) {
	var c errorStatsCache
	clock := &fakeClock{now: time.Now()}
	if _, err := c.get("k", clock.Now, func() ([]ServiceErrorStat, error) {
		return nil, errors.New("clickhouse down")
	}); err == nil {
		t.Fatal("want the read's error")
	}
	got, err := c.get("k", clock.Now, func() ([]ServiceErrorStat, error) {
		return []ServiceErrorStat{{ServiceName: "orders"}}, nil
	})
	if err != nil || len(got) != 1 {
		t.Fatalf("after a failure: %v, %v", got, err)
	}
}

// A caller changing the slice it got does not change what the next
// reader is given.
func TestErrorStatsCacheHandsOutCopies(t *testing.T) {
	var c errorStatsCache
	clock := &fakeClock{now: time.Now()}
	read := func() ([]ServiceErrorStat, error) {
		return []ServiceErrorStat{{ServiceName: "orders", ErrorTraces: 1}}, nil
	}
	first, _ := c.get("k", clock.Now, read)
	first[0].ErrorTraces = 99
	second, _ := c.get("k", clock.Now, read)
	if second[0].ErrorTraces != 1 {
		t.Fatalf("cached answer changed through a caller's slice: %d", second[0].ErrorTraces)
	}
}

// Entries of keys nobody asks for any more are dropped.
func TestErrorStatsCacheDropsStaleKeys(t *testing.T) {
	var c errorStatsCache
	clock := &fakeClock{now: time.Now()}
	read := func() ([]ServiceErrorStat, error) { return nil, nil }
	_, _ = c.get("old", clock.Now, read)
	clock.Add(openErrorStatsTTL)
	_, _ = c.get("new", clock.Now, read)
	if _, ok := c.entries["old"]; ok {
		t.Fatal("stale key kept")
	}
	if _, ok := c.entries["new"]; !ok {
		t.Fatal("new key missing")
	}
}

// The lookback splits at midnight UTC: whole days that are over are
// history, today is read fresh (and yesterday too for the first hour after
// midnight, for late spans), and the window starts at the midnight before
// the lookback rather than inside a day.
func TestErrorWindow(t *testing.T) {
	now := time.Date(2026, 12, 4, 17, 46, 7, 0, time.UTC)
	start, histEnd := errorWindow(now, 30*24*time.Hour)
	if want := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC); !start.Equal(want) {
		t.Errorf("start = %s, want %s", start, want)
	}
	if want := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC); !histEnd.Equal(want) {
		t.Errorf("histEnd = %s, want %s (yesterday is history in the afternoon)", histEnd, want)
	}
	// Just after midnight yesterday is still read fresh.
	_, histEnd = errorWindow(time.Date(2026, 12, 4, 0, 30, 0, 0, time.UTC), 30*24*time.Hour)
	if want := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC); !histEnd.Equal(want) {
		t.Errorf("at 00:30 histEnd = %s, want %s", histEnd, want)
	}
	// Too short for a whole past day: no history, all fresh.
	start, histEnd = errorWindow(now, 12*time.Hour)
	if !start.Equal(histEnd) {
		t.Errorf("a 12 h lookback has history: %s to %s", start, histEnd)
	}
}

// Two windows' stats add up per service, keeping the earliest first error
// and the latest last error with its sample.
func TestMergeErrorStats(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	hist := []ServiceErrorStat{
		{ServiceName: "orders", ErrorTraces: 4, FirstErrorAt: t0, LastErrorAt: t0.Add(time.Hour), SampleTraceID: "old"},
		{ServiceName: "billing", ErrorTraces: 1, FirstErrorAt: t0, LastErrorAt: t0, SampleTraceID: "b"},
	}
	fresh := []ServiceErrorStat{
		{ServiceName: "orders", ErrorTraces: 2, FirstErrorAt: t0.Add(72 * time.Hour), LastErrorAt: t0.Add(80 * time.Hour), SampleTraceID: "new"},
		{ServiceName: "stock", ErrorTraces: 7, FirstErrorAt: t0.Add(70 * time.Hour), LastErrorAt: t0.Add(71 * time.Hour), SampleTraceID: "s"},
	}
	got := map[string]ServiceErrorStat{}
	for _, st := range mergeErrorStats(hist, fresh) {
		got[st.ServiceName] = st
	}
	o := got["orders"]
	if len(got) != 3 || o.ErrorTraces != 6 || !o.FirstErrorAt.Equal(t0) || !o.LastErrorAt.Equal(t0.Add(80*time.Hour)) || o.SampleTraceID != "new" {
		t.Errorf("merged = %+v", got)
	}
	if got["billing"].ErrorTraces != 1 || got["stock"].ErrorTraces != 7 {
		t.Errorf("one-sided services: %+v", got)
	}
}

// The stored days are read once and reused while they are the days asked
// for; the next day asks for other days and reads again. A failure is not
// kept.
func TestErrorHistoryReadOncePerDay(t *testing.T) {
	var c errorHistoryCache
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	var reads atomic.Int32
	read := func() ([]ServiceErrorStat, error) {
		reads.Add(1)
		return []ServiceErrorStat{{ServiceName: "orders", ErrorTraces: 3}}, nil
	}
	from, to := errorWindow(now, 30*24*time.Hour)
	for i := 0; i < 5; i++ {
		got, err := c.get("k", from, to, now.Add(time.Duration(i)*time.Hour), read)
		if err != nil || len(got) != 1 {
			t.Fatalf("get = %v, %v", got, err)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("reads within a day = %d, want 1", n)
	}
	next := now.Add(24 * time.Hour)
	from2, to2 := errorWindow(next, 30*24*time.Hour)
	if _, err := c.get("k", from2, to2, next, read); err != nil {
		t.Fatal(err)
	}
	if n := reads.Load(); n != 2 {
		t.Fatalf("reads on the next day = %d, want 2", n)
	}
	if _, err := c.get("fail", from, to, now, func() ([]ServiceErrorStat, error) { return nil, errors.New("boom") }); err == nil {
		t.Fatal("a failed read answered")
	}
	if _, err := c.get("fail", from, to, now, read); err != nil {
		t.Fatal(err)
	}
	if n := reads.Load(); n != 3 {
		t.Fatalf("a failed read was kept: reads = %d, want 3", n)
	}
}

// The same predicate built for two requests is one cache key. Member is a
// pointer, and keying by %#v printed its address, so neither the shared
// read nor the stored days ever answered an integration with conditions.
func TestGroupsKeyIsByValue(t *testing.T) {
	build := func(v string) [][]LogAttrFilter {
		m := 0
		return [][]LogAttrFilter{{
			{Key: "service.name", Op: AttrOpEq, Value: "b2b-hub", Descendants: true, Member: &m},
			{Key: "http.route", Op: AttrOpEq, Value: v, Descendants: true, Member: &m},
		}}
	}
	if a, b := groupsKey(build("/orders")), groupsKey(build("/orders")); a != b {
		t.Errorf("one predicate, two keys:\n%s\n%s", a, b)
	}
	if groupsKey(build("/orders")) == groupsKey(build("/invoices")) {
		t.Error("two predicates share a key")
	}
	one, two := 0, 1
	if groupsKey([][]LogAttrFilter{{{Key: "k", Op: AttrOpEq, Value: "v", Member: &one}}}) ==
		groupsKey([][]LogAttrFilter{{{Key: "k", Op: AttrOpEq, Value: "v", Member: &two}}}) {
		t.Error("members 0 and 1 share a key")
	}
}
