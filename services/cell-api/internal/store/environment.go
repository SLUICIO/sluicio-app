// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
)

// EnvironmentAttrKey addresses the environment a row was produced in
// (#40). It is a pseudo-attribute: attrClauseIn compiles it to the
// environment expression rather than a map lookup, so a filter on it can
// ride in an integration's attribute groups and reach every read that
// already honours them (messages, metrics, logs, flow, checks).
//
// Namespaced so it can never collide with an attribute a service emits:
// a matcher on deployment.environment.name stays an ordinary lookup.
const EnvironmentAttrKey = "sluicio.environment"

// NoEnvironment is how telemetry without an environment reads: the empty
// value. The UI calls it "(no environment)"; it is a group like any other
// and is never dropped.
const NoEnvironment = ""

// EnvironmentConfig is the cell's environment setting.
type EnvironmentConfig struct {
	// Key, when set, is an attribute to read the environment from before
	// deployment.environment.name / deployment.environment (for
	// installations that use `env`, `environment` or a namespace). It is
	// read on the resource and then on the record, and the defaults still
	// apply where it is absent (see EnvironmentExprIn).
	Key string `json:"key,omitempty"`
	// Aliases map a value as sent onto its canonical name, compared case
	// insensitively: {"prd": "production", "prod": "production"}.
	Aliases map[string]string `json:"aliases,omitempty"`
}

var envConfig atomic.Pointer[EnvironmentConfig]

// SetEnvironmentConfig installs the cell's environment setting. Applied at
// read time, so changing it never rewrites data.
func SetEnvironmentConfig(c EnvironmentConfig) {
	cp := EnvironmentConfig{Key: strings.TrimSpace(c.Key), Aliases: map[string]string{}}
	for k, v := range c.Aliases {
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		if k != "" && v != "" {
			cp.Aliases[k] = v
		}
	}
	envConfig.Store(&cp)
}

// CurrentEnvironmentConfig returns the installed setting (zero value when
// none was set).
func CurrentEnvironmentConfig() EnvironmentConfig {
	if c := envConfig.Load(); c != nil {
		return *c
	}
	return EnvironmentConfig{}
}

// sqlString quotes s as a ClickHouse string literal. The environment
// expression is spliced into many queries as text, and its key and
// aliases come from an operator setting, so they are escaped rather than
// trusted.
func sqlString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// The record-level attribute map of each telemetry table.
const (
	SpansPrimaryMap   = "SpanAttributes"
	LogsPrimaryMap    = "LogAttributes"
	MetricsPrimaryMap = "MetricAttributes"
)

// PrimaryMapOf is the record-level attribute map of a telemetry table.
func PrimaryMapOf(table string) string {
	switch table {
	case "traces":
		return SpansPrimaryMap
	case "logs":
		return LogsPrimaryMap
	case "metrics":
		return MetricsPrimaryMap
	}
	return ""
}

// recordEnvironmentColumn is OpenTelemetry's environment attribute
// (deployment.environment.name, then deployment.environment, which it
// replaced in semantic conventions v1.27) read on the record's own
// attribute map, materialized on traces, logs and metrics by migration
// 0013.
const recordEnvironmentColumn = "RecordEnvironment"

// EnvironmentExprIn is the SQL for a row's environment on the table whose
// record-level attribute map is primaryMap (SpanAttributes, LogAttributes,
// MetricAttributes), with aliases mapped onto canonical names. The first
// of these that is set wins:
//
//  1. the configured key, on the resource;
//  2. OpenTelemetry's environment attribute, on the resource (the
//     materialized Environment column);
//  3. the configured key, then OpenTelemetry's, on the record itself.
//
// The record level is there because not every pipeline puts the
// environment on the resource. A collector that scrapes one cloud
// account for several environments, Azure Monitor for a Service Bus
// namespace per environment for example, can only label each data point,
// and reading the resource alone made every such metric "(no
// environment)": an integration's checks scoped to production read
// nothing at all, and per-environment checks folded test into prod.
//
// A configured key used to replace the defaults; it now comes first and
// the defaults still apply where it is absent, so a cell can name the
// key its metrics carry without losing the environment of its traces.
//
// primaryMap "" reads the resource only, for a query over no single
// table.
func EnvironmentExprIn(primaryMap string) string {
	c := CurrentEnvironmentConfig()
	return withEnvironmentAliases(environmentCoalesceIn(primaryMap, c), c)
}

