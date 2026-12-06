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
// day the sparkline's buckets are narrower than an hour, so those windows
// read the minute rollups instead.
const RollupMinWindow = 24 * time.Hour

// MinuteRollupMinWindow is the shortest window read from minute rollups.
// Shorter windows read few enough spans to stay live.
//
// The 1h card was the cost that grew with the data: at 34-40M stored spans
// on a 2-CPU ClickHouse the busiest integrations' cards read 360-530 MiB
// each, every refresh, and the dashboard and integration page were the
// first limits to break. From minute rollups an hour is sixty rows per
// integration and environment, whatever the traffic.
const MinuteRollupMinWindow = 30 * time.Minute

// MinuteRollupHistory is how far back the minute rollups are kept: every
// window below RollupMinWindow fits in it.
const MinuteRollupHistory = 24 * time.Hour

// minuteRollupMaxLag is how far behind the current minute a minute
// rollup's coverage may be and still be read; the minutes past it are read
// live with the current one. The job rolls every minute, so this covers a
// slow tick without sending every card back to spans.
const minuteRollupMaxLag = 5 * time.Minute

// RollupCoverage is what the rollup job has written for one integration:
// the definition the hours were built for, and the whole hours from From
// up to (not including) Until.
type RollupCoverage struct {
	Definition  string
	From, Until time.Time
	// CompleteFrom is the first unit whose rows carry every column (hours
	// rolled before the newest ones existed do not; see rollup.RowShape).
	CompleteFrom time.Time
}

// rollupCoverage is the job's latest coverage per integration id, nil until
// it has published one. Readers use rollups only for what is listed here.
var rollupCoverageMap, minuteCoverageMap atomic.Pointer[map[string]RollupCoverage]

// SetRollupCoverage publishes the rollup job's hourly coverage to the readers.
func SetRollupCoverage(m map[string]RollupCoverage) { publishCoverage(&rollupCoverageMap, m) }

// SetMinuteRollupCoverage publishes the job's minute coverage to the readers.
func SetMinuteRollupCoverage(m map[string]RollupCoverage) { publishCoverage(&minuteCoverageMap, m) }

func publishCoverage(dst *atomic.Pointer[map[string]RollupCoverage], m map[string]RollupCoverage) {
	cp := make(map[string]RollupCoverage, len(m))
	for k, v := range m {
		cp[k] = v
	}
	dst.Store(&cp)
}

func coverageFor(src *atomic.Pointer[map[string]RollupCoverage], id string) (RollupCoverage, bool) {
	m := src.Load()
	if m == nil {
		return RollupCoverage{}, false
	}
	c, ok := (*m)[id]
	return c, ok
}

// rollupGrain is one size of rollup: its table, its time column and unit,
// and the windows it serves.
type rollupGrain struct {
	table, column, startOf string
	unit                   time.Duration
	maxLag                 time.Duration
	coverage               *atomic.Pointer[map[string]RollupCoverage]
	// errors: the rows keep their newest error (LastErrorAt, LastError).
	errors bool
}

var (
	hourGrain   = rollupGrain{table: "integration_hourly", column: "Hour", startOf: "toStartOfHour", unit: time.Hour, coverage: &rollupCoverageMap}
	minuteGrain = rollupGrain{table: "integration_minutely", column: "Minute", startOf: "toStartOfMinute", unit: time.Minute, maxLag: minuteRollupMaxLag, coverage: &minuteCoverageMap, errors: true}
)

// grainFor picks the rollup a window reads: hours for a day or more,
// minutes from MinuteRollupMinWindow, none below.
func grainFor(window time.Duration) (rollupGrain, bool) {
	switch {
	case window >= RollupMinWindow:
		return hourGrain, true
	case window >= MinuteRollupMinWindow:
		return minuteGrain, true
	}
	return rollupGrain{}, false
}

// RollupTables are the rollup tables, which hold every environment apart
// in a column of their own (see RollupEnvironmentPredicate).
var RollupTables = []string{hourGrain.table, minuteGrain.table}

