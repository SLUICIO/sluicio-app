// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"strings"
	"testing"
	"time"
)

// withoutTraceless cuts the branch that matches logs with no trace off a
// compiled log predicate, for tests about the span-side parts before it.
func withoutTraceless(sql string) string {
	if i := strings.Index(sql, " OR (TraceId = '' AND "); i >= 0 {
		return sql[:i]
	}
	return sql
}

// The reported shape: members picked by service, with a span-only
// condition that keeps run-level traces out of the messages. No metric
// point carries pipeline.name, so applied as written the member's metrics
// left the integration. On metrics a condition whose key the point lacks
// is skipped; service.name and the environment are not.
func pipelineMember(strict bool) [][]LogAttrFilter {
	return WithEnvironment([][]LogAttrFilter{{
		{Key: "service.name", Op: AttrOpEq, Value: "svc-a", Strict: strict},
		{Key: "pipeline.name", Op: AttrOpExists, Descendants: true, Strict: strict},
	}}, "prod")
}

func TestMetricsSkipAConditionWhoseKeyThePointLacks(t *testing.T) {
	from, to := time.Now().Add(-time.Hour), time.Now()
	sql, args := attrGroupsClause("MetricAttributes", pipelineMember(false), from, to)
	assertBinds(t, sql, args)
	if !strings.Contains(sql, "(NOT (mapContains(MetricAttributes, 'pipeline.name') OR mapContains(ResourceAttributes, 'pipeline.name')) OR ") {
		t.Errorf("pipeline.name should apply only to a point that carries it:\n%s", sql)
	}
	if !strings.Contains(sql, "((ServiceName) = ? AND ") {
		t.Errorf("service.name must stay as written:\n%s", sql)
	}
	if strings.Contains(sql, "mapContains(MetricAttributes, '"+EnvironmentAttrKey+"')") {
		t.Errorf("the environment must stay as written, or one environment reads another's points:\n%s", sql)
	}
}

func TestStrictGroupsApplyAsWritten(t *testing.T) {
	from, to := time.Now().Add(-time.Hour), time.Now()
	for _, primary := range []string{"MetricAttributes", "LogAttributes"} {
		sql, args := attrGroupsClause(primary, pipelineMember(true), from, to)
		assertBinds(t, sql, args)
		if strings.Contains(sql, "NOT (mapContains") || strings.Contains(sql, "TraceId = ''") {
			t.Errorf("%s: a strict group was relaxed:\n%s", primary, sql)
		}
	}
}

// not_exists already holds for a point without the key, and a metric's
// name is on every point; neither is wrapped.
func TestNotRelaxed(t *testing.T) {
	g := [][]LogAttrFilter{{
		{Key: "service.name", Op: AttrOpEq, Value: "svc-a"},
		{Key: "flow.kind", Op: AttrOpNotExists},
		{Key: MetricNameAttrKey, Op: AttrOpStartsWith, Value: "app."},
	}}
	sql, args := attrGroupsClause("MetricAttributes", g, time.Time{}, time.Time{})
	assertBinds(t, sql, args)
	if strings.Contains(sql, "NOT (mapContains") {
		t.Errorf("nothing here should be relaxed:\n%s", sql)
	}
}

// A shared service told apart by a key its metrics carry is still split:
// the condition applies to every point that has the key.
func TestSplitKeyStillSplits(t *testing.T) {
	g := [][]LogAttrFilter{{
		{Key: "service.name", Op: AttrOpEq, Value: "shared"},
		{Key: "flow.id", Op: AttrOpEq, Value: "f1"},
	}}
	sql, args := attrGroupsClause("MetricAttributes", g, time.Time{}, time.Time{})
	assertBinds(t, sql, args)
	want := "(NOT (mapContains(MetricAttributes, 'flow.id') OR mapContains(ResourceAttributes, 'flow.id')) OR (if(mapContains(MetricAttributes, 'flow.id'), MetricAttributes['flow.id'], ResourceAttributes['flow.id'])) = ?)"
	if !strings.Contains(sql, want) {
		t.Errorf("want the condition kept for points that carry flow.id:\n%s", sql)
	}
}

// A log with a trace is decided by its span, as before; a log with none
// is matched like a metric point, beside the strict match and the gate.
func TestLogsWithoutATraceAreMatchedLikeMetrics(t *testing.T) {
	from, to := time.Now().Add(-time.Hour), time.Now()
	sql, args := attrGroupsClause("LogAttributes", pipelineMember(false), from, to)
	assertBinds(t, sql, args)
	i := strings.Index(sql, " OR (TraceId = '' AND ")
	if i < 0 {
		t.Fatalf("expected a branch for logs with no trace:\n%s", sql)
	}
	if !strings.Contains(sql[:i], "(TraceId, SpanId) IN") {
		t.Errorf("logs with a trace should still follow the span tree:\n%s", sql[:i])
	}
	if !strings.Contains(sql[i:], "NOT (mapContains(LogAttributes, 'pipeline.name')") {
		t.Errorf("the traceless branch should skip pipeline.name when absent:\n%s", sql[i:])
	}

	// Services and environments alone render as they always have.
	plain, _ := attrGroupsClause("LogAttributes", WithEnvironment([][]LogAttrFilter{{{Key: "service.name", Op: AttrOpEq, Value: "svc-a"}}}, "prod"), from, to)
	if strings.Contains(plain, "TraceId = ''") {
		t.Errorf("nothing to relax, nothing added:\n%s", plain)
	}
}

// Sources keep their conditions as written: a source's condition is
// about the source's own records.
func TestSourcesAreNotRelaxed(t *testing.T) {
	source := []LogAttrFilter{
		{Key: "service.name", Op: AttrOpMatches, Value: "^(?:broker)$", Source: true},
		{Key: "queue", Op: AttrOpEq, Value: "orders", Source: true},
	}
	sql, args := attrGroupsClause("MetricAttributes", [][]LogAttrFilter{{{Key: "service.name", Op: AttrOpEq, Value: "svc-a"}}, source}, time.Time{}, time.Time{})
	assertBinds(t, sql, args)
	if strings.Contains(sql, "NOT (mapContains") {
		t.Errorf("a source condition was relaxed:\n%s", sql)
	}
}
