// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
)

// SeriesStat is one integration's dashboard card numbers over a window:
// distinct traces per bucket for the sparkline, and the span duration p95.
type SeriesStat struct {
	Series  []int
	P95Ms   float64
	Samples uint64 // spans behind P95Ms; 0 means no span was timed
}

// seriesTTL is how long one read of a card's numbers answers every reader
// of the same integration, window and environment, for a window of an hour
// or less. Every open dashboard asked for every card's numbers every ten
// seconds; five people looking at the same cards now cost one read.
const seriesTTL = 15 * time.Second

// sharedReadTTL scales seriesTTL with the window: a week's sparkline has
// buckets seven hours wide and reads a week of spans, so re-reading it
// every 15 s showed nothing new at the cost of the whole cell. A 240th of
// the window, between 15 s and 10 minutes: an hour 15 s, a day 6 minutes,
// a week 10 minutes.
func sharedReadTTL(window time.Duration) time.Duration {
	return min(max(window/240, seriesTTL), 10*time.Minute)
}

type seriesEntry struct {
	at   time.Time
	ttl  time.Duration
	stat SeriesStat
}

type seriesCache struct {
	mu      sync.Mutex
	entries map[string]seriesEntry
}

func (c *seriesCache) lookup(key string, now time.Time) (SeriesStat, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || now.Sub(e.at) >= e.ttl {
		return SeriesStat{}, false
	}
	return SeriesStat{Series: append([]int(nil), e.stat.Series...), P95Ms: e.stat.P95Ms, Samples: e.stat.Samples}, true
}

func (c *seriesCache) store(key string, stat SeriesStat, ttl time.Duration, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]seriesEntry{}
	}
	// Keys follow integrations, windows and environments: drop the stale
	// ones as new ones arrive so the map does not keep every one ever read.
	if len(c.entries) > 256 {
		for k, e := range c.entries {
			if now.Sub(e.at) >= e.ttl {
				delete(c.entries, k)
			}
		}
	}
	c.entries[key] = seriesEntry{at: now, ttl: ttl, stat: stat}
}

// seriesBuckets lays buckets evenly over [from, to]: their width, and the
// start of the first, aligned to whole widths from the epoch the way
// toStartOfInterval aligns them.
func seriesBuckets(from, to time.Time, buckets int) (step, start int64) {
	total := int64(to.Sub(from).Seconds())
	step = total / int64(buckets)
	if step < 1 {
		step = 1
	}
	return step, from.Unix() - from.Unix()%step
}