// IsRollupTable reports whether table is one of RollupTables.
func IsRollupTable(table string) bool {
	return table == hourGrain.table || table == minuteGrain.table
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
	return s.rollUp(ctx, hourGrain, org, integrationID, def, services, groups, from, to)
}

// RollUpMinutes is RollUpHours for the minute rollups, for windows under a
// day.
func (s *Store) RollUpMinutes(ctx context.Context, org, integrationID, def string, services []string, groups [][]LogAttrFilter, from, to time.Time) error {
	return s.rollUp(ctx, minuteGrain, org, integrationID, def, services, groups, from, to)
}

func (s *Store) rollUp(ctx context.Context, g rollupGrain, org, integrationID, def string, services []string, groups [][]LogAttrFilter, from, to time.Time) error {
	if len(services) == 0 || !to.After(from) {
		return nil
	}
	in := strings.TrimSuffix(strings.Repeat("?,", len(services)), ",")
	// inSlice marks the spans of the slice; the others read are members'
	// spans in the slice's traces, which count only for MemberTraces. With
	// no conditions every member span is in the slice.
	inSlice, sliceArgs := attrGroupsClause("SpanAttributes", groups, from, to)
	traceGate := ""
	var gateArgs []any
	if inSlice == "" {
		inSlice = "1"
	} else {
		traceGate = fmt.Sprintf(`
		    AND TraceId IN (SELECT TraceId FROM traces WHERE Timestamp >= ? AND Timestamp < ? AND ServiceName IN (%s) AND %s)`, in, inSlice)
		gateArgs = append([]any{from, to}, anyStrings(services)...)
		gateArgs = append(gateArgs, sliceArgs...)
	}
	cols, sel := "", ""
	if g.errors {
		cols = ", LastErrorAt, LastError"
		sel = `,
		       maxIf(Timestamp, s AND StatusCode = 'Error'),
		       argMaxStateIf(tuple(svc, TraceId), Timestamp, s AND StatusCode = 'Error')`
	}
	// ServiceErrors: the newest error per member service, which the
	// integration page's open errors read (rolledServiceErrors).
	// MemberTraces: the slice's traces per member, which its member list
	// and flow graph read (RolledMemberCounts).
	q := fmt.Sprintf(`
		INSERT INTO %s (OrganizationId, IntegrationId, Definition, Environment, %s, Traces, ErrorTraces, Durations, Spans, ServiceErrors, MemberTraces, MemberErrorTraces%s, BuiltAt)
		SELECT ?, ?, ?, env, %s(Timestamp) AS t,
		       uniqStateIf(TraceId, s), uniqStateIf(TraceId, s AND StatusCode = 'Error'),
		       quantileTDigestStateIf(0.95)(DurationNs, s), toUInt64(countIf(s)),
		       mapFromArrays((maxMapIf([svc], [Timestamp], s AND StatusCode = 'Error') AS se).1, se.2),
		       uniqMapState(map(svc, TraceId)), uniqMapStateIf(map(svc, TraceId), StatusCode = 'Error')%s, now64(3)
		FROM (
		    SELECT Timestamp, TraceId, toString(ServiceName) AS svc, StatusCode, DurationNs, %s AS env, %s AS s
		    FROM traces
		    WHERE Timestamp >= ? AND Timestamp < ? AND ServiceName IN (%s)%s
		)
		GROUP BY env, t
		SETTINGS max_threads = 1`, g.table, g.column, cols, g.startOf, sel, environmentRawExprIn(SpansPrimaryMap), inSlice, in, traceGate)
	args := []any{org, integrationID, def}
	if inSlice != "1" {
		args = append(args, sliceArgs...)
	}
	args = append(args, from, to)
	args = append(args, anyStrings(services)...)
	args = append(args, gateArgs...)
	if err := s.conn.Exec(ctx, q, args...); err != nil {
		return fmt.Errorf("roll up %s (%s): %w", integrationID, g.column, err)
	}
	return nil
}

