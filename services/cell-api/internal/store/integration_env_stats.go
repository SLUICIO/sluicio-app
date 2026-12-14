// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"
)

type envStatEntry struct {
	at    time.Time
	ttl   time.Duration
	stats map[string]SliceStat
}

// envStatCache shares the list's per-environment numbers the way
// sliceStatCache shares its rows.
type envStatCache struct {
	mu      sync.Mutex
	entries map[string]envStatEntry
}

func (c *envStatCache) lookup(key string, now time.Time) (map[string]SliceStat, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || now.Sub(e.at) >= e.ttl {
		return nil, false
	}
	return maps.Clone(e.stats), true
}

func (c *envStatCache) store(key string, stats map[string]SliceStat, ttl time.Duration, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]envStatEntry{}
	}
	if len(c.entries) > 256 {
		for k, e := range c.entries {
			if now.Sub(e.at) >= e.ttl {
				delete(c.entries, k)
			}
		}
	}
	c.entries[key] = envStatEntry{at: now, ttl: ttl, stats: maps.Clone(stats)}
}

// SliceTraceStatsByEnvironmentShared is SliceTraceStatsByEnvironment for
// the integration list's per-environment chips, read like the rows beside
// them (SliceTraceStatsShared): the traffic from the rollups where they
// cover the window, the open errors from the error spans only when a
// clear-errors watermark falls inside it, and the answer shared by every
// reader of the window for sharedReadTTL of it.
//
// The chips used to read every span of the window on every refresh,
// grouped by environment: a list over 7 days read a week of spans every
// 10 seconds while the row beside each chip came from the rollups. Only
// Traces, ErrorTraces and OpenErrorTraces are set; the newest error is
// the row's, not the chip's.
func (s *Store) SliceTraceStatsByEnvironmentShared(ctx context.Context, slices []IntegrationSlice, q SliceQuery) (map[string]map[string]SliceStat, error) {
	now := time.Now()
	window := q.To.Sub(q.From).Round(time.Second)
	keyOf := func(sl IntegrationSlice) string { return "env|" + sliceStatKey(ctx, window, q, sl) }
	out := make(map[string]map[string]SliceStat, len(slices))
	var todo []IntegrationSlice
	for _, sl := range slices {
		if st, ok := s.envStats.lookup(keyOf(sl), now); ok {
			out[sl.Key] = st
			continue
		}
		todo = append(todo, sl)
	}
	if len(todo) == 0 {
		return out, nil
	}
	ttl := sharedReadTTL(window)
	keep := func(sl IntegrationSlice, st map[string]SliceStat) {
		if st == nil {
			st = map[string]SliceStat{}
		}
		s.envStats.store(keyOf(sl), st, ttl, now)
		out[sl.Key] = st
	}

	rolled, live, err := s.rolledStatsByEnvironment(ctx, todo, q.From, q.To)
	if err != nil {
		return nil, err
	}
	var errorSlices []IntegrationSlice
	for _, sl := range todo {
		byEnv, ok := rolled[sl.Key]
		if !ok {
			continue
		}
		if ackedWithin(sl.Services, q) {
			errorSlices = append(errorSlices, sl)
			continue
		}
		// No watermark inside the window: every error is open.
		for env, st := range byEnv {
			st.OpenErrorTraces = st.ErrorTraces
			byEnv[env] = st
		}
		keep(sl, byEnv)
	}
	if len(errorSlices) > 0 {
		eq := q
		eq.ErrorsOnly = true
		errs, err := s.SliceTraceStatsByEnvironment(ctx, errorSlices, eq)
		if err != nil {
			return nil, err
		}
		for _, sl := range errorSlices {
			byEnv := rolled[sl.Key]
			for env, e := range errs[sl.Key] {
				if st, ok := byEnv[env]; ok {
					st.OpenErrorTraces = e.OpenErrorTraces
					byEnv[env] = st
				}
			}
			keep(sl, byEnv)
		}
	}
	if len(live) > 0 {
		read, err := s.SliceTraceStatsByEnvironment(ctx, live, q)
		if err != nil {
			return nil, err
		}
		for _, sl := range live {
			keep(sl, read[sl.Key])
		}
	}
	return out, nil
}

// rolledStatsByEnvironment reads the traces and error traces of each slice
// whose rollups cover [from, to], per environment: the stored
// environment, aliased as the spans' environment is. A day or more reads
// the hourly rows and the current hour from the minute rows; a slice whose
// minute rows do not reach the current hour, or whose rollups do not cover
// the window, is returned in rest for the caller to read from spans.
func (s *Store) rolledStatsByEnvironment(ctx context.Context, slices []IntegrationSlice, from, to time.Time) (map[string]map[string]SliceStat, []IntegrationSlice, error) {
	out := map[string]map[string]SliceStat{}
	g, ok := grainFor(to.Sub(from))
	if !ok {
		return out, slices, nil
	}
	env := withEnvironmentAliases("Environment", CurrentEnvironmentConfig())
	var (
		rest  []IntegrationSlice
		inner []string
		args  []any
	)
	part := func(gr rollupGrain, key, def string, from, until time.Time) {
		inner = append(inner, fmt.Sprintf(`
		    SELECT toString(?) AS k, %[3]s AS env, Traces AS t, ErrorTraces AS e
		    FROM %[2]s FINAL
		    WHERE IntegrationId = ? AND Definition = ? AND %[1]s >= ? AND %[1]s < ?`, gr.column, gr.table, env))
		args = append(args, key, key, def, from, until)
	}
	for _, sl := range slices {
		def, start, liveFrom, ok := rollupWindow(g, sl, from, to)
		if !ok {
			rest = append(rest, sl)
			continue
		}
		if g == hourGrain {
			mcov, ok := coverageFor(minuteGrain.coverage, sl.Key)
			if !ok || mcov.Definition != def || mcov.From.After(liveFrom) || to.Sub(mcov.Until) > minuteRollupMaxLag {
				rest = append(rest, sl)
				continue
			}
			part(hourGrain, sl.Key, def, start, liveFrom)
			part(minuteGrain, sl.Key, def, liveFrom, mcov.Until)
		} else {
			part(g, sl.Key, def, start, liveFrom)
		}
		// Covered: a slice with no rows had no traffic in any environment.
		out[sl.Key] = map[string]SliceStat{}
	}
	if len(inner) == 0 {
		return out, rest, nil
	}
	rows, err := s.conn.Query(ctx, `
		SELECT k, env, toUInt64(uniqMerge(t)) AS traces, toUInt64(uniqMerge(e)) AS errors
		FROM (`+strings.Join(inner, "\n\t\t    UNION ALL")+`
		)
		GROUP BY k, env`, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("integration rollups by environment: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, e string
		var st SliceStat
		if err := rows.Scan(&key, &e, &st.Traces, &st.ErrorTraces); err != nil {
			return nil, nil, err
		}
		if out[key] == nil {
			out[key] = map[string]SliceStat{}
		}
		out[key][e] = st
	}
	return out, rest, rows.Err()
}