// environmentCoalesceIn is the first-set-wins part of EnvironmentExprIn,
// before the aliases.
func environmentCoalesceIn(primaryMap string, c EnvironmentConfig) string {
	// The configured key is read from its materialized columns once every
	// stored part holds it (SyncEnvironmentColumns), and from the maps
	// until then: right either way, and the columns spare every read with
	// an environment selected from opening two maps per row.
	keyRes, keyRec := "", ""
	if c.Key != "" {
		keyRes, keyRec = "ResourceAttributes["+sqlString(c.Key)+"]", primaryMap+"["+sqlString(c.Key)+"]"
		if envColumnsReadyFor(c.Key) {
			keyRes, keyRec = keyResourceEnvColumn, keyRecordEnvColumn
		}
	}
	var parts []string
	if keyRes != "" {
		parts = append(parts, "nullIf("+keyRes+", '')")
	}
	parts = append(parts, "nullIf(Environment, '')")
	if primaryMap != "" {
		if c.Key != "" {
			parts = append(parts, "nullIf("+keyRec+", '')")
		}
		// OpenTelemetry's keys on the record are materialized at insert
		// (migration 0013), so a cell without a configured key resolves
		// the environment from LowCardinality columns alone and never
		// opens a map. That matters because the environment table filter
		// runs over every row in the window, before the query's own
		// conditions (#47).
		parts = append(parts, "nullIf("+recordEnvironmentColumn+", '')")
	}
	return "coalesce(" + strings.Join(parts, ", ") + ", '')"
}

// environmentRawExprIn is EnvironmentExprIn before the aliases: what the
// rollup job stores, so an alias change applies to stored hours at once.
func environmentRawExprIn(primaryMap string) string {
	return environmentCoalesceIn(primaryMap, CurrentEnvironmentConfig())
}

// RollupEnvironmentPredicate is "the stored hour's environment is one of
// envs", over a rollup table's raw Environment with the aliases
// applied as they are to spans.
func RollupEnvironmentPredicate(envs []string) string {
	lits := make([]string, len(envs))
	for i, e := range envs {
		lits[i] = sqlString(e)
	}
	return "(" + withEnvironmentAliases("Environment", CurrentEnvironmentConfig()) + ") IN (" + strings.Join(lits, ", ") + ")"
}

// withEnvironmentAliases maps raw onto canonical names through the
// configured aliases, compared case-insensitively.
func withEnvironmentAliases(raw string, c EnvironmentConfig) string {
	if len(c.Aliases) == 0 {
		return raw
	}
	froms := make([]string, 0, len(c.Aliases))
	for k := range c.Aliases {
		froms = append(froms, k)
	}
	sort.Strings(froms)
	fromLits := make([]string, len(froms))
	toLits := make([]string, len(froms))
	for i, k := range froms {
		fromLits[i] = sqlString(k)
		toLits[i] = sqlString(c.Aliases[k])
	}
	return "transform(lower(" + raw + "), [" + strings.Join(fromLits, ", ") + "], [" +
		strings.Join(toLits, ", ") + "], " + raw + ")"
}

// CanonicalEnvironment maps a raw value through the aliases, the same way
// EnvironmentExpr does in SQL.
func CanonicalEnvironment(v string) string {
	if to, ok := CurrentEnvironmentConfig().Aliases[strings.ToLower(v)]; ok {
		return to
	}
	return v
}

// WithEnvironment narrows an integration's attribute groups to one
// environment by AND-ing the environment onto every group. Every group,
// because a group is one alternative way to belong to the integration,
// and each must be read in the chosen environment. With no groups the
// result is the environment alone. The input is not modified.
func WithEnvironment(groups [][]LogAttrFilter, env string) [][]LogAttrFilter {
	envFilter := LogAttrFilter{Key: EnvironmentAttrKey, Op: AttrOpEq, Value: env}
	if len(groups) == 0 {
		return [][]LogAttrFilter{{envFilter}}
	}
	out := make([][]LogAttrFilter, len(groups))
	for i, g := range groups {
		ng := make([]LogAttrFilter, 0, len(g)+1)
		ng = append(ng, g...)
		f := envFilter
		// Carry the group's membership tags, so "one trace through every
		// service" still asks for one group per member.
		if len(g) > 0 {
			f.RequireAllGroups = g[0].RequireAllGroups
			f.Member = g[0].Member
		}
		out[i] = append(ng, f)
	}
	return out
}

