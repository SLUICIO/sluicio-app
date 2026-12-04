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
