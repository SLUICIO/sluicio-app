// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/proto"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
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

// hourRollupMaxLag is how far behind the current hour the hourly coverage
// may be: the job closes an hour ten minutes after it ended, and the
// minute rollups stand in from the last closed one.
const hourRollupMaxLag = 2 * time.Hour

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
	hourGrain   = rollupGrain{table: "integration_hourly", column: "Hour", startOf: "toStartOfHour", unit: time.Hour, maxLag: hourRollupMaxLag, coverage: &rollupCoverageMap}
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

// rollupGateSep separates a definition's slice from its start-span gate.
const rollupGateSep = "+"

// GatedRollupDefinition is the definition of an integration's rollups when
// its trace-completion rules name start spans: its RollupDefinition and the
// start spans, so a changed rule rebuilds them as a changed condition does.
// Only those rows carry the gated message counts (GatedTraces). With no
// start span it is RollupDefinition, so an integration without a gate keeps
// its rows.
//
// The slice comes first and whole, because every other rollup reader (the
// sparkline, the members, the calls, the open errors) knows the slice and
// not the rules: they read the same rows through holdsSlice.
func GatedRollupDefinition(services []string, groups [][]LogAttrFilter, startSpans []string) string {
	def := RollupDefinition(services, groups)
	if len(startSpans) == 0 {
		return def
	}
	sorted := append([]string(nil), startSpans...)
	sort.Strings(sorted)
	sorted = slices.Compact(sorted)
	// gateRule names the message rule the rows were counted under, so rows
	// of an earlier one are rebuilt rather than read.
	sum := sha256.Sum256([]byte(gateRule + "\x00" + strings.Join(sorted, "\x00")))
	return def + rollupGateSep + hex.EncodeToString(sum[:])[:16]
}

// gateRule is the version of the message rule (StartSpanBefore) gated rows
// are counted under. 2: per span, a day before to an hour after; 1 bounded
// the start span by the roll's range.
const gateRule = "2"

