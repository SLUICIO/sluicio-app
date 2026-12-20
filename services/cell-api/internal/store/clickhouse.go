// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Package store contains the cell-api's ClickHouse query layer. Each
// function maps cleanly to one of the API endpoints; the SQL is kept
// in a single place so it can be reviewed and tuned without touching
// the HTTP layer.
package store

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/facetmappings"
)

// Store exposes the read queries cell-api needs.
type Store struct {
	conn driver.Conn

	errorStats   errorStatsCache
	errorHistory errorHistoryCache
	series       seriesCache
	sliceStats   sliceStatCache
	envStats     sharedCache[map[string]SliceStat]
	linkEdges    sharedCache[[]ServiceEdgeRow]
	serviceEnvs  sharedCache[map[string][]EnvironmentVolume]
	attrKeys     sharedCache[[]AttributeKeysRow]
	services     servicesCache
	rolledAll    rolledAllCache
	errorDays    ErrorDayStore
}

// New returns a Store backed by the given ClickHouse connection.
func New(conn driver.Conn) *Store {
	return &Store{conn: conn}
}

// Conn exposes the underlying ClickHouse connection. Used by the
// servicetypes widget engine, which issues its own SQL but should
// share the same connection / pool as the rest of cell-api.
func (s *Store) Conn() driver.Conn {
	return s.conn
}

// ServiceRow is one row from the services-list query.
//
// Counts are at *trace* granularity — a trace is one logical unit of
// work, regardless of how many spans the service emitted within it.
// TraceCount is the number of distinct traces this service
// participated in over the window; ErrorTraceCount is the subset of
// those whose at-least-one span ended with status Error.
//
// FirstSeen is *all-time* across the whole table, not bounded by the
// listing's time range — so the value answers "when did we first
// hear from this service" rather than "when did it first send within
// this window". LastSeen and the counts are bounded by the window.
type ServiceRow struct {
	ServiceName      string
	ServiceNamespace string
	// FirstSeen is zero from ListServices — see the note there. Read
	// first_seen_at from the Postgres catalog instead.
	FirstSeen       time.Time
	LastSeen        time.Time
	TraceCount      uint64
	ErrorTraceCount uint64
}

// ListServices returns one row per service seen in the given range,
// most recently active first.
//
// Counts are approximate (uniq, not uniqExact). Exact distinct counting
// builds a hash set of every TraceId in the window, which is free at
// 21k traces and is not at 588k - the Services page went from instant at
// one hour to a visible wait at six, on the same nine services. The
// number is a magnitude in a table cell; HyperLogLog's ~0.5% is invisible
// there, and it stays exact at the low cardinalities where error counts
// live.
//
// No FirstSeen. It used to be joined in from a 30-day scan of the whole
// traces table on every call - ten read paths, every page render - and
// nothing read it: the Services handler takes first_seen_at from the
// Postgres catalog, and the reconciler that maintains it has its own
// query (DiscoverServices). The field stays on ServiceRow, zero-valued,
// rather than churning ten call sites.
func (s *Store) ListServices(ctx context.Context, from, to time.Time) ([]ServiceRow, error) {
	return s.ListServicesIn(ctx, from, to, nil)
}

// ListServicesIn is ListServices narrowed to some environments (#40): a
// service's traffic, errors and last-seen in them alone. None is every
// environment.
//
// The answer is shared with every reader of the same window length,
// environments and table filter for sharedReadTTL of the window (see
// servicesCache).
func (s *Store) ListServicesIn(ctx context.Context, from, to time.Time, envs []string) ([]ServiceRow, error) {
	key := servicesKey(imclickhouse.TableFilterKey(ctx), from, to, envs)
	now := time.Now()
	if rows, ok := s.services.lookup(key, now); ok {
		return rows, nil
	}
	rows, err := s.listServicesIn(ctx, from, to, envs)
	if err != nil {
		return nil, err
	}
	s.services.store(key, rows, sharedReadTTL(to.Sub(from)), now)
	return rows, nil
}

