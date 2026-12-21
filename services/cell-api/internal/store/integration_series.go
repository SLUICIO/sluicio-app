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
	Failed  []int      // distinct failed traces per bucket; nil unless Grid.Failed
	Grid    SeriesGrid // where Series' buckets fall in time
	P95Ms   float64
	Samples uint64 // spans behind P95Ms; 0 means no span was timed
}

// SeriesGrid is where a sparkline's buckets fall: N of them, Step wide,
// from Start. Start is a whole number of Steps from the epoch, so a bucket
// reads as a round time (10:05, not 10:02:30) when the dashboard names the
// one under the pointer. The first and last bucket are cut by the window
// and hold only its part of them; the last is the one still filling.
type SeriesGrid struct {
	Start time.Time
	Step  time.Duration
	N     int
	// Failed asks for the failed traces of each bucket too. The dashboard
	// draws no failures per bucket and does not pay for merging them.
	Failed bool
}

// SparklineGrid is the grid of a window's sparkline. A minute up to half an
// hour and five minutes below a day, as the spans and the minute rollups
// allow; from a day on the hourly rollups answer, so whole hours, and
// coarser for a week or a month so the line stays readable.
func SparklineGrid(from, to time.Time) SeriesGrid {
	step := time.Minute
	switch w := to.Sub(from); {
	case w <= 30*time.Minute:
	case w < 24*time.Hour:
		step = 5 * time.Minute
	case w < 72*time.Hour:
		step = time.Hour
	default:
		step = 6 * time.Hour
	}
	return gridOf(from, to, step)
}

// gridOf lays buckets of step over [from, to].
func gridOf(from, to time.Time, step time.Duration) SeriesGrid {
	start := from.UTC().Truncate(step)
	last := to.UTC().Add(-time.Nanosecond).Truncate(step)
	n := int(last.Sub(start)/step) + 1
	if n < 1 {
		n = 1
	}
	return SeriesGrid{Start: start, Step: step, N: n}
}

// TrafficGrid is the grid of an integration's traffic graph, which is wide
// and has room for finer buckets than a card's line: some 25 to 75 of them
// up to a month. As for the sparkline, every step is a whole number of the
// units its window is rolled up in.
func TrafficGrid(from, to time.Time) SeriesGrid {
	step := time.Minute
	switch w := to.Sub(from); {
	case w <= time.Hour:
	case w <= 6*time.Hour:
		step = 5 * time.Minute
	case w < 24*time.Hour:
		step = 15 * time.Minute
	case w <= 72*time.Hour:
		step = time.Hour
	case w <= 8*24*time.Hour:
		step = 3 * time.Hour
	case w <= 15*24*time.Hour:
		step = 6 * time.Hour
	default:
		step = 12 * time.Hour
	}
	g := gridOf(from, to, step)
	g.Failed = true
	return g
}

// index is the bucket t falls in, the first or last for a t outside.
func (g SeriesGrid) index(t time.Time) int {
	i := int(t.Sub(g.Start) / g.Step)
	return min(max(i, 0), g.N-1)
}

