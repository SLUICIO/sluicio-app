// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package tracecompletion

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

// memStates is a stateStore in memory, applying commitTick the way the
// Postgres store does.
type memStates struct {
	progress map[uuid.UUID]progress
	open     map[uuid.UUID]map[string]openTrace
	counts   map[uuid.UUID]map[countKey]int
}

func newMemStates() *memStates {
	return &memStates{progress: map[uuid.UUID]progress{}, open: map[uuid.UUID]map[string]openTrace{}, counts: map[uuid.UUID]map[countKey]int{}}
}

func (m *memStates) loadProgress(_ context.Context, id uuid.UUID) (progress, bool, error) {
	p, ok := m.progress[id]
	return p, ok, nil
}

func (m *memStates) loadOpen(_ context.Context, id uuid.UUID) (map[string]*openTrace, error) {
	out := map[string]*openTrace{}
	for k, v := range m.open[id] {
		v := v
		out[k] = &v
	}
	return out, nil
}

func (m *memStates) commitTick(_ context.Context, id uuid.UUID, c tickChanges) error {
	if c.Replace || m.open[id] == nil {
		m.open[id] = map[string]openTrace{}
	}
	if c.Replace || m.counts[id] == nil {
		m.counts[id] = map[countKey]int{}
	}
	for _, d := range c.Deletes {
		delete(m.open[id], d)
	}
	for _, o := range c.Upserts {
		m.open[id][o.TraceID] = o
	}
	for k, n := range c.Completed {
		m.counts[id][k] += n
	}
	for k := range m.counts[id] {
		if k.Bucket.Before(c.PruneCountsBefore) {
			delete(m.counts[id], k)
		}
	}
	m.progress[id] = c.Progress
	return nil
}

func (m *memStates) storedCounts(_ context.Context, id uuid.UUID, since time.Time) (Counts, error) {
	var c Counts
	for k, n := range m.counts[id] {
		if !k.Bucket.Before(since.Truncate(time.Minute)) {
			c.Completed += n
		}
	}
	for _, o := range m.open[id] {
		if o.Baseline.Before(since) {
			continue
		}
		switch o.State {
		case openPending:
			c.Pending++
		case openDelayed:
			c.Delayed++
		}
	}
	return c, nil
}

func at(t time.Time) *time.Time { return &t }

// Sightings merged over ticks give what one scan of the whole trace would:
// the earliest sighting of every span, the start, the first and last span.
func TestProgressMergeKeepsTheEarliestSighting(t *testing.T) {
	t0 := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	p := traceProgress{StartAt: at(t0), TraceMin: t0, Last: t0.Add(time.Second), At: [][]*time.Time{{at(t0.Add(5 * time.Second)), nil}}}
	p.merge(traceProgress{TraceMin: t0.Add(time.Minute), Last: t0.Add(2 * time.Minute), Env: "production",
		At: [][]*time.Time{{at(t0.Add(time.Minute)), at(t0.Add(90 * time.Second))}, {at(t0.Add(2 * time.Minute))}}})
	if !p.StartAt.Equal(t0) || !p.TraceMin.Equal(t0) || !p.Last.Equal(t0.Add(2*time.Minute)) || p.Env != "production" {
		t.Fatalf("merged %+v", p)
	}
	if !p.At[0][0].Equal(t0.Add(5*time.Second)) || !p.At[0][1].Equal(t0.Add(90*time.Second)) || len(p.At) != 2 || !p.At[1][0].Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("stage sightings %v", p.At)
	}
}

// Stored sightings classify exactly as the scanned trace they came from.
func TestStoredSightingsClassifyLikeTheScan(t *testing.T) {
	spec := RuleSpec{Kind: "trace_completion", StartSpanName: "start", Stages: []Stage{
		{Spans: []SpanMatch{{SpanName: "a"}}, TimeoutSeconds: 60},
		{Spans: []SpanMatch{{SpanName: "b1"}, {SpanName: "b2"}}, Require: RequireAll, TimeoutSeconds: 60},
	}, LookbackSeconds: 600}
	spec.Normalize()
	stages := spec.EffectiveStages()
	t0 := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	sp := newSightings(stages)
	sp.at[0][0], sp.has[0][0] = t0.Add(10*time.Second), true
	sp.at[1][0], sp.has[1][0] = t0.Add(20*time.Second), true
	scanned := traceAgg{TraceID: "t", StartAt: t0, HasStart: true, TraceMin: t0, LastSpan: t0.Add(20 * time.Second)}
	scanned.foldStages(stages, sp)
	scanned.raw = sp
	stored := progressOf(scanned).agg("t", stages)
	for _, now := range []time.Time{t0.Add(30 * time.Second), t0.Add(5 * time.Minute)} {
		a, b := classify(spec, scanned, now), classify(spec, stored, now)
		if a != b {
			t.Fatalf("at %s: scanned %+v, stored %+v", now, a, b)
		}
	}
}

// The state is rebuilt by a full scan when there is none, the rule
// changed, the cell was away for longer than the lookback, or an hour has
// passed; otherwise it is advanced.
func TestNeedsRebuild(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	lookback := time.Hour
	st := &ruleState{progress: progress{Definition: "d", ScannedUntil: now.Add(-30 * time.Second), ReconciledAt: now.Add(-10 * time.Minute)}}
	if needsRebuild(st, "d", lookback, now) {
		t.Error("a current state was rebuilt")
	}
	for name, c := range map[string]struct {
		st  *ruleState
		def string
	}{
		"none":       {nil, "d"},
		"changed":    {st, "other"},
		"long gap":   {&ruleState{progress: progress{Definition: "d", ScannedUntil: now.Add(-2 * time.Hour), ReconciledAt: now.Add(-10 * time.Minute)}}, "d"},
		"hour since": {&ruleState{progress: progress{Definition: "d", ScannedUntil: now.Add(-30 * time.Second), ReconciledAt: now.Add(-time.Hour)}}, "d"},
	} {
		if !needsRebuild(c.st, c.def, lookback, now) {
			t.Errorf("%s: not rebuilt", name)
		}
	}
}

// A rule's definition follows what decides its messages: the spec, its
// environments and the integration's members, in any order.
func TestRuleDefinition(t *testing.T) {
	r := Rule{Spec: RuleSpec{StartSpanName: "start", TimeoutSeconds: 60}}
	base := ruleDefinition(r, []string{"a", "b"})
	if ruleDefinition(r, []string{"b", "a"}) != base {
		t.Error("member order changed the definition")
	}
	if ruleDefinition(r, []string{"a"}) == base {
		t.Error("a member change kept the definition")
	}
	r2 := r
	r2.Spec.StartSpanName = "other"
	if ruleDefinition(r2, []string{"a", "b"}) == base {
		t.Error("a spec change kept the definition")
	}
	r3 := r
	r3.EnvironmentMode, r3.Environments = EnvironmentOnly, []string{"production"}
	if ruleDefinition(r3, []string{"a", "b"}) == base {
		t.Error("an environment change kept the definition")
	}
}