func (s *Store) listServicesIn(ctx context.Context, from, to time.Time, envs []string) ([]ServiceRow, error) {
	where := "Timestamp >= ? AND Timestamp <= ?"
	args := []any{from, to}
	if len(envs) > 0 {
		where += " AND (" + EnvironmentExprIn(SpansPrimaryMap) + ") IN (" + strings.TrimSuffix(strings.Repeat("?,", len(envs)), ",") + ")"
		for _, e := range envs {
			args = append(args, e)
		}
	}
	q := `
		SELECT
			ServiceName,
			any(ServiceNamespace)                        AS ServiceNamespace,
			max(Timestamp)                               AS LastSeen,
			toUInt64(uniq(TraceId))                      AS TraceCount,
			toUInt64(uniqIf(TraceId, StatusCode = 'Error')) AS ErrorTraceCount
		FROM traces
		WHERE ` + where + `
		GROUP BY ServiceName
		ORDER BY LastSeen DESC
		LIMIT 5000
	`
	rows, err := s.conn.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list services: %w", err)
	}
	defer rows.Close()

	var out []ServiceRow
	for rows.Next() {
		var r ServiceRow
		if err := rows.Scan(
			&r.ServiceName, &r.ServiceNamespace, &r.LastSeen,
			&r.TraceCount, &r.ErrorTraceCount,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ServiceDiscovery is one row returned by DiscoverServices: a service in
// one environment, the minimum the catalog reconciler needs to keep the
// Postgres services and service_environments tables in sync.
type ServiceDiscovery struct {
	ServiceName      string
	ServiceNamespace string
	// Environment is as sent, before the aliases; "" for none.
	Environment string
	FirstSeen        time.Time
	LastSeen         time.Time
}

// maxDiscoveredEnvironments bounds the environments one service is kept
// with, for an attribute that turns out to hold something unique per run.
const maxDiscoveredEnvironments = 100

// DiscoverServices returns the distinct services seen across `traces`,
// `logs`, and `metrics` over the given window, one row per environment they
// ran in, with their first / last telemetry times in that window. A service that only ever emits metrics
// (e.g. a RabbitMQ exporter) or only logs is registered in the catalog
// just like one that emits traces. This is what the catalog reconciler
// uses to upsert the persisted services list — it's intentionally
// simpler than ListServices (no counts) so the reconciler can run
// frequently. All three tables lead their sorting key with ServiceName,
// so the GROUP BY is index-friendly. Empty service names are skipped.
func (s *Store) DiscoverServices(ctx context.Context, from, to time.Time) ([]ServiceDiscovery, error) {
	part := func(table string) string {
		return `SELECT ServiceName, ServiceNamespace, ` + environmentRawExprIn(PrimaryMapOf(table)) + ` AS Env, Timestamp FROM ` + table + `
		        WHERE Timestamp >= ? AND Timestamp <= ? AND ServiceName != ''`
	}
	q := fmt.Sprintf(`
		SELECT ServiceName, Env,
		       any(ServiceNamespace) AS ServiceNamespace,
		       min(Timestamp)         AS FirstSeen,
		       max(Timestamp)         AS LastSeen
		FROM (
		    %s
		    UNION ALL
		    %s
		    UNION ALL
		    %s
		)
		GROUP BY ServiceName, Env
		ORDER BY ServiceName, LastSeen DESC
		LIMIT %d BY ServiceName`, part("traces"), part("logs"), part("metrics"), maxDiscoveredEnvironments)
	rows, err := s.conn.Query(ctx, q, from, to, from, to, from, to)
	if err != nil {
		return nil, fmt.Errorf("discover services: %w", err)
	}
	defer rows.Close()
	out := make([]ServiceDiscovery, 0)
	for rows.Next() {
		var r ServiceDiscovery
		if err := rows.Scan(&r.ServiceName, &r.Environment, &r.ServiceNamespace, &r.FirstSeen, &r.LastSeen); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LateDays returns the UTC days before before whose partitions of traces,
// logs or metrics received a part since since: telemetry that arrived late
// for its timestamp (a long job's root span exported when it ends, a
// collector replaying its buffer after an outage). A finished day only
// gets new parts when such data lands in it, or a merge or TTL its
// arrival set off, so this reads part metadata alone, no telemetry.
func (s *Store) LateDays(ctx context.Context, since, before time.Time) ([]time.Time, error) {
	rows, err := s.conn.Query(ctx, `
		SELECT DISTINCT partition
		FROM system.parts
		WHERE database = currentDatabase() AND table IN ('traces', 'logs', 'metrics') AND active
		  AND modification_time >= ? AND partition < ?
		ORDER BY partition`, since.UTC(), before.UTC().Format("2006-01-02"))
	if err != nil {
		return nil, fmt.Errorf("late days: %w", err)
	}
	defer rows.Close()
	var out []time.Time
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		if d, err := time.Parse("2006-01-02", p); err == nil {
			out = append(out, d)
		}
	}
	return out, rows.Err()
}

// LateMinute is a minute a service's spans reached late (late_spans), and
// when they last did.
type LateMinute struct {
	Service string
	Minute  time.Time
	Arrived time.Time
}

// LateMinutes returns the minutes of an organization's traces that spans
// reached late, after since: more than eight minutes behind their own
// timestamp, as ingest recorded it. It names the rows the rollups must
// count again.
func (s *Store) LateMinutes(ctx context.Context, org string, since time.Time) ([]LateMinute, error) {
	rows, err := s.conn.Query(ctx, `
		SELECT toString(ServiceName), Minute, max(ArrivedAt)
		FROM late_spans
		WHERE OrganizationId = ? AND ArrivedAt > toDateTime64(?, 3, 'UTC')
		GROUP BY ServiceName, Minute`, org, since.UTC().Format("2006-01-02 15:04:05.000"))
	if err != nil {
		return nil, fmt.Errorf("late minutes: %w", err)
	}
	defer rows.Close()
	var out []LateMinute
	for rows.Next() {
		var m LateMinute
		if err := rows.Scan(&m.Service, &m.Minute, &m.Arrived); err != nil {
			return nil, err
		}
		m.Minute, m.Arrived = m.Minute.UTC(), m.Arrived.UTC()
		out = append(out, m)
	}
	return out, rows.Err()
}

// ServiceAttribute is one (service, key, value) tuple observed in the
// recent telemetry window. Used by the catalog reconciler to feed
// service_resource_attributes — the local snapshot the policy
// resolver joins against for attribute-based access decisions.
type ServiceAttribute struct {
	ServiceName string
	Key         string
	Value       string
}

// DiscoverServiceResourceAttributes returns the distinct (service,
// resource-attribute-key, value) tuples seen over the window. Used
// by the catalog reconciler to populate the local
// service_resource_attributes table. The query reads from the
// traces table — logs and metrics carry the same ResourceAttributes
// shape (it's the OTel resource), so sampling traces is enough.
//
// Capped per (service, key), because the comment used to promise a cap
// the query did not have. Without one, a service carrying a churning
// k8s.pod.name returns every value it ever had in the window - thousands
// of rows per service, all loaded into memory here and then upserted,
// to describe an attribute whose current value is the only one anybody
// wanted.
// maxResourceAttrValuesPerKey bounds the long tail. The consumer keeps
// one value per key anyway (the map it builds is keyed by key), so this
// only ever discards values that were about to be overwritten - most
// recent first, so the one that survives is the current one.
const maxResourceAttrValuesPerKey = 5

func (s *Store) DiscoverServiceResourceAttributes(ctx context.Context, from, to time.Time) ([]ServiceAttribute, error) {
	// ARRAY JOIN over the Map directly yields (key, value) tuples in
	// lockstep — one row per map entry per source row. The previous
	// formulation with two parallel arrayJoin() calls produced an N²
	// cartesian product, then post-filtered with `value = expected`
	// to keep the matched N. At a service with 30 resource attributes
	// that's 900 rows of work per source row to keep 30; this version
	// does 30, period.
	const q = `
		SELECT ServiceName, kv.1 AS key, kv.2 AS value
		FROM traces
		ARRAY JOIN ResourceAttributes AS kv
		WHERE Timestamp >= ? AND Timestamp <= ?
		GROUP BY ServiceName, key, value
		ORDER BY ServiceName, key, max(Timestamp) DESC
		LIMIT ? BY ServiceName, key`
	rows, err := s.conn.Query(ctx, q, from, to, maxResourceAttrValuesPerKey)
	if err != nil {
		return nil, fmt.Errorf("discover service resource attributes: %w", err)
	}
	defer rows.Close()
	out := make([]ServiceAttribute, 0)
	for rows.Next() {
		var sa ServiceAttribute
		if err := rows.Scan(&sa.ServiceName, &sa.Key, &sa.Value); err != nil {
			return nil, err
		}
		out = append(out, sa)
	}
	return out, rows.Err()
}

// DistinctTraceCounts returns the number of distinct traces that touched
// any of the given services in the window, and the subset of those whose
// at-least-one span (within those services) ended with status Error.
//
// DistinctSpanNames returns the distinct span names seen across the given
// services within the window, most-frequent first, capped at `limit`. Used
// to suggest start/stage spans when building a trace-completion rule (so the
// user picks from what actually flows through the integration rather than
// typing blind).
// attrs (when non-empty) AND-s extra span-attribute predicates — e.g. an
// integration's attribute matchers — so the span vocabulary reflects only
// the matching rows.
func (s *Store) DistinctSpanNames(ctx context.Context, serviceNames []string, from, to time.Time, limit int, attrGroups [][]LogAttrFilter) ([]string, error) {
	if len(serviceNames) == 0 {
		return []string{}, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	placeholders := make([]string, len(serviceNames))
	args := make([]any, 0, len(serviceNames)+2)
	for i, n := range serviceNames {
		placeholders[i] = "?"
		args = append(args, n)
	}
	args = append(args, from, to)
	attrSQL := ""
	if clause, cargs := attrGroupsClause("SpanAttributes", attrGroups, from, to); clause != "" {
		attrSQL = " AND " + clause
		args = append(args, cargs...)
	}
	q := `
		SELECT SpanName
		FROM traces
		WHERE ServiceName IN (` + strings.Join(placeholders, ",") + `)
		  AND Timestamp >= ? AND Timestamp <= ?
		  AND SpanName != ''` + attrSQL + `
		GROUP BY SpanName
		ORDER BY count() DESC
		LIMIT ` + strconv.Itoa(limit)
	rows, err := s.conn.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("distinct span names: %w", err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// This is the integration-level count: unlike summing per-service
// TraceCount (ListServices), a trace that spans two of the integration's
// services is counted once here — matching what the Messages tab shows,
// which groups by TraceId.
// attrs (when non-empty) AND-s span-attribute predicates — e.g. an
// integration's attribute matchers — so the counts reflect only traces
// that have a matching span. Pass nil for no attribute filtering.
func (s *Store) DistinctTraceCounts(ctx context.Context, serviceNames []string, from, to time.Time, attrGroups [][]LogAttrFilter) (total uint64, errored uint64, err error) {
	if len(serviceNames) == 0 {
		return 0, 0, nil
	}
	args := []any{from, to}
	placeholders := make([]string, len(serviceNames))
	for i, name := range serviceNames {
		placeholders[i] = "?"
		args = append(args, name)
	}
	attrSQL := ""
	if clause, cargs := attrGroupsClause("SpanAttributes", attrGroups, from, to); clause != "" {
		attrSQL = " AND " + clause
		args = append(args, cargs...)
	}
	q := `
		SELECT
			toUInt64(uniqExact(TraceId)) AS total,
			toUInt64(uniqExactIf(TraceId, StatusCode = 'Error')) AS errored
		FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ?
		  AND ServiceName IN (` + strings.Join(placeholders, ",") + `)` + attrSQL
	if err := s.conn.QueryRow(ctx, q, args...).Scan(&total, &errored); err != nil {
		return 0, 0, fmt.Errorf("distinct trace counts: %w", err)
	}
	return total, errored, nil
}

// IntegrationTrafficSeries returns the distinct trace counts of a service
// set on grid, one integration at a time: the reference IntegrationSeries
// is compared with. Empty buckets stay zero, so a quiet integration renders
// a flat line instead of falling back to placeholder data. The org filter
// is applied centrally via ctx (Phase-2 additional_table_filters), same as
// the other trace reads. Returns a zero-filled series (never nil) on empty
// input or error so the caller can render honestly regardless.
//
// groups is the integration's conditions (nil for none): the series counts
// its own slice, and so follows an environment the read is narrowed to,
// rather than every trace its member services carried.
func (s *Store) IntegrationTrafficSeries(ctx context.Context, serviceNames []string, from, to time.Time, grid SeriesGrid, groups [][]LogAttrFilter) ([]int, error) {
	series := make([]int, grid.N) // zero-filled = honest "no traffic" default
	if len(serviceNames) == 0 || !to.After(from) {
		return series, nil
	}
	step := int64(grid.Step / time.Second)

	args := []any{from, to}
	placeholders := make([]string, len(serviceNames))
	for i, name := range serviceNames {
		placeholders[i] = "?"
		args = append(args, name)
	}
	sliceSQL, sliceArgs := checkSliceClause(groups, from, to)
	args = append(args, sliceArgs...)
	q := fmt.Sprintf(`
		SELECT toStartOfInterval(Timestamp, INTERVAL %d SECOND) AS bucket,
		       toUInt64(uniqExact(TraceId)) AS cnt
		FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ?
		  AND ServiceName IN (%s)%s
		GROUP BY bucket
		ORDER BY bucket ASC`, step, strings.Join(placeholders, ","), sliceSQL)
	rows, err := s.conn.Query(ctx, q, args...)
	if err != nil {
		return series, fmt.Errorf("integration traffic series: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var bucket time.Time
		var cnt uint64
		if err := rows.Scan(&bucket, &cnt); err != nil {
			return series, err
		}
		series[grid.index(bucket)] += int(cnt)
	}
	return series, rows.Err()
}

// CountDistinctTracesIn returns how many of the given trace_ids actually
// appear on the given services within [from,to]. Used to make the
// success-rate "delayed" count window-consistent: intersect the
// (sticky, all-time) open-delayed trace ids with the window's traffic so
// delayed can never exceed messages. Empty inputs → 0.
// ServiceTraceCountsFiltered returns, per service, the distinct trace
// count (total + errored) of traces that touch the service AND belong to
// an integration's attribute-matching set (a span anywhere in the trace,
// across the member services, satisfies every attribute matcher). Used for
// attribute-scoped flow-graph node counts. Keyed by service name; services
// with no matching traffic are omitted. Returns an empty map when attrs is
// empty (the caller should use the unfiltered per-service counts then).
func (s *Store) ServiceTraceCountsFiltered(ctx context.Context, services []string, from, to time.Time, attrGroups [][]LogAttrFilter) (map[string][2]uint64, error) {
	out := map[string][2]uint64{}
	if len(services) == 0 || len(attrGroups) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(services))
	for i := range services {
		placeholders[i] = "?"
	}
	in := strings.Join(placeholders, ",")
	args := []any{from, to}
	for _, n := range services {
		args = append(args, n)
	}
	// Subquery args: from, to, services, then attribute-clause args.
	args = append(args, from, to)
	for _, n := range services {
		args = append(args, n)
	}
	attrSQL := ""
	if clause, cargs := attrGroupsClause("SpanAttributes", attrGroups, from, to); clause != "" {
		attrSQL = " AND " + clause
		args = append(args, cargs...)
	}
	q := `
		SELECT ServiceName,
		       toUInt64(uniqExact(TraceId)) AS total,
		       toUInt64(uniqExactIf(TraceId, StatusCode = 'Error')) AS errored
		FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ?
		  AND ServiceName IN (` + in + `)
		  AND TraceId IN (
		      SELECT TraceId FROM traces
		      WHERE Timestamp >= ? AND Timestamp <= ?
		        AND ServiceName IN (` + in + `)` + attrSQL + `
		  )
		GROUP BY ServiceName`
	rows, err := s.conn.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("service trace counts filtered: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var total, errored uint64
		if err := rows.Scan(&name, &total, &errored); err != nil {
			return nil, err
		}
		out[name] = [2]uint64{total, errored}
	}
	return out, rows.Err()
}

// MemberTraceCounts is ServiceTraceCountsFiltered for an integration's
// slice, read from its rollups when they cover the window
// (RolledMemberCounts) and from spans when they do not or the read fails.
// The member list and the flow graph ask it on every view of an
// integration with conditions; from spans that walked every member span of
// the window.
func (s *Store) MemberTraceCounts(ctx context.Context, sl IntegrationSlice, from, to time.Time) (map[string][2]uint64, error) {
	if len(sl.Services) == 0 || len(sl.Groups) == 0 {
		return map[string][2]uint64{}, nil
	}
	if counts, ok, err := s.RolledMemberCounts(ctx, sl, from, to); err == nil && ok {
		return counts, nil
	}
	return s.ServiceTraceCountsFiltered(ctx, sl.Services, from, to, sl.Groups)
}

// IntegrationEdges is ServiceEdges for an integration's slice, read from
// its rollups when they cover the window (RolledEdges) and from spans when
// they do not or the read fails. The flow graph asks it on every view and
// refresh of an integration page; from spans it joined every member span
// of the window to its parent.
func (s *Store) IntegrationEdges(ctx context.Context, sl IntegrationSlice, from, to time.Time) ([]ServiceEdgeRow, error) {
	if len(sl.Services) < 2 {
		return nil, nil
	}
	if edges, ok, err := s.RolledEdges(ctx, sl, from, to); err == nil && ok {
		return edges, nil
	}
	return s.ServiceEdges(ctx, sl.Services, from, to, sl.Groups)
}

func (s *Store) CountDistinctTracesIn(ctx context.Context, serviceNames, traceIDs []string, from, to time.Time, attrGroups [][]LogAttrFilter) (uint64, error) {
	if len(serviceNames) == 0 || len(traceIDs) == 0 {
		return 0, nil
	}
	args := []any{from, to}
	svc := make([]string, len(serviceNames))
	for i, n := range serviceNames {
		svc[i] = "?"
		args = append(args, n)
	}
	tids := make([]string, len(traceIDs))
	for i, t := range traceIDs {
		tids[i] = "?"
		args = append(args, t)
	}
	attrSQL := ""
	if clause, cargs := attrGroupsClause("SpanAttributes", attrGroups, from, to); clause != "" {
		attrSQL = " AND " + clause
		args = append(args, cargs...)
	}
	q := `
		SELECT toUInt64(uniqExact(TraceId))
		FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ?
		  AND ServiceName IN (` + strings.Join(svc, ",") + `)
		  AND TraceId IN (` + strings.Join(tids, ",") + `)` + attrSQL
	var n uint64
	if err := s.conn.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count distinct traces in: %w", err)
	}
	return n, nil
}

// checkSliceClause renders a bound integration's conditions for the span
// reads a health check makes, so the check reads the slice the
// integration's status and Messages tab read - not every span of its
// member services. Empty (and no args) for a check with no conditions.
func checkSliceClause(groups [][]LogAttrFilter, from, to time.Time) (string, []any) {
	clause, args := attrGroupsClause("SpanAttributes", groups, from, to)
	if clause == "" {
		return "", nil
	}
	return " AND " + clause, args
}

// LatencyMsForServices returns the aggregate span duration in milliseconds
// over [from,to] for the given services, at the requested quantile (use
// 1.0 for max). samples is the span count behind the aggregate — 0 means no
// data (the caller treats that as "don't evaluate"). Powers the
// trace-latency ("response time > X") health check. groups is the bound
// integration's conditions (nil for none).
func (s *Store) LatencyMsForServices(ctx context.Context, serviceNames []string, quantile float64, from, to time.Time, groups [][]LogAttrFilter) (float64, uint64, error) {
	if len(serviceNames) == 0 {
		return 0, 0, nil
	}
	args := []any{quantile, from, to}
	svc := make([]string, len(serviceNames))
	for i, n := range serviceNames {
		svc[i] = "?"
		args = append(args, n)
	}
	sliceSQL, sliceArgs := checkSliceClause(groups, from, to)
	args = append(args, sliceArgs...)
	q := `
		SELECT quantile(?)(DurationNs) / 1e6 AS latency_ms, toUInt64(count()) AS samples
		FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ?
		  AND ServiceName IN (` + strings.Join(svc, ",") + `)` + sliceSQL
	var latencyMs float64
	var samples uint64
	if err := s.conn.QueryRow(ctx, q, args...).Scan(&latencyMs, &samples); err != nil {
		return 0, 0, fmt.Errorf("latency for services: %w", err)
	}
	return safeFloat(latencyMs), samples, nil
}

// errorSpanCondition renders the "this span is a failure" condition for
// failed-trace counting: StatusCode='Error', AND-ed with any attribute
// predicates (over span + resource attributes). Returns the condition
// SQL and its bind args — the caller must place those args FIRST when
// the condition sits in the SELECT clause (placeholder order).
func errorSpanCondition(attrs []LogAttrFilter) (string, []any) {
	cond := "StatusCode = 'Error'"
	var args []any
	for _, f := range attrs {
		c, a := attrClauseIn("SpanAttributes", f)
		cond += " AND " + c
		args = append(args, a...)
	}
	return cond, args
}

// CountErrorTracesForServices counts the distinct traces that have at
// least one error span on any of the given services within [from,to].
// Powers the trace_error alert evaluator ("alert when this integration
// has ≥ N failed traces in the last W minutes"). attrs narrow which
// error spans count (AND-ed span/resource attribute predicates; keys
// validated upstream via attrKeyRe); empty = any error span. groups is
// the bound integration's conditions (nil for none): an error counts
// when its span is in the integration's slice, as on its status.
func (s *Store) CountErrorTracesForServices(ctx context.Context, serviceNames []string, from, to time.Time, attrs []LogAttrFilter, groups [][]LogAttrFilter) (uint64, error) {
	if len(serviceNames) == 0 {
		return 0, nil
	}
	cond, condArgs := errorSpanCondition(attrs)
	// Placeholder order: the condition (SELECT clause) binds first, then
	// the Timestamp bounds, then the ServiceName IN-list, then the slice.
	args := append(condArgs, from, to)
	svc := make([]string, len(serviceNames))
	for i, n := range serviceNames {
		svc[i] = "?"
		args = append(args, n)
	}
	sliceSQL, sliceArgs := checkSliceClause(groups, from, to)
	args = append(args, sliceArgs...)
	// StatusCode also sits in WHERE, where ClickHouse filters on it before
	// reading the other columns: the condition alone in uniqExactIf made
	// every rule read every span of its scope and window, every 30 seconds,
	// when only the failed ones (a percent or two) can count. The slice
	// clause does not depend on which rows the outer query keeps, so the
	// count is the same.
	q := `
		SELECT toUInt64(uniqExactIf(TraceId, ` + cond + `))
		FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ? AND StatusCode = 'Error'
		  AND ServiceName IN (` + strings.Join(svc, ",") + `)` + sliceSQL
	var n uint64
	if err := s.conn.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count error traces for services: %w", err)
	}
	return n, nil
}

// ExceptionRow is one exception a failing span recorded (#42).
type ExceptionRow struct {
	Timestamp   time.Time
	ServiceName string
	TraceID     string
	Type        string
	Message     string
	Stacktrace  string
}

// LatestException returns the most recent exception recorded by a
// failing span on the given services within [from,to], read the same
// way the message list reads one: the span's exception event, else its
// exception.* attributes. groups is the bound integration's conditions
// (nil for none), as on CountErrorTracesForServices. ok is false when no
// failing span in scope recorded one.
func (s *Store) LatestException(ctx context.Context, serviceNames []string, from, to time.Time, groups [][]LogAttrFilter) (ExceptionRow, bool, error) {
	if len(serviceNames) == 0 {
		return ExceptionRow{}, false, nil
	}
	args := []any{from, to}
	svc := make([]string, len(serviceNames))
	for i, n := range serviceNames {
		svc[i] = "?"
		args = append(args, n)
	}
	sliceSQL, sliceArgs := checkSliceClause(groups, from, to)
	args = append(args, sliceArgs...)
	q := `
		SELECT Timestamp, ServiceName, TraceId,
		       ` + exceptionTypeExpr + `,
		       ` + exceptionMessageExpr + `,
		       if(ExceptionType != '',
		          EventsAttributes[indexOf(EventsName, 'exception')]['exception.stacktrace'],
		          SpanAttributes['exception.stacktrace'])
		FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ?
		  AND ServiceName IN (` + strings.Join(svc, ",") + `)
		  AND StatusCode = 'Error'
		  AND ` + exceptionTypeExpr + ` != ''` + sliceSQL + `
		ORDER BY Timestamp DESC
		LIMIT 1`
	rows, err := s.conn.Query(ctx, q, args...)
	if err != nil {
		return ExceptionRow{}, false, fmt.Errorf("latest exception: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		return ExceptionRow{}, false, rows.Err()
	}
	var r ExceptionRow
	if err := rows.Scan(&r.Timestamp, &r.ServiceName, &r.TraceID, &r.Type, &r.Message, &r.Stacktrace); err != nil {
		return ExceptionRow{}, false, fmt.Errorf("latest exception: %w", err)
	}
	return r, true, nil
}

// CountTracesMatchingAttrs counts the distinct traces that have at least
// one span matching ALL of attrs on any of the given services within
// [from,to], REGARDLESS of that span's status.
//
// The deliberate difference from CountErrorTracesForServices is the
// absence of `StatusCode = 'Error'`. That function ANDs its attrs onto
// the error condition, so it can only ever narrow the set of failures;
// this one can select a trace that succeeded and still reported a number
// worth alerting on (`documents.failed = 3` on an OK span).
//
// attrs must be non-empty — the caller validates it. An empty list here
// would count every trace in scope and quietly turn a span-attribute
// rule into a traffic rule.
//
// groups is the bound integration's conditions (nil for none).
func (s *Store) CountTracesMatchingAttrs(ctx context.Context, serviceNames []string, from, to time.Time, attrs []LogAttrFilter, groups [][]LogAttrFilter) (uint64, error) {
	if len(serviceNames) == 0 || len(attrs) == 0 {
		return 0, nil
	}
	cond := ""
	var condArgs []any
	for i, f := range attrs {
		c, a := attrClauseIn("SpanAttributes", f)
		if i > 0 {
			cond += " AND "
		}
		cond += c
		condArgs = append(condArgs, a...)
	}
	// Placeholder order: the condition (SELECT clause) binds first, then
	// the Timestamp bounds, then the ServiceName IN-list, then the slice.
	// Mirrors CountErrorTracesForServices.
	args := append(condArgs, from, to)
	svc := make([]string, len(serviceNames))
	for i, n := range serviceNames {
		svc[i] = "?"
		args = append(args, n)
	}
	sliceSQL, sliceArgs := checkSliceClause(groups, from, to)
	args = append(args, sliceArgs...)
	q := `
		SELECT toUInt64(uniqExactIf(TraceId, ` + cond + `))
		FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ?
		  AND ServiceName IN (` + strings.Join(svc, ",") + `)` + sliceSQL
	var n uint64
	if err := s.conn.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count traces matching attrs: %w", err)
	}
	return n, nil
}

// DistinctTraceCountsGated is DistinctTraceCounts restricted to traces
// that contain at least one of the given start spans — the start-span
// gate of a trace-completion rule ("only traces that begin with 'Start'
// are this integration's messages"). When startSpans is empty it is
// equivalent to DistinctTraceCounts. Errored = the gated subset whose
// at-least-one span ended with status Error.
func (s *Store) DistinctTraceCountsGated(ctx context.Context, serviceNames, startSpans []string, from, to time.Time, attrGroups [][]LogAttrFilter) (total uint64, errored uint64, err error) {
	if len(serviceNames) == 0 {
		return 0, 0, nil
	}
	if len(startSpans) == 0 {
		return s.DistinctTraceCounts(ctx, serviceNames, from, to, attrGroups)
	}
	// Arg order must follow the order the placeholders appear in the SQL
	// string: the start-span IN-list (in the SELECT) first, then any
	// attribute-matcher aggregates (also in the SELECT), then the
	// Timestamp bounds, then the ServiceName IN-list (both in WHERE).
	svcPlaceholders := make([]string, len(serviceNames))
	for i := range serviceNames {
		svcPlaceholders[i] = "?"
	}
	startPlaceholders := make([]string, len(startSpans))
	for i := range startSpans {
		startPlaceholders[i] = "?"
	}
	args := make([]any, 0, len(startSpans)+2+len(serviceNames))
	for _, name := range startSpans {
		args = append(args, name)
	}
	// The integration's DNF attribute predicate becomes a single per-trace
	// "has a span matching the predicate" aggregate that must hold (HAVING).
	attrAgg := ""
	attrHaving := ""
	if clause, cargs := attrGroupsClause("SpanAttributes", attrGroups, from, to); clause != "" {
		attrAgg = ",\n\t\t\t\tcountIf(" + clause + ") > 0 AS has_attr"
		attrHaving = " AND has_attr"
		args = append(args, cargs...)
	}
	args = append(args, from, to)
	for _, name := range serviceNames {
		args = append(args, name)
	}
	q := `
		SELECT
			toUInt64(count())                AS total,
			toUInt64(countIf(has_error))     AS errored
		FROM (
			SELECT
				TraceId,
				countIf(StatusCode = 'Error') > 0 AS has_error,
				countIf(SpanName IN (` + strings.Join(startPlaceholders, ",") + `)) > 0 AS has_start` + attrAgg + `
			FROM traces
			WHERE Timestamp >= ? AND Timestamp <= ?
			  AND ServiceName IN (` + strings.Join(svcPlaceholders, ",") + `)
			GROUP BY TraceId
			HAVING has_start` + attrHaving + `
		)`
	if err := s.conn.QueryRow(ctx, q, args...).Scan(&total, &errored); err != nil {
		return 0, 0, fmt.Errorf("gated distinct trace counts: %w", err)
	}
	return total, errored, nil
}

// ServiceStatsRow is the aggregate stats for one service. Counts are
// at trace granularity; latency percentiles are per-span (operation
// duration) since that's the right grain for "how slow is this
// service".
type ServiceStatsRow struct {
	ServiceNamespace string
	TraceCount       uint64
	ErrorTraceCount  uint64
	P50DurationNs    float64
	P95DurationNs    float64
}

// ServiceStats returns aggregate stats for a single service over the range.
func (s *Store) ServiceStats(ctx context.Context, service string, from, to time.Time) (ServiceStatsRow, error) {
	const q = `
		SELECT
			any(ServiceNamespace),
			toUInt64(uniqExact(TraceId)),
			toUInt64(uniqExactIf(TraceId, StatusCode = 'Error')),
			quantile(0.5)(DurationNs),
			quantile(0.95)(DurationNs)
		FROM traces
		WHERE ServiceName = ? AND Timestamp >= ? AND Timestamp <= ?
	`
	row := s.conn.QueryRow(ctx, q, service, from, to)
	var r ServiceStatsRow
	if err := row.Scan(&r.ServiceNamespace, &r.TraceCount, &r.ErrorTraceCount, &r.P50DurationNs, &r.P95DurationNs); err != nil {
		return ServiceStatsRow{}, fmt.Errorf("service stats: %w", err)
	}
	// quantile() over an empty result set returns NaN, which encoding/json
	// then refuses to serialize — leaving the API with a 200 + empty body
	// and the frontend with a "JSON.parse: unexpected end of data" crash.
	// Normalise to 0 so an empty window just shows zero latency.
	r.P50DurationNs = safeFloat(r.P50DurationNs)
	r.P95DurationNs = safeFloat(r.P95DurationNs)
	return r, nil
}

// ServiceStatsSeriesResult holds the per-bucket time series behind the
// service-detail golden-signal sparklines. All slices are Grid.N long and
// zero-filled for empty buckets. ErrorRate is a fraction (0..1) to
// match ServiceStatsRow; latencies are in milliseconds.
type ServiceStatsSeriesResult struct {
	Grid      SeriesGrid
	Traces    []int
	ErrorRate []float64
	P50Ms     []float64
	P95Ms     []float64
}

// ServiceStatsSeries returns the bucketed golden signals for a service
// over [from,to): distinct traces, error rate, and p50/p95 latency per
// bucket, on the grid of the dashboard's sparklines, so the line can name
// the time under the pointer the same way. One pass over `traces`.
func (s *Store) ServiceStatsSeries(ctx context.Context, service string, from, to time.Time) (ServiceStatsSeriesResult, error) {
	grid := SparklineGrid(from, to)
	res := ServiceStatsSeriesResult{
		Grid:      grid,
		Traces:    make([]int, grid.N),
		ErrorRate: make([]float64, grid.N),
		P50Ms:     make([]float64, grid.N),
		P95Ms:     make([]float64, grid.N),
	}
	if !to.After(from) {
		return res, nil
	}

	q := fmt.Sprintf(`
		SELECT toStartOfInterval(Timestamp, INTERVAL %d SECOND) AS bucket,
		       toUInt64(uniqExact(TraceId)) AS traces,
		       toUInt64(uniqExactIf(TraceId, StatusCode = 'Error')) AS err_traces,
		       quantile(0.5)(DurationNs) AS p50,
		       quantile(0.95)(DurationNs) AS p95
		FROM traces
		WHERE ServiceName = ? AND Timestamp >= ? AND Timestamp < ?
		GROUP BY bucket
		ORDER BY bucket ASC`, int64(grid.Step.Seconds()))
	rows, err := s.conn.Query(ctx, q, service, from, to)
	if err != nil {
		return res, fmt.Errorf("service stats series: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var bucket time.Time
		var traces, errTraces uint64
		var p50, p95 float64
		if err := rows.Scan(&bucket, &traces, &errTraces, &p50, &p95); err != nil {
			return res, err
		}
		idx := grid.index(bucket)
		res.Traces[idx] = int(traces)
		if traces > 0 {
			res.ErrorRate[idx] = float64(errTraces) / float64(traces)
		}
		res.P50Ms[idx] = safeFloat(p50) / 1_000_000
		res.P95Ms[idx] = safeFloat(p95) / 1_000_000
	}
	return res, rows.Err()
}

// ErrorTraceCountSince counts the distinct error traces for a service
// with Timestamp strictly after `since` (and up to `to`). Backs the
// "clear errors" acknowledgement: after the team clears errors, a
// service's effective error count is the number of NEW error traces
// since the acknowledgement watermark, so it reads healthy again until
// fresh failures arrive. Same error definition as everywhere else
// (uniqExactIf(TraceId, StatusCode='Error')). groups is a bound
// integration's conditions (nil for none), as in
// CountErrorTracesForServices.
func (s *Store) ErrorTraceCountSince(ctx context.Context, service string, since, to time.Time, attrs []LogAttrFilter, groups [][]LogAttrFilter) (uint64, error) {
	cond, condArgs := errorSpanCondition(attrs)
	sliceSQL, sliceArgs := checkSliceClause(groups, since, to)
	q := `
		SELECT toUInt64(uniqExactIf(TraceId, ` + cond + `))
		FROM traces
		WHERE ServiceName = ? AND Timestamp > ? AND Timestamp <= ? AND StatusCode = 'Error'` + sliceSQL
	args := append(condArgs, service, since, to)
	args = append(args, sliceArgs...)
	var n uint64
	if err := s.conn.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("error trace count since: %w", err)
	}
	return n, nil
}

// ErrorTraceCountSinceFiltered is ErrorTraceCountSince narrowed to an
// integration's slice of a service's traffic.
//
// It exists because an acknowledgement is recorded per SERVICE, while a
// service can carry many integrations (one Node-RED runtime emits every
// flow). Recounting a service's errors since the watermark and showing
// that on an integration page reports failures the integration does not
// own — which is the bug this scoping exists to close.
//
// Membership matches ServiceTraceCountsFiltered exactly: a trace belongs
// to the integration when SOME span of it, on SOME member service,
// satisfies the attribute predicate — then every error span of that
// trace on `service` counts. Diverging from that here (say, by AND-ing
// the attributes onto the error span itself) would make this number
// disagree with the trace count sitting beside it, which is the same
// class of contradiction, moved rather than fixed.
//
// attrGroups is DNF (OR of AND-groups) to mirror how integration
// matchers combine. Empty attrGroups is a programming error rather than
// a no-op — callers with no predicate want ErrorTraceCountSince — so it
// returns an error rather than silently counting everything.
func (s *Store) ErrorTraceCountSinceFiltered(
	ctx context.Context,
	service string,
	members []string,
	since, to time.Time,
	attrGroups [][]LogAttrFilter,
) (uint64, error) {
	if len(attrGroups) == 0 || len(members) == 0 {
		return 0, fmt.Errorf("error trace count since filtered: needs members and attribute groups")
	}
	placeholders := make([]string, len(members))
	for i := range members {
		placeholders[i] = "?"
	}
	in := strings.Join(placeholders, ",")

	// Placeholder order follows the SQL: outer service + bounds, then the
	// membership subquery's bounds + member list, then the attr clause.
	args := []any{service, since, to, since, to}
	for _, n := range members {
		args = append(args, n)
	}
	attrSQL := ""
	if clause, cargs := attrGroupsClause("SpanAttributes", attrGroups, since, to); clause != "" {
		attrSQL = " AND " + clause
		args = append(args, cargs...)
	}
	q := `
		SELECT toUInt64(uniqExactIf(TraceId, StatusCode = 'Error'))
		FROM traces
		WHERE ServiceName = ? AND Timestamp > ? AND Timestamp <= ?
		  AND TraceId IN (
		      SELECT TraceId FROM traces
		      WHERE Timestamp > ? AND Timestamp <= ?
		        AND ServiceName IN (` + in + `)` + attrSQL + `
		  )`
	var n uint64
	if err := s.conn.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("error trace count since filtered: %w", err)
	}
	return n, nil
}

// ServiceErrorStat is the per-service error summary behind the persistent
// "unacknowledged errors" feed: how many distinct error traces a service
// produced over the scanned window, when they first/last occurred, and a
// sample (the most recent) trace id to drill into.
type ServiceErrorStat struct {
	ServiceName   string
	ErrorTraces   uint64
	FirstErrorAt  time.Time
	LastErrorAt   time.Time
	SampleTraceID string
}

// ErrorTraceStatsByService returns, per service, the distinct error-trace
// count + first/last error time + the most-recent error trace id over
// [from, to]. Unlike the window-scoped error counts on the dashboards,
// the errors feed scans a broad retention window so an error stays
// surfaced until it's acknowledged (cleared), independent of the page's
// time selector. Same error definition as everywhere else (a span with
// StatusCode='Error').
// ErrorTraceStatsScoped is ErrorTraceStatsByService narrowed to one
// integration's slice: its member services AND its matcher predicate.
//
// The unscoped version groups by service, which cannot attribute an
// error to an integration when several share a runtime — an error in any
// one flow then counts against all of them, including flows the reader
// has no access to. Same service-centric assumption as #27 and #28, in
// the error path.
//
// An integration with no attribute matchers narrows nothing, so the
// answer equals the service-wide one and there is no special case.
func (s *Store) ErrorTraceStatsScoped(ctx context.Context, services []string, from, to time.Time, groups [][]LogAttrFilter) ([]ServiceErrorStat, error) {
	if len(services) == 0 {
		return nil, nil
	}
	ph := make([]string, len(services))
	for i := range services {
		ph[i] = "?"
	}
	// Only traces with an error span in the members are counted, so the
	// predicate's trace-level lookups gather those alone: over thirty days
	// of a busy integration with descendant rules, gathering every trace
	// read 25 GiB for a handful of errors.
	scopeArgs := []any{from, to}
	for _, n := range services {
		scopeArgs = append(scopeArgs, n)
	}
	scope := traceScope{
		sql:  "SELECT TraceId FROM traces WHERE Timestamp >= ? AND Timestamp <= ? AND StatusCode = 'Error' AND ServiceName IN (" + strings.Join(ph, ",") + ")",
		args: scopeArgs,
	}
	attrSQL, attrArgs := attrGroupsClauseWithin("SpanAttributes", groups, from, to, scope)
	predicate := ""
	if attrSQL != "" {
		predicate = " AND " + attrSQL
	}
	q := fmt.Sprintf(`
		SELECT ServiceName,
		       toUInt64(uniqExact(TraceId)) AS errs,
		       min(Timestamp) AS first_at,
		       max(Timestamp) AS last_at,
		       argMax(TraceId, Timestamp) AS sample
		FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ? AND StatusCode = 'Error'
		  AND ServiceName IN (%s)%s
		GROUP BY ServiceName`, strings.Join(ph, ","), predicate)

	args := make([]any, 0, 2+len(services)+len(attrArgs))
	args = append(args, from, to)
	for _, n := range services {
		args = append(args, n)
	}
	args = append(args, attrArgs...)

	rows, err := s.conn.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("error trace stats scoped: %w", err)
	}
	defer rows.Close()
	out := make([]ServiceErrorStat, 0)
	for rows.Next() {
		var st ServiceErrorStat
		if err := rows.Scan(&st.ServiceName, &st.ErrorTraces, &st.FirstErrorAt, &st.LastErrorAt, &st.SampleTraceID); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

func (s *Store) ErrorTraceStatsByService(ctx context.Context, from, to time.Time) ([]ServiceErrorStat, error) {
	const q = `
		SELECT ServiceName,
		       toUInt64(uniqExact(TraceId)) AS errs,
		       min(Timestamp) AS first_at,
		       max(Timestamp) AS last_at,
		       argMax(TraceId, Timestamp) AS sample
		FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ? AND StatusCode = 'Error'
		GROUP BY ServiceName`
	rows, err := s.conn.Query(ctx, q, from, to)
	if err != nil {
		return nil, fmt.Errorf("error trace stats by service: %w", err)
	}
	defer rows.Close()
	out := make([]ServiceErrorStat, 0)
	for rows.Next() {
		var st ServiceErrorStat
		if err := rows.Scan(&st.ServiceName, &st.ErrorTraces, &st.FirstErrorAt, &st.LastErrorAt, &st.SampleTraceID); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// ErrorTraceStatsByServiceDays is ErrorTraceStatsByService over [from,
// to) per UTC day, keyed by the day's midnight: the days the open-error
// history keeps (ErrorDayStore). A day with no errors has no entry.
func (s *Store) ErrorTraceStatsByServiceDays(ctx context.Context, from, to time.Time) (map[time.Time][]ServiceErrorStat, error) {
	const q = `
		SELECT toDate(Timestamp) AS d, ServiceName,
		       toUInt64(uniqExact(TraceId)) AS errs,
		       min(Timestamp) AS first_at,
		       max(Timestamp) AS last_at,
		       argMax(TraceId, Timestamp) AS sample
		FROM traces
		WHERE Timestamp >= ? AND Timestamp < ? AND StatusCode = 'Error'
		GROUP BY d, ServiceName`
	rows, err := s.conn.Query(ctx, q, from, to)
	if err != nil {
		return nil, fmt.Errorf("error trace stats by service and day: %w", err)
	}
	defer rows.Close()
	out := map[time.Time][]ServiceErrorStat{}
	for rows.Next() {
		var d time.Time
		var st ServiceErrorStat
		if err := rows.Scan(&d, &st.ServiceName, &st.ErrorTraces, &st.FirstErrorAt, &st.LastErrorAt, &st.SampleTraceID); err != nil {
			return nil, err
		}
		day := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
		out[day] = append(out[day], st)
	}
	return out, rows.Err()
}

// safeFloat replaces NaN / ±Inf with 0 so the value round-trips through
// encoding/json. Latency / quantile aggregates over empty rows come back
// as NaN from ClickHouse; in that case 0 is the meaningful display value.
func safeFloat(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

// SpanRow is the projection used by the recent-spans and search queries.
// Both ResourceAttributes (attached to the originating service /
// process) and SpanAttributes (attached to the individual operation)
// are exposed so callers can present them as one merged view —
// OpenTelemetry semantically treats both as "attributes about this
// span", and that's how users think about them.
type SpanRow struct {
	Timestamp          time.Time
	TraceID            string
	SpanID             string
	ParentSpanID       string
	ServiceName        string
	SpanName           string
	SpanKind           string
	StatusCode         string
	StatusMessage      string
	DurationNs         uint64
	ResourceAttributes map[string]string
	SpanAttributes     map[string]string
	// LinkTraceIDs / LinkSpanIDs are the spans this one links to: the
	// asynchronous hand-offs (a queue, a scheduled retry, a delayed
	// delivery) that a parent/child edge cannot express.
	//
	// EMPTY MEANS UNKNOWN, not "none". Links were not stored before
	// migration 0008 and there is no backfill, so a span ingested
	// earlier will always report none whether or not it had any. Any
	// reader drawing hand-offs has to say so rather than presenting
	// silence as an answer.
	LinkTraceIDs []string
	LinkSpanIDs  []string
	// LinksTotal is how many links the span carried before truncation at
	// ingest. Greater than len(LinkTraceIDs) means the rest were dropped
	// and the reader must say "showing N of M".
	LinksTotal uint32
	// Events are the span's events (issue #42): an exception is one,
	// named "exception" with exception.type / .message / .stacktrace.
	// Empty means "not recorded" for spans ingested before migration 0009.
	EventsTimestamp  []time.Time
	EventsName       []string
	EventsAttributes []map[string]string
	EventsTotal      uint32
}

// RecentSpans returns the most recent spans for a service in the range.
func (s *Store) RecentSpans(ctx context.Context, service string, from, to time.Time, limit int) ([]SpanRow, error) {
	const q = `
		SELECT
			Timestamp, TraceId, SpanId, ParentSpanId, ServiceName,
			SpanName, SpanKind, StatusCode, StatusMessage, DurationNs,
			ResourceAttributes, SpanAttributes,
			LinkTraceIds, LinkSpanIds, LinksTotal,
			EventsTimestamp, EventsName, EventsAttributes, EventsTotal
		FROM traces
		WHERE ServiceName = ? AND Timestamp >= ? AND Timestamp <= ?
		ORDER BY Timestamp DESC
		LIMIT ?
	`
	return s.querySpans(ctx, q, service, from, to, limit)
}

// failedFilterClause renders the optional WHERE applied after the
// matching/summary CTEs join, restricting results to traces that
// contain at least one Error-status span.
func failedFilterClause(onlyFailed bool) string {
	if onlyFailed {
		return "WHERE s.has_error = 1"
	}
	return ""
}

// MessageCursor is a keyset position for paging messages: the
// (first_match, TraceId) of the last row of a page. FirstMatchNano is
// when the message STARTED within the searched slice, in unix
// nanoseconds (integer comparison avoids a DateTime64 precision
// round-trip); TraceId is the unique tiebreaker. The next page is
// everything ordered strictly after.
//
// It follows the sort key, which is the first matching span. It used to
// be the LAST one while the column the reader sees showed the first: a
// list ordered by a number it does not display reads as a broken sort,
// and was one.
type MessageCursor struct {
	FirstMatchNano int64
	TraceID        string
}

// MessagesSearchParams is the parameter bag for SearchMessages — the
// structured-filter sibling of SearchTraces. The caller is expected
// to have already translated the UI's filter list into the bits and
// pieces this struct carries (clause fragments + scalar hints); see
// messageviews.Build for the canonical translation.
type MessagesSearchParams struct {
	From          time.Time
	To            time.Time
	Limit         int
	ServiceFilter []string
	OnlyFailed    bool
	StatusOK      bool
	// Clauses are extra predicates already in ClickHouse syntax,
	// AND-ed into the matching CTE's WHERE. Each clause carries its
	// own bind placeholders (`?`) which the corresponding Args fill.
	Clauses []string
	Args    []any
	// Before is the keyset cursor; nil = first page.
	Before *MessageCursor
	// PromotedKeys are attribute keys to surface per trace, in column
	// order (issue #23). Resolved against every span of the trace (of the
	// slice, with SliceSummary), not only the matched one: the span carrying a business value is
	// usually not the span the matcher selected, and requiring the two
	// to coincide would push that constraint onto the customer's flow
	// design. Capped by the caller; see integrations.MaxMessageColumns.
	PromotedKeys []string
	// ExcludeClauses hold the POSITIVE form of each negated filter row,
	// and turn into an anti-join rather than a flipped predicate.
	//
	// A negation over a MESSAGE is universal: "no step has rpc.service =
	// abc", not "some step does not". Applied to spans the way a positive
	// filter is, a negation would match any message with at least one
	// span lacking the attribute - which is nearly every message, for
	// nearly every negation, so the filter would look applied and sift
	// out almost nothing.
	//
	// The anti-join is deliberately NOT constrained by Clauses. A trace
	// with a span matching a positive row and a DIFFERENT span carrying
	// the excluded value must still be excluded; conjoining the two would
	// only exclude traces where one span did both.
	ExcludeClauses []string
	ExcludeArgs    []any
	// SliceSummary, when set, bounds each message's summary (duration,
	// span and service counts, promoted columns) to the spans of the
	// slice being read: ServiceFilter plus SliceClauses, which carry the
	// integration's conditions and the caller's access. An integration is
	// a slice, not a union of its services' traffic: when member A also
	// calls C, C's spans are not this integration's, and neither its
	// span count nor its attribute values belong in the row. Unset, the
	// summary reads the whole trace, as a global or service search wants.
	SliceSummary bool
	SliceClauses []string
	SliceArgs    []any
}

// promotedColumnSQL builds the aggregate expressions that resolve
// PromotedKeys inside a per-trace GROUP BY, plus the args they bind.
//
// This is cheap in a way worth stating: it goes in a CTE that already
// reads every span of every result trace and already groups by TraceId,
// so each key is one more aggregate over a pass that is happening
// regardless — no extra scan, no join.
//
// argMaxIf takes the value from the LAST span that carries the key.
// Consistent with matched_span_attrs, which is already argMax by
// timestamp, and it is the defensible answer when a key changes through
// a flow: the final state is what a reader wants. A span attribute wins
// over a resource attribute of the same name because it is specific to
// the operation, matching mergeAttributes in the API layer.
//
// The ordering key is (Timestamp, SpanId), not Timestamp alone, and that
// second element is the whole point. Timestamp is the span's START, so
// two spans that begin in the same instant tie — a fan-out emitted in
// one loop iteration, or any runtime whose clock is coarser than the
// nanosecond column that stores it. argMax over tied rows picks
// arbitrarily: stable within a query plan, and free to change when the
// parts underneath merge. That is exactly the defect that made a
// health check on httpcheck.status fire 69 times against a site that
// was up (issue #22), and a column that changes value on refresh
// without the data changing would be the same defect wearing different
// clothes. SpanId is an arbitrary tiebreak but a FIXED one, which is
// the property that matters.
func promotedColumnSQL(keys []string) (selects string, args []any) {
	if len(keys) == 0 {
		return "", nil
	}
	var b strings.Builder
	for i, k := range keys {
		b.WriteString(fmt.Sprintf(
			",\n\t\t           argMaxIf(if(has(SpanAttributes, ?), SpanAttributes[?], ResourceAttributes[?]), (Timestamp, SpanId), has(SpanAttributes, ?) OR has(ResourceAttributes, ?)) AS promoted_%d",
			i))
		args = append(args, k, k, k, k, k)
	}
	return b.String(), args
}

// SearchMessages is the structured-filter trace search. Behaves like
// SearchTraces but instead of one free-text needle it takes a list of
// already-built ClickHouse predicate fragments plus their arguments.
// Returns the same SearchTraceRow shape so the API layer is uniform.
//
// When the filter list is empty the result set is "every trace in the
// window" capped at limit, ordered most-recent-first — the UI uses
// this for the empty Messages view.
// buildMessagesSearchSQL compiles the message search into SQL + binds.
//
// Two aggregation passes rather than one, and the reason is memory. The
// single-pass version carried argMax(ResourceAttributes) and
// argMax(SpanAttributes) - two whole maps - in the aggregation state of
// EVERY TraceId in the window, and only then applied the LIMIT. A day of
// traffic on a busy service is millions of groups each holding a copy of
// both maps, which is how a customer's message search became
// "Memory limit (for query) exceeded" rather than a slow page.
//
// candidates aggregates only what the ordering and the filters need: a
// timestamp and an error flag, about sixteen bytes per trace. matching
// then reads the attributes for the survivors alone, so the expensive
// state exists for at most `limit` groups instead of the whole window.
//
// The predicates appear in both passes because matched_* must describe
// the spans that MATCHED, not every span in the trace - the same
// distinction matchedSpanIDsExpr encodes. Their binds are therefore
// repeated, and the order below is the order the statement reads them.
//
// argMax orders on (Timestamp, SpanId), not Timestamp alone. Spans in one
// trace routinely share a timestamp, and argMax then picks among the tied
// rows arbitrarily - which row depends on the read order, so the same
// search could report a different span on every reload. promotedColumnSQL
// already broke ties this way; these columns did not, and splitting the
// query is what made the two disagree in a test.
// exceptionTypeExpr and exceptionMessageExpr read a span's exception:
// the event it recorded (#42) first, then the exception.* span
// attributes some instrumentations set instead.
const (
	exceptionTypeExpr    = "if(ExceptionType != '', ExceptionType, SpanAttributes['exception.type'])"
	exceptionMessageExpr = "if(ExceptionType != '', ExceptionMessage, SpanAttributes['exception.message'])"
)

func buildMessagesSearchSQL(p MessagesSearchParams) (string, []any) {
	// The SCOPE - window and service allow-list - is kept separate from
	// the row predicates, because the exclusion subquery needs the scope
	// without them. It is also what keeps a message's absence explicable:
	// the anti-join looks only at spans the reader could have seen on
	// this page, so nothing disappears because of a step outside it.
	scopeClauses := []string{"Timestamp >= ? AND Timestamp <= ?"}
	scopeArgs := []any{p.From, p.To}
	if len(p.ServiceFilter) > 0 {
		placeholders := make([]string, len(p.ServiceFilter))
		for i, name := range p.ServiceFilter {
			placeholders[i] = "?"
			scopeArgs = append(scopeArgs, name)
		}
		scopeClauses = append(scopeClauses, "ServiceName IN ("+strings.Join(placeholders, ",")+")")
	}
	scope := strings.Join(scopeClauses, " AND ")

	where := strings.Join(append([]string{scope}, p.Clauses...), " AND ")
	whereArgs := append(append([]any{}, scopeArgs...), p.Args...)

	// The exclusion is a TRACE-level filter, so it belongs to the
	// candidate pass alone. The attribute pass is already restricted to
	// the candidates that survived it; repeating it there would
	// re-evaluate the subquery to remove nothing.
	//
	// One anti-join covers every negated row: excluding traces that have
	// a span matching A OR B is exactly "no span has A" AND "no span has
	// B", at one pass instead of one per row.
	candidateWhere := where
	candidateArgs := append([]any{}, whereArgs...)
	if len(p.ExcludeClauses) > 0 {
		candidateWhere += fmt.Sprintf(
			" AND TraceId NOT IN (SELECT TraceId FROM traces WHERE %s AND (%s))",
			scope, strings.Join(p.ExcludeClauses, " OR "))
		candidateArgs = append(candidateArgs, scopeArgs...)
		candidateArgs = append(candidateArgs, p.ExcludeArgs...)
	}

	// The status filter (err only / ok only) and the keyset cursor both
	// go in the candidate pass's HAVING so they apply BEFORE the LIMIT. A
	// post-JOIN status filter (an older design) shrinks a page below the
	// limit, which both hides matches beyond the first candidate window
	// and makes keyset pagination stop early. has_error is computed over
	// the matched spans and reused for display, so the filter and the
	// row's status pill always agree.
	havingConds := []string{}
	cursorArgs := []any{}
	switch {
	case p.OnlyFailed:
		havingConds = append(havingConds, "has_error = 1")
	case p.StatusOK:
		havingConds = append(havingConds, "has_error = 0")
	}
	if p.Before != nil {
		havingConds = append(havingConds, "(toUnixTimestamp64Nano(first_match) < ? OR (toUnixTimestamp64Nano(first_match) = ? AND TraceId < ?))")
		cursorArgs = append(cursorArgs, p.Before.FirstMatchNano, p.Before.FirstMatchNano, p.Before.TraceID)
	}
	having := ""
	if len(havingConds) > 0 {
		having = "HAVING " + strings.Join(havingConds, " AND ")
	}

	promotedSelects, promotedArgs := promotedColumnSQL(p.PromotedKeys)
	promotedOuter := ""
	for i := range p.PromotedKeys {
		promotedOuter += fmt.Sprintf(",\n\t\t    s.promoted_%d", i)
	}

	args := []any{}
	args = append(args, candidateArgs...) // candidates, incl. any exclusion
	args = append(args, cursorArgs...)    // candidates HAVING
	args = append(args, p.Limit)          // candidates LIMIT
	args = append(args, whereArgs...)     // matching, the same row predicates
	args = append(args, promotedArgs...)  // summary SELECT

	// The summary reads the page's messages from an hour before the
	// earliest to a day after the latest. Unbounded it looked the hundred
	// trace ids up in every stored day of the services: on a 2-CPU cell at
	// 120M spans 22M rows and up to 10 s for an hour's page of an
	// integration's messages, where the bound reads 0.4M. A trace that runs
	// longer than a day shows the part inside it. OrNull: with no
	// candidates min() is the epoch, and an hour before it overflowed
	// (Convert overflow), failing every search that found nothing.
	summaryWhere := "TraceId IN (SELECT TraceId FROM candidates)" +
		" AND Timestamp >= (SELECT minOrNull(first_match) FROM candidates) - INTERVAL 1 HOUR" +
		" AND Timestamp <= (SELECT maxOrNull(first_match) FROM candidates) + INTERVAL 1 DAY"
	if p.SliceSummary {
		if len(p.ServiceFilter) > 0 {
			summaryWhere += " AND ServiceName IN (" + strings.TrimSuffix(strings.Repeat("?,", len(p.ServiceFilter)), ",") + ")"
			for _, name := range p.ServiceFilter {
				args = append(args, name)
			}
		}
		for _, c := range p.SliceClauses {
			summaryWhere += " AND (" + c + ")"
		}
		args = append(args, p.SliceArgs...)
	}

	sql := fmt.Sprintf(`
		WITH candidates AS (
		    -- first_match is when this message started in the slice being
		    -- searched: the earliest span that satisfied the query, inside
		    -- the window and the services the reader may see. It is both
		    -- the sort key and the time the row shows, because a list
		    -- ordered by one number while displaying another reads as a
		    -- broken sort, and was one.
		    SELECT TraceId,
		           min(Timestamp)                    AS first_match,
		           countIf(StatusCode = 'Error') > 0 AS has_error
		    FROM traces
		    WHERE %s
		    GROUP BY TraceId
		    %s
		    ORDER BY first_match DESC, TraceId DESC
		    LIMIT ?
		),
		matching AS (
		    SELECT TraceId,
		           argMax(ServiceName, (Timestamp, SpanId))        AS matched_service,
		           argMax(SpanName, (Timestamp, SpanId))           AS matched_span_name,
		           argMax(ResourceAttributes, (Timestamp, SpanId)) AS matched_resource_attrs,
		           argMax(SpanAttributes, (Timestamp, SpanId))     AS matched_span_attrs,
		           %s                                              AS matched_span_ids,
		           -- What failed (#42): the first exception an ERRORING
		           -- span recorded. The same spans has_error is computed
		           -- over (scope and predicates), so a message never names
		           -- an exception from a step the reader cannot see. Here
		           -- rather than in candidates, which must not touch the
		           -- attribute maps.
		           argMinIf(`+exceptionTypeExpr+`, Timestamp,
		                    StatusCode = 'Error' AND `+exceptionTypeExpr+` != '') AS exception_type,
		           argMinIf(`+exceptionMessageExpr+`, Timestamp,
		                    StatusCode = 'Error' AND `+exceptionTypeExpr+` != '') AS exception_message
		    FROM traces
		    WHERE TraceId IN (SELECT TraceId FROM candidates) AND %s
		    GROUP BY TraceId
		),
		summary AS (
		    SELECT TraceId,
		           min(Timestamp)                                                                                     AS span_start,
		           (max(toUnixTimestamp64Nano(Timestamp) + DurationNs) - min(toUnixTimestamp64Nano(Timestamp))) / 1000000 AS duration_ms,
		           toUInt64(count())                                                                                  AS total_spans,
		           toUInt64(length(arrayDistinct(groupArray(ServiceName))))                                           AS service_count%s
		    FROM traces
		    WHERE %s
		    GROUP BY TraceId
		)
		SELECT
		    s.TraceId,
		    c.first_match AS trace_start,
		    s.duration_ms,
		    c.has_error,
		    s.total_spans,
		    s.service_count,
		    m.matched_service,
		    m.matched_span_name,
		    m.matched_resource_attrs,
		    m.matched_span_attrs,
		    m.matched_span_ids,
		    m.exception_type,
		    m.exception_message,
		    c.first_match%s
		FROM summary AS s
		INNER JOIN matching AS m ON s.TraceId = m.TraceId
		INNER JOIN candidates AS c ON s.TraceId = c.TraceId
		ORDER BY c.first_match DESC, c.TraceId DESC
	`, candidateWhere, having, matchedSpanIDsExpr(len(p.Clauses) > 0), where, promotedSelects, summaryWhere, promotedOuter)

	return sql, args
}

func (s *Store) SearchMessages(ctx context.Context, p MessagesSearchParams) ([]SearchTraceRow, error) {
	sql, args := buildMessagesSearchSQL(p)

	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("search messages: %w", err)
	}
	defer rows.Close()

	var out []SearchTraceRow
	for rows.Next() {
		var r SearchTraceRow
		// The promoted values are scanned into a slice sized to the
		// request, then addressed positionally — the query built one
		// column per key in the same order, so index i is key i.
		promoted := make([]string, len(p.PromotedKeys))
		dest := []any{
			&r.TraceID, &r.TraceStart, &r.DurationMs, &r.HasError,
			&r.TotalSpans, &r.ServiceCount,
			&r.MatchedService, &r.MatchedSpanName,
			&r.MatchedResourceAttrs, &r.MatchedSpanAttrs,
			&r.MatchedSpanIDs,
			&r.ExceptionType, &r.ExceptionMessage,
			&r.FirstMatch,
		}
		for i := range promoted {
			dest = append(dest, &promoted[i])
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		r.Promoted = promoted
		out = append(out, r)
	}
	return out, rows.Err()
}

// AttributeKeysRow is one entry in the attribute-key catalog. Source is
// either "span" or "resource" — useful for the UI to badge each key
// with where it comes from.
type AttributeKeysRow struct {
	Key      string
	Source   string
	UseCount uint64
}

// SignalUsageRow is one service's row/byte footprint for a signal in a
// window — the raw material of the usage report's "what could you trim"
// nudges.
type SignalUsageRow struct {
	ServiceName string
	Rows        uint64
}

// RowsByService counts rows per service in the window for one signal
// table ("logs" or "traces"). Backs the usage report.
func (s *Store) RowsByService(ctx context.Context, table string, from, to time.Time) ([]SignalUsageRow, error) {
	if table != "logs" && table != "traces" && table != "metrics" {
		return nil, fmt.Errorf("rows by service: unsupported table %q", table)
	}
	q := fmt.Sprintf(`
		SELECT ServiceName, toUInt64(count()) AS rows
		FROM %s
		WHERE Timestamp >= ? AND Timestamp <= ?
		GROUP BY ServiceName
		ORDER BY rows DESC`, table)
	rows, err := s.conn.Query(ctx, q, from, to)
	if err != nil {
		return nil, fmt.Errorf("rows by service (%s): %w", table, err)
	}
	defer rows.Close()
	var out []SignalUsageRow
	for rows.Next() {
		var r SignalUsageRow
		if err := rows.Scan(&r.ServiceName, &r.Rows); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TableAvgRowBytes returns the average COMPRESSED on-disk bytes per row
// of one telemetry table (system.tables total_bytes / total_rows) — the
// honest basis for "this data costs you ~X MB/day" estimates. Returns 0
// when the table is empty.
func (s *Store) TableAvgRowBytes(ctx context.Context, table string) (float64, error) {
	if table != "logs" && table != "traces" && table != "metrics" {
		return 0, fmt.Errorf("avg row bytes: unsupported table %q", table)
	}
	const q = `
		SELECT toUInt64(coalesce(total_bytes, 0)), toUInt64(coalesce(total_rows, 0))
		FROM system.tables
		WHERE database = currentDatabase() AND name = ?`
	var bytes, rows uint64
	if err := s.conn.QueryRow(ctx, q, table).Scan(&bytes, &rows); err != nil {
		return 0, fmt.Errorf("avg row bytes (%s): %w", table, err)
	}
	if rows == 0 {
		return 0, nil
	}
	return float64(bytes) / float64(rows), nil
}

// DistinctErrorTypes returns the error identifiers observed on error
// spans in the window — the type of the span's recorded exception event
// (#42), else an exception.type span attribute, else the span's
// StatusMessage — most frequent first. Backs
// the message-search error-type picker: the set isn't static (it's
// whatever the org's telemetry emits), so the UI offers the observed
// values with a free-text fallback.
func (s *Store) DistinctErrorTypes(ctx context.Context, from, to time.Time, limit int) ([]string, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	const q = `
		SELECT etype, toUInt64(count()) AS uses FROM (
		    SELECT multiIf(ExceptionType != '', ExceptionType, SpanAttributes['exception.type'] != '', SpanAttributes['exception.type'], StatusMessage) AS etype
		    FROM traces
		    WHERE Timestamp >= ? AND Timestamp <= ? AND StatusCode = 'Error'
		)
		WHERE etype != ''
		GROUP BY etype
		ORDER BY uses DESC, etype ASC
		LIMIT ?
	`
	rows, err := s.conn.Query(ctx, q, from, to, limit)
	if err != nil {
		return nil, fmt.Errorf("distinct error types: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var etype string
		var uses uint64
		if err := rows.Scan(&etype, &uses); err != nil {
			return nil, err
		}
		out = append(out, etype)
	}
	return out, rows.Err()
}

// DistinctAttributeKeys returns the attribute keys recently seen on
// spans in the given window, deduplicated across the SpanAttributes
// and ResourceAttributes maps. The query reads a bounded recent sample
// (LIMIT inside the subquery) so the cost stays predictable.
//
// The UI uses this to populate the "payload field path" picker — so
// users can choose orderId, http.route, file.name, etc. without
// having to remember them.
func (s *Store) DistinctAttributeKeys(ctx context.Context, from, to time.Time, sampleLimit int) ([]AttributeKeysRow, error) {
	// sampleLimit is accepted for call-site compatibility and no longer
	// caps anything: the keys are aggregated over the window rather than
	// sampled from it. Kept rather than removed from the signature so
	// this change is one query, not a fan-out across callers.
	_ = sampleLimit
	const q = `
		SELECT key, source, toUInt64(count()) AS uses FROM (
		    SELECT arrayJoin(k) AS key, 'span' AS source
		    FROM (
		        SELECT SpanAttributes.keys AS k FROM traces
		        WHERE Timestamp >= ? AND Timestamp <= ?
		        LIMIT ?
		    )
		    UNION ALL
		    SELECT arrayJoin(k) AS key, 'resource' AS source
		    FROM (
		        SELECT ResourceAttributes.keys AS k FROM traces
		        WHERE Timestamp >= ? AND Timestamp <= ?
		        LIMIT ?
		    )
		)
		GROUP BY key, source
		ORDER BY uses DESC, key ASC
		LIMIT 200
	`
	rows, err := s.conn.Query(ctx, q, from, to, sampleLimit, from, to, sampleLimit)
	if err != nil {
		return nil, fmt.Errorf("distinct attribute keys: %w", err)
	}
	defer rows.Close()
	var out []AttributeKeysRow
	for rows.Next() {
		var r AttributeKeysRow
		if err := rows.Scan(&r.Key, &r.Source, &r.UseCount); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DistinctAttributeKeysScoped is the integration-scoped form of
// DistinctAttributeKeys: it returns the attribute keys (span + resource)
// seen on traces that flow through the given services AND match the
// integration's DNF attribute predicate, in the window. Powers the
// payload-field typeahead on an integration's Messages tab, so the user
// only sees attributes that actually appear within *that* integration
// rather than the whole org's vocabulary.
//
// The scope predicate (ServiceName IN … AND the matcher groups) is applied
// inside each LIMIT-bounded subquery so the sample is drawn from matching
// rows, not the global stream — same scoping shape as DistinctSpanNames.
//
// The answer is shared between readers of the same slice and window
// length for sharedReadTTL: the editors on an integration's settings ask
// for thirty days of it on every open, two at a time, and an
// integration's attribute names change far more slowly than that.
func (s *Store) DistinctAttributeKeysScoped(ctx context.Context, serviceNames []string, from, to time.Time, sampleLimit int, attrGroups [][]LogAttrFilter) ([]AttributeKeysRow, error) {
	if len(serviceNames) == 0 {
		return []AttributeKeysRow{}, nil
	}
	sorted := slices.Sorted(slices.Values(serviceNames))
	key := servicesKey(imclickhouse.TableFilterKey(ctx), from, to, sorted) + "|" + groupsKey(attrGroups)
	now := time.Now()
	if rows, ok := s.attrKeys.lookup(key, now, cloneAttrKeys); ok {
		return rows, nil
	}
	rows, err := s.distinctAttributeKeysScoped(ctx, serviceNames, from, to, sampleLimit, attrGroups)
	if err != nil {
		return nil, err
	}
	s.attrKeys.store(key, rows, sharedReadTTL(to.Sub(from)), now, cloneAttrKeys)
	return rows, nil
}

func (s *Store) distinctAttributeKeysScoped(ctx context.Context, serviceNames []string, from, to time.Time, sampleLimit int, attrGroups [][]LogAttrFilter) ([]AttributeKeysRow, error) {
	// sampleLimit is accepted for call-site compatibility and no longer
	// caps anything: the keys are aggregated over the window rather than
	// sampled from it. Kept rather than removed from the signature so
	// this change is one query, not a fan-out across callers.
	_ = sampleLimit
	placeholders := make([]string, len(serviceNames))
	svcArgs := make([]any, 0, len(serviceNames))
	for i, n := range serviceNames {
		placeholders[i] = "?"
		svcArgs = append(svcArgs, n)
	}
	svcIn := "ServiceName IN (" + strings.Join(placeholders, ",") + ")"
	// The matcher predicate is evaluated against SpanAttributes (and the
	// ServiceName column for service.name conditions) — same as the other
	// integration-scoped span queries.
	attrSQL := ""
	var attrArgs []any
	if clause, cargs := attrGroupsClause("SpanAttributes", attrGroups, from, to); clause != "" {
		attrSQL = " AND " + clause
		attrArgs = cargs
	}
	// Aggregated over the window, NOT over a sample of its rows.
	//
	// This used to read `LIMIT <sampleLimit>` rows and take their keys.
	// The traces table is ordered by (ServiceName, SpanName, …), so an
	// unordered LIMIT returns the first granules: two thousand rows of
	// the SAME span name. Every key came back with a use count of
	// exactly the sample size, and any attribute carried by a different
	// KIND of span in the same integration was invisible — the picker
	// simply did not offer it, with nothing on screen to say why.
	//
	// It also made the count a lie. The number shown beside each key was
	// the sample cap, so ranking by "how many spans carry this" ranked
	// nothing, and a key on three spans looked as common as one on every
	// span.
	//
	// Reading the two attribute columns over the window is what the rest
	// of this file already does for windowed counts, and it is a
	// columnar read of two columns rather than of rows.
	//
	// Only the maps' keys are read (the .keys subcolumns, as
	// ServiceProfiles does). mapKeys(m) reads the whole map, values and
	// all, and the values are most of it: thirty days of one integration
	// read 16-22 GiB that way on a cell in use, mostly resource
	// attribute values nothing here looks at.
	q := `
		SELECT key, source, toUInt64(count()) AS uses FROM (
		    SELECT arrayJoin(SpanAttributes.keys)     AS key, 'span' AS source
		    FROM traces
		    WHERE ` + svcIn + ` AND Timestamp >= ? AND Timestamp <= ?` + attrSQL + `
		    UNION ALL
		    SELECT arrayJoin(ResourceAttributes.keys) AS key, 'resource' AS source
		    FROM traces
		    WHERE ` + svcIn + ` AND Timestamp >= ? AND Timestamp <= ?` + attrSQL + `
		)
		GROUP BY key, source
		ORDER BY uses DESC, key ASC
		LIMIT 200
	`
	// Both halves take the same args in the same order:
	// service names…, from, to, matcher args…
	args := make([]any, 0, (len(svcArgs)+len(attrArgs)+2)*2)
	for i := 0; i < 2; i++ {
		args = append(args, svcArgs...)
		args = append(args, from, to)
		args = append(args, attrArgs...)
	}
	rows, err := s.conn.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("distinct attribute keys (scoped): %w", err)
	}
	defer rows.Close()
	var out []AttributeKeysRow
	for rows.Next() {
		var r AttributeKeysRow
		if err := rows.Scan(&r.Key, &r.Source, &r.UseCount); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SearchTraceRow is one row in the SearchTraces result: a full trace
// summary plus a representative snapshot from the matching span
// (which service the match came from, what the span was called, and
// the merged resource + span attributes — so the UI can show the
// matching file.name / http.route / messaging.destination as chips).
type SearchTraceRow struct {
	TraceID              string
	TraceStart           time.Time
	DurationMs           float64
	HasError             bool
	TotalSpans           uint64
	ServiceCount         uint64
	MatchedService       string
	MatchedSpanName      string
	MatchedResourceAttrs map[string]string
	MatchedSpanAttrs     map[string]string
	// MatchedSpanIDs are the spans that actually satisfied the search
	// predicate, oldest first, so the trace view can open on the span the
	// user was looking for instead of making them hunt for it.
	//
	// EMPTY when the search carried no span-level predicate — "every
	// trace in the last hour" matches every span, and highlighting all of
	// them says nothing. Empty here means "no opinion", and the trace
	// view keeps its own default selection.
	//
	// Capped (see matchedSpanIDsExpr): a caller that wants every span in
	// a trace should fetch the trace.
	MatchedSpanIDs []string
	// ExceptionType and ExceptionMessage name the first exception a
	// failing span in the searched slice recorded (#42): its exception
	// event, else exception.* span attributes. Empty when none did, and
	// always empty from SearchTraces.
	ExceptionType    string
	ExceptionMessage string
	// FirstMatch is when the message started within the slice that was
	// searched: the earliest span satisfying the query, in the window
	// and in the services the reader may see. It is the keyset cursor
	// key AND the time SearchMessages returns as TraceStart, so the
	// order and the column agree. Unset (zero) by SearchTraces, which
	// does not paginate.
	FirstMatch time.Time
	// Promoted holds the values of MessagesSearchParams.PromotedKeys, in
	// the same order, one entry per requested key. An entry is the empty
	// string when no span in the trace carried that key — a blank cell,
	// not a missing column, because a column that disappears on some
	// rows makes a table unreadable. Nil when none were requested.
	Promoted []string
}

// matchedSpanIDsExpr builds the aggregate that collects matching span
// ids inside the `matching` CTE, oldest first.
//
// hasPredicate=false yields a typed empty array rather than the real
// aggregate: with no predicate every span in the window "matches", and
// both the work and the answer would be pointless.
//
// The two caps are deliberate and different. groupArray(1000) bounds
// what a single trace can pull into memory — a runaway fan-out trace
// must not be able to make this query expensive. The arraySlice then
// keeps only the first 50, which is what actually crosses the wire: the
// UI selects one span and highlights the rest, and nobody navigates a
// 1000-item highlight list. Sorting happens between the two, so the 50
// are genuinely the oldest matches and not an arbitrary 50.
//
// arrayDistinct is NOT cosmetic. `traces` holds one ROW per write, and
// the same span legitimately appears several times before ClickHouse
// merges the parts — a real local trace showed 20 rows for 4 spans. The
// aggregate collects rows, so without deduping a handful of repeatedly
// written spans could fill all 50 slots and push genuine later matches
// out of the response entirely. It runs after the sort because it keeps
// first-occurrence order, which is what makes "oldest first" survive.
func matchedSpanIDsExpr(hasPredicate bool) string {
	if !hasPredicate {
		return "CAST([], 'Array(String)')"
	}
	return "arraySlice(arrayDistinct(arrayMap(t -> t.2, arraySort(t -> t.1, groupArray(1000)((Timestamp, SpanId))))), 1, 50)"
}

// SearchTraces runs a case-insensitive search across span attributes
// and surfaces matching traces (not spans) within the supplied range.
//
// onlyFailed restricts the result to traces that contain at least
// one Error-status span — useful for "show me what's failing"
// without having to scan everything.
// accessClause is an optional extra predicate AND-ed into the matching
// CTE, carrying its own `?` binds in accessArgs. It exists because a
// caller's reach is not always expressible as a list of service names:
// a grant of one integration on a shared runtime is a SLICE of that
// service's traffic, and passing the member services alone would return
// every sibling flow (issue #28). Empty means no extra restriction.
func (s *Store) SearchTraces(ctx context.Context, q string, from, to time.Time, limit int, serviceFilter []string, onlyFailed bool, accessClause string, accessArgs []any) ([]SearchTraceRow, error) {
	var serviceFilterClause string
	var serviceFilterArgs []any
	if len(serviceFilter) > 0 {
		placeholders := make([]string, len(serviceFilter))
		for i, name := range serviceFilter {
			placeholders[i] = "?"
			serviceFilterArgs = append(serviceFilterArgs, name)
		}
		serviceFilterClause = " AND ServiceName IN (" + strings.Join(placeholders, ",") + ")"
	}
	if strings.TrimSpace(accessClause) != "" {
		serviceFilterClause += " AND " + accessClause
		serviceFilterArgs = append(serviceFilterArgs, accessArgs...)
	}

	sql := fmt.Sprintf(`
		WITH matching AS (
		    SELECT TraceId,
		           argMax(ServiceName, Timestamp)         AS matched_service,
		           argMax(SpanName, Timestamp)            AS matched_span_name,
		           argMax(ResourceAttributes, Timestamp)  AS matched_resource_attrs,
		           argMax(SpanAttributes, Timestamp)      AS matched_span_attrs,
		           %s                                     AS matched_span_ids,
		           max(Timestamp)                         AS latest_match
		    FROM traces
		    WHERE Timestamp >= ? AND Timestamp <= ?
		    AND `+spanTextMatch+`%s
		    GROUP BY TraceId
		    ORDER BY latest_match DESC
		    LIMIT ?
		),
		summary AS (
		    SELECT TraceId,
		           min(Timestamp)                                                                                     AS trace_start,
		           (max(toUnixTimestamp64Nano(Timestamp) + DurationNs) - min(toUnixTimestamp64Nano(Timestamp))) / 1000000 AS duration_ms,
		           countIf(StatusCode = 'Error') > 0                                                                  AS has_error,
		           toUInt64(count())                                                                                  AS total_spans,
		           toUInt64(length(arrayDistinct(groupArray(ServiceName))))                                           AS service_count
		    FROM traces
		    WHERE TraceId IN (SELECT TraceId FROM matching)
		    GROUP BY TraceId
		)
		SELECT
		    s.TraceId,
		    s.trace_start,
		    s.duration_ms,
		    s.has_error,
		    s.total_spans,
		    s.service_count,
		    m.matched_service,
		    m.matched_span_name,
		    m.matched_resource_attrs,
		    m.matched_span_attrs,
		    m.matched_span_ids
		FROM summary AS s
		INNER JOIN matching AS m ON s.TraceId = m.TraceId
		%s
		ORDER BY s.trace_start DESC
	`, matchedSpanIDsExpr(strings.TrimSpace(q) != ""), serviceFilterClause, failedFilterClause(onlyFailed))

	args := []any{
		from, to,
		q, q, q, q, q, q, q, q, q,
	}
	args = append(args, serviceFilterArgs...)
	args = append(args, limit)

	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("search traces: %w", err)
	}
	defer rows.Close()

	var out []SearchTraceRow
	for rows.Next() {
		var r SearchTraceRow
		if err := rows.Scan(
			&r.TraceID, &r.TraceStart, &r.DurationMs, &r.HasError,
			&r.TotalSpans, &r.ServiceCount,
			&r.MatchedService, &r.MatchedSpanName,
			&r.MatchedResourceAttrs, &r.MatchedSpanAttrs,
			&r.MatchedSpanIDs,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TraceSummaryRow describes a single trace from the point of view of
// one of the services that participated in it. It's what the service
// detail page renders one row per — the unit of work, not the span.
type TraceSummaryRow struct {
	TraceID              string
	TraceStart           time.Time
	DurationMs           float64
	HasError             bool
	TotalSpans           uint64
	ServiceCount         uint64
	ServiceFirstSpanName string
	ServiceResourceAttrs map[string]string
	ServiceSpanAttrs     map[string]string
}

// RecentTracesForService returns the most recent traces in which the
// supplied service participated within the given range, with summary
// data and a representative attribute snapshot from the service's
// first span in the trace.
func (s *Store) RecentTracesForService(ctx context.Context, service string, from, to time.Time, limit int, onlyFailed bool) ([]TraceSummaryRow, error) {
	// When onlyFailed, restrict the candidate trace set to traces that
	// had at least one error span on THIS service in the window.
	innerHaving := ""
	if onlyFailed {
		innerHaving = "HAVING countIf(StatusCode = 'Error') > 0"
	}
	q := fmt.Sprintf(`
		SELECT
		    TraceId,
		    min(Timestamp) AS trace_start,
		    (max(toUnixTimestamp64Nano(Timestamp) + DurationNs) - min(toUnixTimestamp64Nano(Timestamp))) / 1000000 AS duration_ms,
		    countIf(StatusCode = 'Error') > 0 AS has_error,
		    toUInt64(count()) AS total_spans,
		    toUInt64(length(arrayDistinct(groupArray(ServiceName)))) AS service_count,
		    argMinIf(SpanName, Timestamp, ServiceName = ?) AS first_span_name,
		    argMinIf(ResourceAttributes, Timestamp, ServiceName = ?) AS resource_attrs,
		    argMinIf(SpanAttributes, Timestamp, ServiceName = ?) AS span_attrs
		FROM traces
		WHERE TraceId IN (
		    SELECT TraceId FROM (
		        SELECT TraceId, max(Timestamp) AS latest
		        FROM traces
		        WHERE ServiceName = ? AND Timestamp >= ? AND Timestamp <= ?
		        GROUP BY TraceId
		        %s
		        ORDER BY latest DESC
		        LIMIT 500
		    )
		)
		GROUP BY TraceId
		ORDER BY trace_start DESC
		LIMIT ?
	`, innerHaving)
	rows, err := s.conn.Query(ctx, q,
		service, service, service, // argMinIf x3
		service, from, to, // inner subquery
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("recent traces for service: %w", err)
	}
	defer rows.Close()

	var out []TraceSummaryRow
	for rows.Next() {
		var r TraceSummaryRow
		if err := rows.Scan(
			&r.TraceID, &r.TraceStart, &r.DurationMs, &r.HasError,
			&r.TotalSpans, &r.ServiceCount,
			&r.ServiceFirstSpanName, &r.ServiceResourceAttrs, &r.ServiceSpanAttrs,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ServiceEdgeRow is one directed edge in the service flow graph —
// "source service called target service" — aggregated over the
// supplied range. The counts are at trace granularity so a single
// trace that crosses the boundary several times still counts once.
type ServiceEdgeRow struct {
	Source     string
	Target     string
	TraceCount uint64
	ErrorCount uint64
	// Kind distinguishes a CALL (parent/child nesting inside one trace)
	// from a LINK (an asynchronous hand-off to another trace). Empty
	// means call, so every existing producer keeps working.
	//
	// They are not interchangeable and must not be summed: a queue is
	// not a function call, and the counts measure different things —
	// traces that crossed a boundary versus traces that handed off.
	Kind string
}

// Edge kinds. See ServiceEdgeRow.Kind.
const (
	EdgeKindCall = "call"
	EdgeKindLink = "link"
)

// callParent is the SQL for the span a span's call came through: its
// parent, unless it links to a span in its own trace, which then
// delivered it. A message consumer often takes the message's context as
// its parent (the publish span, per the messaging conventions) and records
// the span that handed the message over as a link. With a sidecar or a
// broker client in between, both sit in the same trace, and reading the
// parent drew a direct call from the publisher to the consumer beside the
// real path through the deliverer, and the last step as a hand-off: one
// message, two edges, one of them dashed as if a queue stood there. A link
// into another trace is a hand-off and stays one (otherTraceLinks).
//
// alias qualifies the columns ("child" gives child.TraceId), empty for none.
func callParent(alias string) string {
	if alias != "" {
		alias += "."
	}
	return strings.NewReplacer("$", alias).Replace(
		"if(has($LinkTraceIds, $TraceId), $LinkSpanIds[indexOf($LinkTraceIds, $TraceId)], $ParentSpanId)")
}

// otherTraceLinks is the SQL for a span's links into other traces, as
// (trace, span) pairs: its hand-offs. A link into its own trace is the
// delivery callParent follows, not a hand-off.
func otherTraceLinks(alias string) string {
	if alias != "" {
		alias += "."
	}
	return strings.NewReplacer("$", alias).Replace(
		"arrayFilter(l -> l.1 != $TraceId, arrayZip($LinkTraceIds, $LinkSpanIds))")
}

// CallParent is callParent for a span already read: the span its call
// came through.
func (r SpanRow) CallParent() string {
	for i, t := range r.LinkTraceIDs {
		if t == r.TraceID && i < len(r.LinkSpanIDs) {
			return r.LinkSpanIDs[i]
		}
	}
	return r.ParentSpanID
}

// ServiceEdges returns the set of cross-service edges (parent→child
// span service hops) observed in the supplied range, restricted to
// the supplied service allowlist. Same-service hops are dropped —
// we want service-level topology, not span-level.
//
// Self-joins on the traces table are bounded on both sides by the
// time range so ClickHouse can prune partitions for both halves.
// For pathological traces that straddle a window boundary, the edge
// is dropped for that window; acceptable for monitoring traffic
// which is typically short-lived.
// attrs (when non-empty) restricts edges to traces that match an
// integration's attribute matchers — via a TraceId-membership subquery —
// so the topology counts reflect only the integration's slice of traffic.
func (s *Store) ServiceEdges(ctx context.Context, services []string, from, to time.Time, attrGroups [][]LogAttrFilter) ([]ServiceEdgeRow, error) {
	if len(services) < 2 {
		return nil, nil
	}
	placeholders := make([]string, len(services))
	for i := range services {
		placeholders[i] = "?"
	}
	in := strings.Join(placeholders, ",")

	args := []any{from, to, from, to}
	for _, name := range services {
		args = append(args, name)
	}
	for _, name := range services {
		args = append(args, name)
	}

	// Optional attribute scoping: keep only traces having a span that
	// matches the integration's DNF predicate. Expressed as a TraceId
	// subquery so the predicate isn't confined to the parent/child join rows.
	attrFilter := ""
	if clause, cargs := attrGroupsClause("SpanAttributes", attrGroups, from, to); clause != "" {
		subArgs := []any{from, to}
		for _, name := range services {
			subArgs = append(subArgs, name)
		}
		attrSQL := " AND " + clause
		subArgs = append(subArgs, cargs...)
		attrFilter = `
		    AND child.TraceId IN (
		        SELECT TraceId FROM traces
		        WHERE Timestamp >= ? AND Timestamp <= ?
		          AND ServiceName IN (` + in + `)` + attrSQL + `
		    )`
		args = append(args, subArgs...)
	}

	sql := fmt.Sprintf(`
		SELECT
		    parent.ServiceName AS source,
		    child.ServiceName  AS target,
		    -- Deliberately still EXACT. Switching these to uniq was tried
		    -- and measured at 825.8 vs 823.9 MiB: the memory here is the
		    -- join's hash table, not the distinct counting, so the
		    -- approximation bought nothing and cost exactness.
		    toUInt64(uniqExact(child.TraceId)) AS trace_count,
		    toUInt64(uniqExactIf(child.TraceId, child.StatusCode = 'Error' OR parent.StatusCode = 'Error')) AS error_count
		FROM traces AS child
		INNER JOIN traces AS parent
		    ON parent.TraceId = child.TraceId
		    AND parent.SpanId = `+callParent("child")+`
		WHERE child.Timestamp >= ? AND child.Timestamp <= ?
		    AND parent.Timestamp >= ? AND parent.Timestamp <= ?
		    AND child.ServiceName IN (%s)
		    AND parent.ServiceName IN (%s)
		    AND child.ServiceName != parent.ServiceName%s
		GROUP BY source, target
		ORDER BY trace_count DESC
	`, in, in, attrFilter)

	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("service edges: %w", err)
	}
	defer rows.Close()

	var out []ServiceEdgeRow
	for rows.Next() {
		var r ServiceEdgeRow
		if err := rows.Scan(&r.Source, &r.Target, &r.TraceCount, &r.ErrorCount); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ServiceNeighborRow is one neighbor of a focal service in the trace
// graph — i.e. a service that either calls into the focal service
// (Direction == "upstream") or is called by it (Direction == "downstream").
// Counts mirror ServiceEdgeRow: trace granularity, error attribution on
// either endpoint of the hop.
type ServiceNeighborRow struct {
	Direction   string // "upstream" or "downstream"
	ServiceName string
	TraceCount  uint64
	ErrorCount  uint64
	// Kind is EdgeKindCall or EdgeKindLink; empty means call. A
	// suggestion that folds the two together without saying which is
	// which loses the distinction between a function call and a queue.
	Kind string
}

// ServiceNeighbors returns every service that talks directly to the
// focal service in the supplied window, grouped by direction.
//
// Both halves of the self-join are bounded by the time range so
// ClickHouse can prune partitions on each side. The OR predicate
// dispatches to one of two cases — the focal service is either the
// parent (we're collecting its callees / downstream) or the child
// (we're collecting its callers / upstream). Same-service hops are
// dropped so a service that calls itself doesn't appear in its own
// neighbor list.
//
// The result is at trace granularity: if a single trace crosses the
// boundary several times, it counts once toward TraceCount; if any of
// the crossings was an error (on either span), it counts once toward
// ErrorCount.
func (s *Store) ServiceNeighbors(ctx context.Context, serviceName string, from, to time.Time) ([]ServiceNeighborRow, error) {
	if serviceName == "" {
		return nil, nil
	}
	q := `
		SELECT
		    if(parent.ServiceName = ?, 'downstream', 'upstream') AS direction,
		    if(parent.ServiceName = ?, child.ServiceName, parent.ServiceName) AS service_name,
		    toUInt64(uniqExact(child.TraceId)) AS trace_count,
		    toUInt64(uniqExactIf(child.TraceId, child.StatusCode = 'Error' OR parent.StatusCode = 'Error')) AS error_count
		FROM traces AS child
		INNER JOIN traces AS parent
		    ON parent.TraceId = child.TraceId
		    AND parent.SpanId = ` + callParent("child") + `
		WHERE child.Timestamp >= ? AND child.Timestamp <= ?
		    AND parent.Timestamp >= ? AND parent.Timestamp <= ?
		    AND (parent.ServiceName = ? OR child.ServiceName = ?)
		    AND child.ServiceName != parent.ServiceName
		GROUP BY direction, service_name
		ORDER BY direction ASC, trace_count DESC
	`
	rows, err := s.conn.Query(ctx, q,
		serviceName, serviceName, // for the two if() branches
		from, to, from, to, // window bounds for both sides
		serviceName, serviceName, // OR predicate
	)
	if err != nil {
		return nil, fmt.Errorf("service neighbors: %w", err)
	}
	defer rows.Close()

	var out []ServiceNeighborRow
	for rows.Next() {
		var r ServiceNeighborRow
		if err := rows.Scan(&r.Direction, &r.ServiceName, &r.TraceCount, &r.ErrorCount); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SpansForTrace returns spans for the given trace ID, ordered by start
// time ascending, up to `limit` rows. Frontends use this to build the
// parent-child waterfall.
//
// The limit is a safety net: typical traces have ≤ 200 spans, but a
// pathological / runaway workload can produce thousands. Returning all
// of them blows the JSON payload AND the browser's waterfall renderer
// (no virtualization at the span level). At limit the caller knows the
// trace was truncated and can render a "showing first N of M spans"
// banner.
//
// limit=0 means "use the default cap"; a caller can pass an explicit
// value up to spansForTraceCeiling.
func (s *Store) SpansForTrace(ctx context.Context, traceID string, limit int) ([]SpanRow, error) {
	if limit <= 0 {
		limit = spansForTraceDefault
	}
	if limit > spansForTraceCeiling {
		limit = spansForTraceCeiling
	}
	const q = `
		SELECT
			Timestamp, TraceId, SpanId, ParentSpanId, ServiceName,
			SpanName, SpanKind, StatusCode, StatusMessage, DurationNs,
			ResourceAttributes, SpanAttributes,
			LinkTraceIds, LinkSpanIds, LinksTotal,
			EventsTimestamp, EventsName, EventsAttributes, EventsTotal
		FROM traces
		WHERE TraceId = ?
		ORDER BY Timestamp ASC
		LIMIT ?
	`
	return s.querySpans(ctx, q, traceID, limit)
}

// ServiceLinkEdges returns cross-service edges derived from span LINKS
// rather than parent/child nesting (issue #25).
//
// The counterpart to ServiceEdges, and it has to be a separate query
// rather than a widened join. ServiceEdges joins on
// `parent.TraceId = child.TraceId`, which confines it to a single
// trace — and a link, by definition, points at a different one. No
// adjustment to that join can ever reach a linked service.
//
// Direction is the FLOW: source ran first and handed to target. The
// link itself points the other way (an OTel link is written on the span
// that was caused, pointing back at its cause), so the join reads
// "producer = the trace being pointed AT, consumer = the trace doing
// the pointing" and emits producer → consumer.
//
// Counts are distinct CONSUMER traces, and are deliberately not
// comparable to ServiceEdges' counts: a call edge counts traces that
// crossed a boundary, a link edge counts traces that handed off to
// another trace. Summing the two would produce a number that is
// neither.
//
// The answer is shared by every reader of the same window length, member
// list and table filter for sharedReadTTL of the window: an integration's
// flow re-reads it on every refresh, and the producer side reads every
// span of the members in the window.
func (s *Store) ServiceLinkEdges(ctx context.Context, services []string, from, to time.Time) ([]ServiceEdgeRow, error) {
	if len(services) < 2 {
		return nil, nil
	}
	sorted := slices.Sorted(slices.Values(services))
	key := servicesKey(imclickhouse.TableFilterKey(ctx), from, to, sorted)
	now := time.Now()
	if rows, ok := s.linkEdges.lookup(key, now, cloneEdgeRows); ok {
		return rows, nil
	}
	rows, err := s.serviceLinkEdges(ctx, services, from, to)
	if err != nil {
		return nil, err
	}
	s.linkEdges.store(key, rows, sharedReadTTL(to.Sub(from)), now, cloneEdgeRows)
	return rows, nil
}

func (s *Store) serviceLinkEdges(ctx context.Context, services []string, from, to time.Time) ([]ServiceEdgeRow, error) {
	if len(services) < 2 {
		return nil, nil
	}
	ph := make([]string, len(services))
	for i := range services {
		ph[i] = "?"
	}
	in := strings.Join(ph, ",")

	args := []any{from, to}
	for _, n := range services {
		args = append(args, n)
	}
	args = append(args, from, to)
	for _, n := range services {
		args = append(args, n)
	}

	// consumer: the spans carrying links, expanded one row per link.
	// producer: the spans of the traces those links point at.
	//
	// Both sides are window-bounded so ClickHouse can prune partitions,
	// which does mean a hand-off spanning the window boundary is missed
	// for that window — the same trade ServiceEdges already makes, and
	// the same reasoning: monitoring traffic is short-lived.
	// Joined on the linked SPAN, not just the linked trace. A link
	// records both, and the span is the precise one: the producer trace
	// can involve several services, and attributing the hand-off to all
	// of them would invent edges from services that merely happened to
	// take part in the trace the message came from.
	sql := fmt.Sprintf(`
		SELECT
		    producer.ServiceName AS source,
		    consumer.ServiceName AS target,
		    toUInt64(uniqExact(consumer.TraceId)) AS trace_count,
		    toUInt64(uniqExactIf(consumer.TraceId, consumer.StatusCode = 'Error' OR producer.StatusCode = 'Error')) AS error_count
		FROM (
		    SELECT TraceId, ServiceName, StatusCode,
		           arrayJoin(`+otherTraceLinks("")+`) AS link
		    FROM traces
		    WHERE Timestamp >= ? AND Timestamp <= ?
		      AND ServiceName IN (%s)
		      AND notEmpty(LinkTraceIds)
		) AS consumer
		INNER JOIN (
		    SELECT DISTINCT TraceId, SpanId, ServiceName, StatusCode
		    FROM traces
		    WHERE Timestamp >= ? AND Timestamp <= ?
		      AND ServiceName IN (%s)
		) AS producer
		    ON producer.TraceId = consumer.link.1 AND producer.SpanId = consumer.link.2
		WHERE producer.ServiceName != consumer.ServiceName
		GROUP BY source, target
	`, in, in)

	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("service link edges: %w", err)
	}
	defer rows.Close()

	var out []ServiceEdgeRow
	for rows.Next() {
		var r ServiceEdgeRow
		if err := rows.Scan(&r.Source, &r.Target, &r.TraceCount, &r.ErrorCount); err != nil {
			return nil, err
		}
		r.Kind = EdgeKindLink
		out = append(out, r)
	}
	return out, rows.Err()
}

// ServiceLinkNeighbors is ServiceNeighbors for hand-offs: the services
// this one exchanges messages with by LINK rather than by call.
//
// Same shape and same direction convention as ServiceNeighbors, so the
// suggestion surfaces can merge the two lists and only have to say
// which kind each row is.
func (s *Store) ServiceLinkNeighbors(ctx context.Context, serviceName string, from, to time.Time) ([]ServiceNeighborRow, error) {
	if serviceName == "" {
		return nil, nil
	}
	q := `
		SELECT
		    if(producer.ServiceName = ?, 'downstream', 'upstream') AS direction,
		    if(producer.ServiceName = ?, consumer.ServiceName, producer.ServiceName) AS service_name,
		    toUInt64(uniqExact(consumer.TraceId)) AS trace_count,
		    toUInt64(uniqExactIf(consumer.TraceId, consumer.StatusCode = 'Error' OR producer.StatusCode = 'Error')) AS error_count
		FROM (
		    SELECT TraceId, ServiceName, StatusCode,
		           arrayJoin(` + otherTraceLinks("") + `) AS link
		    FROM traces
		    WHERE Timestamp >= ? AND Timestamp <= ? AND notEmpty(LinkTraceIds)
		) AS consumer
		INNER JOIN (
		    SELECT DISTINCT TraceId, SpanId, ServiceName, StatusCode
		    FROM traces
		    WHERE Timestamp >= ? AND Timestamp <= ?
		) AS producer
		    ON producer.TraceId = consumer.link.1 AND producer.SpanId = consumer.link.2
		WHERE (producer.ServiceName = ? OR consumer.ServiceName = ?)
		  AND producer.ServiceName != consumer.ServiceName
		GROUP BY direction, service_name
		ORDER BY direction ASC, trace_count DESC
	`
	rows, err := s.conn.Query(ctx, q,
		serviceName, serviceName,
		from, to, from, to,
		serviceName, serviceName,
	)
	if err != nil {
		return nil, fmt.Errorf("service link neighbors: %w", err)
	}
	defer rows.Close()

	var out []ServiceNeighborRow
	for rows.Next() {
		var r ServiceNeighborRow
		if err := rows.Scan(&r.Direction, &r.ServiceName, &r.TraceCount, &r.ErrorCount); err != nil {
			return nil, err
		}
		r.Kind = EdgeKindLink
		out = append(out, r)
	}
	return out, rows.Err()
}

// TraceHead summarises another trace in one line — enough to render the
// far side of a hand-off without opening it (issue #24).
type TraceHead struct {
	TraceID string
	// ServiceName and SpanName come from the trace's FIRST span: the
	// thing that started over there, which is what a reader following a
	// hand-off wants to know.
	ServiceName string
	SpanName    string
	StartedAt   time.Time
	SpanCount   uint64
	HasError    bool
	// Services is every distinct service in the linked trace, used to
	// apply the caller's policy allowlist. Not rendered.
	Services []string
}

// IncomingLink is a trace that links TO one of the traces asked about —
// the reverse of the link direction stored on a span (issue #24).
//
// WHY THIS NEEDS ITS OWN QUERY. An OpenTelemetry link is recorded on the
// span that was CAUSED, pointing back at its cause: a consumer links to
// the producer, not the other way round. So a trace can read its own
// predecessors straight off its spans, and can say nothing at all about
// what came after it. "Where did this message go" — the product's whole
// question — is only answerable by searching for who points at us.
type IncomingLink struct {
	// TraceID is the trace that CONTAINS the link: the successor.
	TraceID string
	// LinksTo is which of the queried traces it points at.
	LinksTo string
	// LinksToSpan is the SPAN it points at, so the trace view can draw
	// the hand-off leaving the step it actually left rather than
	// floating unattached beside the picture.
	LinksToSpan string
	ServiceName string
	SpanName    string
	StartedAt   time.Time
	SpanCount   uint64
	HasError    bool
	Services    []string
}

// TracesLinkingTo finds the traces whose spans link to any of traceIDs.
//
// notBefore bounds the search on one side for free: a link points from
// an effect to its cause, so a trace that links to ours cannot have
// started before ours did. Passing the earliest queried trace's start
// halves the search space without hiding anything.
//
// Backed by idx_link_trace_ids, the bloom filter added in migration 0008
// for exactly this lookup and unused until now. Measured at 0.035s
// against 638k spans.
func (s *Store) TracesLinkingTo(ctx context.Context, traceIDs []string, notBefore time.Time) ([]IncomingLink, error) {
	if len(traceIDs) == 0 {
		return nil, nil
	}
	ph := make([]string, len(traceIDs))
	args := make([]any, 0, len(traceIDs)*2+1)
	for i, id := range traceIDs {
		ph[i] = "?"
		args = append(args, id)
	}
	// A zero notBefore means "no lower bound" — used by the chain walk,
	// where the frontier holds traces with different starts and the
	// cheapest correct answer is not to bound at all. Binding a zero
	// time would ask ClickHouse for everything since year zero.
	timeClause := ""
	if !notBefore.IsZero() {
		timeClause = "\n\t\t      AND Timestamp >= ?"
		args = append(args, notBefore)
	}
	for _, id := range traceIDs {
		args = append(args, id)
	}
	list := strings.Join(ph, ",")

	// One pass: find the linking spans, expand their link arrays, keep
	// only the pointers aimed at the traces we asked about, and
	// summarise each linking trace in the same shape as TraceHeads.
	sql := `
		SELECT TraceId,
		       link.1 AS links_to,
		       link.2 AS links_to_span,
		       argMin(ServiceName, (Timestamp, SpanId)) AS head_service,
		       argMin(SpanName, (Timestamp, SpanId))    AS head_span,
		       min(Timestamp)                           AS started_at,
		       toUInt64(count())                        AS span_count,
		       countIf(StatusCode = 'Error') > 0        AS has_error,
		       arrayDistinct(groupArray(ServiceName))   AS services
		FROM (
		    SELECT TraceId, ServiceName, SpanName, SpanId, Timestamp, StatusCode,
		           arrayJoin(arrayZip(LinkTraceIds, LinkSpanIds)) AS link
		    FROM traces
		    WHERE hasAny(LinkTraceIds, [` + list + `])` + timeClause + `
		)
		WHERE link.1 IN (` + list + `) AND link.1 != TraceId
		GROUP BY links_to, links_to_span, TraceId
	`
	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("traces linking to: %w", err)
	}
	defer rows.Close()

	var out []IncomingLink
	for rows.Next() {
		var l IncomingLink
		if err := rows.Scan(&l.TraceID, &l.LinksTo, &l.LinksToSpan, &l.ServiceName, &l.SpanName,
			&l.StartedAt, &l.SpanCount, &l.HasError, &l.Services); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// LinksFrom returns, per trace, the distinct traces its spans link to —
// its predecessors, since a link points from effect to cause.
//
// The counterpart to TracesLinkingTo. Walking a chain needs both: one
// step back is a read of your own spans, one step forward is a search.
func (s *Store) LinksFrom(ctx context.Context, traceIDs []string) (map[string][]string, error) {
	if len(traceIDs) == 0 {
		return nil, nil
	}
	ph := make([]string, len(traceIDs))
	args := make([]any, 0, len(traceIDs))
	for i, id := range traceIDs {
		ph[i] = "?"
		args = append(args, id)
	}
	sql := `
		SELECT TraceId, arrayFilter(t -> t != TraceId, arrayDistinct(groupArrayArray(LinkTraceIds)))
		FROM traces
		WHERE TraceId IN (` + strings.Join(ph, ",") + `)
		  AND notEmpty(LinkTraceIds)
		GROUP BY TraceId
	`
	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("links from: %w", err)
	}
	defer rows.Close()

	out := map[string][]string{}
	for rows.Next() {
		var id string
		var links []string
		if err := rows.Scan(&id, &links); err != nil {
			return nil, err
		}
		out[id] = links
	}
	return out, rows.Err()
}

// TraceHeads summarises a set of traces by id.
//
// Deliberately NOT time-bounded. A hand-off is asynchronous by nature —
// the producer trace of a delayed delivery can be hours or days older
// than the consumer — so bounding this to the view's window would hide
// exactly the links that matter most. The TraceId bloom filter
// (idx_trace_id) is what keeps that affordable; SpansForTrace already
// relies on the same thing.
func (s *Store) TraceHeads(ctx context.Context, traceIDs []string) ([]TraceHead, error) {
	if len(traceIDs) == 0 {
		return nil, nil
	}
	ph := make([]string, len(traceIDs))
	args := make([]any, 0, len(traceIDs))
	for i, id := range traceIDs {
		ph[i] = "?"
		args = append(args, id)
	}
	// argMin over (Timestamp, SpanId), not Timestamp alone: spans that
	// start in the same instant tie, and an arbitrary winner would make
	// the same hand-off describe itself differently between reads. Same
	// rule as the promoted-column aggregate.
	sql := `
		SELECT TraceId,
		       argMin(ServiceName, (Timestamp, SpanId)) AS head_service,
		       argMin(SpanName, (Timestamp, SpanId))    AS head_span,
		       min(Timestamp)                           AS started_at,
		       toUInt64(count())                        AS span_count,
		       countIf(StatusCode = 'Error') > 0        AS has_error,
		       arrayDistinct(groupArray(ServiceName))   AS services
		FROM traces
		WHERE TraceId IN (` + strings.Join(ph, ",") + `)
		GROUP BY TraceId
	`
	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("trace heads: %w", err)
	}
	defer rows.Close()

	var out []TraceHead
	for rows.Next() {
		var h TraceHead
		if err := rows.Scan(&h.TraceID, &h.ServiceName, &h.SpanName, &h.StartedAt,
			&h.SpanCount, &h.HasError, &h.Services); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// Bounds for the SpansForTrace query. The default works for ~99% of
// integration traces we've seen; the ceiling is a hard server-side
// cap so a misbehaving client can't ask for everything.
const (
	spansForTraceDefault = 5000
	spansForTraceCeiling = 50000
)

// ServiceProfileRow summarizes recent activity for a single service.
// It feeds the servicetypes registry to classify the service.
//
// IOFacets is the distinct set of (io.kind, io.role) pairs observed on
// the service's spans, encoded as "<kind>:<role>" strings — e.g.
// "file:input", "queue:output". The cell-api maps this into the
// servicetypes.ServiceProfile.IOFacets lookup table.
type ServiceProfileRow struct {
	SpanKinds        []string
	ResourceAttrKeys []string
	SpanAttrKeys     []string
	IOFacets         []string
}

// ServiceProfile reads a bounded recent sample of a service's spans
// in the supplied range and returns the distinct span kinds, attribute
// keys, and effective io.kind/io.role pairs it has used. The inner
// LIMIT keeps the work O(constant) regardless of volume.
//
// The resolver substitutes user-defined facet attribute mappings for
// the raw SpanAttributes['io.kind'] / ['io.role'] lookups when
// deriving the io_facet column. Without rules the resolver is the
// identity and the query behaves exactly as before. With rules, a
// service that emits e.g. peer.service='sftp.bank.com' but no
// io.kind / io.role will still classify as file-input.
func (s *Store) ServiceProfile(ctx context.Context, resolver facetmappings.Resolver, service string, from, to time.Time) (ServiceProfileRow, error) {
	// The resolver expressions are referenced four times in the
	// generated SQL (twice in the `!= ''` checks, twice in the
	// concat). ClickHouse placeholders are positional, so we append
	// the args in the same left-to-right order — the SQL fragment
	// below mirrors that ordering.
	q := fmt.Sprintf(`
		SELECT
		    groupUniqArray(SpanKind) AS kinds,
		    arrayDistinct(arrayFlatten(groupArray(mapKeys(ResourceAttributes)))) AS resource_keys,
		    arrayDistinct(arrayFlatten(groupArray(mapKeys(SpanAttributes)))) AS span_keys,
		    arrayFilter(x -> x != '', groupUniqArray(io_facet)) AS io_facets
		FROM (
		    SELECT
		        SpanKind,
		        ResourceAttributes,
		        SpanAttributes,
		        if((%[1]s) != '' AND (%[2]s) != '',
		           concat((%[1]s), ':', (%[2]s)),
		           '') AS io_facet
		    FROM traces
		    WHERE ServiceName = ? AND Timestamp >= ? AND Timestamp <= ?
		    LIMIT 500
		)
	`, resolver.KindExpr, resolver.RoleExpr)

	args := make([]any, 0,
		2*len(resolver.KindArgs)+2*len(resolver.RoleArgs)+3,
	)
	// The %[1]s / %[2]s positional verbs duplicate the expressions
	// but their placeholders must each be paired with a fresh copy
	// of the resolver's args, in source order: kind, role, kind,
	// role. Then the WHERE clause's ServiceName + window.
	args = append(args, resolver.KindArgs...)
	args = append(args, resolver.RoleArgs...)
	args = append(args, resolver.KindArgs...)
	args = append(args, resolver.RoleArgs...)
	args = append(args, service, from, to)

	var p ServiceProfileRow
	row := s.conn.QueryRow(ctx, q, args...)
	if err := row.Scan(&p.SpanKinds, &p.ResourceAttrKeys, &p.SpanAttrKeys, &p.IOFacets); err != nil {
		return ServiceProfileRow{}, fmt.Errorf("service profile: %w", err)
	}
	return p, nil
}

// ServiceProfiles is ServiceProfile for many services at once, for
// callers that classify a whole list (the integrations list needs the
// facets of every member service).
//
// One query instead of one per service. The per-service sample cap is
// preserved with `LIMIT n BY ServiceName`, so each service is profiled
// from its own 500 spans exactly as the single-service version does —
// a plain LIMIT would let one chatty service consume the whole sample
// and leave the quiet ones unclassified.
//
// All services in one call must share a resolver. The caller groups by
// resolver first; see classifyServiceFacetsBulk.
//
// LIMIT BY cannot stop a read early, so this reads every span of the
// services in the window: the facet pass asks for two weeks of them every
// fifteen minutes. It therefore reads only the maps' keys, and runs on one
// thread so that a background pass does not take every core from the
// pages people are waiting on.
func (s *Store) ServiceProfiles(ctx context.Context, resolver facetmappings.Resolver, services []string, from, to time.Time) (map[string]ServiceProfileRow, error) {
	if len(services) == 0 {
		return map[string]ServiceProfileRow{}, nil
	}
	ph := make([]string, len(services))
	for i := range services {
		ph[i] = "?"
	}
	q := fmt.Sprintf(`
		SELECT
		    ServiceName,
		    groupUniqArray(SpanKind) AS kinds,
		    arrayDistinct(arrayFlatten(groupArray(rk))) AS resource_keys,
		    arrayDistinct(arrayFlatten(groupArray(sk))) AS span_keys,
		    arrayFilter(x -> x != '', groupUniqArray(io_facet)) AS io_facets
		FROM (
		    SELECT
		        ServiceName,
		        SpanKind,
		        ResourceAttributes.keys AS rk,
		        SpanAttributes.keys AS sk,
		        if((%[1]s) != '' AND (%[2]s) != '',
		           concat((%[1]s), ':', (%[2]s)),
		           '') AS io_facet
		    FROM traces
		    WHERE ServiceName IN (%[3]s) AND Timestamp >= ? AND Timestamp <= ?
		    LIMIT 500 BY ServiceName
		)
		GROUP BY ServiceName
		SETTINGS max_threads = 1
	`, resolver.KindExpr, resolver.RoleExpr, strings.Join(ph, ","))

	args := make([]any, 0, 4*len(resolver.KindArgs)+len(services)+2)
	// Same left-to-right pairing as ServiceProfile: kind, role, kind,
	// role, then the WHERE clause.
	args = append(args, resolver.KindArgs...)
	args = append(args, resolver.RoleArgs...)
	args = append(args, resolver.KindArgs...)
	args = append(args, resolver.RoleArgs...)
	for _, n := range services {
		args = append(args, n)
	}
	args = append(args, from, to)

	rows, err := s.conn.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("service profiles: %w", err)
	}
	defer rows.Close()

	out := make(map[string]ServiceProfileRow, len(services))
	for rows.Next() {
		var name string
		var p ServiceProfileRow
		if err := rows.Scan(&name, &p.SpanKinds, &p.ResourceAttrKeys, &p.SpanAttrKeys, &p.IOFacets); err != nil {
			return nil, err
		}
		out[name] = p
	}
	return out, rows.Err()
}

// IntegrationProfile profiles ONE integration's own slice of traffic:
// the spans of its member services that also satisfy its attribute
// predicate.
//
// This is deliberately not ServiceProfiles-then-union. A service can
// belong to several integrations, and the attribute matchers are exactly
// how those integrations are told apart — three Node-RED flows on one
// runtime are three integrations distinguished only by
// `node_red.flow.id`. Unioning the member service's facets hands all
// three the union of everything that runtime does, so the facet column
// reads the same on every row and the facet filter selects all or
// nothing.
//
// `groups` is the integration's DNF attribute predicate (nil when it has
// none). With no predicate the slice is all of the members' traffic and
// the result matches the old rollup exactly, so callers need no special
// case for the simple integration.
//
// The per-service sample cap is kept even though the result is one
// profile: a chatty member would otherwise consume the whole sample and
// the integration would be classified as if its quiet members did not
// exist.
//
// Read on one thread and from the maps' keys, for the reason given on
// ServiceProfiles.
func (s *Store) IntegrationProfile(ctx context.Context, resolver facetmappings.Resolver, services []string, groups [][]LogAttrFilter, from, to time.Time) (ServiceProfileRow, error) {
	var out ServiceProfileRow
	if len(services) == 0 {
		return out, nil
	}
	ph := make([]string, len(services))
	for i := range services {
		ph[i] = "?"
	}

	attrSQL, attrArgs := SpanAttrGroupsClause(groups, from, to)
	predicate := ""
	if attrSQL != "" {
		predicate = " AND " + attrSQL
	}

	q := fmt.Sprintf(`
		SELECT
		    groupUniqArray(SpanKind) AS kinds,
		    arrayDistinct(arrayFlatten(groupArray(rk))) AS resource_keys,
		    arrayDistinct(arrayFlatten(groupArray(sk))) AS span_keys,
		    arrayFilter(x -> x != '', groupUniqArray(io_facet)) AS io_facets
		FROM (
		    SELECT
		        ServiceName,
		        SpanKind,
		        ResourceAttributes.keys AS rk,
		        SpanAttributes.keys AS sk,
		        if((%[1]s) != '' AND (%[2]s) != '',
		           concat((%[1]s), ':', (%[2]s)),
		           '') AS io_facet
		    FROM traces
		    WHERE ServiceName IN (%[3]s) AND Timestamp >= ? AND Timestamp <= ?%[4]s
		    LIMIT 500 BY ServiceName
		)
		SETTINGS max_threads = 1
	`, resolver.KindExpr, resolver.RoleExpr, strings.Join(ph, ","), predicate)

	args := make([]any, 0, 4*len(resolver.KindArgs)+len(services)+2+len(attrArgs))
	// Same left-to-right pairing as ServiceProfiles: kind, role, kind,
	// role, then the WHERE clause, then the attribute predicate last
	// because it is appended to the end of that clause.
	args = append(args, resolver.KindArgs...)
	args = append(args, resolver.RoleArgs...)
	args = append(args, resolver.KindArgs...)
	args = append(args, resolver.RoleArgs...)
	for _, n := range services {
		args = append(args, n)
	}
	args = append(args, from, to)
	args = append(args, attrArgs...)

	row := s.conn.QueryRow(ctx, q, args...)
	if err := row.Scan(&out.SpanKinds, &out.ResourceAttrKeys, &out.SpanAttrKeys, &out.IOFacets); err != nil {
		return ServiceProfileRow{}, fmt.Errorf("integration profile: %w", err)
	}
	return out, nil
}

// SliceSpanIDs are the spans of one trace that belong to a slice: those
// of the given services that satisfy clause (an integration's
// conditions). The trace view inside an integration shows these alone, so
// member A's call into C does not put C's spans on the integration's
// page.
func (s *Store) SliceSpanIDs(ctx context.Context, traceID string, services []string, clause string, clauseArgs []any) (map[string]struct{}, error) {
	out := map[string]struct{}{}
	if traceID == "" || len(services) == 0 {
		return out, nil
	}
	predicate := ""
	if strings.TrimSpace(clause) != "" {
		predicate = " AND (" + clause + ")"
	}
	q := fmt.Sprintf(`
		SELECT DISTINCT SpanId FROM traces
		WHERE TraceId = ? AND ServiceName IN (%s)%s`,
		strings.TrimSuffix(strings.Repeat("?,", len(services)), ","), predicate)
	args := make([]any, 0, 1+len(services)+len(clauseArgs))
	args = append(args, traceID)
	for _, n := range services {
		args = append(args, n)
	}
	args = append(args, clauseArgs...)
	rows, err := s.conn.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("slice span ids: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("slice span ids: %w", err)
		}
		out[id] = struct{}{}
	}
	return out, rows.Err()
}

// TraceMatches reports whether a trace has at least one span inside the
// given slice: one of `services`, satisfying `clause` when non-empty.
//
// Exists so a caller holding already-fetched rows can still ask a
// question only the database can answer — a matcher predicate is a query
// over span attributes, not something to re-implement in Go against a
// row set. LIMIT 1: this is an existence test, not a count.
func (s *Store) TraceMatches(ctx context.Context, traceID string, services []string, clause string, clauseArgs []any) (bool, error) {
	if traceID == "" || len(services) == 0 {
		return false, nil
	}
	ph := make([]string, len(services))
	for i := range services {
		ph[i] = "?"
	}
	predicate := ""
	if strings.TrimSpace(clause) != "" {
		predicate = " AND " + clause
	}
	q := fmt.Sprintf(`
		SELECT 1 FROM traces
		WHERE TraceId = ? AND ServiceName IN (%s)%s
		LIMIT 1`, strings.Join(ph, ","), predicate)

	args := make([]any, 0, 1+len(services)+len(clauseArgs))
	args = append(args, traceID)
	for _, n := range services {
		args = append(args, n)
	}
	args = append(args, clauseArgs...)

	rows, err := s.conn.Query(ctx, q, args...)
	if err != nil {
		return false, fmt.Errorf("trace matches: %w", err)
	}
	defer rows.Close()
	return rows.Next(), rows.Err()
}

// DistinctServiceNames returns the distinct service names seen in the
// range. Used to enumerate candidates when resolving services for
// an integration.
func (s *Store) DistinctServiceNames(ctx context.Context, from, to time.Time) ([]string, error) {
	const q = `
		SELECT DISTINCT ServiceName
		FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ?
	`
	rows, err := s.conn.Query(ctx, q, from, to)
	if err != nil {
		return nil, fmt.Errorf("distinct services: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

func (s *Store) querySpans(ctx context.Context, query string, args ...any) ([]SpanRow, error) {
	rows, err := s.conn.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query spans: %w", err)
	}
	defer rows.Close()

	var out []SpanRow
	for rows.Next() {
		var r SpanRow
		if err := rows.Scan(
			&r.Timestamp, &r.TraceID, &r.SpanID, &r.ParentSpanID, &r.ServiceName,
			&r.SpanName, &r.SpanKind, &r.StatusCode, &r.StatusMessage, &r.DurationNs,
			&r.ResourceAttributes, &r.SpanAttributes,
			&r.LinkTraceIDs, &r.LinkSpanIDs, &r.LinksTotal,
			&r.EventsTimestamp, &r.EventsName, &r.EventsAttributes, &r.EventsTotal,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LogRow is the projection used by the logs query. It mirrors the
// ingest-side row (and the `logs` table) but lives here so the read
// layer has no dependency on cell-ingest. ResourceAttributes and
// LogAttributes are exposed separately; the API layer merges them for
// display the same way it does for spans.
type LogRow struct {
	Timestamp          time.Time
	ObservedTimestamp  time.Time
	TraceID            string
	SpanID             string
	SeverityNumber     int32
	SeverityText       string
	ServiceName        string
	ServiceNamespace   string
	ScopeName          string
	Body               string
	ResourceAttributes map[string]string
	LogAttributes      map[string]string
	// LogID is the row's unique id (the LogId UUID column, as a string),
	// used as the keyset tiebreaker. Paired with Timestamp it gives a
	// stable total order even for byte-identical rows at the same
	// timestamp — which a content hash could not distinguish.
	LogID string
}

// LogCursor is a keyset position: the (TSNano, Ord) of the last row of
// a page, where TSNano is the row's timestamp in unix nanoseconds and
// Ord is its LogId. Comparing integer nanoseconds (rather than binding
// a time.Time against DateTime64) avoids a sub-second precision
// round-trip that would otherwise drop rows at a boundary timestamp.
type LogCursor struct {
	TSNano int64
	Ord    string
}

// LogAttrFilter is one attribute predicate over the merged resource +
// log attributes of a log row. Key is validated by the caller (safe
// charset) because it is interpolated into the map subscript. Op is one
// of the AttrOp* constants. Value is compared as a string for the text
// ops and parsed as a float for the numeric ones.
type LogAttrFilter struct {
	Key   string `json:"key"`
	Op    string `json:"op"`
	Value string `json:"value"`
	// Descendants widens a DNF group from the spans it matches to those
	// spans and everything below them in the same trace. It is a property
	// of the GROUP: when any filter in a group carries it, the group's
	// conditions pick the anchor spans and the children follow whether or
	// not they satisfy them. See attrGroupsClause.
	Descendants bool `json:"descendants,omitempty"`
	// RequireAllGroups turns the DNF from a union into a conjunction asked
	// of the TRACE: every group must be satisfied by some span of the same
	// trace before any of that trace's spans belong. A property of the
	// whole predicate, carried on each row of it because the predicate
	// travels as a plain group list. See attrGroupsClause.
	RequireAllGroups bool `json:"require_all_groups,omitempty"`
	// Member is which member of an integration the filter's GROUP belongs
	// to (#39). With RequireAllGroups, one group per member must be
	// satisfied, not every group: a member whose conditions are joined
	// with "or" is several groups, and only one of its alternatives has to
	// hold. Nil makes the group its own member, which is how every group
	// was read before members existed.
	Member *int `json:"member,omitempty"`
	// Source marks a group as one of an integration's metric or log
	// SOURCES (#43): telemetry that is evidence about the integration
	// without being one of its members, a broker's queue for instance.
	// A source group is OR-ed beside the members' predicate and never
	// takes part in the one-trace gate, which a broker's gauges could
	// not satisfy. A property of the group: any filter carrying it
	// marks the whole group.
	Source bool `json:"source,omitempty"`
	// SplitOnly narrows a member group, on metrics and on logs with no
	// trace, to records that carry at least one of the keys its conditions
	// name. By default a condition on a key the record does not carry is
	// skipped (see relaxableFilter), so a record carrying none of them
	// belongs to every integration on its service. A read for someone
	// granted one integration sets it on the groups of a service another
	// integration shares: they see that service's points split to their
	// integration, never its unsplit share. A property of the group, like
	// Source.
	SplitOnly bool `json:"split_only,omitempty"`
}

// Attribute filter operators. Text ops compare the attribute value as a
// string; numeric ops cast it via toFloat64OrNull (non-numeric / absent
// values simply don't match).
const (
	AttrOpEq          = "eq"
	AttrOpNeq         = "neq"
	AttrOpContains    = "contains"
	AttrOpNotContains = "not_contains"
	AttrOpStartsWith  = "starts_with"
	AttrOpEndsWith    = "ends_with"
	AttrOpMatches     = "matches" // RE2 regex (ClickHouse match())
	AttrOpExists      = "exists"
	// AttrOpNotExists is the counterpart, and it is NOT the same as
	// `neq ''`. A ClickHouse Map returns the empty string for a key it
	// does not hold, so an absent attribute and one explicitly set to ""
	// read identically through the value expression; only mapContains
	// tells them apart.
	AttrOpNotExists = "not_exists"
	AttrOpGt        = "gt"
	AttrOpGte       = "gte"
	AttrOpLt        = "lt"
	AttrOpLte       = "lte"
)

// LogQueryParams is the parameter bag for SearchLogs. The zero value of
// an optional filter (empty Service, MinSeverity 0, empty BodyContains /
// TraceID, nil Before, no Attrs) means "don't filter on it".
type LogQueryParams struct {
	Service     string   // exact match; "" = all services (global Logs page)
	ServiceIn   []string // ServiceName IN (...); used to scope to an integration's services
	From        time.Time
	To          time.Time
	Limit       int
	MinSeverity int32 // OTLP SeverityNumber floor; 0 = no floor
	// Levels picks named levels (debug, info, warn, error, fatal), OR-ed:
	// the Logs page lets a reader choose warn and fatal without error.
	// Empty = no filter. AND-ed with MinSeverity when both are set.
	Levels       []string
	BodyContains string          // case-insensitive substring of Body; "" = no filter
	TraceID      string          // exact match; "" = no filter
	Attrs        []LogAttrFilter // attribute predicates, AND-ed
	// AttrGroups is a DNF predicate AND-ed on top of Attrs — used for an
	// integration's OR attribute matchers. Empty = no extra predicate.
	AttrGroups [][]LogAttrFilter
	Before     *LogCursor // keyset cursor; nil = first page
}

// attrEffectiveExprIn is the SQL for an attribute's effective value: the
// primary attribute (LogAttributes for logs, MetricAttributes for
// metrics) if present, else the resource attribute. The key is
// interpolated (caller must have validated it against a safe charset).
func attrEffectiveExprIn(primaryMap, key string) string {
	return fmt.Sprintf("if(mapContains(%[1]s, '%[2]s'), %[1]s['%[2]s'], ResourceAttributes['%[2]s'])", primaryMap, key)
}

// serviceNameAttrKey is the matcher attribute that addresses a span/log/metric
// row's owning service. It maps to the indexed `ServiceName` column on every
// signal table — not to the attribute maps — so a condition on it compiles to
// `ServiceName <op> ?`. This is what lets an integration rule scope attribute
// predicates per service (e.g. `ServiceName='A' AND producer='B'`).
const serviceNameAttrKey = "service.name"

// spanNameAttrKey addresses a span's NAME — the SpanName column, not an
// entry in either attribute map.
//
// It exists because the obvious thing has to work. Somebody wanting to
// alert on a span called "Error Detected" writes `span.name`, and before
// this that predicate compiled to a lookup of SpanAttributes['span.name']
// — a key nothing emits. The rule saved without complaint and then
// matched nothing, forever, which is the worst way for a check to be
// wrong: it looks armed.
//
// Only meaningful against the span tables, so it is gated on the primary
// map being SpanAttributes. The logs and metrics tables have no SpanName
// column, and there `span.name` stays an ordinary attribute lookup.
const spanNameAttrKey = "span.name"

// MetricNameAttrKey addresses a metric data point's NAME, the MetricName
// column, the way span.name addresses a span's. A metric source (#43)
// narrows to some of a broker's metrics with it (rabbitmq.queue.*). On
// any other signal it is an attribute nothing carries.
const MetricNameAttrKey = "metric.name"

// attrEffectiveExpr is the log-table specialisation of
// attrEffectiveExprIn (primary map = LogAttributes).
func attrEffectiveExpr(key string) string { return attrEffectiveExprIn("LogAttributes", key) }

// attrClauseIn renders one attribute predicate to a SQL fragment plus
// its bind args, against the given primary attribute map. Values are
// always bound; the key is interpolated (validated upstream).
func attrClauseIn(primaryMap string, f LogAttrFilter) (string, []any) {
	// service.name addresses the indexed ServiceName column directly, so an
	// integration rule's per-service condition (ServiceName='A') stays fast
	// and works identically across traces/logs/metrics.
	eff := attrEffectiveExprIn(primaryMap, f.Key)
	if f.Key == serviceNameAttrKey {
		eff = "ServiceName"
	}
	if f.Key == spanNameAttrKey && primaryMap == "SpanAttributes" {
		eff = "SpanName"
	}
	if f.Key == MetricNameAttrKey && primaryMap == "MetricAttributes" {
		eff = "MetricName"
	}
	// The environment is derived, not a map entry (#40): exists means a
	// row has one, and every value comparison reads the canonical name.
	if f.Key == EnvironmentAttrKey {
		eff = EnvironmentExprIn(primaryMap)
		switch f.Op {
		case AttrOpExists:
			return "(" + eff + ") != ''", nil
		case AttrOpNotExists:
			return "(" + eff + ") = ''", nil
		}
	}
	switch f.Op {
	case AttrOpEq:
		return "(" + eff + ") = ?", []any{f.Value}
	case AttrOpNeq:
		return "(" + eff + ") != ?", []any{f.Value}
	case AttrOpContains:
		return "positionCaseInsensitive(" + eff + ", ?) > 0", []any{f.Value}
	case AttrOpNotContains:
		return "positionCaseInsensitive(" + eff + ", ?) = 0", []any{f.Value}
	case AttrOpStartsWith:
		return "startsWithUTF8(lower(" + eff + "), lower(?))", []any{f.Value}
	case AttrOpEndsWith:
		return "endsWithUTF8(lower(" + eff + "), lower(?))", []any{f.Value}
	case AttrOpMatches:
		// RE2 regex over the effective attribute value. match() returns 0
		// for an invalid pattern, so a bad regex simply matches nothing.
		return "match(" + eff + ", ?)", []any{f.Value}
	case AttrOpExists:
		if f.Key == serviceNameAttrKey {
			return "ServiceName != ''", nil
		}
		if f.Key == spanNameAttrKey && primaryMap == "SpanAttributes" {
			return "SpanName != ''", nil
		}
		return fmt.Sprintf("(mapContains(%[1]s, '%[2]s') OR mapContains(ResourceAttributes, '%[2]s'))", primaryMap, f.Key), nil
	case AttrOpNotExists:
		// Deliberately mapContains and not `= ''`. The value expression
		// cannot distinguish "no such key" from "key set to the empty
		// string", and this operator exists precisely to answer the
		// first question - "this row does not carry rpc.service at all".
		//
		// Both maps, mirroring exists and the value expression above: an
		// attribute is absent only when NEITHER the primary map nor the
		// resource attributes hold it.
		if f.Key == serviceNameAttrKey {
			return "ServiceName = ''", nil
		}
		if f.Key == spanNameAttrKey && primaryMap == "SpanAttributes" {
			return "SpanName = ''", nil
		}
		return fmt.Sprintf("(NOT mapContains(%[1]s, '%[2]s') AND NOT mapContains(ResourceAttributes, '%[2]s'))", primaryMap, f.Key), nil
	case AttrOpGt, AttrOpGte, AttrOpLt, AttrOpLte:
		cmp := map[string]string{AttrOpGt: ">", AttrOpGte: ">=", AttrOpLt: "<", AttrOpLte: "<="}[f.Op]
		n, err := strconv.ParseFloat(f.Value, 64)
		if err != nil {
			return "1 = 0", nil // non-numeric value with a numeric op → matches nothing
		}
		return "toFloat64OrNull(" + eff + ") " + cmp + " ?", []any{n}
	default:
		return "1 = 0", nil
	}
}

// attrClause renders one log-attribute predicate (primary map =
// LogAttributes). See attrClauseIn.
func attrClause(f LogAttrFilter) (string, []any) { return attrClauseIn("LogAttributes", f) }

// SpanAttrClause renders one attribute predicate against the span tables
// (primary map = SpanAttributes, falling back to ResourceAttributes). It's
// the exported form callers use to AND extra attribute predicates — e.g.
// an integration's attribute matchers — into the Messages/trace search,
// whose Clauses are raw ClickHouse fragments.
func SpanAttrClause(f LogAttrFilter) (string, []any) { return attrClauseIn("SpanAttributes", f) }

// attrGroupsClause renders a DNF attribute predicate against primaryMap:
// the filters within a group are AND-ed, and the groups are OR-ed —
// `(g0a AND g0b) OR (g1a) OR …`. This is how an integration's grouped
// attribute matchers express OR. Empty groups/filters are skipped; returns
// ("", nil) when there's nothing to match so the caller adds no clause.
//
// A group marked Descendants matches the spans its conditions select AND
// every span below them in the same trace (see subtreeClause). Its cost is
// a lookup bounded by [from, to], so the window is required for it. A zero
// window renders the anchor condition alone, which is exact for any
// question asked of a trace as a whole - a trace holds a descendant of an
// anchor only if it holds the anchor - and narrower than the subtree for a
// question asked span by span.
//
// Metrics carry no span tree, so there the condition applies as written,
// except that a member's condition on a key the data point does not carry
// is skipped (relaxableFilter): span-only conditions must not take the
// member's own metrics away. Logs keep their own match and add the logs of
// the subtree's spans; a log with no trace has no span to be decided by,
// so it is matched like a metric point.
func attrGroupsClause(primaryMap string, groups [][]LogAttrFilter, from, to time.Time) (string, []any) {
	return attrGroupsClauseWithin(primaryMap, groups, from, to, traceScope{})
}

// traceScope is a subquery of TraceIds a read can only ever count rows
// from, passed down to the trace-level lookups of a predicate (the
// descendant walk and the all-members gate) so they gather those traces
// alone instead of every trace in the window. Empty is no narrowing.
type traceScope struct {
	sql  string
	args []any
}

func (t traceScope) and() (string, []any) {
	if t.sql == "" {
		return "", nil
	}
	return " AND TraceId IN (" + t.sql + ")", t.args
}

// attrGroupsClauseWithin is attrGroupsClause whose trace-level lookups are
// narrowed to scope. Only for a caller whose own WHERE already keeps no row
// outside scope, so the narrowing cannot change its answer.
func attrGroupsClauseWithin(primaryMap string, groups [][]LogAttrFilter, from, to time.Time, scope traceScope) (string, []any) {
	// Sources (#43) are a plain union beside the members' predicate, so
	// they are compiled apart from it and never reach the gate.
	var members, sources [][]LogAttrFilter
	for _, g := range groups {
		if isSourceGroup(g) {
			sources = append(sources, g)
		} else {
			members = append(members, g)
		}
	}
	if len(sources) > 0 {
		clause, args := attrGroupsClauseWithin(primaryMap, members, from, to, scope)
		var srcParts []string
		var srcArgs []any
		for _, g := range sources {
			var andParts []string
			for _, f := range g {
				c, a := attrClauseIn(primaryMap, f)
				andParts = append(andParts, c)
				srcArgs = append(srcArgs, a...)
			}
			if len(andParts) > 0 {
				srcParts = append(srcParts, "("+strings.Join(andParts, " AND ")+")")
			}
		}
		switch {
		case len(srcParts) == 0:
			return clause, args
		case clause == "":
			return "(" + strings.Join(srcParts, " OR ") + ")", srcArgs
		}
		return "(" + clause + " OR " + strings.Join(srcParts, " OR ") + ")", append(args, srcArgs...)
	}
	if primaryMap == "MetricAttributes" {
		// No span tree to walk and no trace to gate on.
		return relaxedGroupsClause(primaryMap, groups)
	}
	orParts := make([]string, 0, len(groups))
	var args []any
	// Kept alongside the compiled OR so the trace-level gate below can ask
	// for each group separately: the union says a span matched SOME rule,
	// and the gate says the trace satisfied EVERY one of them.
	groupSQL := make([]string, 0, len(groups))
	groupArgs := make([][]any, 0, len(groups))
	groupMember := make([]int, 0, len(groups))
	requireAll := false
	for gi, g := range groups {
		andParts := make([]string, 0, len(g))
		var andArgs []any
		descendants := false
		for _, f := range g {
			clause, cargs := attrClauseIn(primaryMap, f)
			andParts = append(andParts, clause)
			andArgs = append(andArgs, cargs...)
			descendants = descendants || f.Descendants
		}
		if len(andParts) == 0 {
			continue
		}
		plain := "(" + strings.Join(andParts, " AND ") + ")"
		for _, f := range g {
			requireAll = requireAll || f.RequireAllGroups
		}
		// The gate reads the traces table whatever the outer query reads,
		// so the group is rendered against the span attributes for it. A
		// log's own attribute map does not exist there, and asking for it
		// is not a wrong answer but a query that will not run.
		gateSQL, gateArgs := plain, andArgs
		if primaryMap != "SpanAttributes" {
			gateSQL, gateArgs = attrGroupsClause("SpanAttributes", [][]LogAttrFilter{stripDescendants(g)}, time.Time{}, time.Time{})
		}
		groupSQL = append(groupSQL, gateSQL)
		groupArgs = append(groupArgs, gateArgs)
		groupMember = append(groupMember, groupMemberOf(g, gi))
		if !descendants || from.IsZero() || to.IsZero() {
			orParts = append(orParts, plain)
			args = append(args, andArgs...)
			continue
		}
		// The anchor is a question about SPANS whichever table the outer
		// query reads, so it is rendered against the span attributes.
		anchor, anchorArgs := plain, andArgs
		if primaryMap != "SpanAttributes" {
			anchor, anchorArgs = attrGroupsClause("SpanAttributes", [][]LogAttrFilter{stripDescendants(g)}, time.Time{}, time.Time{})
		}
		sub, subArgs := subtreeClauseWithin(anchor, anchorArgs, from, to, scope)
		if primaryMap == "SpanAttributes" {
			orParts = append(orParts, sub)
			args = append(args, subArgs...)
			continue
		}
		orParts = append(orParts, "("+plain+" OR "+sub+")")
		args = append(args, andArgs...)
		args = append(args, subArgs...)
	}
	if len(orParts) == 0 {
		return "", nil
	}
	clause := "(" + strings.Join(orParts, " OR ") + ")"
	if gate, gateArgs := allGroupsClause(primaryMap, groupSQL, groupArgs, groupMember, requireAll, from, to, scope); gate != "" {
		clause = "(" + clause + " AND " + gate + ")"
		args = append(args, gateArgs...)
	}
	if primaryMap == "LogAttributes" {
		// Beside the strict match and outside the gate: a log with no
		// trace cannot answer a question asked of a trace, as a metric
		// point cannot.
		if relaxed, rargs := relaxedGroupsClause(primaryMap, groups); relaxed != "" && relaxes(groups) {
			clause = "(" + clause + " OR (TraceId = '' AND " + relaxed + "))"
			args = append(args, rargs...)
		}
	}
	return clause, args
}

// relaxedGroupsClause renders member groups for a record that carries no
// span: each condition holds when it matches or when its key is absent
// from the record (relaxableFilter), and the groups are OR-ed. A SplitOnly
// group also requires the record to carry one of those keys.
func relaxedGroupsClause(primaryMap string, groups [][]LogAttrFilter) (string, []any) {
	var orParts []string
	var args []any
	for _, g := range groups {
		andParts := make([]string, 0, len(g)+1)
		var carries []string
		for _, f := range g {
			c, a := attrClauseIn(primaryMap, f)
			if relaxableFilter(primaryMap, f) {
				has := fmt.Sprintf("(mapContains(%[1]s, '%[2]s') OR mapContains(ResourceAttributes, '%[2]s'))", primaryMap, f.Key)
				c = "(NOT " + has + " OR " + c + ")"
				carries = append(carries, has)
			}
			andParts = append(andParts, c)
			args = append(args, a...)
		}
		// A group naming no key but services and environments claims the
		// whole service, split or not.
		if isSplitOnlyGroup(g) && len(carries) > 0 {
			andParts = append(andParts, "("+strings.Join(carries, " OR ")+")")
		}
		if len(andParts) > 0 {
			orParts = append(orParts, "("+strings.Join(andParts, " AND ")+")")
		}
	}
	if len(orParts) == 0 {
		return "", nil
	}
	return "(" + strings.Join(orParts, " OR ") + ")", args
}

// relaxableFilter reports whether a member's condition applies to a
// record without a span only when the record carries its key. Members
// are chosen by service and their conditions written against spans:
// `pipeline.name exists` keeps run-level traces out of an integration's
// messages, and no metric point carries pipeline.name, so applied as
// written it took the member's metrics away with no sign of it. A
// condition whose key the record does carry still applies, which is
// what splits a shared service whose metrics carry the splitting key.
//
// Not relaxed: service.name (membership), the environment (a read of one
// environment must not see another's points) and a metric's name, all of
// which every record has; and not_exists, which already holds for a
// record without the key.
func relaxableFilter(primaryMap string, f LogAttrFilter) bool {
	switch {
	case f.Key == serviceNameAttrKey, f.Key == EnvironmentAttrKey:
		return false
	case f.Key == MetricNameAttrKey && primaryMap == "MetricAttributes":
		return false
	case f.Op == AttrOpNotExists:
		return false
	}
	return true
}

// relaxes reports whether any member group has a condition the relaxed
// form would skip, so a predicate of services and environments alone
// renders as it always has.
func relaxes(groups [][]LogAttrFilter) bool {
	for _, g := range groups {
		for _, f := range g {
			if relaxableFilter("LogAttributes", f) {
				return true
			}
		}
	}
	return false
}

// isSplitOnlyGroup reports whether a group reads split records only.
func isSplitOnlyGroup(g []LogAttrFilter) bool {
	for _, f := range g {
		if f.SplitOnly {
			return true
		}
	}
	return false
}

// isSourceGroup reports whether a group is an integration's source.
func isSourceGroup(g []LogAttrFilter) bool {
	for _, f := range g {
		if f.Source {
			return true
		}
	}
	return false
}

// groupMemberOf is the member a group belongs to: the first filter's
// Member, or, when it has none, a member of its own. Negative so it can
// never collide with a member an integration set.
func groupMemberOf(g []LogAttrFilter, index int) int {
	for _, f := range g {
		if f.Member != nil {
			return *f.Member
		}
	}
	return -1 - index
}

// allGroupsClause renders "and this row's trace satisfies every one of the
// members", for a predicate whose rules are combined with all rather than
// any.
//
// The question cannot be asked of a row: a rule names a service, and one
// span is in one service, so a span can only ever satisfy one of them. It
// is asked of the trace, which is the unit a message is anyway.
//
// A member is satisfied when ANY of its groups is (#39). Its groups are
// the alternatives of one entry on the Services tab - "order-gateway
// where x = 1 or x = 2" is two groups - and requiring every group read
// that "or" as "and". members runs parallel to groups.
//
// Metrics carry no trace, and a single member is already its own
// conjunction, so both render nothing and the caller keeps the union.
func allGroupsClause(primaryMap string, groups []string, args [][]any, members []int, requireAll bool, from, to time.Time, scope traceScope) (string, []any) {
	order := make([]int, 0, len(groups))
	byMember := map[int][]int{}
	for i, m := range members {
		if _, ok := byMember[m]; !ok {
			order = append(order, m)
		}
		byMember[m] = append(byMember[m], i)
	}
	if !requireAll || len(order) < 2 || primaryMap == "MetricAttributes" || from.IsZero() || to.IsZero() {
		return "", nil
	}
	having := make([]string, 0, len(order))
	var havingArgs []any
	for _, m := range order {
		alts := make([]string, 0, len(byMember[m]))
		for _, i := range byMember[m] {
			alts = append(alts, "countIf("+groups[i]+") > 0")
			havingArgs = append(havingArgs, args[i]...)
		}
		if len(alts) == 1 {
			// A member of one group renders exactly as before members
			// existed, so an integration stored that way reads the same.
			having = append(having, alts[0])
			continue
		}
		having = append(having, "("+strings.Join(alts, " OR ")+")")
	}
	scopeSQL, scopeArgs := scope.and()
	// The WHERE narrows to the spans that satisfy SOME group before the
	// grouping, so the pass reads the integration's own traffic rather
	// than every span in the window.
	sql := fmt.Sprintf(`TraceId IN (
		SELECT TraceId FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ? AND (%s)%s
		GROUP BY TraceId
		HAVING %s
	)`, strings.Join(groups, " OR "), scopeSQL, strings.Join(having, " AND "))
	out := []any{from, to}
	for _, a := range args {
		out = append(out, a...)
	}
	out = append(out, scopeArgs...)
	out = append(out, havingArgs...)
	return sql, out
}

// stripDescendants returns the group with the two predicate-level flags
// cleared, for rendering it as a plain condition inside a lookup that is
// already the flag's own doing.
func stripDescendants(g []LogAttrFilter) []LogAttrFilter {
	out := make([]LogAttrFilter, len(g))
	for i, f := range g {
		f.Descendants = false
		f.RequireAllGroups = false
		out[i] = f
	}
	return out
}

// subtreeDepthCap bounds the walk down a trace. One level is added per
// step, so the cap is the deepest nesting followed; a trace is capped at
// its own span count first, which is the deepest it can be. The cap only
// guards a malformed trace whose parent links form a cycle.
const subtreeDepthCap = 512

// subtreeClause renders "this row's (TraceId, SpanId) is an anchor span or
// sits anywhere below one", for an anchor condition over the traces table.
//
// ClickHouse has no dependable recursive query for this, so the tree is
// walked per trace in arrays: each trace that holds an anchor is gathered
// as its (SpanId, ParentSpanId) edges, and arrayFold grows the set one
// level at a time from the anchors, keeping the newest level as the
// frontier so each step only asks about the spans it just added.
//
// Only traces holding an anchor are gathered, and both passes are bounded
// by the window: a child that started outside it is not followed, which is
// the same edge every windowed query already has.
func subtreeClause(anchor string, anchorArgs []any, from, to time.Time) (string, []any) {
	return subtreeClauseWithin(anchor, anchorArgs, from, to, traceScope{})
}

// subtreeClauseWithin is subtreeClause gathering only the traces in scope.
// The walk reads every span of every trace holding an anchor, with the
// anchor's attribute lookups, so over a long window on a busy integration
// it read nearly the whole table; a read that only counts some traces (the
// open-error scan counts traces with an error) gathers those alone.
func subtreeClauseWithin(anchor string, anchorArgs []any, from, to time.Time, scope traceScope) (string, []any) {
	scopeSQL, scopeArgs := scope.and()
	sql := fmt.Sprintf(`(TraceId, SpanId) IN (
		SELECT TraceId, arrayJoin(arrayDistinct(arrayFold(
		    (acc, _) -> (
		        arrayConcat(acc.1, arrayMap(e -> e.1, arrayFilter(e -> has(acc.2, e.2), edges))),
		        arrayMap(e -> e.1, arrayFilter(e -> has(acc.2, e.2), edges))),
		    range(least(length(edges), %d)), (anchors, anchors)).1))
		FROM (
		    SELECT TraceId,
		           groupArray((SpanId, ParentSpanId)) AS edges,
		           groupArrayIf(SpanId, %[2]s)        AS anchors
		    FROM traces
		    WHERE Timestamp >= ? AND Timestamp <= ?
		      AND TraceId IN (SELECT TraceId FROM traces WHERE Timestamp >= ? AND Timestamp <= ? AND %[2]s%[3]s)
		    GROUP BY TraceId
		)
	)`, subtreeDepthCap, anchor, scopeSQL)
	args := make([]any, 0, 2*len(anchorArgs)+4+len(scopeArgs))
	args = append(args, anchorArgs...)
	args = append(args, from, to, from, to)
	args = append(args, anchorArgs...)
	args = append(args, scopeArgs...)
	return sql, args
}

// SpanAttrGroupsClause is the span-table form of attrGroupsClause (primary
// map = SpanAttributes) for callers that AND a raw DNF predicate into a
// trace / message search. The window bounds any Descendants group; pass
// zero values only where the question is about a trace as a whole.
func SpanAttrGroupsClause(groups [][]LogAttrFilter, from, to time.Time) (string, []any) {
	return attrGroupsClause("SpanAttributes", groups, from, to)
}

// SpanSubtreeClause is subtreeClause for callers holding a raw anchor
// condition rather than attribute groups: the saved-view search, whose
// filters are already compiled to ClickHouse fragments.
func SpanSubtreeClause(anchor string, anchorArgs []any, from, to time.Time) (string, []any) {
	return subtreeClause(anchor, anchorArgs, from, to)
}

// SearchLogs returns logs in the range, newest first, with the optional
// filters applied. An empty Service searches across all services (the
// global Logs page); a non-empty Service narrows to one (the
// per-service section). Before pages by keyset on (Timestamp, ord
// hash): each returned row carries its Ord so the caller can build the
// next cursor from the last row.
func (s *Store) SearchLogs(ctx context.Context, p LogQueryParams) ([]LogRow, error) {
	where, args := logPredicates(p)
	if p.Before != nil {
		where = append(where, "(toUnixTimestamp64Nano(Timestamp) < ? OR (toUnixTimestamp64Nano(Timestamp) = ? AND toString(LogId) < ?))")
		args = append(args, p.Before.TSNano, p.Before.TSNano, p.Before.Ord)
	}
	limit := p.Limit
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	args = append(args, limit)

	sql := fmt.Sprintf(`
		SELECT
			Timestamp, ObservedTimestamp, TraceId, SpanId,
			SeverityNumber, SeverityText, ServiceName, ServiceNamespace,
			ScopeName, Body, ResourceAttributes, LogAttributes,
			toString(LogId) AS _ord
		FROM logs
		WHERE %s
		ORDER BY Timestamp DESC, _ord DESC
		LIMIT ?
	`, strings.Join(where, " AND "))

	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("search logs: %w", err)
	}
	defer rows.Close()

	var out []LogRow
	for rows.Next() {
		var r LogRow
		if err := rows.Scan(
			&r.Timestamp, &r.ObservedTimestamp, &r.TraceID, &r.SpanID,
			&r.SeverityNumber, &r.SeverityText, &r.ServiceName, &r.ServiceNamespace,
			&r.ScopeName, &r.Body, &r.ResourceAttributes, &r.LogAttributes,
			&r.LogID,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CountLogs returns how many logs match the params' filters in the
// range. Reuses logPredicates (severity floor, body-contains, service /
// ServiceIn scope, attribute predicates) so it stays in lockstep with
// SearchLogs. Backs the log-alert evaluator: it counts matches over the
// rule's trailing window and compares to the rule's threshold. Cursor /
// limit fields on the params are ignored.
// GetLogByID fetches a single log row by its LogId. Returns (row, true,
// nil) when found, (zero, false, nil) when not. The org filter applied
// via ctx (additional_table_filters) scopes this to the caller's org,
// so a LogId leaked from another tenant returns not-found.
func (s *Store) GetLogByID(ctx context.Context, id string) (LogRow, bool, error) {
	const sql = `
		SELECT
			Timestamp, ObservedTimestamp, TraceId, SpanId,
			SeverityNumber, SeverityText, ServiceName, ServiceNamespace,
			ScopeName, Body, ResourceAttributes, LogAttributes,
			toString(LogId) AS _ord
		FROM logs
		WHERE toString(LogId) = ?
		LIMIT 1
	`
	rows, err := s.conn.Query(ctx, sql, id)
	if err != nil {
		return LogRow{}, false, fmt.Errorf("get log by id: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		return LogRow{}, false, rows.Err()
	}
	var r LogRow
	if err := rows.Scan(
		&r.Timestamp, &r.ObservedTimestamp, &r.TraceID, &r.SpanID,
		&r.SeverityNumber, &r.SeverityText, &r.ServiceName, &r.ServiceNamespace,
		&r.ScopeName, &r.Body, &r.ResourceAttributes, &r.LogAttributes,
		&r.LogID,
	); err != nil {
		return LogRow{}, false, err
	}
	return r, true, nil
}

func (s *Store) CountLogs(ctx context.Context, p LogQueryParams) (uint64, error) {
	where, args := logPredicates(p)
	sql := "SELECT toUInt64(count()) FROM logs WHERE " + strings.Join(where, " AND ")
	var n uint64
	if err := s.conn.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count logs: %w", err)
	}
	return n, nil
}

// DistinctLogServices returns the service names that have logs in the
// range, alphabetically. Sourced from the logs table (not traces) so
// log-only emitters — a broker, a streaming platform — are included.
// Backs the searchable service filter on the Logs page.
func (s *Store) DistinctLogServices(ctx context.Context, from, to time.Time) ([]string, error) {
	const q = `
		SELECT DISTINCT ServiceName
		FROM logs
		WHERE Timestamp >= ? AND Timestamp <= ?
		ORDER BY ServiceName ASC
	`
	rows, err := s.conn.Query(ctx, q, from, to)
	if err != nil {
		return nil, fmt.Errorf("distinct log services: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// LogAttrKeyRow is one entry in the log attribute-key catalog: the key,
// how many times it was seen in the sample, an approximate distinct
// value count (uniqExact over the sample — under-counts very high
// cardinality keys, like the design's HLL sketch but cheaper), and
// whether every non-empty value parsed as a number (so the UI can offer
// numeric operators).
type LogAttrKeyRow struct {
	Key         string
	UseCount    uint64
	Cardinality uint64
	Numeric     bool
}

// LogAttrValueRow is one top-N value for an attribute key, with how many
// log events carried it. Backs the value-picker's second step.
type LogAttrValueRow struct {
	Value  string
	Events uint64
}

// DistinctLogAttributeKeys returns the attribute keys seen on a bounded
// recent sample of logs (both resource and log attributes, merged),
// each tagged numeric when all of its non-empty sampled values parse as
// a float. Backs the Logs page's attribute-filter key autocomplete and
// the per-key operator set. The inner LIMIT keeps the scan O(constant).
//
// serviceIn and groups scope the keys to what the caller may read (see
// pickerScope); both empty is the unrestricted, cell-wide list.
func (s *Store) DistinctLogAttributeKeys(ctx context.Context, from, to time.Time, sampleLimit int, serviceIn []string, groups [][]LogAttrFilter) ([]LogAttrKeyRow, error) {
	// sampleLimit is accepted for call-site compatibility and no longer
	// caps anything: the keys are aggregated over the window rather than
	// sampled from it. Kept rather than removed from the signature so
	// this change is one query, not a fan-out across callers.
	_ = sampleLimit
	// arrayJoin over a Map yields (key, value) tuples. Per key we count
	// uses and decide numeric = (≥1 non-empty value) AND (no non-empty
	// value fails toFloat64OrNull). min() across the two sources ANDs
	// their numeric verdicts.
	scope, scopeArgs := pickerScope("LogAttributes", serviceIn, groups, from, to)
	q := fmt.Sprintf(`
		SELECT key, toUInt64(sum(uses)) AS uses, toUInt64(max(card)) AS cardinality, min(is_numeric) AS numeric
		FROM (
			SELECT kv.1 AS key,
			       toUInt64(count()) AS uses,
			       toUInt64(uniqExact(kv.2)) AS card,
			       toUInt8(countIf(kv.2 != '') > 0 AND countIf(kv.2 != '' AND isNull(toFloat64OrNull(kv.2))) = 0) AS is_numeric
			FROM (SELECT arrayJoin(LogAttributes) AS kv FROM logs WHERE Timestamp >= ? AND Timestamp <= ?%[1]s LIMIT ?)
			GROUP BY key
			UNION ALL
			SELECT kv.1 AS key,
			       toUInt64(count()) AS uses,
			       toUInt64(uniqExact(kv.2)) AS card,
			       toUInt8(countIf(kv.2 != '') > 0 AND countIf(kv.2 != '' AND isNull(toFloat64OrNull(kv.2))) = 0) AS is_numeric
			FROM (SELECT arrayJoin(ResourceAttributes) AS kv FROM logs WHERE Timestamp >= ? AND Timestamp <= ?%[1]s LIMIT ?)
			GROUP BY key
		)
		GROUP BY key
		ORDER BY uses DESC, key ASC
		LIMIT 500
	`, scope)
	args := []any{from, to}
	args = append(args, scopeArgs...)
	args = append(args, sampleLimit, from, to)
	args = append(args, scopeArgs...)
	args = append(args, sampleLimit)
	rows, err := s.conn.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("distinct log attribute keys: %w", err)
	}
	defer rows.Close()
	var out []LogAttrKeyRow
	for rows.Next() {
		var r LogAttrKeyRow
		var numeric uint8
		if err := rows.Scan(&r.Key, &r.UseCount, &r.Cardinality, &numeric); err != nil {
			return nil, err
		}
		r.Numeric = numeric == 1
		out = append(out, r)
	}
	return out, rows.Err()
}

// LogAttrValues returns the top-N values for one attribute key in the
// range, ranked by how many log events carried each value. The key is
// interpolated (caller validates the charset); it reads the effective
// value (log attribute, else resource attribute) so it matches how the
// filters compare. Backs the value picker's second step.
//
// serviceIn and groups scope the values to what the caller may read (see
// pickerScope); both empty is the unrestricted, cell-wide list.
func (s *Store) LogAttrValues(ctx context.Context, key string, from, to time.Time, limit int, serviceIn []string, groups [][]LogAttrFilter) ([]LogAttrValueRow, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	eff := attrEffectiveExpr(key)
	scope, scopeArgs := pickerScope("LogAttributes", serviceIn, groups, from, to)
	sql := fmt.Sprintf(`
		SELECT v, toUInt64(count()) AS events
		FROM (
			SELECT %s AS v
			FROM logs
			WHERE Timestamp >= ? AND Timestamp <= ?%s
			  AND (mapContains(LogAttributes, '%s') OR mapContains(ResourceAttributes, '%s'))
		)
		WHERE v != ''
		GROUP BY v
		ORDER BY events DESC, v ASC
		LIMIT ?
	`, eff, scope, key, key)
	args := []any{from, to}
	args = append(args, scopeArgs...)
	args = append(args, limit)
	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("log attr values: %w", err)
	}
	defer rows.Close()
	var out []LogAttrValueRow
	for rows.Next() {
		var r LogAttrValueRow
		if err := rows.Scan(&r.Value, &r.Events); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// TraceAttrValuesScoped returns the top-N values for one span/resource
// attribute key, ranked by how many spans carried each value, scoped to the
// given services AND the integration's DNF matcher predicate in the window.
// The traces-table analogue of LogAttrValues; backs the value typeahead on
// the integration Messages tab. High-cardinality keys are bounded by LIMIT —
// the GROUP BY scans matching rows but only the top N are returned, so cost
// tracks scan volume (services ∩ window ∩ has-attribute), not value count.
//
// The key is interpolated (caller validates the charset via attrKeyRe); the
// service names, matcher args and limit bind positionally.
func (s *Store) TraceAttrValuesScoped(ctx context.Context, serviceNames []string, key string, from, to time.Time, limit int, attrGroups [][]LogAttrFilter) ([]LogAttrValueRow, error) {
	if len(serviceNames) == 0 {
		return []LogAttrValueRow{}, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	placeholders := make([]string, len(serviceNames))
	args := make([]any, 0, len(serviceNames)+3)
	for i, n := range serviceNames {
		placeholders[i] = "?"
		args = append(args, n)
	}
	args = append(args, from, to)
	// Same matcher predicate the message search applies — so the value list
	// reflects only rows that actually belong to the integration.
	attrSQL := ""
	if clause, cargs := attrGroupsClause("SpanAttributes", attrGroups, from, to); clause != "" {
		attrSQL = " AND " + clause
		args = append(args, cargs...)
	}
	args = append(args, limit)
	// Effective value = span attribute, else resource attribute — matching how
	// the filters compare.
	eff := attrEffectiveExprIn("SpanAttributes", key)
	sql := fmt.Sprintf(`
		SELECT v, toUInt64(count()) AS events
		FROM (
			SELECT %s AS v
			FROM traces
			WHERE ServiceName IN (%s)
			  AND Timestamp >= ? AND Timestamp <= ?
			  AND (mapContains(SpanAttributes, '%s') OR mapContains(ResourceAttributes, '%s'))%s
		)
		WHERE v != ''
		GROUP BY v
		ORDER BY events DESC, v ASC
		LIMIT ?
	`, eff, strings.Join(placeholders, ","), key, key, attrSQL)
	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("trace attr values (scoped): %w", err)
	}
	defer rows.Close()
	var out []LogAttrValueRow
	for rows.Next() {
		var r LogAttrValueRow
		if err := rows.Scan(&r.Value, &r.Events); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LogLevels are the named levels a log read can pick, in order, with
// their OTLP SeverityNumber ranges. TRACE (1-4) counts as debug, as the
// level badge reads it.
var LogLevels = []struct {
	Name     string
	From, To int32
}{
	{"debug", 1, 8},
	{"info", 9, 12},
	{"warn", 13, 16},
	{"error", 17, 20},
	{"fatal", 21, 24},
}

// IsLogLevel reports whether name is one of LogLevels.
func IsLogLevel(name string) bool {
	for _, l := range LogLevels {
		if l.Name == name {
			return true
		}
	}
	return false
}

// logLevelClause ORs the ranges of the picked levels. Unknown names are
// ignored (handlers reject them first); none known means no clause.
func logLevelClause(levels []string) (string, []any) {
	var parts []string
	var args []any
	for _, l := range LogLevels {
		for _, want := range levels {
			if want == l.Name {
				parts = append(parts, "SeverityNumber BETWEEN ? AND ?")
				args = append(args, l.From, l.To)
				break
			}
		}
	}
	if len(parts) == 0 {
		return "", nil
	}
	return "(" + strings.Join(parts, " OR ") + ")", args
}

// logPredicates builds the WHERE clauses + bind args shared by the log
// search and the volume histogram: time window, service, severity
// floor, body substring, trace id, and attribute filters. The cursor
// and limit are query-specific and added by the caller.
func logPredicates(p LogQueryParams) ([]string, []any) {
	where := []string{"Timestamp >= ?", "Timestamp <= ?"}
	args := []any{p.From, p.To}
	if p.Service != "" {
		where = append(where, "ServiceName = ?")
		args = append(args, p.Service)
	}
	if len(p.ServiceIn) > 0 {
		clause, cargs := inClause("ServiceName", p.ServiceIn)
		where = append(where, clause)
		args = append(args, cargs...)
	}
	if p.MinSeverity > 0 {
		where = append(where, "SeverityNumber >= ?")
		args = append(args, p.MinSeverity)
	}
	if clause, largs := logLevelClause(p.Levels); clause != "" {
		where = append(where, clause)
		args = append(args, largs...)
	}
	if p.BodyContains != "" {
		// Single-token query (no whitespace): AND a hasTokenCaseInsensitive
		// predicate so the tokenbf_v1 skip-index on Body can prune parts
		// before we touch them. The position match still runs for
		// confirmation (bloom filters can false-positive). For multi-word
		// queries we fall through to the slow path — bloom on a phrase
		// doesn't help. See docs/performance-audit.md → P0-4.
		if !strings.ContainsAny(p.BodyContains, " \t\n") {
			where = append(where, "hasTokenCaseInsensitive(Body, ?) AND positionCaseInsensitive(Body, ?) > 0")
			args = append(args, p.BodyContains, p.BodyContains)
		} else {
			where = append(where, "positionCaseInsensitive(Body, ?) > 0")
			args = append(args, p.BodyContains)
		}
	}
	if p.TraceID != "" {
		where = append(where, "TraceId = ?")
		args = append(args, p.TraceID)
	}
	for _, f := range p.Attrs {
		clause, cargs := attrClause(f)
		where = append(where, clause)
		args = append(args, cargs...)
	}
	// AttrGroups is a DNF predicate (e.g. an integration's OR matchers),
	// AND-ed in against the log attribute map.
	if clause, cargs := attrGroupsClause("LogAttributes", p.AttrGroups, p.From, p.To); clause != "" {
		where = append(where, clause)
		args = append(args, cargs...)
	}
	return where, args
}

// LogVolumeBucket is one time bucket of the volume histogram: log
// counts split into the four severity bands the histogram stacks
// (bottom→top: info → warn → err → fatal). "info" folds in debug/trace
// (everything below WARN) so the neutral bar represents quiet volume.
type LogVolumeBucket struct {
	Bucket time.Time
	Info   uint64
	Warn   uint64
	Err    uint64
	Fatal  uint64
}

// LogVolume returns per-bucket severity-banded counts for the volume
// histogram, applying the same filters as SearchLogs (minus cursor).
// stepSeconds is the bucket width the handler derives from the window.
func (s *Store) LogVolume(ctx context.Context, p LogQueryParams, stepSeconds int) ([]LogVolumeBucket, error) {
	if stepSeconds <= 0 {
		stepSeconds = 60
	}
	where, args := logPredicates(p)
	sql := fmt.Sprintf(`
		SELECT
			toStartOfInterval(Timestamp, INTERVAL %d SECOND) AS bucket,
			toUInt64(countIf(SeverityNumber < 13)) AS info,
			toUInt64(countIf(SeverityNumber >= 13 AND SeverityNumber < 17)) AS warn,
			toUInt64(countIf(SeverityNumber >= 17 AND SeverityNumber < 21)) AS err,
			toUInt64(countIf(SeverityNumber >= 21)) AS fatal
		FROM logs
		WHERE %s
		GROUP BY bucket
		ORDER BY bucket ASC
	`, stepSeconds, strings.Join(where, " AND "))
	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("log volume: %w", err)
	}
	defer rows.Close()
	var out []LogVolumeBucket
	for rows.Next() {
		var b LogVolumeBucket
		if err := rows.Scan(&b.Bucket, &b.Info, &b.Warn, &b.Err, &b.Fatal); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// LogGroupRow is one rollup row of a log search grouped by a dimension:
// total matching logs and how many were errors (severity ≥ 17).
type LogGroupRow struct {
	Key        string
	Count      uint64
	ErrorCount uint64
}

// LogGroups rolls up a log search by a dimension — "severity",
// "attribute" (using attrKey), or "service" (default) — honouring the
// same filters as SearchLogs (minus cursor/limit). attrKey must be
// validated by the caller. Integration grouping is done by the handler
// over the "service" rollup.
func (s *Store) LogGroups(ctx context.Context, p LogQueryParams, by, attrKey string) ([]LogGroupRow, error) {
	where, args := logPredicates(p)
	var groupExpr string
	switch by {
	case "severity":
		groupExpr = "multiIf(SeverityNumber >= 21, 'fatal', SeverityNumber >= 17, 'error', SeverityNumber >= 13, 'warn', 'info')"
	case "attribute":
		groupExpr = attrEffectiveExprIn("LogAttributes", attrKey)
		where = append(where, fmt.Sprintf("(mapContains(LogAttributes, '%[1]s') OR mapContains(ResourceAttributes, '%[1]s'))", attrKey))
	default:
		groupExpr = "ServiceName"
	}
	sql := fmt.Sprintf(`
		SELECT %[1]s AS gk,
		       toUInt64(count()) AS c,
		       toUInt64(countIf(SeverityNumber >= 17)) AS errs
		FROM logs
		WHERE %[2]s
		GROUP BY gk
		HAVING gk != ''
		ORDER BY c DESC, gk ASC
		LIMIT 300
	`, groupExpr, strings.Join(where, " AND "))
	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("log groups: %w", err)
	}
	defer rows.Close()
	var out []LogGroupRow
	for rows.Next() {
		var r LogGroupRow
		if err := rows.Scan(&r.Key, &r.Count, &r.ErrorCount); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MetricNameRow is one entry in a metric catalog: the metric name plus
// its OTLP type, unit, how many data points landed in the window, how
// many distinct services emitted it, and when it was last seen. The UI
// uses it to populate the metric picker before charting any one series.
type MetricNameRow struct {
	MetricName   string
	MetricType   string
	Unit         string
	PointCount   uint64
	ServiceCount uint64
	LastSeen     time.Time
}

// DistinctMetricServices returns the service names that emitted metrics
// in the range, alphabetically — the candidate set for resolving an
// integration to its member services.
func (s *Store) DistinctMetricServices(ctx context.Context, from, to time.Time) ([]string, error) {
	const q = `SELECT DISTINCT ServiceName FROM metrics WHERE Timestamp >= ? AND Timestamp <= ? ORDER BY ServiceName ASC`
	rows, err := s.conn.Query(ctx, q, from, to)
	if err != nil {
		return nil, fmt.Errorf("distinct metric services: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// metricServiceIn builds a bare "ServiceName IN (?,?,…)" clause plus its
// bind args for the metrics table, or ("", nil) when serviceIn is empty.
// Callers prefix " AND " as needed. Used to enforce group-policy service
// visibility on the global metric endpoints (a teamless caller never gets
// here — the handler short-circuits on empty access — but a team-scoped
// caller is constrained to exactly the services their policies grant).
// pickerScope renders the access scope of an attribute picker: the
// services the caller may read and, for a read through an integration,
// that integration's conditions against primaryMap. Returned as an
// " AND ..." suffix for a WHERE that already has its time bounds, with
// its args in order. Empty when the caller is unrestricted.
//
// The pickers list attribute KEYS and VALUES, which are data in their
// own right - an order number, a customer id - so they are scoped like
// the rows they come from, not left cell-wide.
func pickerScope(primaryMap string, serviceIn []string, groups [][]LogAttrFilter, from, to time.Time) (string, []any) {
	sql := ""
	var args []any
	if c, a := metricServiceIn(serviceIn); c != "" {
		sql += " AND " + c
		args = append(args, a...)
	}
	if c, a := attrGroupsClause(primaryMap, groups, from, to); c != "" {
		sql += " AND " + c
		args = append(args, a...)
	}
	return sql, args
}

func metricServiceIn(serviceIn []string) (clause string, args []any) {
	if len(serviceIn) == 0 {
		return "", nil
	}
	ph := make([]string, len(serviceIn))
	args = make([]any, len(serviceIn))
	for i, n := range serviceIn {
		ph[i] = "?"
		args[i] = n
	}
	return "ServiceName IN (" + strings.Join(ph, ",") + ")", args
}

// MetricNames returns the distinct metrics emitted in the range,
// alphabetically. An empty service catalogs every service's metrics
// (the global Metrics page); a non-empty service narrows to one (the
// per-service section). serviceIn, when non-empty, further restricts the
// catalog to a policy-derived allowlist of services. ServiceCount is how
// many distinct services reported each metric. A metric keeps one
// type/unit in practice, so any() is safe for those columns.
func (s *Store) MetricNames(ctx context.Context, service string, serviceIn []string, from, to time.Time) ([]MetricNameRow, error) {
	where := []string{"Timestamp >= ?", "Timestamp <= ?"}
	args := []any{from, to}
	if service != "" {
		where = append(where, "ServiceName = ?")
		args = append(args, service)
	}
	if c, a := metricServiceIn(serviceIn); c != "" {
		where = append(where, c)
		args = append(args, a...)
	}
	q := fmt.Sprintf(`
		SELECT
			MetricName,
			any(MetricType) AS metric_type,
			any(Unit) AS unit,
			toUInt64(count()) AS point_count,
			toUInt64(uniqExact(ServiceName)) AS service_count,
			max(Timestamp) AS last_seen
		FROM metrics
		WHERE %s
		GROUP BY MetricName
		ORDER BY MetricName ASC
	`, strings.Join(where, " AND "))
	rows, err := s.conn.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("metric names: %w", err)
	}
	defer rows.Close()

	var out []MetricNameRow
	for rows.Next() {
		var r MetricNameRow
		if err := rows.Scan(&r.MetricName, &r.MetricType, &r.Unit, &r.PointCount, &r.ServiceCount, &r.LastSeen); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MetricSeriesPoint is one time bucket of a charted metric series.
type MetricSeriesPoint struct {
	Bucket time.Time
	Value  float64
}

// MetricSeriesResult is a charted series plus the metadata the UI needs
// to label it: the OTLP type, the unit, and which aggregation we picked
// for that type (so the y-axis can read "avg" vs "increase").
type MetricSeriesResult struct {
	MetricType  string
	Unit        string
	Aggregation string // "avg" | "increase"
	Points      []MetricSeriesPoint
}

// metricBucketValue maps one bucket's raw aggregates to the charted
// value, applying the type-appropriate aggregation, and reports which
// aggregation it used:
//
//   - gauge / non-monotonic sum → avg(Value): the mean reading.
//   - monotonic sum (a counter) → increase: the rise in the cumulative
//     value from the previous bucket to this one (delta of per-bucket
//     max values), floored at 0 so a counter reset doesn't render
//     negative. The first bucket has no predecessor (havePrev false), so
//     its increase is reported as 0. Computed across buckets — a
//     within-bucket max-min would read 0 whenever a bucket holds a
//     single point.
//   - histogram → mean observation: sum(Value)/sum(Count), where Value
//     is the bucket sum and Count the observation count.
//
// The caller owns prevMax/havePrev state (it differs per series) and
// must update prevMax = maxValue after each monotonic-sum bucket.
func metricBucketValue(metricType string, isMonotonic uint8, avgValue, maxValue, sumValue float64, sumCount uint64, prevMax float64, havePrev bool) (value float64, aggregation string) {
	switch {
	case metricType == "histogram":
		aggregation = "avg"
		if sumCount > 0 {
			value = sumValue / float64(sumCount)
		}
	case metricType == "sum" && isMonotonic == 1:
		aggregation = "increase"
		if havePrev {
			if d := maxValue - prevMax; d > 0 {
				value = d
			}
		}
	default:
		aggregation = "avg"
		value = avgValue
	}
	return value, aggregation
}

// metricSeriesValue applies an explicit per-bucket transform, falling back to
// the type-based default (metricBucketValue) for "" / "auto". Lets a chart turn
// a counter into an increase or a per-second rate over the bucket, or show the
// raw reading — the bucket width (stepSeconds) IS the interval.
//
//	raw      — the value as stored (counter: cumulative max; else avg)
//	increase — counter rise within the bucket (Δ, reset-guarded)
//	rate     — increase / stepSeconds (per-second)
//	auto/""  — metricBucketValue's type-based choice
func metricSeriesValue(transform, metricType string, isMonotonic uint8, avgValue, maxValue, sumValue float64, sumCount uint64, prevMax float64, havePrev bool, stepSeconds int) (value float64, aggregation string) {
	switch transform {
	case "raw":
		if isMonotonic == 1 {
			return maxValue, "raw"
		}
		return avgValue, "raw"
	case "increase", "rate":
		var inc float64
		if havePrev {
			if d := maxValue - prevMax; d > 0 {
				inc = d
			}
		}
		if transform == "rate" {
			if stepSeconds > 0 {
				return inc / float64(stepSeconds), "rate"
			}
			return inc, "rate"
		}
		return inc, "increase"
	default:
		return metricBucketValue(metricType, isMonotonic, avgValue, maxValue, sumValue, sumCount, prevMax, havePrev)
	}
}

// metricSeriesSelect is the per-bucket projection shared by the
// single-series and by-service queries. %s is the GROUP BY / ORDER BY
// key prefix (empty for single-series, "ServiceName, " for by-service).
const metricSeriesSelect = `
		SELECT
			%s
			toStartOfInterval(Timestamp, INTERVAL %d SECOND) AS bucket,
			any(MetricType) AS metric_type,
			max(IsMonotonic) AS is_monotonic,
			any(Unit) AS unit,
			avg(Value) AS avg_value,
			max(Value) AS max_value,
			sum(Value) AS sum_value,
			toUInt64(sum(Count)) AS sum_count
		FROM metrics
		WHERE %s
		GROUP BY %s bucket
		ORDER BY %s bucket ASC`

// MetricSeries returns a single time-bucketed series for one metric of
// one service. stepSeconds is the bucket width — an integer the handler
// derives from the window (never user free-text) so interpolating it
// into the INTERVAL literal is safe. All label combinations of the
// metric are folded together — v1 charts the metric, not per-attribute
// series.
func (s *Store) MetricSeries(ctx context.Context, service, metricName string, from, to time.Time, stepSeconds int, transform string) (MetricSeriesResult, error) {
	if stepSeconds <= 0 {
		stepSeconds = 60
	}
	sql := fmt.Sprintf(metricSeriesSelect, "", stepSeconds,
		"ServiceName = ? AND MetricName = ? AND Timestamp >= ? AND Timestamp <= ?", "", "")

	rows, err := s.conn.Query(ctx, sql, service, metricName, from, to)
	if err != nil {
		return MetricSeriesResult{}, fmt.Errorf("metric series: %w", err)
	}
	defer rows.Close()

	var res MetricSeriesResult
	var prevMax float64
	havePrev := false
	for rows.Next() {
		var (
			bucket      time.Time
			metricType  string
			isMonotonic uint8
			unit        string
			avgValue    float64
			maxValue    float64
			sumValue    float64
			sumCount    uint64
		)
		if err := rows.Scan(&bucket, &metricType, &isMonotonic, &unit, &avgValue, &maxValue, &sumValue, &sumCount); err != nil {
			return MetricSeriesResult{}, err
		}
		res.MetricType = metricType
		res.Unit = unit
		value, agg := metricSeriesValue(transform, metricType, isMonotonic, avgValue, maxValue, sumValue, sumCount, prevMax, havePrev, stepSeconds)
		res.Aggregation = agg
		prevMax, havePrev = maxValue, true
		res.Points = append(res.Points, MetricSeriesPoint{Bucket: bucket, Value: safeFloat(value)})
	}
	return res, rows.Err()
}

// MetricServiceSeries is one service's charted series of a metric.
type MetricServiceSeries struct {
	ServiceName string
	Points      []MetricSeriesPoint
}

// MetricSeriesByServiceResult is the by-service charting result: the
// shared metadata (type, unit, aggregation) plus one series per
// emitting service, ordered by service name.
type MetricSeriesByServiceResult struct {
	MetricType  string
	Unit        string
	Aggregation string
	Series      []MetricServiceSeries
}

// MetricSeriesByService returns one time-bucketed series per service
// emitting the metric — the data behind the global Metrics page's
// one-line-per-service chart. serviceFilter narrows to specific
// services when non-empty. Buckets align across services (same
// toStartOfInterval boundaries) so the UI can pivot them into a single
// multi-line dataset. The monotonic-counter increase is tracked
// per-service: prevMax resets at each service boundary.
func (s *Store) MetricSeriesByService(ctx context.Context, metricName string, from, to time.Time, stepSeconds int, serviceFilter []string, transform string) (MetricSeriesByServiceResult, error) {
	if stepSeconds <= 0 {
		stepSeconds = 60
	}
	where := []string{"MetricName = ?", "Timestamp >= ?", "Timestamp <= ?"}
	args := []any{metricName, from, to}
	if len(serviceFilter) > 0 {
		placeholders := make([]string, len(serviceFilter))
		for i, name := range serviceFilter {
			placeholders[i] = "?"
			args = append(args, name)
		}
		where = append(where, "ServiceName IN ("+strings.Join(placeholders, ",")+")")
	}
	sql := fmt.Sprintf(metricSeriesSelect, "ServiceName,", stepSeconds,
		strings.Join(where, " AND "), "ServiceName,", "ServiceName,")

	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return MetricSeriesByServiceResult{}, fmt.Errorf("metric series by service: %w", err)
	}
	defer rows.Close()

	var res MetricSeriesByServiceResult
	var cur *MetricServiceSeries
	var prevMax float64
	havePrev := false
	for rows.Next() {
		var (
			serviceName string
			bucket      time.Time
			metricType  string
			isMonotonic uint8
			unit        string
			avgValue    float64
			maxValue    float64
			sumValue    float64
			sumCount    uint64
		)
		if err := rows.Scan(&serviceName, &bucket, &metricType, &isMonotonic, &unit, &avgValue, &maxValue, &sumValue, &sumCount); err != nil {
			return MetricSeriesByServiceResult{}, err
		}
		res.MetricType = metricType
		res.Unit = unit
		// Rows are ordered by ServiceName; a change starts a new series
		// and resets the per-service counter state.
		if cur == nil || cur.ServiceName != serviceName {
			res.Series = append(res.Series, MetricServiceSeries{ServiceName: serviceName})
			cur = &res.Series[len(res.Series)-1]
			prevMax, havePrev = 0, false
		}
		value, agg := metricSeriesValue(transform, metricType, isMonotonic, avgValue, maxValue, sumValue, sumCount, prevMax, havePrev, stepSeconds)
		res.Aggregation = agg
		prevMax, havePrev = maxValue, true
		cur.Points = append(cur.Points, MetricSeriesPoint{Bucket: bucket, Value: safeFloat(value)})
	}
	return res, rows.Err()
}

// MetricCatalogParams narrows the metric explorer catalog: an optional
// name substring, an optional OTLP type, and attribute filters over
// MetricAttributes/ResourceAttributes, AND-ed. StepSeconds is the
// sparkline bucket width.
type MetricCatalogParams struct {
	Service     string
	ServiceIn   []string // ServiceName IN (...); scopes to an integration's services
	NameQuery   string
	MetricType  string
	From        time.Time
	To          time.Time
	StepSeconds int
	Attrs       []LogAttrFilter
	// AttrGroups is a DNF predicate AND-ed on top of Attrs — an
	// integration's OR attribute matchers, against MetricAttributes.
	AttrGroups [][]LogAttrFilter
	// Limit caps how many metrics (alphabetical, after the name filter)
	// are returned — so a broad/empty query never computes values +
	// sparklines for the whole estate. 0 = no limit.
	Limit int
}

// MetricCatalogRow is one metric in the explorer table: the headline
// (type-aware) current value, a sparkline of the windowed series, and
// how many distinct (service, label-set) series roll up into it.
type MetricCatalogRow struct {
	MetricName  string
	MetricType  string
	Unit        string
	IsMonotonic uint8
	Aggregation string // "latest" | "rate" | "mean"
	Value       float64
	SeriesCount uint64
	PointCount  uint64
	LastSeen    time.Time
	Spark       []float64
}

// metricPredicates builds the WHERE clauses + bind args shared by the
// catalog's aggregate and sparkline queries. Attribute filters resolve
// against MetricAttributes first, then ResourceAttributes.
func metricPredicates(p MetricCatalogParams) ([]string, []any) {
	where := []string{"Timestamp >= ?", "Timestamp <= ?"}
	args := []any{p.From, p.To}
	if p.Service != "" {
		where = append(where, "ServiceName = ?")
		args = append(args, p.Service)
	}
	if len(p.ServiceIn) > 0 {
		clause, cargs := inClause("ServiceName", p.ServiceIn)
		where = append(where, clause)
		args = append(args, cargs...)
	}
	if p.NameQuery != "" {
		where = append(where, "positionCaseInsensitive(MetricName, ?) > 0")
		args = append(args, p.NameQuery)
	}
	if p.MetricType != "" {
		where = append(where, "MetricType = ?")
		args = append(args, p.MetricType)
	}
	for _, f := range p.Attrs {
		clause, cargs := attrClauseIn("MetricAttributes", f)
		where = append(where, clause)
		args = append(args, cargs...)
	}
	if clause, cargs := attrGroupsClause("MetricAttributes", p.AttrGroups, p.From, p.To); clause != "" {
		where = append(where, clause)
		args = append(args, cargs...)
	}
	return where, args
}

// MetricMatchCounts is how many metric series, and data points, match p
// across every metric - what the integration editor reports for a
// member whose telemetry is metrics rather than traces.
//
// It filters with metricPredicates, the metric catalog's predicate, so
// the rows it counts are the rows the integration's Metrics tab shows. A
// series is one (metric, service, attributes, resource attributes)
// stream, the definition MetricSeriesCount uses for alert rules: one
// queue of a broker is one series of its own, because the queue name is
// a resource attribute.
func (s *Store) MetricMatchCounts(ctx context.Context, p MetricCatalogParams) (series, points uint64, err error) {
	where, args := metricPredicates(p)
	q := fmt.Sprintf(`
		SELECT
			toUInt64(uniqExact((MetricName, ServiceName, ServiceNamespace, mapSort(MetricAttributes), mapSort(ResourceAttributes)))),
			toUInt64(count())
		FROM metrics
		WHERE %s`, strings.Join(where, " AND "))
	if err := s.conn.QueryRow(ctx, q, args...).Scan(&series, &points); err != nil {
		return 0, 0, fmt.Errorf("metric match counts: %w", err)
	}
	return series, points, nil
}

// AnyMetricPoint says whether any metric point matches p, with the same
// predicate as MetricMatchCounts. Asking whether an integration with no
// traces carried metrics used to count its series over the whole window
// (MetricMatchCounts), once per quiet integration per list refresh: a
// raw scan of every attribute map that grew with the window. One point
// is enough to answer.
func (s *Store) AnyMetricPoint(ctx context.Context, p MetricCatalogParams) (bool, error) {
	where, args := metricPredicates(p)
	q := fmt.Sprintf(`SELECT 1 FROM metrics WHERE %s LIMIT 1`, strings.Join(where, " AND "))
	rows, err := s.conn.Query(ctx, q, args...)
	if err != nil {
		return false, fmt.Errorf("any metric point: %w", err)
	}
	defer rows.Close()
	found := rows.Next()
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("any metric point: %w", err)
	}
	return found, nil
}

// metricHeadlineValue maps a metric's windowed aggregates to the single
// "current" value the explorer table shows, by OTLP type:
//   - histogram          → mean observation (sum/count)
//   - monotonic sum       → per-second rate over the window
//   - gauge / other sum   → latest reading
func metricHeadlineValue(metricType string, isMonotonic uint8, latest, earliest, sumValue float64, sumCount uint64, spanSeconds float64) (float64, string) {
	switch {
	case metricType == "histogram":
		if sumCount > 0 {
			return sumValue / float64(sumCount), "mean"
		}
		return 0, "mean"
	case metricType == "sum" && isMonotonic == 1:
		if spanSeconds > 0 {
			if r := (latest - earliest) / spanSeconds; r > 0 {
				return r, "rate"
			}
		}
		return 0, "rate"
	default:
		return latest, "latest"
	}
}

// MetricCatalog returns the explorer table: one row per metric matching
// the filters, each with a type-aware headline value, a sparkline, and
// a distinct-series count. Two passes: an aggregate query for the
// headline numbers + series count, and a bucketed query (reusing
// metricSeriesSelect grouped by MetricName) for the sparklines.
func (s *Store) MetricCatalog(ctx context.Context, p MetricCatalogParams) ([]MetricCatalogRow, error) {
	if p.StepSeconds <= 0 {
		p.StepSeconds = 60
	}
	where, args := metricPredicates(p)
	whereSQL := strings.Join(where, " AND ")

	// Bound how many metrics we materialize (values + sparklines) so a
	// broad query never scans the whole estate. p.Limit is an int we
	// control, so it's safe to inline.
	limitSQL := ""
	if p.Limit > 0 {
		limitSQL = fmt.Sprintf("\n\t\tLIMIT %d", p.Limit)
	}

	// Pass 1: per-metric aggregates.
	aggSQL := fmt.Sprintf(`
		SELECT
			MetricName,
			any(MetricType) AS mtype,
			any(Unit) AS unit,
			max(IsMonotonic) AS is_monotonic,
			toUInt64(uniqExact(ServiceName, mapSort(MetricAttributes))) AS series,
			toUInt64(count()) AS points,
			max(Timestamp) AS last_seen,
			argMax(Value, Timestamp) AS latest_v,
			argMin(Value, Timestamp) AS earliest_v,
			sum(Value) AS sum_v,
			toUInt64(sum(Count)) AS sum_c,
			min(Timestamp) AS first_ts,
			max(Timestamp) AS last_ts
		FROM metrics
		WHERE %s
		GROUP BY MetricName
		ORDER BY MetricName ASC%s
	`, whereSQL, limitSQL)

	rows, err := s.conn.Query(ctx, aggSQL, args...)
	if err != nil {
		return nil, fmt.Errorf("metric catalog aggregate: %w", err)
	}
	defer rows.Close()

	type agg struct {
		idx int
		row MetricCatalogRow
	}
	byName := map[string]*agg{}
	var out []MetricCatalogRow
	for rows.Next() {
		var (
			name        string
			mtype, unit string
			isMono      uint8
			series      uint64
			points      uint64
			lastSeen    time.Time
			latestV     float64
			earliestV   float64
			sumV        float64
			sumC        uint64
			firstTS     time.Time
			lastTS      time.Time
		)
		if err := rows.Scan(&name, &mtype, &unit, &isMono, &series, &points, &lastSeen, &latestV, &earliestV, &sumV, &sumC, &firstTS, &lastTS); err != nil {
			return nil, err
		}
		value, aggregation := metricHeadlineValue(mtype, isMono, latestV, earliestV, sumV, sumC, lastTS.Sub(firstTS).Seconds())
		out = append(out, MetricCatalogRow{
			MetricName:  name,
			MetricType:  mtype,
			Unit:        unit,
			IsMonotonic: isMono,
			Aggregation: aggregation,
			Value:       safeFloat(value),
			SeriesCount: series,
			PointCount:  points,
			LastSeen:    lastSeen,
		})
		byName[name] = &agg{idx: len(out) - 1}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}

	// Pass 2: sparklines, bucketed per metric (reuse the shared select).
	sparkSQL := fmt.Sprintf(metricSeriesSelect, "MetricName,", p.StepSeconds, whereSQL, "MetricName,", "MetricName,")
	srows, err := s.conn.Query(ctx, sparkSQL, args...)
	if err != nil {
		return nil, fmt.Errorf("metric catalog sparkline: %w", err)
	}
	defer srows.Close()

	var curName string
	var prevMax float64
	havePrev := false
	for srows.Next() {
		var (
			name        string
			bucket      time.Time
			metricType  string
			isMonotonic uint8
			unit        string
			avgValue    float64
			maxValue    float64
			sumValue    float64
			sumCount    uint64
		)
		if err := srows.Scan(&name, &bucket, &metricType, &isMonotonic, &unit, &avgValue, &maxValue, &sumValue, &sumCount); err != nil {
			return nil, err
		}
		if name != curName {
			curName, prevMax, havePrev = name, 0, false
		}
		value, _ := metricBucketValue(metricType, isMonotonic, avgValue, maxValue, sumValue, sumCount, prevMax, havePrev)
		prevMax, havePrev = maxValue, true
		if a, ok := byName[name]; ok {
			out[a.idx].Spark = append(out[a.idx].Spark, safeFloat(value))
		}
	}
	return out, srows.Err()
}

// inClause renders a `col IN (?, ?, …)` predicate plus its bind args.
func inClause(col string, vals []string) (string, []any) {
	ph := make([]string, len(vals))
	args := make([]any, len(vals))
	for i, v := range vals {
		ph[i] = "?"
		args[i] = v
	}
	return col + " IN (" + strings.Join(ph, ", ") + ")", args
}

// MetricGroupRow is one rollup row of the metric catalog grouped by a
// dimension: how many distinct metrics, series, and points fall in it.
type MetricGroupRow struct {
	Key         string
	MetricCount uint64
	SeriesCount uint64
	PointCount  uint64
}

// MetricGroups rolls up the catalog by a dimension — "type", "attribute"
// (using attrKey), or "service" (default) — honouring the same filters
// as MetricCatalog. Empty group keys are dropped. attrKey must be
// validated by the caller (it is interpolated). Integration grouping is
// done by the handler over the "service" rollup.
func (s *Store) MetricGroups(ctx context.Context, p MetricCatalogParams, by, attrKey string) ([]MetricGroupRow, error) {
	where, args := metricPredicates(p)
	var groupExpr string
	switch by {
	case "type":
		groupExpr = "MetricType"
	case "attribute":
		groupExpr = attrEffectiveExprIn("MetricAttributes", attrKey)
		where = append(where, fmt.Sprintf("(mapContains(MetricAttributes, '%[1]s') OR mapContains(ResourceAttributes, '%[1]s'))", attrKey))
	default:
		groupExpr = "ServiceName"
	}
	sql := fmt.Sprintf(`
		SELECT %[1]s AS gk,
		       toUInt64(uniqExact(MetricName)) AS metrics,
		       toUInt64(uniqExact(ServiceName, mapSort(MetricAttributes))) AS series,
		       toUInt64(count()) AS points
		FROM metrics
		WHERE %[2]s
		GROUP BY gk
		HAVING gk != ''
		ORDER BY metrics DESC, gk ASC
		LIMIT 300
	`, groupExpr, strings.Join(where, " AND "))
	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("metric groups: %w", err)
	}
	defer rows.Close()
	var out []MetricGroupRow
	for rows.Next() {
		var r MetricGroupRow
		if err := rows.Scan(&r.Key, &r.MetricCount, &r.SeriesCount, &r.PointCount); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MetricAttributeKeys discovers the attribute keys present on metrics in
// the window, with usage count, cardinality, and a numeric flag — the
// metrics analogue of DistinctLogAttributeKeys. Both the per-point
// MetricAttributes and the ResourceAttributes are surfaced. A non-empty
// metricName scopes discovery to one metric (the drawer's per-metric
// Attributes section); "" spans all metrics (the explorer filter picker).
//
// groups is a bound integration's conditions, for a read through an
// integration (nil for none).
func (s *Store) MetricAttributeKeys(ctx context.Context, metricName string, serviceIn []string, groups [][]LogAttrFilter, from, to time.Time, sampleLimit int) ([]LogAttrKeyRow, error) {
	if sampleLimit <= 0 {
		sampleLimit = 4000
	}
	// The inner samples take the most RECENT rows (ORDER BY Timestamp
	// DESC) so accumulated history — e.g. many cumulative-counter points
	// from earlier with sparser labels — doesn't crowd current
	// attributes out of the bounded sample.
	metricPred := ""
	if metricName != "" {
		metricPred = " AND MetricName = ?"
	}
	// Group-policy service allowlist, appended to BOTH UNION subqueries'
	// WHERE (after the optional MetricName predicate, before the LIMIT).
	svcClause, svcArgs := pickerScope("MetricAttributes", serviceIn, groups, from, to)
	metricPred += svcClause
	q := fmt.Sprintf(`
		SELECT key, toUInt64(sum(uses)) AS uses, toUInt64(max(card)) AS cardinality, min(is_numeric) AS numeric
		FROM (
			SELECT kv.1 AS key,
			       toUInt64(count()) AS uses,
			       toUInt64(uniqExact(kv.2)) AS card,
			       toUInt8(countIf(kv.2 != '') > 0 AND countIf(kv.2 != '' AND isNull(toFloat64OrNull(kv.2))) = 0) AS is_numeric
			FROM (SELECT arrayJoin(MetricAttributes) AS kv FROM (SELECT MetricAttributes FROM metrics WHERE Timestamp >= ? AND Timestamp <= ?%[1]s ORDER BY Timestamp DESC LIMIT ?))
			GROUP BY key
			UNION ALL
			SELECT kv.1 AS key,
			       toUInt64(count()) AS uses,
			       toUInt64(uniqExact(kv.2)) AS card,
			       toUInt8(countIf(kv.2 != '') > 0 AND countIf(kv.2 != '' AND isNull(toFloat64OrNull(kv.2))) = 0) AS is_numeric
			FROM (SELECT arrayJoin(ResourceAttributes) AS kv FROM (SELECT ResourceAttributes FROM metrics WHERE Timestamp >= ? AND Timestamp <= ?%[1]s ORDER BY Timestamp DESC LIMIT ?))
			GROUP BY key
		)
		GROUP BY key
		ORDER BY uses DESC, key ASC
		LIMIT 500
	`, metricPred)
	args := []any{from, to}
	if metricName != "" {
		args = append(args, metricName)
	}
	args = append(args, svcArgs...)
	args = append(args, sampleLimit, from, to)
	if metricName != "" {
		args = append(args, metricName)
	}
	args = append(args, svcArgs...)
	args = append(args, sampleLimit)
	rows, err := s.conn.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("metric attribute keys: %w", err)
	}
	defer rows.Close()
	var out []LogAttrKeyRow
	for rows.Next() {
		var r LogAttrKeyRow
		var numeric uint8
		if err := rows.Scan(&r.Key, &r.UseCount, &r.Cardinality, &numeric); err != nil {
			return nil, err
		}
		r.Numeric = numeric == 1
		out = append(out, r)
	}
	return out, rows.Err()
}

// MetricAttributeValues returns the top-N values for one attribute key on
// metrics in the window, ranked by point count — the metrics analogue of
// LogAttrValues. A non-empty metricName scopes to one metric. A non-empty
// search restricts to values containing it (case-insensitive), so the UI
// can show the top 10 yet still find a value buried beyond the cap when an
// attribute has hundreds of distinct values.
//
// groups is a bound integration's conditions, for a read through an
// integration (nil for none).
func (s *Store) MetricAttributeValues(ctx context.Context, key, metricName, search string, serviceIn []string, groups [][]LogAttrFilter, from, to time.Time, limit int) ([]LogAttrValueRow, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	eff := attrEffectiveExprIn("MetricAttributes", key)
	metricPred := ""
	args := []any{from, to}
	if metricName != "" {
		metricPred = " AND MetricName = ?"
		args = append(args, metricName)
	}
	if c, a := pickerScope("MetricAttributes", serviceIn, groups, from, to); c != "" {
		metricPred += c
		args = append(args, a...)
	}
	searchPred := ""
	if search != "" {
		searchPred = " AND positionCaseInsensitive(v, ?) > 0"
		args = append(args, search)
	}
	args = append(args, limit)
	sql := fmt.Sprintf(`
		SELECT v, toUInt64(count()) AS events
		FROM (
			SELECT %s AS v
			FROM metrics
			WHERE Timestamp >= ? AND Timestamp <= ?%s
			  AND (mapContains(MetricAttributes, '%s') OR mapContains(ResourceAttributes, '%s'))
		)
		WHERE v != ''%s
		GROUP BY v
		ORDER BY events DESC, v ASC
		LIMIT ?
	`, eff, metricPred, key, key, searchPred)
	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("metric attribute values: %w", err)
	}
	defer rows.Close()
	var out []LogAttrValueRow
	for rows.Next() {
		var r LogAttrValueRow
		if err := rows.Scan(&r.Value, &r.Events); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UsageVolumeRow is a per-service tally of ingested telemetry: trace
// spans, metric data points + distinct active series, and log records.
type UsageVolumeRow struct {
	Service      string
	Spans        uint64
	MetricPoints uint64
	MetricSeries uint64
	Logs         uint64
}

// UsageVolume returns per-service ingestion counts across the three
// signals — spans (traces), metric data points + active series (metrics)
// and log records (logs). When windowed is false it counts everything
// currently stored in each table (total at rest, after retention/TTL);
// when true it bounds the count to [from, to]. serviceIn, when non-empty,
// restricts to the caller's visible services (G5). One grouped count per
// signal table, merged by service in Go so a service that emits only one
// signal still appears. A metric "series" is a distinct
// (MetricName, MetricAttributes) within a service — the same definition the
// metric catalog uses. Order is unspecified; callers sort. Grand totals
// are the sum of the rows.
func (s *Store) UsageVolume(ctx context.Context, serviceIn []string, from, to time.Time, windowed bool) ([]UsageVolumeRow, error) {
	svcClause, svcArgs := metricServiceIn(serviceIn) // generic "ServiceName IN (...)"
	byService := map[string]*UsageVolumeRow{}
	row := func(name string) *UsageVolumeRow {
		r := byService[name]
		if r == nil {
			r = &UsageVolumeRow{Service: name}
			byService[name] = r
		}
		return r
	}
	buildWhere := func() (string, []any) {
		conds := []string{}
		args := []any{}
		if windowed {
			conds = append(conds, "Timestamp >= ?", "Timestamp <= ?")
			args = append(args, from, to)
		}
		if svcClause != "" {
			conds = append(conds, svcClause)
			args = append(args, svcArgs...)
		}
		if len(conds) == 0 {
			return "", args
		}
		return "WHERE " + strings.Join(conds, " AND "), args
	}

	// Spans + logs: a plain row count per service.
	countOnly := []struct {
		table string
		set   func(*UsageVolumeRow, uint64)
	}{
		{"traces", func(r *UsageVolumeRow, n uint64) { r.Spans = n }},
		{"logs", func(r *UsageVolumeRow, n uint64) { r.Logs = n }},
	}
	for _, sig := range countOnly {
		where, args := buildWhere()
		sql := fmt.Sprintf("SELECT ServiceName, toUInt64(count()) AS n FROM %s %s GROUP BY ServiceName", sig.table, where)
		rows, err := s.conn.Query(ctx, sql, args...)
		if err != nil {
			return nil, fmt.Errorf("usage volume %s: %w", sig.table, err)
		}
		for rows.Next() {
			var name string
			var n uint64
			if err := rows.Scan(&name, &n); err != nil {
				rows.Close()
				return nil, err
			}
			sig.set(row(name), n)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	// Metrics: data points (count) + active series (distinct metric+labels).
	{
		where, args := buildWhere()
		sql := fmt.Sprintf(
			"SELECT ServiceName, toUInt64(count()) AS n, toUInt64(uniqExact(MetricName, mapSort(MetricAttributes))) AS series FROM metrics %s GROUP BY ServiceName",
			where,
		)
		rows, err := s.conn.Query(ctx, sql, args...)
		if err != nil {
			return nil, fmt.Errorf("usage volume metrics: %w", err)
		}
		for rows.Next() {
			var name string
			var n, series uint64
			if err := rows.Scan(&name, &n, &series); err != nil {
				rows.Close()
				return nil, err
			}
			r := row(name)
			r.MetricPoints = n
			r.MetricSeries = series
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	out := make([]UsageVolumeRow, 0, len(byService))
	for _, r := range byService {
		out = append(out, *r)
	}
	return out, nil
}

// SignalStorageRow is the on-disk footprint of one telemetry table.
type SignalStorageRow struct {
	Table           string
	CompressedBytes uint64
	Rows            uint64
}

// TableStorage returns the on-disk (compressed) size and row count of the
// three telemetry tables from system.parts (active parts only) — the real
// storage footprint, whole-table and all-time. Lets the API derive an
// approximate bytes-per-row so per-service counts can be shown as an
// estimated size (exact per-service compressed bytes aren't available;
// compression spans rows of many services).
func (s *Store) TableStorage(ctx context.Context) (map[string]SignalStorageRow, error) {
	const q = `
		SELECT table,
		       toUInt64(sum(data_compressed_bytes)) AS bytes,
		       toUInt64(sum(rows)) AS rows
		FROM system.parts
		WHERE active AND database = currentDatabase() AND table IN ('traces', 'metrics', 'logs')
		GROUP BY table`
	rows, err := s.conn.Query(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("table storage: %w", err)
	}
	defer rows.Close()
	out := map[string]SignalStorageRow{}
	for rows.Next() {
		var r SignalStorageRow
		if err := rows.Scan(&r.Table, &r.CompressedBytes, &r.Rows); err != nil {
			return nil, err
		}
		out[r.Table] = r
	}
	return out, rows.Err()
}

// metricAggExpr maps an alert-rule aggregation keyword to its ClickHouse
// projection over the raw Value column. Unknown keywords fall back to
// avg. The keyword is from a fixed allow-list (never user free-text), so
// interpolating it is safe.
func metricAggExpr(aggregation string) string {
	switch aggregation {
	case "max":
		return "max(Value)"
	case "min":
		return "min(Value)"
	case "sum":
		return "sum(Value)"
	case "p95":
		return "quantile(0.95)(Value)"
	case "last":
		// The reading at the latest timestamp in the window — a
		// point-in-time gauge check (e.g. queue depth) rather than a
		// reduction over the window.
		return "argMax(Value, Timestamp)"
	case "age":
		// Treats the latest VALUE as Unix-epoch seconds and returns how
		// long ago that was — now − value, in seconds. Powers staleness
		// checks on timestamp metrics like file.mtime ("how old is the
		// file", i.e. now − mtime). NOTE: this is now − the metric VALUE,
		// not now − the ingest Timestamp (that would be data freshness).
		// argMax picks the value at the latest sample; pair with gt so the
		// rule fires when the file is older than the threshold seconds.
		return "toUnixTimestamp(now()) - argMax(Value, Timestamp)"
	default:
		return "avg(Value)"
	}
}

// metricCheckPredicates is the WHERE of every read a metric check makes:
// the metric, the window, the check's own attribute filters, the services
// in scope and, for a check bound to an integration, that integration's
// conditions.
//
// The conditions are what make one queue of a broker an integration of
// its own. Without them a check bound to "rabbitmq, where
// rabbitmq.queue.name is invoices.outbound" read every queue on the
// broker, and a backlog check on one queue was decided by whichever
// queue's sample won the tie at the latest timestamp.
func metricCheckPredicates(metricName string, attrs []LogAttrFilter, from, to time.Time, serviceIn []string, groups [][]LogAttrFilter) ([]string, []any) {
	where := []string{"MetricName = ?", "Timestamp >= ?", "Timestamp <= ?"}
	args := []any{metricName, from, to}
	for _, f := range attrs {
		clause, cargs := attrClauseIn("MetricAttributes", f)
		where = append(where, clause)
		args = append(args, cargs...)
	}
	if len(serviceIn) > 0 {
		ph := make([]string, len(serviceIn))
		for i, n := range serviceIn {
			ph[i] = "?"
			args = append(args, n)
		}
		where = append(where, "ServiceName IN ("+strings.Join(ph, ",")+")")
	}
	if clause, cargs := attrGroupsClause("MetricAttributes", groups, from, to); clause != "" {
		where = append(where, clause)
		args = append(args, cargs...)
	}
	return where, args
}

// MetricPresence counts a metric's points in [from, to] on serviceIn, and
// how many of those a slice's groups keep. It explains a check that reads
// nothing: a metric the services never report is a different mistake from
// one whose points the integration's conditions all exclude. The groups'
// condition is evaluated per point inside countIf, so one pass answers
// both.
func (s *Store) MetricPresence(ctx context.Context, metricName string, serviceIn []string, groups [][]LogAttrFilter, from, to time.Time) (inSlice, onServices uint64, err error) {
	if len(serviceIn) == 0 {
		return 0, 0, nil
	}
	where, args := metricCheckPredicates(metricName, nil, from, to, serviceIn, nil)
	keep, kargs := attrGroupsClause("MetricAttributes", groups, from, to)
	if keep == "" {
		keep = "1"
	}
	q := fmt.Sprintf("SELECT toUInt64(countIf(%s)), toUInt64(count()) FROM metrics WHERE %s", keep, strings.Join(where, " AND "))
	if err := s.conn.QueryRow(ctx, q, append(kargs, args...)...).Scan(&inSlice, &onServices); err != nil {
		return 0, 0, fmt.Errorf("metric presence: %w", err)
	}
	return inSlice, onServices, nil
}

// MetricAggregate reduces a metric's points to a single number over the
// window, applying the given aggregation and attribute filters — the
// value an alert rule compares against its threshold. Returns the
// aggregate and the matched sample count (0 ⇒ no data, value is 0).
// serviceIn (when non-empty) restricts the aggregate to a set of
// services — the caller's policy allowlist. Pass nil for no restriction
// (org admins, and the alert evaluator, which is a trusted system path).
// groups is the bound integration's conditions (nil for none).
func (s *Store) MetricAggregate(ctx context.Context, metricName string, attrs []LogAttrFilter, aggregation string, from, to time.Time, serviceIn []string, groups [][]LogAttrFilter) (float64, uint64, error) {
	where, args := metricCheckPredicates(metricName, attrs, from, to, serviceIn, groups)
	var sql string
	if aggregation == "increase" || aggregation == "rate" {
		// Counter delta: rise per series (guarded against resets), summed
		// across series. A "series" is one (service, namespace, resource
		// attrs, metric attrs) stream — pooling max/min across series would
		// undercount, so reduce per series first then sum.
		//
		// The maps are compared sorted. A map is stored in the order its
		// keys arrived, and that order is not stable: the same series
		// lands as several differently-ordered maps, and grouping by the
		// map as stored split one counter into fragments whose rises were
		// summed instead of measured. Every series identity in this file
		// sorts the same way, for the same reason.
		sql = fmt.Sprintf(`
			SELECT sum(delta) AS v, sum(cnt) AS n FROM (
				SELECT greatest(max(Value) - min(Value), 0) AS delta, toUInt64(count()) AS cnt
				FROM metrics
				WHERE %s
				GROUP BY ServiceName, ServiceNamespace, mapSort(MetricAttributes), mapSort(ResourceAttributes)
			)
		`, strings.Join(where, " AND "))
	} else {
		sql = fmt.Sprintf(`
			SELECT %s AS v, toUInt64(count()) AS n
			FROM metrics
			WHERE %s
		`, metricAggExpr(aggregation), strings.Join(where, " AND "))
	}

	var (
		v float64
		n uint64
	)
	if err := s.conn.QueryRow(ctx, sql, args...).Scan(&v, &n); err != nil {
		return 0, 0, fmt.Errorf("metric aggregate: %w", err)
	}
	if n == 0 {
		return 0, 0, nil
	}
	if aggregation == "rate" {
		if secs := to.Sub(from).Seconds(); secs > 0 {
			v = v / secs
		}
	}
	return safeFloat(v), n, nil
}

// MetricSeriesCount reports how many distinct SERIES a rule's filter
// leaves in the group — one series being a (service, namespace, metric
// attrs, resource attrs) stream, the same definition the increase/rate
// branch of MetricAggregate already reduces over.
//
// This exists because a point-in-time aggregation (last, age) pools
// every matching row and then picks one: argMax(Value, Timestamp). When
// several series share a timestamp — which they do whenever one scrape
// emits a fan-out, e.g. httpcheck.status emitting one point per HTTP
// status class — the tie is broken arbitrarily and the rule reads a
// value that belongs to a series the author never meant to select.
//
// The count is what lets the rule builder say so before the rule is
// saved. Nothing about the aggregate itself changes.
func (s *Store) MetricSeriesCount(ctx context.Context, metricName string, attrs []LogAttrFilter, from, to time.Time, serviceIn []string, groups [][]LogAttrFilter) (uint64, error) {
	where, args := metricCheckPredicates(metricName, attrs, from, to, serviceIn, groups)
	sql := fmt.Sprintf(`
		SELECT toUInt64(uniqExact((ServiceName, ServiceNamespace, mapSort(MetricAttributes), mapSort(ResourceAttributes))))
		FROM metrics
		WHERE %s
	`, strings.Join(where, " AND "))
	var n uint64
	if err := s.conn.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("metric series count: %w", err)
	}
	return n, nil
}

// MetricGroupAggregate is one (attribute value → aggregate) row from
// MetricAggregateGrouped.
type MetricGroupAggregate struct {
	Label   string
	Value   float64
	Samples uint64
}

// metricGroupCap bounds how many distinct split values a single grouped
// evaluation returns — a guard against a high-cardinality split key
// (e.g. accidentally splitting by a per-message id) blowing up the
// alert. Highest values first, so the cap keeps the most-breaching ones.
const metricGroupCap = 500

// MetricAggregateGrouped reduces a metric the same way as MetricAggregate
// but per distinct value of splitKey (a metric attribute), returning one
// row per value. Backs split-by alert rules ("DLQ depth split by
// queue_name"): the caller compares each row to the threshold and
// enumerates the breaching values. Rows are ordered by value descending
// and capped at metricGroupCap.
// serviceIn (when non-empty) restricts the aggregate to the caller's
// policy-visible services; pass nil for no restriction (admins / the
// trusted evaluator path).
func (s *Store) MetricAggregateGrouped(ctx context.Context, metricName string, attrs []LogAttrFilter, aggregation, splitKey string, from, to time.Time, serviceIn []string, groups [][]LogAttrFilter) ([]MetricGroupAggregate, error) {
	where, args := metricCheckPredicates(metricName, attrs, from, to, serviceIn, groups)
	label := attrEffectiveExprIn("MetricAttributes", splitKey)
	var sql string
	if aggregation == "increase" || aggregation == "rate" {
		// Counter delta per split value: reduce per (label, series) then sum
		// per label — same per-series-then-sum reasoning as MetricAggregate.
		sql = fmt.Sprintf(`
			SELECT label, sum(delta) AS v, sum(cnt) AS n FROM (
				SELECT %s AS label, greatest(max(Value) - min(Value), 0) AS delta, toUInt64(count()) AS cnt
				FROM metrics
				WHERE %s
				GROUP BY label, ServiceName, ServiceNamespace, mapSort(MetricAttributes), mapSort(ResourceAttributes)
			)
			GROUP BY label
			HAVING n > 0
			ORDER BY v DESC
			LIMIT %d
		`, label, strings.Join(where, " AND "), metricGroupCap)
	} else {
		sql = fmt.Sprintf(`
			SELECT %s AS label, %s AS v, toUInt64(count()) AS n
			FROM metrics
			WHERE %s
			GROUP BY label
			HAVING n > 0
			ORDER BY v DESC
			LIMIT %d
		`, label, metricAggExpr(aggregation), strings.Join(where, " AND "), metricGroupCap)
	}

	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("metric aggregate grouped: %w", err)
	}
	defer rows.Close()
	secs := to.Sub(from).Seconds()
	var out []MetricGroupAggregate
	for rows.Next() {
		var g MetricGroupAggregate
		if err := rows.Scan(&g.Label, &g.Value, &g.Samples); err != nil {
			return nil, err
		}
		g.Value = safeFloat(g.Value)
		if aggregation == "rate" && secs > 0 {
			g.Value = g.Value / secs
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// ── Error attribution by dimension (issue #12) ───────────────────────

// ErrorDimension names what an error breakdown groups by. Spelled as a
// type rather than a bare string so a caller cannot pass an arbitrary
// column name into the query builder.
type ErrorDimension struct {
	// AttributeKey groups by the value of one span/resource attribute.
	// Empty means group by span name instead.
	AttributeKey string
	// Exception groups by what failed rather than where: the type of
	// the exception the erroring span recorded (#42), else an
	// exception.type attribute. Spans that recorded neither are left out.
	// Takes precedence over AttributeKey.
	Exception bool
}

// ErrorBucket is one row of an error breakdown: a dimension value and
// how many of the integration's failing traces carry it.
type ErrorBucket struct {
	Value  string
	Errors uint64
}

// ErrorTracesByDimension groups an integration's FAILING traces by
// something more specific than the service they ran on.
//
// Membership is per-trace and matches ServiceTraceCountsFiltered exactly:
// a trace belongs to the integration when some span on some member
// service satisfies the attribute predicate. Any other definition would
// disagree with the counts rendered beside this breakdown, which was the
// substance of the bug 3f91fcd fixed.
//
// The bucket is taken from the ERRORING span, not from the trace, because
// the question is "where did it fail", not "what was this trace about".
// A trace that failed in two different flows therefore counts in both,
// so the buckets can sum to more than the trace total. That is the
// honest arithmetic for this question and the caller must not present
// the sum as a total.
func (s *Store) ErrorTracesByDimension(
	ctx context.Context,
	services []string,
	from, to time.Time,
	attrGroups [][]LogAttrFilter,
	dim ErrorDimension,
	limit int,
) ([]ErrorBucket, error) {
	if len(services) == 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = 50
	}

	placeholders := make([]string, len(services))
	for i := range services {
		placeholders[i] = "?"
	}
	in := strings.Join(placeholders, ",")

	// The grouping expression. An attribute is looked up on the span
	// first and the resource second, matching how a payload filter
	// resolves it, so a breakdown agrees with the search that produced
	// the integration.
	group := "SpanName"
	var groupArgs []any
	switch {
	case dim.Exception:
		group = "if(ExceptionType != '', ExceptionType, SpanAttributes['exception.type'])"
	case dim.AttributeKey != "":
		group = "coalesce(nullIf(SpanAttributes[?], ''), ResourceAttributes[?])"
		groupArgs = []any{dim.AttributeKey, dim.AttributeKey}
	}

	args := []any{}
	args = append(args, groupArgs...)
	args = append(args, from, to)
	for _, n := range services {
		args = append(args, n)
	}
	// Membership subquery: same window, same services, same predicate.
	args = append(args, from, to)
	for _, n := range services {
		args = append(args, n)
	}
	attrSQL := ""
	if clause, cargs := attrGroupsClause("SpanAttributes", attrGroups, from, to); clause != "" {
		attrSQL = " AND " + clause
		args = append(args, cargs...)
	}

	q := `
		SELECT ` + group + ` AS dim,
		       toUInt64(uniqExact(TraceId)) AS errors
		FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ?
		  AND ServiceName IN (` + in + `)
		  AND StatusCode = 'Error'
		  AND TraceId IN (
		      SELECT TraceId FROM traces
		      WHERE Timestamp >= ? AND Timestamp <= ?
		        AND ServiceName IN (` + in + `)` + attrSQL + `
		  )
		GROUP BY dim
		HAVING dim != ''
		ORDER BY errors DESC
		LIMIT ` + strconv.Itoa(limit)

	rows, err := s.conn.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("error traces by dimension: %w", err)
	}
	defer rows.Close()
	out := []ErrorBucket{}
	for rows.Next() {
		var b ErrorBucket
		if err := rows.Scan(&b.Value, &b.Errors); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ErrorTraceTotalFiltered counts an integration's DISTINCT failing
// traces across all its member services.
//
// Exists because the breakdown's buckets must not be summed to get a
// total: a trace that failed on two dimension values is counted in both
// buckets, deliberately, so adding them up overcounts. The total is
// therefore its own question with its own query.
func (s *Store) ErrorTraceTotalFiltered(
	ctx context.Context,
	services []string,
	from, to time.Time,
	attrGroups [][]LogAttrFilter,
) (uint64, error) {
	if len(services) == 0 {
		return 0, nil
	}
	placeholders := make([]string, len(services))
	for i := range services {
		placeholders[i] = "?"
	}
	in := strings.Join(placeholders, ",")

	args := []any{from, to}
	for _, n := range services {
		args = append(args, n)
	}
	args = append(args, from, to)
	for _, n := range services {
		args = append(args, n)
	}
	attrSQL := ""
	if clause, cargs := attrGroupsClause("SpanAttributes", attrGroups, from, to); clause != "" {
		attrSQL = " AND " + clause
		args = append(args, cargs...)
	}

	q := `
		SELECT toUInt64(uniqExact(TraceId))
		FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ?
		  AND ServiceName IN (` + in + `)
		  AND StatusCode = 'Error'
		  AND TraceId IN (
		      SELECT TraceId FROM traces
		      WHERE Timestamp >= ? AND Timestamp <= ?
		        AND ServiceName IN (` + in + `)` + attrSQL + `
		  )`
	var n uint64
	if err := s.conn.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("error trace total filtered: %w", err)
	}
	return n, nil
}

// LinksRecordedSince returns when this cell began storing span links,
// or the zero time if it never has.
//
// Needed because an empty link array is AMBIGUOUS. Migration 0008 gave
// every existing row an empty array, so a span with no links and a span
// stored before links existed are byte-identical. Without this, the UI
// could only guess, and it guessed wrong: every hand-off-free trace
// claimed to predate the feature.
//
// The migration's own applied_at is the boundary. A trace that ran
// entirely before it has genuinely unknown hand-offs; one that ran after
// it has none, and that is a fact rather than a gap.
func (s *Store) LinksRecordedSince(ctx context.Context) (time.Time, error) {
	var t time.Time
	err := s.conn.QueryRow(ctx,
		`SELECT applied_at FROM schema_migrations WHERE version = '0008_span_links' LIMIT 1`).Scan(&t)
	if err != nil {
		// Not applied yet, or the table is shaped differently on an old
		// cell. Zero means "never", which makes every trace unknown --
		// the conservative direction.
		return time.Time{}, nil
	}
	return t, nil
}