// holdsSlice reports whether rows written under definition rowDef answer a
// read for definition def: the same one, or, when def names no gate, the
// same slice rolled up with one. Gated rows carry every column ungated rows
// do.
func holdsSlice(rowDef, def string) bool {
	return def != "" && (rowDef == def || (!strings.Contains(def, rollupGateSep) && strings.HasPrefix(rowDef, def+rollupGateSep)))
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
// its table filter. startSpans is the start-span gate of its
// trace-completion rules (GatedRollupDefinition), nil for none. One thread,
// like the other background reads, so the job never takes the cores from
// the pages.
func (s *Store) RollUpHours(ctx context.Context, org, integrationID, def string, services []string, groups [][]LogAttrFilter, startSpans []string, from, to time.Time) error {
	return s.rollUp(ctx, hourGrain, org, integrationID, def, rollupScope{services, groups, startSpans}, from, to)
}

// RollUpMinutes is RollUpHours for the minute rollups, for windows under a
// day.
func (s *Store) RollUpMinutes(ctx context.Context, org, integrationID, def string, services []string, groups [][]LogAttrFilter, startSpans []string, from, to time.Time) error {
	return s.rollUp(ctx, minuteGrain, org, integrationID, def, rollupScope{services, groups, startSpans}, from, to)
}

// rollupScope is what one integration's rows are rolled from.
type rollupScope struct {
	services   []string
	groups     [][]LogAttrFilter
	startSpans []string
}

// rollupPad is how far before a roll's range the spans it joins to may
// lie: a span's parent, or the span of a trace that put it in the slice.
// A roll rewrites its first minute or hour whole, so without it the call
// or member trace whose other half fell just before the range was lost
// from that unit each time the late units were rolled again.
const rollupPad = 10 * time.Minute

// contextPad is how far around a roll's range the rest of a trace is looked
// for, when whether a span is in the slice depends on it: a condition that
// counts what runs below a matching span, or an integration whose members
// must all have taken part. Asked of the rolled range alone, a message
// whose parts lay further apart than one roll (a minute's roll is ten
// minutes long) was in no minute at all, and a failure below a span of the
// minute before was lost. An hour's roll looks six hours around it, a
// minute's, done every minute, one.
func contextPad(g rollupGrain, groups [][]LogAttrFilter) time.Duration {
	for _, grp := range groups {
		for _, f := range grp {
			if f.Descendants || f.RequireAllGroups {
				if g.unit == time.Hour {
					return 6 * time.Hour
				}
				return time.Hour
			}
		}
	}
	return 0
}

// rollUp rolls [from, to) in one statement and, when that is too much for
// one query (memory or time), an hour at a time.
//
// A day of a busy integration's history can need more memory than a cell
// allows one query (the states of every hour of the day are built
// together), or more than its 30 seconds. Refused whole, the same day was
// asked for again on every backfill step for as long as it stayed inside
// the history: on one cell for over a day, each attempt reading gigabytes
// before it failed, and on another the time limit was met 2,680 times in a
// day, a core kept busy and over a gigabyte held nearly throughout. Rolling an hour at
// a time is what the forward rolls do anyway, so the rows are the same.
//
// An integration that needed it once is rolled by hour from then on (until
// a restart), so a month of such days does not first spend a month of
// refusals.
func (s *Store) rollUp(ctx context.Context, g rollupGrain, org, integrationID, def string, sc rollupScope, from, to time.Time) error {
	if to.Sub(from) <= time.Hour {
		return s.rollUpRange(ctx, g, org, integrationID, def, sc, from, to)
	}
	key := g.table + "/" + integrationID + "/" + def
	if _, ok := s.rollByHour.Load(key); !ok {
		err := s.rollUpRange(ctx, g, org, integrationID, def, sc, from, to)
		if !QueryTooHeavy(err) {
			return err
		}
		s.rollByHour.Store(key, struct{}{})
	}
	return s.rollUpByHour(ctx, g, org, integrationID, def, sc, from, to)
}

// rollUpByHour rolls [from, to) one hour per statement.
func (s *Store) rollUpByHour(ctx context.Context, g rollupGrain, org, integrationID, def string, sc rollupScope, from, to time.Time) error {
	for t := from; t.Before(to); {
		next := t.Truncate(time.Hour).Add(time.Hour)
		if next.After(to) {
			next = to
		}
		if err := s.rollUpRange(ctx, g, org, integrationID, def, sc, t, next); err != nil {
			return err
		}
		t = next
	}
	return nil
}

// QueryTooHeavy reports a statement ClickHouse stopped for what it costs:
// the per-query memory ceiling (MEMORY_LIMIT_EXCEEDED) or the time limit
// (TIMEOUT_EXCEEDED). Asked again unchanged it mostly fails the same way.
func QueryTooHeavy(err error) bool {
	var ex *proto.Exception
	return errors.As(err, &ex) && (ex.Code == 241 || ex.Code == 159)
}

func (s *Store) rollUpRange(ctx context.Context, g rollupGrain, org, integrationID, def string, sc rollupScope, from, to time.Time) error {
	services, groups := sc.services, sc.groups
	if len(services) == 0 || !to.After(from) {
		return nil
	}
	in := strings.TrimSuffix(strings.Repeat("?,", len(services)), ",")
	env := environmentRawExprIn(SpansPrimaryMap)
	// inSlice marks the spans of the slice; the others read are members'
	// spans in the slice's traces, which count only for the member and
	// call columns. With no conditions every member span is in the slice.
	pad := contextPad(g, groups)
	inSlice, sliceArgs := attrGroupsClause("SpanAttributes", groups, from.Add(-pad), to.Add(pad))
	traceGate := ""
	var gateArgs []any
	if inSlice == "" {
		inSlice = "1"
	} else {
		traceGate = fmt.Sprintf(`
		      AND TraceId IN (SELECT TraceId FROM traces WHERE Timestamp >= ? AND Timestamp < ? AND ServiceName IN (%s) AND %s)`, in, inSlice)
		gateArgs = append([]any{from.Add(-rollupPad), to}, anyStrings(services)...)
		gateArgs = append(gateArgs, sliceArgs...)
	}
	// g marks the spans that are part of a message of the start-span gate
	// (startSpanJoin): the gated message counts are the slice's traces
	// with such a span, each counted where those spans are, as Traces is.
	gateJoin, gateJoinArgs, gate := startSpanJoin(services, sc.startSpans, from, to, false)
	cols, sel, out := "", "", ""
	if g.errors {
		cols = ", LastErrorAt, LastError"
		sel = `,
		           maxIf(Timestamp, s AND StatusCode = 'Error') AS lea,
		           argMaxStateIf(tuple(svc, TraceId), Timestamp, s AND StatusCode = 'Error') AS le`
		out = ", m.lea, m.le"
	}
	// ServiceErrors: the newest error per member service (the integration
	// page's open errors, rolledServiceErrors). MemberTraces: the slice's
	// traces per member (its member list, RolledMemberCounts). EdgeTraces:
	// the slice's traces per call between members (its flow graph,
	// RolledEdges), joined child to the span its call came through
	// (callParent) once per roll. LinkTraces: the
	// consumer traces per hand-off between members (the remembered shape,
	// KnownEdges), read like the flow's live hand-offs: every member span
	// carrying a link, whatever the conditions, joined to the linked span
	// in the same window. GatedTraces: the slice's traces that are
	// messages of a start-span gate (MessageCounts).
	q := fmt.Sprintf(`
		INSERT INTO %[1]s (OrganizationId, IntegrationId, Definition, Environment, %[2]s, Traces, ErrorTraces, Durations, Spans, ServiceErrors, MemberTraces, MemberErrorTraces, EdgeTraces, EdgeErrorTraces, LinkTraces, GatedTraces, GatedErrorTraces%[3]s, BuiltAt)
		SELECT ?, ?, ?, m.env, m.t, m.tr, m.er, m.du, m.sp, m.se, m.mt, m.me, e.et, e.ee, l.lt, m.gt, m.ge%[5]s, now64(3)
		FROM (
		    SELECT env, %[4]s(Timestamp) AS t,
		           uniqStateIf(TraceId, s) AS tr, uniqStateIf(TraceId, s AND StatusCode = 'Error') AS er,
		           uniqStateIf(TraceId, s AND g) AS gt, uniqStateIf(TraceId, s AND g AND StatusCode = 'Error') AS ge,
		           quantileTDigestStateIf(0.95)(DurationNs, s) AS du, toUInt64(countIf(s)) AS sp,
		           mapFromArrays((maxMapIf([svc], [Timestamp], s AND StatusCode = 'Error') AS sem).1, sem.2) AS se,
		           uniqMapState(map(svc, TraceId)) AS mt, uniqMapStateIf(map(svc, TraceId), StatusCode = 'Error') AS me%[6]s
		    FROM (
		        SELECT Timestamp, TraceId, toString(ServiceName) AS svc, StatusCode, DurationNs, %[7]s AS env, %[8]s AS s, %[11]s AS g
		        FROM traces%[12]s
		        WHERE Timestamp >= ? AND Timestamp < ? AND ServiceName IN (%[9]s)%[10]s
		    )
		    GROUP BY env, t
		) AS m
		LEFT JOIN (
		    SELECT c.env AS env, %[4]s(c.Timestamp) AS t,
		           uniqMapState(map(concat(toString(p.ServiceName), '\x1f', toString(c.ServiceName)), c.TraceId)) AS et,
		           uniqMapStateIf(map(concat(toString(p.ServiceName), '\x1f', toString(c.ServiceName)), c.TraceId),
		                          c.StatusCode = 'Error' OR p.StatusCode = 'Error') AS ee
		    FROM (
		        SELECT Timestamp, TraceId, `+callParent("")+` AS CallParent, ServiceName, StatusCode, %[7]s AS env
		        FROM traces
		        WHERE Timestamp >= ? AND Timestamp < ? AND ServiceName IN (%[9]s) AND ParentSpanId != ''%[10]s
		    ) AS c
		    INNER JOIN (
		        SELECT TraceId, SpanId, ServiceName, StatusCode
		        FROM traces
		        WHERE Timestamp >= ? AND Timestamp < ? AND ServiceName IN (%[9]s)
		    ) AS p ON p.TraceId = c.TraceId AND p.SpanId = c.CallParent
		    WHERE c.ServiceName != p.ServiceName
		    GROUP BY env, t
		) AS e ON e.env = m.env AND e.t = m.t
		LEFT JOIN (
		    SELECT c.env AS env, %[4]s(c.Timestamp) AS t,
		           uniqMapState(map(concat(toString(p.ServiceName), '\x1f', toString(c.ServiceName)), c.TraceId)) AS lt
		    FROM (
		        SELECT Timestamp, TraceId, ServiceName, %[7]s AS env,
		               arrayJoin(`+otherTraceLinks("")+`) AS link
		        FROM traces
		        WHERE Timestamp >= ? AND Timestamp < ? AND ServiceName IN (%[9]s) AND notEmpty(LinkTraceIds)
		    ) AS c
		    INNER JOIN (
		        SELECT DISTINCT TraceId, SpanId, ServiceName
		        FROM traces
		        WHERE Timestamp >= ? AND Timestamp < ? AND ServiceName IN (%[9]s)
		    ) AS p ON p.TraceId = c.link.1 AND p.SpanId = c.link.2
		    WHERE c.ServiceName != p.ServiceName
		    GROUP BY env, t
		) AS l ON l.env = m.env AND l.t = m.t
		SETTINGS max_threads = 1, join_algorithm = 'auto', max_bytes_in_join = 268435456`,
		g.table, g.column, cols, g.startOf, out, sel, env, inSlice, in, traceGate, gate, gateJoin)
	args := []any{org, integrationID, def}
	if inSlice != "1" {
		args = append(args, sliceArgs...)
	}
	args = append(args, gateJoinArgs...)
	args = append(args, from, to)
	args = append(args, anyStrings(services)...)
	args = append(args, gateArgs...)
	args = append(args, from, to)
	args = append(args, anyStrings(services)...)
	args = append(args, gateArgs...)
	args = append(args, from.Add(-rollupPad), to)
	args = append(args, anyStrings(services)...)
	args = append(args, from, to)
	args = append(args, anyStrings(services)...)
	args = append(args, from.Add(-rollupPad), to)
	args = append(args, anyStrings(services)...)
	if err := s.conn.Exec(ctx, q, args...); err != nil {
		return fmt.Errorf("roll up %s (%s): %w", integrationID, g.column, err)
	}
	return nil
}

// The message rule of a start-span gate, which every reader of a gated
// integration's messages applies:
//
// A span of the slice is part of a message when its trace has a start span
// (one of the gate's names, on a member) from StartSpanBefore before it to
// StartSpanAfter after it. A message is in a window, an hour or a minute
// when one of those spans is, and failed there when one of them failed.
//
// The rollups apply it to each span (startSpanJoin), so a unit's gated
// columns depend on its own spans and the stored start spans alone, never on
// the range it was rolled with: the worker's ten-minute forward rolls, a
// day's backfill and a late re-roll write the same rows. Bounded by the roll
// instead, the last forward roll of an hour saw start spans an hour before
// it at most, and a message that failed more than an hour after it started
// was not failed in its card while its list said it was. The reads from
// spans (DistinctTraceCountsGated, the traffic graph, what MessageCounts
// leaves to spans) apply it the same way, so rollups and spans agree on
// every message.
//
// The message list (SearchMessages) looks for the start span from
// StartSpanBefore before each slice of the window it searches to
// StartSpanAfter after the window, for the trace as a whole. It agrees with
// the rest on every message whose spans of the slice lie at most
// StartSpanBefore after its start span (and at most StartSpanAfter before
// it, for clocks that disagree): any message up to a day long. A longer one
// may differ in a window that holds only its spans more than a day after
// its start.
const (
	StartSpanBefore = messageReach
	StartSpanAfter  = messageContext
)

// StartSpanGates returns the time whose spans of the slice a start span at
// t makes messages: the units to roll again when it comes after they were
// rolled (rollup's late re-roll), the rule above read from the start span.
func StartSpanGates(t time.Time) (from, to time.Time) {
	return t.Add(-StartSpanAfter), t.Add(StartSpanBefore)
}

// startSpanJoin applies the message rule to spans read from traces over
// [from, to]: a join that brings each span its trace's start spans, and
// the condition that the span is part of a message. inner keeps only the
// spans of traces with a start span near the window (reads that count
// messages alone); otherwise every span is kept for the condition to mark
// (the rollups, which count the slice's traces too). join is empty and cond
// "0" with no start span.
//
// The lookup reads the members' spans of the gate's names alone, which the
// traces table's order (ServiceName, SpanName, time) finds without a scan:
// a day and an hour of start spans for a forward roll, as many as the
// integration had messages, whatever the rest of its traffic.
func startSpanJoin(services, startSpans []string, from, to time.Time, inner bool) (join string, args []any, cond string) {
	if len(startSpans) == 0 || len(services) == 0 {
		return "", nil, "0"
	}
	kind := "LEFT"
	if inner {
		kind = "INNER"
	}
	join = fmt.Sprintf(`
		    %s JOIN (
		        SELECT TraceId AS gate_trace, groupArray(Timestamp) AS gate_starts
		        FROM traces
		        WHERE Timestamp >= ? AND Timestamp <= ? AND ServiceName IN (%s) AND SpanName IN (%s)
		        GROUP BY TraceId
		    ) AS gate ON TraceId = gate.gate_trace`, kind, marks(len(services)), marks(len(startSpans)))
	args = append([]any{from.Add(-StartSpanBefore), to.Add(StartSpanAfter)}, anyStrings(services)...)
	args = append(args, anyStrings(startSpans)...)
	cond = fmt.Sprintf("arrayExists(x -> x >= Timestamp - toIntervalSecond(%d) AND x <= Timestamp + toIntervalSecond(%d), gate_starts)",
		int64(StartSpanBefore/time.Second), int64(StartSpanAfter/time.Second))
	return join, args, cond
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

// rollupPart is one range of rows of one rollup table.
type rollupPart struct {
	grain       rollupGrain
	from, until time.Time
	// hourly: minute rows standing in for part of an hour, whose traces
	// merge as that hour's.
	hourly bool
}

// bucket is the time the part's rows count under in a series.
func (p rollupPart) bucket() string {
	if p.hourly {
		return "toStartOfHour(" + p.grain.column + ")"
	}
	return p.grain.column
}

// rollupPlan is how a window is read from the rollups: rows that cover it
// from start on, and the end of it they leave to spans, if any.
type rollupPlan struct {
	def   string
	start time.Time
	parts []rollupPart
	live  *timeRange
}

// rollupWindow reports whether a slice may be read from rollups of grain g
// over [from, to], and from which rows. See planRollups.
func rollupWindow(g rollupGrain, sl IntegrationSlice, from, to time.Time) (rollupPlan, bool) {
	if len(sl.Services) == 0 {
		return rollupPlan{}, false
	}
	return planRollups(g, sl.Key, RollupDefinition(sl.Services, withoutEnvironment(sl.Groups)), from, to)
}

// planRollups plans the read of [from, to] from the rollups of grain g of
// an integration under a definition; false when they do not cover it.
//
// Under a day: whole minutes, from the minute of from up to the one to
// falls in, so an hour's card starts up to a minute early. A minute
// coverage a few minutes behind (a slow tick) is still used, without the
// minutes past it.
//
// A day or more: hours, with minute rows for the parts of an hour at either
// end. The hours end where the job has closed them (it waits for an hour's
// late spans, so the last one or two are not there yet) and the minutes go
// on from there to the minute of to, or of to's own minute in a period that
// ended earlier. Minutes are kept for a day, so a window that starts before
// that starts at the hour, up to an hour early, and one that ended before
// that and not on the hour leaves its end to spans (live).
func planRollups(g rollupGrain, key, def string, from, to time.Time) (rollupPlan, bool) {
	cov, ok := coverageFor(g.coverage, key)
	if !ok || !holdsSlice(cov.Definition, def) {
		return rollupPlan{}, false
	}
	def = cov.Definition
	start, until := from.UTC().Truncate(g.unit), to.UTC().Truncate(g.unit)
	if until.After(cov.Until) && until.Sub(cov.Until) <= g.maxLag {
		until = cov.Until
	}
	if start.Before(cov.From) || until.After(cov.Until) || !until.After(start) {
		return rollupPlan{}, false
	}
	p := rollupPlan{def: def, start: start}
	if g.unit == time.Minute {
		p.parts = []rollupPart{{grain: g, from: start, until: until}}
		return p, true
	}
	minutes, _ := coverageFor(minuteGrain.coverage, key)
	has := func(from time.Time) bool { return minutes.Definition == def && !minutes.From.After(from) }
	hours := start
	first, next := from.UTC().Truncate(time.Minute), start.Add(time.Hour)
	if first.After(start) && next.Before(until) && has(first) && !minutes.Until.Before(next) {
		p.parts = append(p.parts, rollupPart{grain: minuteGrain, from: first, until: next, hourly: true})
		p.start, hours = first, next
	}
	p.parts = append(p.parts, rollupPart{grain: g, from: hours, until: until})
	end := to.UTC().Truncate(time.Minute)
	switch {
	case !end.After(until):
	case has(until) && end.Sub(minutes.Until) <= minuteRollupMaxLag:
		if minutes.Until.Before(end) {
			end = minutes.Until
		}
		if end.After(until) {
			p.parts = append(p.parts, rollupPart{grain: minuteGrain, from: until, until: end, hourly: true})
		}
	default:
		p.live = &timeRange{until, to}
	}
	return p, true
}

// readRollups reads the slices that rollupWindow allows, returning the
// numbers per slice key; the others are left to the caller's live read.
// A day or more reads the hourly rollups, from MinuteRollupMinWindow the
// minute ones, and a shorter window none. The series lies on grid, whose
// step is a whole number of the grain's units (SparklineGrid); a bucket
// sums its units' distinct traces.
//
// No span is read when the rollups cover the window (planRollups). The live tail this
// used to read was a minute or two of spans, but for a slice with
// descendants the walk behind it scanned every span of the day's parts in
// that window: 40-60 MiB per card read on a 2-CPU cell at 40M spans.
//
// Two plain reads, per unit and per slice. Not uniqMergeResample: on
// ClickHouse 24.8 merging stored uniq states with -Resample crashed the
// server (Illegal instruction).
func (s *Store) readRollups(ctx context.Context, slices []IntegrationSlice, from, to time.Time, grid SeriesGrid) (map[string]rollupStat, []IntegrationSlice, error) {
	out := map[string]rollupStat{}
	g, ok := grainFor(to.Sub(from))
	if !ok {
		return out, slices, nil
	}
	// Every integration's rows for this window in one read, shared by the
	// batches of a dashboard pass and by every viewer of it. A read of one
	// slice (an integration's own page) uses it when there is one but does
	// not start it: it would read every integration to answer for one.
	shared := s.readAllRollups(ctx, g, from, to, grid, len(slices) > 1)
	var todo []IntegrationSlice
	for _, sl := range slices {
		if e, ok := shared[sl.Key]; ok && len(sl.Services) > 0 && holdsSlice(e.def, RollupDefinition(sl.Services, withoutEnvironment(sl.Groups))) {
			st := e.stat
			st.Series = append([]int(nil), e.stat.Series...)
			st.Failed = append([]int(nil), e.stat.Failed...)
			out[sl.Key] = st
			continue
		}
		todo = append(todo, sl)
	}
	if len(todo) == 0 {
		return out, nil, nil
	}

	var rest []IntegrationSlice
	var inner []string
	var args []any
	errCols := ""
	if g.errors {
		errCols = ", LastErrorAt AS le, LastError AS lx"
	}
	for _, sl := range todo {
		plan, ok := rollupWindow(g, sl, from, to)
		if !ok {
			rest = append(rest, sl)
			continue
		}
		for _, p := range plan.parts {
			inner = append(inner, fmt.Sprintf(`
		    SELECT toString(?) AS k, %[4]s AS h, Traces AS t, ErrorTraces AS e, Durations AS d, Spans AS n%[3]s
		    FROM %[2]s FINAL
		    WHERE IntegrationId = ? AND Definition = ? AND %[1]s >= ? AND %[1]s < ?`, p.grain.column, p.grain.table, errCols, p.bucket()))
			args = append(args, sl.Key, sl.Key, plan.def, p.from, p.until)
		}
		// Covered: a slice with no rows in the window had no traffic.
		out[sl.Key] = rollupStat{SeriesStat: grid.Zero(), Errors: g.errors}
		if plan.live != nil {
			in := strings.TrimSuffix(strings.Repeat("?,", len(sl.Services)), ",")
			sliceSQL, sliceArgs := checkSliceClause(sl.Groups, plan.live.From, plan.live.To)
			inner = append(inner, fmt.Sprintf(`
		    SELECT toString(?) AS k, toStartOfHour(Timestamp) AS h, uniqState(TraceId) AS t,
		           uniqStateIf(TraceId, StatusCode = 'Error') AS e,
		           quantileTDigestState(0.95)(DurationNs) AS d, toUInt64(count()) AS n
		    FROM traces
		    WHERE Timestamp >= ? AND Timestamp <= ? AND ServiceName IN (%s)%s
		    GROUP BY h`, in, sliceSQL))
			args = append(args, sl.Key, plan.live.From, plan.live.To)
			args = append(args, anyStrings(sl.Services)...)
			args = append(args, sliceArgs...)
		}
	}
	if len(inner) == 0 {
		return out, rest, nil
	}
	read, err := s.mergeRollupRows(ctx, g, inner, args, grid)
	if err != nil {
		return nil, nil, err
	}
	for k, st := range read {
		out[k] = st
	}
	return out, rest, nil
}

// messageParts returns the parts of a read of a slice's messages over
// [from, to] from its rollups of grain g, in the columns mergeRollupRows
// reads: with start spans the gated counts of a gate rolled up under
// GatedRollupDefinition, without them the slice's traces. The end the
// rollups leave to spans is read from spans, through the same gate. ok is
// false when the rollups do not cover the window for that definition.
//
// A message is counted in every unit its spans of the slice are in, as
// Traces counts the slice's traces, never where its start span is: a
// failure, or a part of the slice, that came after the start span's unit
// was rolled (a long message, telemetry exported late) is counted when its
// own unit is rolled, from the start span already stored.
func messageParts(g rollupGrain, sl IntegrationSlice, startSpans []string, from, to time.Time) (inner []string, args []any, ok bool) {
	if len(sl.Services) == 0 {
		return nil, nil, false
	}
	plan, ok := planRollups(g, sl.Key, GatedRollupDefinition(sl.Services, withoutEnvironment(sl.Groups), startSpans), from, to)
	if !ok {
		return nil, nil, false
	}
	cols := "Traces AS t, ErrorTraces AS e"
	if len(startSpans) > 0 {
		cols = "GatedTraces AS t, GatedErrorTraces AS e"
	}
	errCols := ""
	if g.errors {
		errCols = ", LastErrorAt AS le, LastError AS lx"
	}
	for _, p := range plan.parts {
		inner = append(inner, fmt.Sprintf(`
		    SELECT toString(?) AS k, %[4]s AS h, %[5]s, Durations AS d, Spans AS n%[3]s
		    FROM %[2]s FINAL
		    WHERE IntegrationId = ? AND Definition = ? AND %[1]s >= ? AND %[1]s < ?`, p.grain.column, p.grain.table, errCols, p.bucket(), cols))
		args = append(args, sl.Key, sl.Key, plan.def, p.from, p.until)
	}
	if plan.live != nil {
		q, a := liveMessagePart(sl, startSpans, plan.live.From, plan.live.To, true)
		inner = append(inner, q)
		args = append(args, a...)
	}
	return inner, args, true
}

// liveMessagePart is the part of a read of a slice's messages that comes
// from spans, over [from, to) or, with through, [from, to]: in the columns
// of messageParts, through the same message rule (startSpanJoin).
func liveMessagePart(sl IntegrationSlice, startSpans []string, from, to time.Time, through bool) (string, []any) {
	sliceSQL, sliceArgs := checkSliceClause(sl.Groups, from, to)
	join, args, cond := startSpanJoin(sl.Services, startSpans, from, to, true)
	gateSQL := ""
	if join != "" {
		gateSQL = " AND " + cond
	}
	end := "<"
	if through {
		end = "<="
	}
	args = append([]any{sl.Key}, args...)
	args = append(args, from, to)
	args = append(args, anyStrings(sl.Services)...)
	args = append(args, sliceArgs...)
	return fmt.Sprintf(`
		    SELECT toString(?) AS k, toStartOfHour(Timestamp) AS h, uniqState(TraceId) AS t,
		           uniqStateIf(TraceId, StatusCode = 'Error') AS e,
		           quantileTDigestState(0.95)(DurationNs) AS d, toUInt64(count()) AS n
		    FROM traces%s
		    WHERE Timestamp >= ? AND Timestamp %s ? AND ServiceName IN (%s)%s%s
		    GROUP BY h`, join, end, marks(len(sl.Services)), sliceSQL, gateSQL), args
}

// mergeRollupRows runs the parts of a rollup read (each a SELECT of k, h,
// t, e, d, n and, for minute rows, le and lx) and merges them per k: the
// totals, then the series on grid, where a bucket sums its units' distinct
// traces. Every k a part names gets an entry, traffic or not.
//
// Two plain reads, per unit and per slice. Not uniqMergeResample: on
// ClickHouse 24.8 merging stored uniq states with -Resample crashed the
// server (Illegal instruction).
func (s *Store) mergeRollupRows(ctx context.Context, g rollupGrain, inner []string, args []any, grid SeriesGrid) (map[string]rollupStat, error) {
	out := map[string]rollupStat{}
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
		return nil, fmt.Errorf("integration rollups: %w", err)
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
			return nil, err
		}
		st := rollupStat{SeriesStat: grid.Zero(), Errors: g.errors}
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
		return nil, err
	}

	failed := ""
	if grid.Failed {
		failed = ", toUInt64(uniqMerge(e)) AS errors"
	}
	rows, err = s.conn.Query(ctx, `
		SELECT k, h, toUInt64(uniqMerge(t)) AS traces`+failed+`
		FROM (`+union+`
		)
		GROUP BY k, h`, args...)
	if err != nil {
		return nil, fmt.Errorf("integration rollups by %s: %w", g.column, err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var at time.Time
		var n, errs uint64
		dest := []any{&key, &at, &n}
		if grid.Failed {
			dest = append(dest, &errs)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		if st, ok := out[key]; ok {
			st.Series[grid.index(at)] += int(n)
			if grid.Failed {
				st.Failed[grid.index(at)] += int(errs)
			}
		}
	}
	return out, rows.Err()
}

// rolledAllEntry is one shared read of every integration's rollups for a
// window: per integration key its numbers and the definition they were
// read for. done closes when the read finishes; a read that failed is not
// kept.
type rolledAllEntry struct {
	at    time.Time
	ttl   time.Duration
	done  chan struct{}
	stats map[string]rolledAll
	err   error
}

type rolledAll struct {
	def  string
	stat rollupStat
}

type rolledAllCache struct {
	mu      sync.Mutex
	entries map[string]*rolledAllEntry
}

// readAllRollups reads, for the window, every integration whose rollups
// cover it, in one read shared by everyone who asks for the same window
// within sharedReadTTL. A dashboard pass asks for its integrations ten at a
// time, and with a hundred and fifty integrations that was thirty rollup
// reads per window and refresh, each with a part per integration; it is
// now two, whoever asks and however many there are. Callers concurrent
// with the read wait for it rather than starting their own. Integrations
// whose current hour the minute rollups do not reach are left out and read
// per batch, where their live tail is read too. So is everything when the
// shared read fails: nil then, never an error.
func (s *Store) readAllRollups(ctx context.Context, g rollupGrain, from, to time.Time, grid SeriesGrid, mayStart bool) map[string]rolledAll {
	src := g.coverage.Load()
	if src == nil || len(*src) == 0 {
		return nil
	}
	start := from.UTC().Truncate(time.Minute)
	end := to.UTC().Truncate(time.Minute)
	key := fmt.Sprintf("%d|%s|%s|%d|%d|%d|%s|%d|%t", lateRecounts.any(), imclickhouse.TableFilterKey(ctx), g.table, start.Unix(), end.Unix(), grid.Start.Unix(), grid.Step, grid.N, grid.Failed)
	now := time.Now()
	c := &s.rolledAll
	c.mu.Lock()
	if e, ok := c.entries[key]; ok {
		select {
		case <-e.done:
			if now.Sub(e.at) < e.ttl {
				c.mu.Unlock()
				return e.stats
			}
		default:
			c.mu.Unlock()
			select {
			case <-e.done:
			case <-ctx.Done():
				return nil
			}
			return e.stats
		}
	}
	if !mayStart {
		c.mu.Unlock()
		return nil
	}
	e := &rolledAllEntry{at: now, ttl: sharedReadTTL(to.Sub(from).Round(time.Second)), done: make(chan struct{})}
	if c.entries == nil {
		c.entries = map[string]*rolledAllEntry{}
	}
	for k, old := range c.entries {
		select {
		case <-old.done:
			if now.Sub(old.at) >= old.ttl {
				delete(c.entries, k)
			}
		default:
		}
	}
	c.entries[key] = e
	c.mu.Unlock()

	// The read serves everyone waiting for it, so the request that
	// happened to start it hanging up does not end it.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	e.stats, e.err = s.readAllRollupsOnce(rctx, g, *src, from, to, grid)
	cancel()
	if e.err != nil {
		e.stats = nil
		c.mu.Lock()
		if c.entries[key] == e {
			delete(c.entries, key)
		}
		c.mu.Unlock()
	}
	close(e.done)
	return e.stats
}

func (s *Store) readAllRollupsOnce(ctx context.Context, g rollupGrain, coverage map[string]RollupCoverage, from, to time.Time, grid SeriesGrid) (map[string]rolledAll, error) {
	// Parts share their time range: the integrations whose coverage ends
	// at the same unit (nearly all of them) are one part, named by their
	// (IntegrationId, Definition) pairs.
	type span struct {
		table       string
		from, until time.Time
	}
	parts := map[span]rollupPart{}
	groups := map[span][]any{}
	var order []span
	defs := map[string]string{}
	for key, cov := range coverage {
		plan, ok := planRollups(g, key, cov.Definition, from, to)
		if !ok || plan.live != nil {
			continue
		}
		for _, p := range plan.parts {
			at := span{p.grain.table, p.from, p.until}
			if _, ok := groups[at]; !ok {
				order = append(order, at)
				parts[at] = p
			}
			groups[at] = append(groups[at], key, plan.def)
		}
		defs[key] = plan.def
	}
	if len(order) == 0 {
		return map[string]rolledAll{}, nil
	}
	errCols := ""
	if g.errors {
		errCols = ", LastErrorAt AS le, LastError AS lx"
	}
	var inner []string
	var args []any
	for _, at := range order {
		p, pairs := parts[at], groups[at]
		inner = append(inner, fmt.Sprintf(`
		    SELECT IntegrationId AS k, %[4]s AS h, Traces AS t, ErrorTraces AS e, Durations AS d, Spans AS n%[3]s
		    FROM %[2]s FINAL
		    WHERE (IntegrationId, Definition) IN (%[5]s) AND %[1]s >= ? AND %[1]s < ?`,
			p.grain.column, p.grain.table, errCols, p.bucket(), strings.TrimSuffix(strings.Repeat("(?, ?),", len(pairs)/2), ",")))
		args = append(args, pairs...)
		args = append(args, p.from, p.until)
	}
	read, err := s.mergeRollupRows(ctx, g, inner, args, grid)
	if err != nil {
		return nil, err
	}
	out := make(map[string]rolledAll, len(defs))
	for key, def := range defs {
		st, ok := read[key]
		if !ok {
			// Covered, and no traffic in the window.
			st = rollupStat{SeriesStat: grid.Zero(), Errors: g.errors}
		}
		out[key] = rolledAll{def: def, stat: st}
	}
	return out, nil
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
	start := from.UTC().Truncate(time.Minute)
	if !holdsSlice(cov.Definition, RollupDefinition(sl.Services, withoutEnvironment(sl.Groups))) || start.Before(cov.From) || to.Sub(cov.Until) > minuteRollupMaxLag {
		return nil, false, nil
	}
	def := cov.Definition
	until := to.UTC().Truncate(time.Minute)
	if cov.Until.Before(until) {
		until = cov.Until
	}
	rows, err := s.conn.Query(ctx, `
		SELECT DISTINCT `+withEnvironmentAliases("Environment", CurrentEnvironmentConfig())+` AS env
		FROM integration_minutely
		WHERE IntegrationId = ? AND Definition = ? AND Minute >= ? AND Minute < ?`,
		sl.Key, def, start, until)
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
	slice := RollupDefinition(sl.Services, withoutEnvironment(sl.Groups))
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
	if c, found := coverageFor(hourGrain.coverage, sl.Key); found && holdsSlice(c.Definition, slice) && !c.CompleteFrom.IsZero() {
		def = c.Definition
		start := c.CompleteFrom
		if start.Before(c.From) {
			start = c.From
		}
		if hours = clip(timeRange{start, c.Until}); hours.To.After(hours.From) {
			covered = append(covered, hours)
		}
	}
	if c, found := coverageFor(minuteGrain.coverage, sl.Key); found && holdsSlice(c.Definition, slice) && (def == "" || c.Definition == def) {
		def = c.Definition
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

// rolledMemberParts returns the parts of a rollup read of columns over
// [from, to] for a slice, covering the window the way the cards do
// (planRollups). ok is false when the rollups do not cover it with rows of the
// current shape.
func rolledMemberParts(sl IntegrationSlice, from, to time.Time, columns string) (parts []string, args []any, ok bool) {
	g, ok := grainFor(to.Sub(from))
	if !ok {
		return nil, nil, false
	}
	plan, ok := rollupWindow(g, sl, from, to)
	if !ok || plan.live != nil {
		return nil, nil, false
	}
	if cov, _ := coverageFor(g.coverage, sl.Key); cov.CompleteFrom.IsZero() || plan.start.Before(cov.CompleteFrom) {
		return nil, nil, false
	}
	for _, p := range plan.parts {
		parts = append(parts, fmt.Sprintf(`
		    SELECT %[3]s FROM %[1]s FINAL
		    WHERE IntegrationId = ? AND Definition = ? AND %[2]s >= ? AND %[2]s < ?`, p.grain.table, p.grain.column, columns))
		args = append(args, sl.Key, plan.def, p.from, p.until)
	}
	return parts, args, true
}

// RolledMemberCounts returns, per member service of a slice, the distinct
// traces of the slice it took part in over [from, to] and how many of them
// failed, from the rollups: what ServiceTraceCountsFiltered reads from
// spans. ok is false when the rollups do not cover the window
// (rolledMemberParts), and the caller reads spans.
func (s *Store) RolledMemberCounts(ctx context.Context, sl IntegrationSlice, from, to time.Time) (map[string][2]uint64, bool, error) {
	traces, errors, ok, err := s.rolledUniqMaps(ctx, sl, from, to, "MemberTraces", "MemberErrorTraces")
	if err != nil || !ok {
		return nil, ok, err
	}
	out := make(map[string][2]uint64, len(traces))
	for svc, n := range traces {
		out[svc] = [2]uint64{n, errors[svc]}
	}
	return out, true, nil
}

// RolledEdges returns the calls between a slice's members over [from,
// to] (a parent span in one member, its child in another) with the
// slice's traces that made each and those where either side failed, from
// the rollups: what ServiceEdges reads from spans, busiest first. ok is
// false when the rollups do not cover the window, and the caller reads
// spans.
func (s *Store) RolledEdges(ctx context.Context, sl IntegrationSlice, from, to time.Time) ([]ServiceEdgeRow, bool, error) {
	traces, errors, ok, err := s.rolledUniqMaps(ctx, sl, from, to, "EdgeTraces", "EdgeErrorTraces")
	if err != nil || !ok {
		return nil, ok, err
	}
	out := make([]ServiceEdgeRow, 0, len(traces))
	for key, n := range traces {
		src, dst, found := strings.Cut(key, "\x1f")
		if !found {
			continue
		}
		out = append(out, ServiceEdgeRow{Source: src, Target: dst, TraceCount: n, ErrorCount: errors[key]})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TraceCount != out[j].TraceCount {
			return out[i].TraceCount > out[j].TraceCount
		}
		return out[i].Source+out[i].Target < out[j].Source+out[j].Target
	})
	return out, true, nil
}

// KnownEdge is a call or hand-off between two of a slice's members that
// its hourly rollups hold, with the start of the last hour it was made
// in. Kind is EdgeKindLink for a hand-off and empty for a call.
type KnownEdge struct {
	Source, Target string
	Kind           string
	LastSeen       time.Time
}

// KnownEdges returns every call and hand-off between a slice's members in all the
// hours its rollups cover, whatever window is on screen: the shape of the
// integration when the window holds no traffic. It follows the
// integration's rules because the rollups do: rows are kept per
// definition (its members and conditions), so new rules read only hours
// rolled up under them, rebuilt in the background. The request's
// environment narrows it like every rollup read. Only hours in the current
// row shape are read (from CompleteFrom): an hour rolled before an upgrade
// has no hand-offs and the old reading of calls, and would draw a shape
// the cell no longer draws until it is rebuilt. ok is false when the
// rollups do not hold the slice's current definition (a reader who may
// see only some members has another one), or no hour of it is complete.
//
// One integration's hourly rows over at most MaxHistory: a few hundred
// small rows, where the same answer from spans was the ninety-day
// self-join the flow used to offer behind a button.
func (s *Store) KnownEdges(ctx context.Context, sl IntegrationSlice) ([]KnownEdge, bool, error) {
	if len(sl.Services) < 2 {
		return nil, true, nil
	}
	cov, ok := coverageFor(hourGrain.coverage, sl.Key)
	if !ok {
		return nil, false, nil
	}
	def := cov.Definition
	from := cov.CompleteFrom
	if from.Before(cov.From) {
		from = cov.From
	}
	if !holdsSlice(def, RollupDefinition(sl.Services, withoutEnvironment(sl.Groups))) || cov.CompleteFrom.IsZero() || !cov.Until.After(from) {
		return nil, false, nil
	}
	rows, err := s.conn.Query(ctx, `
		SELECT edge.1, edge.2, max(Hour)
		FROM (
		    SELECT Hour, EdgeTraces, LinkTraces FROM integration_hourly FINAL
		    WHERE IntegrationId = ? AND Definition = ? AND Hour >= ? AND Hour < ?
		)
		ARRAY JOIN arrayConcat(
		    arrayMap(k -> ('', k), mapKeys(finalizeAggregation(EdgeTraces))),
		    arrayMap(k -> (?, k), mapKeys(finalizeAggregation(LinkTraces)))) AS edge
		GROUP BY edge.1, edge.2`, sl.Key, def, from, cov.Until, EdgeKindLink)
	if err != nil {
		return nil, false, fmt.Errorf("known edges: %w", err)
	}
	defer rows.Close()
	var out []KnownEdge
	for rows.Next() {
		var kind, key string
		var at time.Time
		if err := rows.Scan(&kind, &key, &at); err != nil {
			return nil, false, err
		}
		src, dst, found := strings.Cut(key, "\x1f")
		if !found {
			continue
		}
		out = append(out, KnownEdge{Source: src, Target: dst, Kind: kind, LastSeen: at.UTC()})
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		if a.Target != b.Target {
			return a.Target < b.Target
		}
		return a.Kind < b.Kind
	})
	return out, true, nil
}

// rolledUniqMaps merges two uniqMap columns of a slice's rollup rows over
// the window (rolledMemberParts).
func (s *Store) rolledUniqMaps(ctx context.Context, sl IntegrationSlice, from, to time.Time, col, errCol string) (map[string]uint64, map[string]uint64, bool, error) {
	parts, args, ok := rolledMemberParts(sl, from, to, col+" AS t, "+errCol+" AS e")
	if !ok {
		return nil, nil, false, nil
	}
	var traces, errors map[string]uint64
	err := s.conn.QueryRow(ctx, `
		SELECT uniqMapMerge(t), uniqMapMerge(e)
		FROM (`+strings.Join(parts, "\n\t\t    UNION ALL")+`
		)`, args...).Scan(&traces, &errors)
	if err != nil {
		return nil, nil, false, fmt.Errorf("rolled %s: %w", col, err)
	}
	return traces, errors, true, nil
}