// The p95 is a t-digest: quantile() samples at random, so the same card
// drew a different p95 on every refresh, by a factor of three on a skewed
// slice in the dev data.
//
// IntegrationSeries reads the sparkline and p95 of many integrations' slices
// in one query, one aggregation pass per slice, answering from the shared
// read where another reader asked within seriesTTL. A slice without services
// gets a zero series. The series has buckets entries; traffic past the last
// whole bucket counts in the last one. The shared answer is kept for
// sharedReadTTL of the window.
func (s *Store) IntegrationSeries(ctx context.Context, slices []IntegrationSlice, from, to time.Time, buckets int) (map[string]SeriesStat, error) {
	if buckets <= 0 {
		buckets = 24
	}
	out := make(map[string]SeriesStat, len(slices))
	now := time.Now()
	window := to.Sub(from).Round(time.Second)
	keyOf := func(sl IntegrationSlice) string {
		return fmt.Sprintf("%s|%s|%d|%s|%q|%s", imclickhouse.TableFilterKey(ctx), window, buckets, sl.Key, strings.Join(sl.Services, "\x00"), groupsKey(sl.Groups))
	}
	var todo []IntegrationSlice
	for _, sl := range slices {
		if len(sl.Services) == 0 {
			out[sl.Key] = SeriesStat{Series: make([]int, buckets)}
			continue
		}
		if st, ok := s.series.lookup(keyOf(sl), now); ok {
			out[sl.Key] = st
			continue
		}
		todo = append(todo, sl)
	}
	if len(todo) == 0 {
		return out, nil
	}
	ttl := sharedReadTTL(window)
	// A day or more comes from the hourly rollups where they cover it.
	rolled, todo, err := s.readRollups(ctx, todo, from, to, buckets)
	if err != nil {
		return nil, err
	}
	for _, sl := range slices {
		if st, ok := rolled[sl.Key]; ok {
			s.series.store(keyOf(sl), st.SeriesStat, ttl, now)
			out[sl.Key] = st.SeriesStat
		}
	}
	if len(todo) == 0 {
		return out, nil
	}

	step, start := seriesBuckets(from, to, buckets)
	// Whole buckets up to and past to, so traffic between the last full
	// bucket and to is read; everything past the last is folded into it.
	n := (to.Unix() + 1 - start + step - 1) / step
	if n < int64(buckets) {
		n = int64(buckets)
	}
	end := start + step*n
	branches := make([]string, 0, len(todo))
	var args []any
	for _, sl := range todo {
		in := strings.TrimSuffix(strings.Repeat("?,", len(sl.Services)), ",")
		sliceSQL, sliceArgs := checkSliceClause(sl.Groups, from, to)
		branches = append(branches, fmt.Sprintf(`
		SELECT toString(?) AS k,
		       quantileTDigest(0.95)(DurationNs) / 1e6 AS p95,
		       toUInt64(count()) AS samples,
		       uniqExactResample(%d, %d, %d)(TraceId, toUInt64(toUnixTimestamp(Timestamp))) AS series
		FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ? AND ServiceName IN (%s)%s`, start, end, step, in, sliceSQL))
		args = append(args, sl.Key, from, to)
		for _, n := range sl.Services {
			args = append(args, n)
		}
		args = append(args, sliceArgs...)
	}
	rows, err := s.conn.Query(ctx, strings.Join(branches, "\n\t\tUNION ALL"), args...)
	if err != nil {
		return nil, fmt.Errorf("integration series: %w", err)
	}
	defer rows.Close()
	read := map[string]SeriesStat{}
	for rows.Next() {
		var key string
		var p95 float64
		var samples uint64
		var counts []uint64
		if err := rows.Scan(&key, &p95, &samples, &counts); err != nil {
			return nil, err
		}
		series := make([]int, buckets)
		for i, n := range counts {
			if i >= buckets {
				i = buckets - 1
			}
			series[i] += int(n)
		}
		read[key] = SeriesStat{Series: series, P95Ms: safeFloat(p95), Samples: samples}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, sl := range todo {
		st, ok := read[sl.Key]
		if !ok {
			st = SeriesStat{Series: make([]int, buckets)}
		}
		s.series.store(keyOf(sl), st, ttl, now)
		out[sl.Key] = st
	}
	return out, nil
}

type sliceStatEntry struct {
	at   time.Time
	ttl  time.Duration
	stat SliceStat
}

// sliceStatCache shares the list's and dashboard's per-integration counts
// the way seriesCache shares their sparklines.
type sliceStatCache struct {
	mu      sync.Mutex
	entries map[string]sliceStatEntry
}

func (c *sliceStatCache) lookup(key string, now time.Time) (SliceStat, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || now.Sub(e.at) >= e.ttl {
		return SliceStat{}, false
	}
	return e.stat, true
}

func (c *sliceStatCache) store(key string, stat SliceStat, ttl time.Duration, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]sliceStatEntry{}
	}
	if len(c.entries) > 256 {
		for k, e := range c.entries {
			if now.Sub(e.at) >= e.ttl {
				delete(c.entries, k)
			}
		}
	}
	c.entries[key] = sliceStatEntry{at: now, ttl: ttl, stat: stat}
}

