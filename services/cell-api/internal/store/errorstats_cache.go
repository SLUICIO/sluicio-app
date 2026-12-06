// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
)

// openErrorStatsTTL is how long one scan for open errors answers every
// reader. The scan covers weeks of spans and reads every one of them,
// and every page that shows status asks for it on each refresh, so ten
// open tabs ran it ten times every ten seconds. A new error shows at
// most this much later; an acknowledgement is unaffected, because it is
// read from Postgres after the scan.
const openErrorStatsTTL = 15 * time.Second

type errorStatsEntry struct {
	mu    sync.Mutex
	at    time.Time
	stats []ServiceErrorStat
}

type errorStatsCache struct {
	mu      sync.Mutex
	entries map[string]*errorStatsEntry
}

// get answers from a scan younger than the TTL, or runs read once while
// the other askers for the same key wait for its answer. A failed read
// is not kept.
func (c *errorStatsCache) get(key string, now func() time.Time, read func() ([]ServiceErrorStat, error)) ([]ServiceErrorStat, error) {
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]*errorStatsEntry{}
	}
	e, ok := c.entries[key]
	if !ok {
		// Keys follow organizations, environments and integrations; drop
		// the stale ones so the map does not grow with every one ever asked.
		for k, old := range c.entries {
			if old.mu.TryLock() {
				stale := now().Sub(old.at) >= openErrorStatsTTL
				old.mu.Unlock()
				if stale {
					delete(c.entries, k)
				}
			}
		}
		e = &errorStatsEntry{}
		c.entries[key] = e
	}
	c.mu.Unlock()

	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.at.IsZero() && now().Sub(e.at) < openErrorStatsTTL {
		return append([]ServiceErrorStat(nil), e.stats...), nil
	}
	stats, err := read()
	if err != nil {
		return nil, err
	}
	e.stats, e.at = stats, now()
	return append([]ServiceErrorStat(nil), stats...), nil
}

// errorHistoryGrace is how long after midnight yesterday stays in the
// fresh part, for spans that arrive late.
//
// It used to stay there all day, so every read covered a day and a half on
// average; at 40M stored spans on a 2-CPU ClickHouse that fresh read was
// 114 CPU s an hour. Spans land within seconds or minutes of their
// timestamp, so an hour is plenty.
const errorHistoryGrace = time.Hour

// errorWindow splits an open-error lookback ending at now into whole days
// that are over (from start up to histEnd) and the rest (histEnd to now).
// The window starts at midnight UTC on its first day, so it is up to a day
// longer than the lookback: an unacknowledged error stays visible a few
// hours longer rather than shorter. Yesterday stays in the fresh part for
// errorHistoryGrace after midnight, so spans that arrive late are still
// counted. A lookback too short for history has none: histEnd equals
// start.
func errorWindow(now time.Time, lookback time.Duration) (start, histEnd time.Time) {
	day := func(t time.Time) time.Time { return t.UTC().Truncate(24 * time.Hour) }
	start = day(now.Add(-lookback))
	histEnd = day(now.Add(-errorHistoryGrace))
	if !histEnd.After(start) {
		histEnd = start
	}
	return start, histEnd
}

// mergeErrorStats combines the stats of two disjoint windows per service.
// Distinct error traces are added, so a trace with error spans on both
// sides of the boundary counts twice; that boundary is midnight two days
// ago, and the count is a badge, not a bill.
func mergeErrorStats(a, b []ServiceErrorStat) []ServiceErrorStat {
	by := make(map[string]ServiceErrorStat, len(a)+len(b))
	order := make([]string, 0, len(a)+len(b))
	for _, list := range [][]ServiceErrorStat{a, b} {
		for _, st := range list {
			cur, ok := by[st.ServiceName]
			if !ok {
				by[st.ServiceName] = st
				order = append(order, st.ServiceName)
				continue
			}
			cur.ErrorTraces += st.ErrorTraces
			if st.FirstErrorAt.Before(cur.FirstErrorAt) {
				cur.FirstErrorAt = st.FirstErrorAt
			}
			if st.LastErrorAt.After(cur.LastErrorAt) {
				cur.LastErrorAt, cur.SampleTraceID = st.LastErrorAt, st.SampleTraceID
			}
			by[st.ServiceName] = cur
		}
	}
	out := make([]ServiceErrorStat, 0, len(order))
	for _, n := range order {
		out = append(out, by[n])
	}
	return out
}

// errorHistoryCache keeps, per key, the open-error stats of the whole days
// before yesterday. They no longer change, so they are read once a day
// rather than on every refresh: the scan over thirty days was the largest
// single cost on a busy cell, and with this a read covers today (and
// yesterday for the first hour after midnight).
type errorHistoryCache struct {
	mu      sync.Mutex
	entries map[string]*errorHistoryEntry
}

type errorHistoryEntry struct {
	mu       sync.Mutex
	from, to time.Time
	stats    []ServiceErrorStat
	used     time.Time
}