func anyStrings(in []string) []any {
	out := make([]any, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}

// rollupStat is a slice's numbers over a window read from its rollups.
type rollupStat struct {
	SeriesStat
	Traces, ErrorTraces uint64
	// From the minute rollups only (Errors set): the newest error in the
	// window, which with no acknowledgement inside it is also the newest
	// open one.
	Errors           bool
	LastErrorAt      time.Time
	LastErrorService string
	LastErrorTrace   string
}

// rollupWindow reports whether a slice may be read from rollups of grain
// g over [from, to], and with which definition and units: whole units from
// the unit of from up to the current one come from the rollups, the
// current unit is read live. The window starts at the unit, so a day's
// card shows up to an hour more than a live read would, an hour's card up
// to a minute more. A minute coverage a few minutes behind (a slow tick)
// is still used, with the minutes past it read live.
func rollupWindow(g rollupGrain, sl IntegrationSlice, from, to time.Time) (def string, start, liveFrom time.Time, ok bool) {
	if len(sl.Services) == 0 {
		return "", time.Time{}, time.Time{}, false
	}
	cov, ok := coverageFor(g.coverage, sl.Key)
	if !ok {
		return "", time.Time{}, time.Time{}, false
	}
	def = RollupDefinition(sl.Services, withoutEnvironment(sl.Groups))
	start, liveFrom = from.UTC().Truncate(g.unit), to.UTC().Truncate(g.unit)
	if liveFrom.After(cov.Until) && liveFrom.Sub(cov.Until) <= g.maxLag {
		liveFrom = cov.Until
	}
	if def != cov.Definition || start.Before(cov.From) || liveFrom.After(cov.Until) || !liveFrom.After(start) {
		return "", time.Time{}, time.Time{}, false
	}
	return def, start, liveFrom, true
}

// readRollups reads the slices that rollupWindow allows, returning the
// numbers per slice key; the others are left to the caller's live read.
// A day or more reads the hourly rollups, from MinuteRollupMinWindow the
// minute ones, and a shorter window none. The series has buckets buckets
// of a whole number of units each, from the unit of from; a bucket sums
// its units' distinct traces.
//
// No span is read when the rollups cover the window. A minute window ends
// at the last minute rolled (at most minuteRollupMaxLag behind), and a
// day's current hour comes from the minute rollups. The live tail this
// used to read was a minute or two of spans, but for a slice with
// descendants the walk behind it scanned every span of the day's parts in
// that window: 40-60 MiB per card read on a 2-CPU cell at 40M spans.
//
// Two plain reads, per unit and per slice. Not uniqMergeResample: on
// ClickHouse 24.8 merging stored uniq states with -Resample crashed the
// server (Illegal instruction).
func (s *Store) readRollups(ctx context.Context, slices []IntegrationSlice, from, to time.Time, buckets int) (map[string]rollupStat, []IntegrationSlice, error) {
	out := map[string]rollupStat{}
	g, ok := grainFor(to.Sub(from))
	if !ok {
		return out, slices, nil
	}
	var rest []IntegrationSlice
	var inner []string
	var args []any
	start := from.UTC().Truncate(g.unit)
	// Whole units per bucket; what runs past the last bucket (the current
	// unit, a window not divisible by the bucket count) is folded into it.
	stepUnits := int64(to.Sub(start)/g.unit) / int64(buckets)
	if stepUnits < 1 {
		stepUnits = 1
	}
	// stored reads one rollup table's rows of a slice. bucket is the time
	// the rows count under (h): their own column, or for minute rows of a
	// day's current hour that hour, so their traces merge as one hour's.
	stored := func(table, column, bucket, key, def string, from, until time.Time) {
		errCols := ""
		if g.errors {
			errCols = ", LastErrorAt AS le, LastError AS lx"
		}
		inner = append(inner, fmt.Sprintf(`
		    SELECT toString(?) AS k, %[4]s AS h, Traces AS t, ErrorTraces AS e, Durations AS d, Spans AS n%[3]s
		    FROM %[2]s FINAL
		    WHERE IntegrationId = ? AND Definition = ? AND %[1]s >= ? AND %[1]s < ?`, column, table, errCols, bucket))
		args = append(args, key, key, def, from, until)
	}
	for _, sl := range slices {
		def, _, liveFrom, ok := rollupWindow(g, sl, from, to)
		if !ok {
			rest = append(rest, sl)
			continue
		}
		stored(g.table, g.column, g.column, sl.Key, def, start, liveFrom)
		if g == hourGrain {
			// The current hour: from the minute rollups when they reach it,
			// else from spans.
			if mcov, ok := coverageFor(minuteGrain.coverage, sl.Key); ok && mcov.Definition == def &&
				!mcov.From.After(liveFrom) && to.Sub(mcov.Until) <= minuteRollupMaxLag {
				stored(minuteGrain.table, "Minute", "toStartOfHour(Minute)", sl.Key, def, liveFrom, mcov.Until)
			} else {
				in := strings.TrimSuffix(strings.Repeat("?,", len(sl.Services)), ",")
				sliceSQL, sliceArgs := checkSliceClause(sl.Groups, liveFrom, to)
				inner = append(inner, fmt.Sprintf(`
		    SELECT toString(?) AS k, toStartOfHour(Timestamp) AS h, uniqState(TraceId) AS t,
		           uniqStateIf(TraceId, StatusCode = 'Error') AS e,
		           quantileTDigestState(0.95)(DurationNs) AS d, toUInt64(count()) AS n
		    FROM traces
		    WHERE Timestamp >= ? AND Timestamp <= ? AND ServiceName IN (%s)%s
		    GROUP BY h`, in, sliceSQL))
				args = append(args, sl.Key, liveFrom, to)
				for _, n := range sl.Services {
					args = append(args, n)
				}
				args = append(args, sliceArgs...)
			}
		}
		out[sl.Key] = rollupStat{SeriesStat: SeriesStat{Series: make([]int, buckets)}, Errors: g.errors}
	}
	if len(inner) == 0 {
		return out, rest, nil
	}
	union := strings.Join(inner, "\n\t\t    UNION ALL")

	errSel := ""
	if g.errors {
		errSel = ", max(le) AS last_at, argMaxMerge(lx) AS last"
	}
	rows, err := s.conn.Query(ctx, `
		SELECT k, toUInt64(uniqMerge(t)) AS traces, toUInt64(uniqMerge(e)) AS errors,
		       quantileTDigestMerge(0.95)(d) / 1e6 AS p95, toUInt64(sum(n)) AS spans`+errSel+`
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
		var lastAt time.Time
		var last []any
		dest := []any{&key, &traces, &errors, &p95, &spans}
		if g.errors {
			dest = append(dest, &lastAt, &last)
		}
		if err := rows.Scan(dest...); err != nil {
			rows.Close()
			return nil, nil, err
		}
		st := out[key]
		st.Traces, st.ErrorTraces, st.P95Ms, st.Samples = traces, errors, safeFloat(p95), spans
		if g.errors && errors > 0 && lastAt.Unix() > 0 {
			st.LastErrorAt = lastAt.UTC()
			if len(last) == 2 {
				st.LastErrorService, _ = last[0].(string)
				st.LastErrorTrace, _ = last[1].(string)
			}
		}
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
		return nil, nil, fmt.Errorf("integration rollups by %s: %w", g.column, err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var at time.Time
		var n uint64
		if err := rows.Scan(&key, &at, &n); err != nil {
			return nil, nil, err
		}
		i := int(int64(at.Sub(start)/g.unit) / stepUnits)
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

// RolledEnvironments returns the environments a slice had spans in over
// [from, to], read from its minute rollups: a few rows per integration and
// minute instead of every span of the window. ok is false when the minute
// rollups do not cover the window for the slice's definition, and the
// caller reads spans. The minutes a slow tick has not rolled yet (at most
// minuteRollupMaxLag) are left out; an environment that only just appeared
// shows on the next read.
func (s *Store) RolledEnvironments(ctx context.Context, sl IntegrationSlice, from, to time.Time) ([]string, bool, error) {
	if len(sl.Services) == 0 {
		return nil, false, nil
	}
	cov, ok := coverageFor(minuteGrain.coverage, sl.Key)
	if !ok {
		return nil, false, nil
	}
	def := RollupDefinition(sl.Services, withoutEnvironment(sl.Groups))
	start := from.UTC().Truncate(time.Minute)
	if def != cov.Definition || start.Before(cov.From) || to.Sub(cov.Until) > minuteRollupMaxLag {
		return nil, false, nil
	}
	rows, err := s.conn.Query(ctx, `
		SELECT DISTINCT `+withEnvironmentAliases("Environment", CurrentEnvironmentConfig())+` AS env
		FROM integration_minutely
		WHERE IntegrationId = ? AND Definition = ? AND Minute >= ? AND Minute < ?`,
		sl.Key, def, start, cov.Until)
	if err != nil {
		return nil, false, fmt.Errorf("rolled environments: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var e string
		if err := rows.Scan(&e); err != nil {
			return nil, false, err
		}
		out = append(out, e)
	}
	return out, true, rows.Err()
}

// timeRange is [From, To).
type timeRange struct{ From, To time.Time }

// rolledRanges returns the parts of [from, to) a slice's rollups cover with
// the newest error per service (hours from their CompleteFrom, minutes from
// theirs), and the parts they leave to spans. A gap at the end no longer
// than minuteRollupMaxLag is the minutes the job has not rolled yet and is
// dropped, as on the cards: an error that recent shows on the next read.
// ok is false when no rollup of the slice's definition covers any of it.
func rolledRanges(sl IntegrationSlice, from, to time.Time) (def string, hours, minutes timeRange, gaps []timeRange, ok bool) {
	if len(sl.Services) == 0 || !to.After(from) {
		return "", timeRange{}, timeRange{}, nil, false
	}
	def = RollupDefinition(sl.Services, withoutEnvironment(sl.Groups))
	clip := func(r timeRange) timeRange {
		if r.From.Before(from) {
			r.From = from
		}
		if r.To.After(to) {
			r.To = to
		}
		return r
	}
	var covered []timeRange
	if c, found := coverageFor(hourGrain.coverage, sl.Key); found && c.Definition == def && !c.CompleteFrom.IsZero() {
		start := c.CompleteFrom
		if start.Before(c.From) {
			start = c.From
		}
		if hours = clip(timeRange{start, c.Until}); hours.To.After(hours.From) {
			covered = append(covered, hours)
		}
	}
	if c, found := coverageFor(minuteGrain.coverage, sl.Key); found && c.Definition == def {
		if minutes = clip(timeRange{c.From, c.Until}); minutes.To.After(minutes.From) {
			covered = append(covered, minutes)
		}
	}
	if len(covered) == 0 {
		return "", timeRange{}, timeRange{}, nil, false
	}
	sort.Slice(covered, func(i, j int) bool { return covered[i].From.Before(covered[j].From) })
	at := from
	for _, c := range covered {
		if c.From.After(at) {
			gaps = append(gaps, timeRange{at, c.From})
		}
		if c.To.After(at) {
			at = c.To
		}
	}
	if to.Sub(at) > minuteRollupMaxLag {
		gaps = append(gaps, timeRange{at, to})
	}
	return def, hours, minutes, gaps, true
}

// rolledServiceErrors reads the newest error per member service of a slice
// from its rollups over hours and minutes (rolledRanges): at most a month
// of hourly rows and a day of minute ones, where the same answer from
// spans walked every error span of the members over the month.
func (s *Store) rolledServiceErrors(ctx context.Context, sl IntegrationSlice, def string, hours, minutes timeRange) (map[string]time.Time, error) {
	var inner []string
	var args []any
	for _, part := range []struct {
		table, column string
		r             timeRange
	}{{hourGrain.table, hourGrain.column, hours}, {minuteGrain.table, minuteGrain.column, minutes}} {
		if !part.r.To.After(part.r.From) {
			continue
		}
		inner = append(inner, fmt.Sprintf(`
		    SELECT ServiceErrors AS m FROM %[1]s FINAL
		    WHERE IntegrationId = ? AND Definition = ? AND %[2]s >= ? AND %[2]s < ?`, part.table, part.column))
		args = append(args, sl.Key, def, part.r.From, part.r.To)
	}
	out := map[string]time.Time{}
	if len(inner) == 0 {
		return out, nil
	}
	rows, err := s.conn.Query(ctx, `
		SELECT svc, max(at)
		FROM (`+strings.Join(inner, "\n\t\t    UNION ALL")+`
		)
		ARRAY JOIN mapKeys(m) AS svc, mapValues(m) AS at
		GROUP BY svc`, args...)
	if err != nil {
		return nil, fmt.Errorf("rolled service errors: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var svc string
		var at time.Time
		if err := rows.Scan(&svc, &at); err != nil {
			return nil, err
		}
		out[svc] = at.UTC()
	}
	return out, rows.Err()
}

// RolledMemberCounts returns, per member service of a slice, the distinct
// traces of the slice it took part in over [from, to] and how many of them
// failed, from the rollups: what ServiceTraceCountsFiltered reads from
// spans. It covers the window the way the cards do (readRollups): whole
// units from the unit of from, a day's current hour from the minute
// rollups, the minutes a slow tick has not rolled yet left out. ok is false
// when the rollups do not cover the window with the member traces, and the
// caller reads spans.
func (s *Store) RolledMemberCounts(ctx context.Context, sl IntegrationSlice, from, to time.Time) (map[string][2]uint64, bool, error) {
	g, ok := grainFor(to.Sub(from))
	if !ok {
		return nil, false, nil
	}
	def, start, liveFrom, ok := rollupWindow(g, sl, from, to)
	if !ok {
		return nil, false, nil
	}
	if cov, _ := coverageFor(g.coverage, sl.Key); cov.CompleteFrom.IsZero() || start.Before(cov.CompleteFrom) {
		return nil, false, nil
	}
	parts := []string{fmt.Sprintf(`
		    SELECT MemberTraces AS t, MemberErrorTraces AS e FROM %[1]s FINAL
		    WHERE IntegrationId = ? AND Definition = ? AND %[2]s >= ? AND %[2]s < ?`, g.table, g.column)}
	args := []any{sl.Key, def, start, liveFrom}
	if g == hourGrain {
		mcov, ok := coverageFor(minuteGrain.coverage, sl.Key)
		if !ok || mcov.Definition != def || mcov.From.After(liveFrom) || to.Sub(mcov.Until) > minuteRollupMaxLag {
			return nil, false, nil
		}
		parts = append(parts, `
		    SELECT MemberTraces AS t, MemberErrorTraces AS e FROM integration_minutely FINAL
		    WHERE IntegrationId = ? AND Definition = ? AND Minute >= ? AND Minute < ?`)
		args = append(args, sl.Key, def, liveFrom, mcov.Until)
	}
	var traces, errors map[string]uint64
	err := s.conn.QueryRow(ctx, `
		SELECT uniqMapMerge(t), uniqMapMerge(e)
		FROM (`+strings.Join(parts, "\n\t\t    UNION ALL")+`
		)`, args...).Scan(&traces, &errors)
	if err != nil {
		return nil, false, fmt.Errorf("rolled member counts: %w", err)
	}
	out := make(map[string][2]uint64, len(traces))
	for svc, n := range traces {
		out[svc] = [2]uint64{n, errors[svc]}
	}
	return out, true, nil
}