// WithEnvironments is WithEnvironment for a set of environments: a
// dashboard reading production and test together. One environment is an
// equality, several a match of the whole canonical name.
func WithEnvironments(groups [][]LogAttrFilter, envs []string) [][]LogAttrFilter {
	if len(envs) == 0 {
		return groups
	}
	if len(envs) == 1 {
		return WithEnvironment(groups, envs[0])
	}
	quoted := make([]string, len(envs))
	for i, e := range envs {
		quoted[i] = regexp.QuoteMeta(e)
	}
	out := WithEnvironment(groups, "")
	for _, g := range out {
		f := &g[len(g)-1]
		f.Op, f.Value = AttrOpMatches, "^(?:"+strings.Join(quoted, "|")+")$"
	}
	return out
}

// EnvironmentVolume is what one environment of a slice holds in a window.
type EnvironmentVolume struct {
	Environment string
	Messages    uint64 // distinct traces
	ErrorTraces uint64 // distinct traces with an erroring span
	LogRecords  uint64
	MetricRows  uint64
}

// EnvironmentsIn returns the environments a slice (services narrowed by
// an integration's groups) has telemetry from in [from, to], with what
// each holds. "(no environment)" is the empty name and is included like
// any other: a service that never set the attribute must not vanish.
func (s *Store) EnvironmentsIn(ctx context.Context, services []string, groups [][]LogAttrFilter, from, to time.Time) ([]EnvironmentVolume, error) {
	if len(services) == 0 {
		return []EnvironmentVolume{}, nil
	}
	byEnv := map[string]*EnvironmentVolume{}
	get := func(e string) *EnvironmentVolume {
		v, ok := byEnv[e]
		if !ok {
			v = &EnvironmentVolume{Environment: e}
			byEnv[e] = v
		}
		return v
	}
	in := strings.TrimSuffix(strings.Repeat("?,", len(services)), ",")
	base := func(primary string) (string, []any) {
		args := []any{from, to}
		for _, n := range services {
			args = append(args, n)
		}
		where := "Timestamp >= ? AND Timestamp <= ? AND ServiceName IN (" + in + ")"
		if clause, cargs := attrGroupsClause(primary, groups, from, to); clause != "" {
			where += " AND " + clause
			args = append(args, cargs...)
		}
		return where, args
	}

	where, args := base("SpanAttributes")
	rows, err := s.conn.Query(ctx, `
		SELECT `+EnvironmentExprIn(SpansPrimaryMap)+` AS env,
		       toUInt64(uniqExact(TraceId)),
		       toUInt64(uniqExactIf(TraceId, StatusCode = 'Error'))
		FROM traces WHERE `+where+` GROUP BY env`, args...)
	if err != nil {
		return nil, fmt.Errorf("environments: traces: %w", err)
	}
	for rows.Next() {
		var e string
		var msgs, errs uint64
		if err := rows.Scan(&e, &msgs, &errs); err != nil {
			rows.Close()
			return nil, err
		}
		v := get(e)
		v.Messages, v.ErrorTraces = msgs, errs
	}
	rows.Close()

	for _, t := range []struct {
		table, primary string
		set            func(*EnvironmentVolume, uint64)
	}{
		{"logs", "LogAttributes", func(v *EnvironmentVolume, n uint64) { v.LogRecords = n }},
		{"metrics", "MetricAttributes", func(v *EnvironmentVolume, n uint64) { v.MetricRows = n }},
	} {
		where, args := base(t.primary)
		rows, err := s.conn.Query(ctx, `SELECT `+EnvironmentExprIn(t.primary)+` AS env, toUInt64(count()) FROM `+t.table+` WHERE `+where+` GROUP BY env`, args...)
		if err != nil {
			return nil, fmt.Errorf("environments: %s: %w", t.table, err)
		}
		for rows.Next() {
			var e string
			var n uint64
			if err := rows.Scan(&e, &n); err != nil {
				rows.Close()
				return nil, err
			}
			t.set(get(e), n)
		}
		rows.Close()
	}

	out := make([]EnvironmentVolume, 0, len(byEnv))
	for _, v := range byEnv {
		out = append(out, *v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Environment < out[j].Environment })
	return out, nil
}