// errorHistoryIdle is how long a key nobody asks for is kept.
const errorHistoryIdle = 48 * time.Hour

// get answers from the stored days when they are the ones asked for, and
// reads them once otherwise while other askers for the key wait. A failed
// read is not kept.
func (c *errorHistoryCache) get(key string, from, to, now time.Time, read func() ([]ServiceErrorStat, error)) ([]ServiceErrorStat, error) {
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]*errorHistoryEntry{}
	}
	e, ok := c.entries[key]
	if !ok {
		for k, old := range c.entries {
			if old.mu.TryLock() {
				idle := now.Sub(old.used) >= errorHistoryIdle
				old.mu.Unlock()
				if idle {
					delete(c.entries, k)
				}
			}
		}
		e = &errorHistoryEntry{}
		c.entries[key] = e
	}
	c.mu.Unlock()

	e.mu.Lock()
	defer e.mu.Unlock()
	e.used = now
	if e.stats != nil && e.from.Equal(from) && e.to.Equal(to) {
		return e.stats, nil
	}
	stats, err := read()
	if err != nil {
		return nil, err
	}
	if stats == nil {
		stats = []ServiceErrorStat{}
	}
	e.from, e.to, e.stats = from, to, stats
	return stats, nil
}

// ErrorDayStore keeps the open-error stats of finished days, per telemetry
// filter key, so they outlive a restart (cell-api's errordays.PG).
type ErrorDayStore interface {
	// LoadErrorDays returns the stored days in [from, to) that were read,
	// with their stats (a day read with no errors has none).
	LoadErrorDays(ctx context.Context, key string, from, to time.Time) (map[time.Time][]ServiceErrorStat, error)
	// SaveErrorDays records days as read, with their stats.
	SaveErrorDays(ctx context.Context, key string, days map[time.Time][]ServiceErrorStat) error
}

// SetErrorDays keeps the open-error history's finished days in ds.
func (s *Store) SetErrorDays(ds ErrorDayStore) { s.errorDays = ds }

// historyFromDays is the open-error history over the whole days [from, to)
// from the stored days, reading from ClickHouse only the days not stored
// yet (each run of them in one read) and storing them. A failure to load
// or save the stored days costs a read, never an answer.
func (s *Store) historyFromDays(ctx context.Context, key string, from, to time.Time, readDays func(from, to time.Time) (map[time.Time][]ServiceErrorStat, error)) ([]ServiceErrorStat, error) {
	stored, err := s.errorDays.LoadErrorDays(ctx, key, from, to)
	if err != nil {
		stored = nil
	}
	fresh := map[time.Time][]ServiceErrorStat{}
	var runFrom time.Time
	flush := func(until time.Time) error {
		if runFrom.IsZero() {
			return nil
		}
		days, err := readDays(runFrom, until)
		if err != nil {
			return err
		}
		for d := runFrom; d.Before(until); d = d.Add(24 * time.Hour) {
			fresh[d] = days[d]
		}
		runFrom = time.Time{}
		return nil
	}
	var out []ServiceErrorStat
	for d := from; d.Before(to); d = d.Add(24 * time.Hour) {
		if st, ok := stored[d]; ok {
			if err := flush(d); err != nil {
				return nil, err
			}
			out = mergeErrorStats(out, st)
			continue
		}
		if runFrom.IsZero() {
			runFrom = d
		}
	}
	if err := flush(to); err != nil {
		return nil, err
	}
	for _, st := range fresh {
		out = mergeErrorStats(out, st)
	}
	if len(fresh) > 0 {
		_ = s.errorDays.SaveErrorDays(ctx, key, fresh)
	}
	return out, nil
}

// recentErrorStats reads the open-error stats of the lookback ending now
// as stored whole days plus a fresh read of yesterday and today. With
// readDays and an ErrorDayStore the whole days come from the stored days,
// so a restart or a new day reads only the days not stored yet.
func (s *Store) recentErrorStats(ctx context.Context, key string, lookback time.Duration, read func(from, to time.Time) ([]ServiceErrorStat, error), readDays func(from, to time.Time) (map[time.Time][]ServiceErrorStat, error)) ([]ServiceErrorStat, error) {
	now := time.Now().UTC()
	start, histEnd := errorWindow(now, lookback)
	var hist []ServiceErrorStat
	if histEnd.After(start) {
		h, err := s.errorHistory.get(key, start, histEnd, now, func() ([]ServiceErrorStat, error) {
			if s.errorDays != nil && readDays != nil {
				return s.historyFromDays(ctx, key, start, histEnd, readDays)
			}
			// The read is inclusive at both ends; stop just short of the
			// fresh part so a span at midnight is counted once.
			return read(start, histEnd.Add(-time.Nanosecond))
		})
		if err != nil {
			return nil, err
		}
		hist = h
	}
	fresh, err := read(histEnd, now)
	if err != nil {
		return nil, err
	}
	return mergeErrorStats(hist, fresh), nil
}