// Zero is an empty series on the grid: no traffic, drawn as a flat line.
func (g SeriesGrid) Zero() SeriesStat {
	st := SeriesStat{Series: make([]int, g.N), Grid: g}
	if g.Failed {
		st.Failed = make([]int, g.N)
	}
	return st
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
	st := e.stat
	st.Series = append([]int(nil), e.stat.Series...)
	st.Failed = append([]int(nil), e.stat.Failed...)
	return st, true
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

// The p95 is a t-digest: quantile() samples at random, so the same card
// drew a different p95 on every refresh, by a factor of three on a skewed
// slice in the dev data.
//
// IntegrationSeries reads the sparkline and p95 of many integrations' slices
// in one query, one aggregation pass per slice, answering from the shared
// read where another reader asked within seriesTTL. A slice without services
// gets a zero series. The series lies on SparklineGrid(from, to). The shared
// answer is kept for sharedReadTTL of the window, and for one grid: when the
// window moves into the next bucket every card is read again, so the cards
// of one dashboard share their buckets.
func (s *Store) IntegrationSeries(ctx context.Context, slices []IntegrationSlice, from, to time.Time) (map[string]SeriesStat, error) {
	grid := SparklineGrid(from, to)
	out := make(map[string]SeriesStat, len(slices))
	now := time.Now()
	window := to.Sub(from).Round(time.Second)
	keyOf := keysOnce(func(sl IntegrationSlice) string {
		return fmt.Sprintf("%d|%s|%s|%d|%d|%s|%q|%s", lateRecounts.of(sl.Services, now), imclickhouse.TableFilterKey(ctx), sharedWindowKey(from, to, now), grid.Start.Unix(), grid.N, sl.Key, strings.Join(sl.Services, "\x00"), groupsKey(sl.Groups))
	})
	var todo []IntegrationSlice
	for _, sl := range slices {
		if len(sl.Services) == 0 {
			out[sl.Key] = grid.Zero()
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
	// Half an hour or more comes from the rollups where they cover it.
	rolled, todo, err := s.readRollups(ctx, todo, from, to, grid)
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

	start, step := grid.Start.Unix(), int64(grid.Step/time.Second)
	end := start + step*int64(grid.N)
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
		st := grid.Zero()
		for i, n := range counts {
			st.Series[min(i, grid.N-1)] += int(n)
		}
		st.P95Ms, st.Samples = safeFloat(p95), samples
		read[key] = st
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, sl := range todo {
		st, ok := read[sl.Key]
		if !ok {
			st = grid.Zero()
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
	keyOf := keysOnce(func(sl IntegrationSlice) string { return sliceStatKey(ctx, now, q, sl) })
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
	// On the sparkline's grid, so the dashboard's two reads share one rollup read.
	rolled, live, err := s.readRollups(ctx, todo, q.From, q.To, SparklineGrid(q.From, q.To))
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
// organization and environment, the window, the slice and the
// clear-errors watermarks of its members, so clearing errors shows on the
// next read rather than after the TTL.
func sliceStatKey(ctx context.Context, now time.Time, q SliceQuery, sl IntegrationSlice) string {
	var acks strings.Builder
	for _, n := range sl.Services {
		if w, ok := q.AckedUntil[n]; ok {
			fmt.Fprintf(&acks, "%s=%d,", n, w.UnixNano())
		}
	}
	return fmt.Sprintf("%d|%s|%s|%t|%s|%q|%s|%s", lateRecounts.of(sl.Services, now), imclickhouse.TableFilterKey(ctx), sharedWindowKey(q.From, q.To, now), q.ErrorsOnly, sl.Key,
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

// DistinctTraceCountsGatedShared is MessageCounts for the integration
// list, the dashboard and the integration's page, shared like
// SliceTraceStatsShared, which gives the same pages an ungated
// integration's numbers: every reader of the same window, environment,
// members, start spans and conditions gets one answer for sharedReadTTL
// of the window.
func (s *Store) DistinctTraceCountsGatedShared(ctx context.Context, sl IntegrationSlice, startSpans []string, from, to time.Time) (total, errored uint64, err error) {
	now := time.Now()
	window := to.Sub(from).Round(time.Second)
	key := fmt.Sprintf("gated|%d|%s|%s|%s|%q|%q|%s", lateRecounts.of(sl.Services, now), imclickhouse.TableFilterKey(ctx), sharedWindowKey(from, to, now),
		sl.Key, strings.Join(sl.Services, "\x00"), strings.Join(startSpans, "\x00"), groupsKey(sl.Groups))
	if st, ok := s.sliceStats.lookup(key, now); ok {
		return st.Traces, st.ErrorTraces, nil
	}
	total, errored, err = s.MessageCounts(ctx, sl, startSpans, from, to)
	if err != nil {
		return 0, 0, err
	}
	s.sliceStats.store(key, SliceStat{Traces: total, ErrorTraces: errored}, sharedReadTTL(window), now)
	return total, errored, nil
}

// MessageCounts returns a slice's messages over [from, to] and how many of
// them failed. With start spans (the gate of its trace-completion rules)
// those are its traces with spans of the slice that a start span makes
// messages (StartSpanBefore, DistinctTraceCountsGated), without every trace
// of the slice (DistinctTraceCounts). From the rollups where they cover the
// window, as the cards read an ungated integration's numbers, and from
// spans where they do not. A check reads MessageCountsExact.
//
// The gated count read the window's spans and grouped them by trace on
// every read: on a cell at a million spans a day 6.8 GiB and 12-15 s a
// week, for each gated integration on the dashboard, its page and its
// graph. From the rollups it is one integration's hourly rows.
func (s *Store) MessageCounts(ctx context.Context, sl IntegrationSlice, startSpans []string, from, to time.Time) (total, errored uint64, err error) {
	if len(sl.Services) == 0 {
		return 0, 0, nil
	}
	if g, ok := grainFor(to.Sub(from)); ok {
		if inner, args, ok := messageParts(g, sl, startSpans, from, to); ok {
			if err := s.conn.QueryRow(ctx, `
				SELECT toUInt64(uniqMerge(t)), toUInt64(uniqMerge(e))
				FROM (`+strings.Join(inner, "\n\t\t    UNION ALL")+`
				)`, args...).Scan(&total, &errored); err != nil {
				return 0, 0, fmt.Errorf("rolled message counts: %w", err)
			}
			return total, errored, nil
		}
	}
	return s.DistinctTraceCountsGated(ctx, sl.Services, startSpans, from, to, sl.Groups)
}

// MessageCountsExact is MessageCounts for a check that compares the count
// with a threshold (a low-traffic check): over exactly [from, to). The cards
// may start a window at its hour and leave the minutes a slow tick has not
// rolled, which moves a number on a screen a little; a check asking for
// "fewer than X" would err toward not firing by the same amount. So the
// units the rollups cover inside the window are read from them
// (exactMessagePlan) and the head and tail they leave from spans, through
// the same message rule (liveMessagePart).
//
// The covered middle is merged with uniq, which is exact to 65536 traces in
// the window and within a few percent past that, as the cards and the
// ungated sparkline read it; reading it exactly would mean every span of
// the window again, which is what the rollups are there to spare.
func (s *Store) MessageCountsExact(ctx context.Context, sl IntegrationSlice, startSpans []string, from, to time.Time) (total, errored uint64, err error) {
	if len(sl.Services) == 0 || !to.After(from) {
		return 0, 0, nil
	}
	def := GatedRollupDefinition(sl.Services, withoutEnvironment(sl.Groups), startSpans)
	hours, _ := coverageFor(hourGrain.coverage, sl.Key)
	minutes, _ := coverageFor(minuteGrain.coverage, sl.Key)
	parts, gaps := exactMessagePlan(def, hours, minutes, from, to)
	if len(parts) == 0 {
		return s.DistinctTraceCountsGated(ctx, sl.Services, startSpans, from, to, sl.Groups)
	}
	cols := "Traces AS t, ErrorTraces AS e"
	if len(startSpans) > 0 {
		cols = "GatedTraces AS t, GatedErrorTraces AS e"
	}
	var inner []string
	var args []any
	for _, p := range parts {
		inner = append(inner, fmt.Sprintf(`
		    SELECT toString(?) AS k, toStartOfHour(%[1]s) AS h, %[3]s, Durations AS d, Spans AS n
		    FROM %[2]s FINAL
		    WHERE IntegrationId = ? AND Definition = ? AND %[1]s >= ? AND %[1]s < ?`, p.grain.column, p.grain.table, cols))
		args = append(args, sl.Key, sl.Key, p.def, p.from, p.until)
	}
	for _, g := range gaps {
		q, a := liveMessagePart(sl, startSpans, g.From, g.To, false)
		inner = append(inner, q)
		args = append(args, a...)
	}
	if err := s.conn.QueryRow(ctx, `
		SELECT toUInt64(uniqMerge(t)), toUInt64(uniqMerge(e))
		FROM (`+strings.Join(inner, "\n\t\t    UNION ALL")+`
		)`, args...).Scan(&total, &errored); err != nil {
		return 0, 0, fmt.Errorf("exact message counts: %w", err)
	}
	return total, errored, nil
}

// exactPart is a range of whole units of one rollup table, read under the
// definition its rows were written for.
type exactPart struct {
	grain       rollupGrain
	def         string
	from, until time.Time
}

// exactMessagePlan splits [from, to) into the whole hours, then the whole
// minutes, that a slice's rollups cover under definition def, and the gaps
// they leave (a window's head older than the minute rollups' day, the part
// of a minute at either end, the minutes a slow tick has not rolled yet),
// which are read from spans.
func exactMessagePlan(def string, hours, minutes RollupCoverage, from, to time.Time) (parts []exactPart, gaps []timeRange) {
	from, to = from.UTC(), to.UTC()
	rest := []timeRange{{from, to}}
	if start, end, ok := wholeUnits(def, hours, time.Hour, from, to); ok {
		parts = append(parts, exactPart{hourGrain, hours.Definition, start, end})
		rest = []timeRange{{from, start}, {end, to}}
	}
	for _, r := range rest {
		if !r.To.After(r.From) {
			continue
		}
		start, end, ok := wholeUnits(def, minutes, time.Minute, r.From, r.To)
		if !ok {
			gaps = append(gaps, r)
			continue
		}
		parts = append(parts, exactPart{minuteGrain, minutes.Definition, start, end})
		if start.After(r.From) {
			gaps = append(gaps, timeRange{r.From, start})
		}
		if r.To.After(end) {
			gaps = append(gaps, timeRange{end, r.To})
		}
	}
	return parts, gaps
}

// wholeUnits returns the whole units of size unit inside [from, to) that a
// coverage of definition def holds, if any.
func wholeUnits(def string, cov RollupCoverage, unit time.Duration, from, to time.Time) (start, end time.Time, ok bool) {
	if !holdsSlice(cov.Definition, def) {
		return time.Time{}, time.Time{}, false
	}
	if cov.From.After(from) {
		from = cov.From
	}
	if cov.Until.Before(to) {
		to = cov.Until
	}
	start, end = from.Truncate(unit), to.Truncate(unit)
	if start.Before(from) {
		start = start.Add(unit)
	}
	return start, end, end.After(start)
}
