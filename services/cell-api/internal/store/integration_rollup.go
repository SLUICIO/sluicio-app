// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// RollupMinWindow is the shortest window read from hourly rollups. Below a
// day the sparkline's buckets are narrower than an hour, and a live read of
// a few hours is cheap enough.
const RollupMinWindow = 24 * time.Hour

// RollupCoverage is what the rollup job has written for one integration:
// the definition the hours were built for, and the whole hours from From
// up to (not including) Until.
type RollupCoverage struct {
	Definition  string
	From, Until time.Time
}

// rollupCoverage is the job's latest coverage per integration id, nil until
// it has published one. Readers use rollups only for what is listed here.
var rollupCoverageMap atomic.Pointer[map[string]RollupCoverage]

// SetRollupCoverage publishes the rollup job's coverage to the readers.
func SetRollupCoverage(m map[string]RollupCoverage) {
	cp := make(map[string]RollupCoverage, len(m))
	for k, v := range m {
		cp[k] = v
	}
	rollupCoverageMap.Store(&cp)
}

func rollupCoverageFor(id string) (RollupCoverage, bool) {
	m := rollupCoverageMap.Load()
	if m == nil {
		return RollupCoverage{}, false
	}
	c, ok := (*m)[id]
	return c, ok
}

// RollupDefinition identifies what an integration's rollups were computed
// from: its members, its conditions and the cell's environment key, which
// decides the stored environment. Anything else that changed what its
// spans are would change one of these. A reader's slice with a different
// member list, as for a reader who may see only some members, has another
// definition and reads live, so a rollup never shows a hidden member.
func RollupDefinition(services []string, groups [][]LogAttrFilter) string {
	sorted := append([]string(nil), services...)
	sort.Strings(sorted)
	h := sha256.New()
	fmt.Fprintf(h, "%q|%s|%q", strings.Join(sorted, "\x00"), groupsKey(groups), CurrentEnvironmentConfig().Key)
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// withoutEnvironment drops the environment conditions a request adds to an
// integration's groups (WithEnvironment): rollups keep every environment
// apart, and the request's table filter picks the ones it reads. nil when a
// group held nothing else.
func withoutEnvironment(groups [][]LogAttrFilter) [][]LogAttrFilter {
	var out [][]LogAttrFilter
	for _, g := range groups {
		ng := make([]LogAttrFilter, 0, len(g))
		for _, f := range g {
			if f.Key != EnvironmentAttrKey {
				ng = append(ng, f)
			}
		}
		if len(ng) > 0 {
			out = append(out, ng)
		}
	}
	return out
}

// RollUpHours writes an integration's hourly rows for the whole hours in
// [from, to) under definition def, replacing what an earlier roll wrote for
// those hours. org is the organization the rows belong to; ctx must carry
// its table filter. One thread, like the other background reads, so the
// job never takes the cores from the pages.
func (s *Store) RollUpHours(ctx context.Context, org, integrationID, def string, services []string, groups [][]LogAttrFilter, from, to time.Time) error {
	if len(services) == 0 || !to.After(from) {
		return nil
	}
	in := strings.TrimSuffix(strings.Repeat("?,", len(services)), ",")
	sliceSQL, sliceArgs := checkSliceClause(groups, from, to)
	q := fmt.Sprintf(`
		INSERT INTO integration_hourly (OrganizationId, IntegrationId, Definition, Environment, Hour, Traces, ErrorTraces, Durations, Spans, BuiltAt)
		SELECT ?, ?, ?, %s AS env, toStartOfHour(Timestamp) AS hour,
		       uniqState(TraceId), uniqStateIf(TraceId, StatusCode = 'Error'),
		       quantileTDigestState(0.95)(DurationNs), toUInt64(count()), now64(3)
		FROM traces
		WHERE Timestamp >= ? AND Timestamp < ? AND ServiceName IN (%s)%s
		GROUP BY env, hour
		SETTINGS max_threads = 1`, environmentRawExprIn(SpansPrimaryMap), in, sliceSQL)
	args := []any{org, integrationID, def, from, to}
	for _, n := range services {
		args = append(args, n)
	}
	args = append(args, sliceArgs...)
	if err := s.conn.Exec(ctx, q, args...); err != nil {
		return fmt.Errorf("roll up %s: %w", integrationID, err)
	}
	return nil
}

// rollupStat is a slice's numbers over a window read from its rollups and
// a live read of the current hour.
type rollupStat struct {
	SeriesStat
	Traces, ErrorTraces uint64
}

// rollupWindow reports whether a slice may be read from its rollups over
// [from, to], and with which definition and hours: whole hours from the
// hour of from up to the current hour come from the rollups, the current
// hour is read live. The window starts at the hour, so a day's card shows
// up to an hour more than a live read would.
func rollupWindow(sl IntegrationSlice, from, to time.Time) (def string, start, liveFrom time.Time, ok bool) {
	if to.Sub(from) < RollupMinWindow || len(sl.Services) == 0 {
		return "", time.Time{}, time.Time{}, false
	}
	cov, ok := rollupCoverageFor(sl.Key)
	if !ok {
		return "", time.Time{}, time.Time{}, false
	}
	def = RollupDefinition(sl.Services, withoutEnvironment(sl.Groups))
	start, liveFrom = from.UTC().Truncate(time.Hour), to.UTC().Truncate(time.Hour)
	if def != cov.Definition || start.Before(cov.From) || liveFrom.After(cov.Until) {
		return "", time.Time{}, time.Time{}, false
	}
	return def, start, liveFrom, true
}

// readRollups reads the slices that rollupWindow allows, returning the
// numbers per slice key; the others are left to the caller's live read.
// The series has buckets buckets of a whole number of hours each, from the
// hour of from; a bucket sums its hours' distinct traces.
//
// Two plain reads, per hour and per slice. Not uniqMergeResample: on
// ClickHouse 24.8 merging stored uniq states with -Resample crashed the
// server (Illegal instruction).
func (s *Store) readRollups(ctx context.Context, slices []IntegrationSlice, from, to time.Time, buckets int) (map[string]rollupStat, []IntegrationSlice, error) {
	out := map[string]rollupStat{}
	var rest []IntegrationSlice
	var inner []string
	var args []any
	start := from.UTC().Truncate(time.Hour)
	// Whole hours per bucket; what runs past the last bucket (the current
	// hour, a window not divisible by the bucket count) is folded into it.
	stepHours := int64(to.Sub(start)/time.Hour) / int64(buckets)
	if stepHours < 1 {
		stepHours = 1
	}
	for _, sl := range slices {
		def, _, liveFrom, ok := rollupWindow(sl, from, to)
		if !ok {
			rest = append(rest, sl)
			continue
		}
		in := strings.TrimSuffix(strings.Repeat("?,", len(sl.Services)), ",")
		sliceSQL, sliceArgs := checkSliceClause(sl.Groups, liveFrom, to)
		inner = append(inner, fmt.Sprintf(`
		    SELECT toString(?) AS k, Hour AS h, Traces AS t, ErrorTraces AS e, Durations AS d, Spans AS n
		    FROM integration_hourly FINAL
		    WHERE IntegrationId = ? AND Definition = ? AND Hour >= ? AND Hour < ?
		    UNION ALL
		    SELECT toString(?) AS k, toStartOfHour(Timestamp) AS h, uniqState(TraceId) AS t,
		           uniqStateIf(TraceId, StatusCode = 'Error') AS e,
		           quantileTDigestState(0.95)(DurationNs) AS d, toUInt64(count()) AS n
		    FROM traces
		    WHERE Timestamp >= ? AND Timestamp <= ? AND ServiceName IN (%s)%s
		    GROUP BY h`, in, sliceSQL))
		args = append(args, sl.Key, sl.Key, def, start, liveFrom, sl.Key, liveFrom, to)
		for _, n := range sl.Services {
			args = append(args, n)
		}
		args = append(args, sliceArgs...)
		out[sl.Key] = rollupStat{SeriesStat: SeriesStat{Series: make([]int, buckets)}}
	}
	if len(inner) == 0 {
		return out, rest, nil
	}
	union := strings.Join(inner, "\n\t\t    UNION ALL")

	rows, err := s.conn.Query(ctx, `
		SELECT k, toUInt64(uniqMerge(t)) AS traces, toUInt64(uniqMerge(e)) AS errors,
		       quantileTDigestMerge(0.95)(d) / 1e6 AS p95, toUInt64(sum(n)) AS spans
		FROM (`+union+`
		)
		GROUP BY k`, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("integration rollups: %w", err)
	}
	for rows.Next() {
		var key string
		var traces, errors, spans uint64
		var p95 float64
		if err := rows.Scan(&key, &traces, &errors, &p95, &spans); err != nil {
			rows.Close()
			return nil, nil, err
		}
		st := out[key]
		st.Traces, st.ErrorTraces, st.P95Ms, st.Samples = traces, errors, safeFloat(p95), spans
		out[key] = st
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	rows, err = s.conn.Query(ctx, `
		SELECT k, h, toUInt64(uniqMerge(t)) AS traces
		FROM (`+union+`
		)
		GROUP BY k, h`, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("integration rollups by hour: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var hour time.Time
		var n uint64
		if err := rows.Scan(&key, &hour, &n); err != nil {
			return nil, nil, err
		}
		i := int(int64(hour.Sub(start)/time.Hour) / stepHours)
		if i < 0 {
			i = 0
		}
		if i >= buckets {
			i = buckets - 1
		}
		if st, ok := out[key]; ok {
			st.Series[i] += int(n)
		}
	}
	return out, rest, rows.Err()
}