// RecentErrorTraceStats is ErrorTraceStatsByService over the last
// lookback, shared for a few seconds by every reader with the same
// telemetry filter (organization and environments).
func (s *Store) RecentErrorTraceStats(ctx context.Context, lookback time.Duration) ([]ServiceErrorStat, error) {
	key := fmt.Sprintf("all|%s|%s", lookback, imclickhouse.TableFilterKey(ctx))
	return s.errorStats.get(key, time.Now, func() ([]ServiceErrorStat, error) {
		return s.recentErrorStats(ctx, key, lookback, func(from, to time.Time) ([]ServiceErrorStat, error) {
			return s.ErrorTraceStatsByService(ctx, from, to)
		}, func(from, to time.Time) (map[time.Time][]ServiceErrorStat, error) {
			return s.ErrorTraceStatsByServiceDays(ctx, from, to)
		})
	})
}

// groupsKey renders an integration's predicate by value for a cache key.
// Not with %#v: a filter's Member is a pointer, and %#v prints its address,
// so the same predicate built for two requests gave two keys and neither
// cache ever answered an integration with conditions.
func groupsKey(groups [][]LogAttrFilter) string {
	b, err := json.Marshal(groups)
	if err != nil {
		// Every field marshals; an error would mean a new field that does
		// not, and a key that never matches is slow but never wrong.
		return fmt.Sprintf("unkeyable-%p", &groups)
	}
	return string(b)
}

// RecentErrorTraceStatsScoped is ErrorTraceStatsScoped over the last
// lookback for one integration's slice, shared the same way by readers of
// the same slice.
//
// Where the slice's rollups cover the lookback, the newest error per
// member comes from them and only the gaps are read from spans; each
// service read that way has ErrorTraces 1 (whether, not how many), which
// is all the integration page's open errors use. The scan from spans over
// the month read up to 46 GiB on a 2-CPU ClickHouse at 120M stored spans,
// passed the 30 s limit, and so never filled the history cache and ran
// again on every view. Without rollups (a reader who may see only some
// members, or before the job's first run) it is the scan as before.
func (s *Store) RecentErrorTraceStatsScoped(ctx context.Context, sl IntegrationSlice, lookback time.Duration) ([]ServiceErrorStat, error) {
	if len(sl.Services) == 0 {
		return nil, nil
	}
	key := fmt.Sprintf("scoped|%s|%s|%s|%q|%s", lookback, imclickhouse.TableFilterKey(ctx), sl.Key, strings.Join(sl.Services, "\x00"), groupsKey(sl.Groups))
	return s.errorStats.get(key, time.Now, func() ([]ServiceErrorStat, error) {
		now := time.Now().UTC()
		start, _ := errorWindow(now, lookback)
		if stats, ok, err := s.rolledErrorStats(ctx, sl, start, now); ok || err != nil {
			return stats, err
		}
		// Only while the rollups do not cover the lookback, so its days are
		// not stored.
		return s.recentErrorStats(ctx, key, lookback, func(from, to time.Time) ([]ServiceErrorStat, error) {
			return s.ErrorTraceStatsScoped(ctx, sl.Services, from, to, sl.Groups)
		}, nil)
	})
}

// rolledErrorStats is the newest error per member of a slice over
// [from, to) from its rollups, with the parts they do not cover read from
// spans. ok is false when no rollup of the slice's definition covers any
// of it.
func (s *Store) rolledErrorStats(ctx context.Context, sl IntegrationSlice, from, to time.Time) ([]ServiceErrorStat, bool, error) {
	def, hours, minutes, gaps, ok := rolledRanges(sl, from, to)
	if !ok {
		return nil, false, nil
	}
	rolled, err := s.rolledServiceErrors(ctx, sl, def, hours, minutes)
	if err != nil {
		return nil, true, err
	}
	stats := make([]ServiceErrorStat, 0, len(rolled))
	for svc, at := range rolled {
		stats = append(stats, ServiceErrorStat{ServiceName: svc, ErrorTraces: 1, FirstErrorAt: at, LastErrorAt: at})
	}
	for _, g := range gaps {
		// Inclusive at both ends; stop short of the covered part. A gap
		// the budget cannot read is left out, as a failed read leaves out
		// every persisted error: after an upgrade the hours not yet rebuilt
		// are most of the month, and the page must not wait on them.
		gctx, cancel := context.WithTimeout(ctx, openErrorGapBudget)
		live, err := s.ErrorTraceStatsScoped(gctx, sl.Services, g.From, g.To.Add(-time.Nanosecond), sl.Groups)
		timedOut := gctx.Err() != nil && ctx.Err() == nil
		cancel()
		if err != nil {
			if timedOut {
				continue
			}
			return nil, true, err
		}
		stats = mergeErrorStats(stats, live)
	}
	return stats, true, nil
}

// openErrorGapBudget bounds the read from spans of a part of the lookback
// the rollups do not cover yet.
const openErrorGapBudget = 10 * time.Second