// SignalVolumesIn is what a slice's logs and metrics hold in each of envs
// over [from, to], and nothing for any other environment: the part of
// EnvironmentsIn a caller still needs when it knows where the slice's
// messages ran, for the environments its members ran in otherwise.
//
// Read over every environment, the slice's conditions opened the
// attribute maps of every log record of the members in the window, and
// for a descendant condition walked every trace of them: a week of one
// integration's logs read 4 GiB on every page of it, to learn that its
// logs came from where its traces did. Here the environment is the
// PREWHERE, from columns, so the maps of the other environments are never
// opened, and the walk gathers only the traces of the logs it may count.
// No environment, no read.
//
// The answer is shared for sharedReadTTL of the window by every reader of
// the same slice, environments and table filter, as ServiceEnvironments'
// is: every page of an integration asks, and a week of logs does not
// change in ten minutes in a way this says anything about.
func (s *Store) SignalVolumesIn(ctx context.Context, services []string, groups [][]LogAttrFilter, from, to time.Time, envs []string) ([]EnvironmentVolume, error) {
	if len(services) == 0 || len(envs) == 0 {
		return []EnvironmentVolume{}, nil
	}
	sorted := slices.Sorted(slices.Values(envs))
	members := slices.Sorted(slices.Values(services))
	key := fmt.Sprintf("%s|%s|%q|%s|%q", imclickhouse.TableFilterKey(ctx), sharedWindowKey(from, to, time.Now()),
		strings.Join(members, "\x00"), groupsKey(groups), strings.Join(sorted, "\x00"))
	now := time.Now()
	clone := func(v []EnvironmentVolume) []EnvironmentVolume { return append([]EnvironmentVolume{}, v...) }
	if vols, ok := s.signalVols.lookup(key, now, clone); ok {
		return vols, nil
	}
	vols, err := s.signalVolumesIn(ctx, services, groups, from, to, envs)
	if err != nil {
		return nil, err
	}
	s.signalVols.store(key, vols, sharedReadTTL(to.Sub(from)), now, clone)
	return vols, nil
}