// SliceTraceStatsShared is SliceTraceStats for the integration list and the
// dashboard: each slice's answer is shared by every reader of the same
// window and environment for sharedReadTTL of the window, and only the
// slices without one are read. A service's clear-errors watermark is part
// of the key, so clearing errors shows on the next read rather than after
// the TTL. Readers that act on the numbers (alerts, export) use
// SliceTraceStats.
func (s *Store) SliceTraceStatsShared(ctx context.Context, slices []IntegrationSlice, q SliceQuery) (map[string]SliceStat, error) {
	now := time.Now()
	window := q.To.Sub(q.From).Round(time.Second)
	keyOf := func(sl IntegrationSlice) string { return sliceStatKey(ctx, window, q, sl) }
	out := make(map[string]SliceStat, len(slices))
	var todo []IntegrationSlice
	for _, sl := range slices {
		if st, ok := s.sliceStats.lookup(keyOf(sl), now); ok {
			out[sl.Key] = st
			continue
		}
		todo = append(todo, sl)
	}
	if len(todo) == 0 {
		return out, nil
	}
	ttl := sharedReadTTL(window)
	if q.ErrorsOnly {
		// Only the error side: it reads the error spans alone, and the
		// rollups hold nothing it needs.
		read, err := s.SliceTraceStats(ctx, todo, q)
		if err != nil {
			return nil, err
		}
		for _, sl := range todo {
			st := read[sl.Key]
			s.sliceStats.store(keyOf(sl), st, ttl, now)
			out[sl.Key] = st
		}
		return out, nil
	}
	// The traffic comes from the rollups where they cover the window, and
	// only the error side (open errors, the newest one) is read from
	// spans, which reads the error traces alone.
	rolled, live, err := s.readRollups(ctx, todo, q.From, q.To, 24)
	if err != nil {
		return nil, err
	}
	if len(rolled) > 0 {
		// The error side: from the minute rollups' newest error when no
		// acknowledgement falls inside the window (open errors are then
		// all errors), else from the error spans.
		var errorSlices []IntegrationSlice
		for _, sl := range todo {
			r, ok := rolled[sl.Key]
			if !ok {
				continue
			}
			if r.Errors && !ackedWithin(sl.Services, q) {
				st := SliceStat{Traces: r.Traces, ErrorTraces: r.ErrorTraces, OpenErrorTraces: r.ErrorTraces}
				if r.ErrorTraces > 0 {
					st.LastErrorAt, st.LastErrorService, st.SampleTraceID = r.LastErrorAt, r.LastErrorService, r.LastErrorTrace
				}
				s.sliceStats.store(keyOf(sl), st, ttl, now)
				out[sl.Key] = st
				continue
			}
			errorSlices = append(errorSlices, sl)
		}
		if len(errorSlices) > 0 {
			eq := q
			eq.ErrorsOnly = true
			errs, err := s.SliceTraceStats(ctx, errorSlices, eq)
			if err != nil {
				return nil, err
			}
			for _, sl := range errorSlices {
				st := errs[sl.Key]
				st.Traces, st.ErrorTraces = rolled[sl.Key].Traces, rolled[sl.Key].ErrorTraces
				s.sliceStats.store(keyOf(sl), st, ttl, now)
				out[sl.Key] = st
			}
		}
		todo = live
	}
	if len(todo) == 0 {
		return out, nil
	}
	read, err := s.SliceTraceStats(ctx, todo, q)
	if err != nil {
		return nil, err
	}
	for _, sl := range todo {
		st := read[sl.Key]
		s.sliceStats.store(keyOf(sl), st, ttl, now)
		out[sl.Key] = st
	}
	return out, nil
}

// sliceStatKey is what a shared slice read is shared by: the request's
// organization and environment, the window's length, the slice and the
// clear-errors watermarks of its members, so clearing errors shows on the
// next read rather than after the TTL.
func sliceStatKey(ctx context.Context, window time.Duration, q SliceQuery, sl IntegrationSlice) string {
	var acks strings.Builder
	for _, n := range sl.Services {
		if w, ok := q.AckedUntil[n]; ok {
			fmt.Fprintf(&acks, "%s=%d,", n, w.UnixNano())
		}
	}
	return fmt.Sprintf("%s|%s|%t|%s|%q|%s|%s", imclickhouse.TableFilterKey(ctx), window, q.ErrorsOnly, sl.Key,
		strings.Join(sl.Services, "\x00"), groupsKey(sl.Groups), acks.String())
}

// ackedWithin reports whether a member's "clear errors" watermark falls
// inside the query's window, the case where open errors are fewer than
// errors (see openErrorCondition).
func ackedWithin(services []string, q SliceQuery) bool {
	for _, n := range services {
		if w, ok := q.AckedUntil[n]; ok && w.After(q.From) {
			return true
		}
	}
	return false
}

// DistinctTraceCountsGatedShared is DistinctTraceCountsGated for the
// integration list, the dashboard and the integration's page, shared like
// SliceTraceStatsShared, which gives the same pages an ungated
// integration's numbers: every reader of the same window, environment,
// members, start spans and conditions gets one answer for sharedReadTTL
// of the window.
//
// A gated integration's count cannot come from the rollups, which count
// every trace through the members whether or not it began with a start
// span, so each read scans the window's spans and groups them by trace.
// Read once a row on every 10-second refresh, a list over 7 days kept
// ClickHouse reading gigabytes per gated integration per refresh, and
// the integration's page did the same on its own refresh.
func (s *Store) DistinctTraceCountsGatedShared(ctx context.Context, serviceNames, startSpans []string, from, to time.Time, attrGroups [][]LogAttrFilter) (total, errored uint64, err error) {
	now := time.Now()
	window := to.Sub(from).Round(time.Second)
	key := fmt.Sprintf("gated|%s|%s|%q|%q|%s", imclickhouse.TableFilterKey(ctx), window,
		strings.Join(serviceNames, "\x00"), strings.Join(startSpans, "\x00"), groupsKey(attrGroups))
	if st, ok := s.sliceStats.lookup(key, now); ok {
		return st.Traces, st.ErrorTraces, nil
	}
	total, errored, err = s.DistinctTraceCountsGated(ctx, serviceNames, startSpans, from, to, attrGroups)
	if err != nil {
		return 0, 0, err
	}
	s.sliceStats.store(key, SliceStat{Traces: total, ErrorTraces: errored}, sharedReadTTL(window), now)
	return total, errored, nil
}