func (s *Store) signalVolumesIn(ctx context.Context, services []string, groups [][]LogAttrFilter, from, to time.Time, envs []string) ([]EnvironmentVolume, error) {
	out := []EnvironmentVolume{}
	in := strings.TrimSuffix(strings.Repeat("?,", len(services)), ",")
	lits := make([]string, len(envs))
	for i, e := range envs {
		lits[i] = sqlString(e)
	}
	byEnv := map[string]*EnvironmentVolume{}
	for _, t := range []struct {
		table, primary string
		set            func(*EnvironmentVolume, uint64)
	}{
		{"logs", LogsPrimaryMap, func(v *EnvironmentVolume, n uint64) { v.LogRecords = n }},
		{"metrics", MetricsPrimaryMap, func(v *EnvironmentVolume, n uint64) { v.MetricRows = n }},
	} {
		env := EnvironmentExprIn(t.primary)
		pre := " PREWHERE " + env + " IN (" + strings.Join(lits, ", ") + ")"
		where := "Timestamp >= ? AND Timestamp <= ? AND ServiceName IN (" + in + ")"
		args := append([]any{from, to}, anyStrings(services)...)
		var scope traceScope
		if t.table == "logs" {
			// Every record counted is in one of envs, so the trace-level
			// lookups need gather only the traces those records belong to.
			scope = traceScope{sql: "SELECT TraceId FROM logs" + pre + " WHERE " + where + " AND TraceId != ''", args: args}
		}
		if clause, cargs := attrGroupsClauseWithin(t.primary, groups, from, to, scope); clause != "" {
			where += " AND " + clause
			args = append(args, cargs...)
		}
		rows, err := s.conn.Query(ctx, `SELECT `+env+` AS env, toUInt64(count()) FROM `+t.table+pre+` WHERE `+where+` GROUP BY env`, args...)
		if err != nil {
			return nil, fmt.Errorf("environments: %s: %w", t.table, err)
		}
		for rows.Next() {
			var e string
			var n uint64
			if err := rows.Scan(&e, &n); err != nil {
				rows.Close()
				return nil, err
			}
			v, ok := byEnv[e]
			if !ok {
				v = &EnvironmentVolume{Environment: e}
				byEnv[e] = v
			}
			t.set(v, n)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	for _, v := range byEnv {
		out = append(out, *v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Environment < out[j].Environment })
	return out, nil
}

// ServiceEnvironments returns, for every service with telemetry in
// [from, to], the environments it ran in and what each holds: the
// per-environment chips on the Services list (#40). Traces give the
// messages and failures; logs and metrics count too, so a service that
// only reports metrics (a broker) still shows where it runs.
//
// The answer is shared by every reader of the same window length and
// table filter for sharedReadTTL of the window, as ListServicesIn's is:
// the Services list re-reads both on every refresh, and this one reads
// every span, log record and metric point of the window.
func (s *Store) ServiceEnvironments(ctx context.Context, from, to time.Time) (map[string][]EnvironmentVolume, error) {
	key := servicesKey(imclickhouse.TableFilterKey(ctx), from, to, nil)
	now := time.Now()
	if vols, ok := s.serviceEnvs.lookup(key, now, cloneEnvVolumes); ok {
		return vols, nil
	}
	vols, err := s.serviceEnvironments(ctx, from, to)
	if err != nil {
		return nil, err
	}
	s.serviceEnvs.store(key, vols, sharedReadTTL(to.Sub(from)), now, cloneEnvVolumes)
	return vols, nil
}

func (s *Store) serviceEnvironments(ctx context.Context, from, to time.Time) (map[string][]EnvironmentVolume, error) {
	type key struct{ svc, env string }
	vols := map[key]*EnvironmentVolume{}
	get := func(svc, e string) *EnvironmentVolume {
		k := key{svc, e}
		v, ok := vols[k]
		if !ok {
			v = &EnvironmentVolume{Environment: e}
			vols[k] = v
		}
		return v
	}
	rows, err := s.conn.Query(ctx, `
		SELECT ServiceName, `+EnvironmentExprIn(SpansPrimaryMap)+` AS env,
		       toUInt64(uniq(TraceId)),
		       toUInt64(uniqIf(TraceId, StatusCode = 'Error'))
		FROM traces WHERE Timestamp >= ? AND Timestamp <= ?
		GROUP BY ServiceName, env LIMIT 20000`, from, to)
	if err != nil {
		return nil, fmt.Errorf("service environments: traces: %w", err)
	}
	for rows.Next() {
		var svc, e string
		var msgs, errs uint64
		if err := rows.Scan(&svc, &e, &msgs, &errs); err != nil {
			rows.Close()
			return nil, err
		}
		v := get(svc, e)
		v.Messages, v.ErrorTraces = msgs, errs
	}
	rows.Close()
	for _, t := range []struct {
		table string
		set   func(*EnvironmentVolume, uint64)
	}{
		{"logs", func(v *EnvironmentVolume, n uint64) { v.LogRecords = n }},
		{"metrics", func(v *EnvironmentVolume, n uint64) { v.MetricRows = n }},
	} {
		rows, err := s.conn.Query(ctx, `
			SELECT ServiceName, `+EnvironmentExprIn(PrimaryMapOf(t.table))+` AS env, toUInt64(count())
			FROM `+t.table+` WHERE Timestamp >= ? AND Timestamp <= ?
			GROUP BY ServiceName, env LIMIT 20000`, from, to)
		if err != nil {
			return nil, fmt.Errorf("service environments: %s: %w", t.table, err)
		}
		for rows.Next() {
			var svc, e string
			var n uint64
			if err := rows.Scan(&svc, &e, &n); err != nil {
				rows.Close()
				return nil, err
			}
			t.set(get(svc, e), n)
		}
		rows.Close()
	}
	out := map[string][]EnvironmentVolume{}
	for k, v := range vols {
		out[k.svc] = append(out[k.svc], *v)
	}
	return out, nil
}
