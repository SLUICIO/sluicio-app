// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The incremental evaluator. A rule's state lives in Postgres
// (trace_completion_open / _counts / _progress, migration 0114) and a tick
// reads only what arrived since the previous one:
//
//  1. One scan of the rule's spans in (scanned_until - overlap, now],
//     grouped by trace. Sightings of messages already open are merged into
//     their stored ones.
//  2. Traces in that window the rule does not know yet are confirmed with
//     a lookup by trace id over the lookback (the TraceId bloom index): a
//     message is owned by the tick its start falls in, so one that started
//     before the window is not taken for new.
//  3. Every open message is classified as of now. Completing needs only
//     the evidence in hand; a message about to turn delayed, and every one
//     already delayed, is read again by trace id first, so a span that
//     landed with an old timestamp is never missed and cannot raise a
//     false alarm.
//  4. The changes are written in one transaction.
//
// So a tick costs the traffic of half a minute, plus lookups of the
// messages that turned or stayed delayed, instead of grouping every span
// of the lookback (four times the longest SLA) by trace twice a minute.
// A full scan still rebuilds the state on start of a rule, on a change of
// its definition, after a gap longer than the lookback, and once an hour,
// so anything the increments could miss is corrected within the hour.

package tracecompletion

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"time"

	"github.com/google/uuid"
)

// overlap is how far a tick reads back past the previous one, for spans
// that land a little after their timestamp.
const overlap = 2 * time.Minute

// reconcileEvery is how often a full scan rebuilds a rule's state.
const reconcileEvery = time.Hour

// lookupBatch bounds a lookup by trace id.
const lookupBatch = 500

// traceProgress is what has been seen of one message: when its start span
// and each span of each stage were first seen, its first and last span,
// and its environment. Stored as JSON in trace_completion_open.
type traceProgress struct {
	StartAt  *time.Time     `json:"start,omitempty"`
	TraceMin time.Time      `json:"min"`
	Last     time.Time      `json:"last"`
	Env      string         `json:"env,omitempty"`
	At       [][]*time.Time `json:"at"`
}

// progressOf captures a scanned trace's sightings.
func progressOf(a traceAgg) traceProgress {
	p := traceProgress{TraceMin: a.TraceMin.UTC(), Last: a.LastSpan.UTC(), Env: a.Environment}
	if a.HasStart {
		t := a.StartAt.UTC()
		p.StartAt = &t
	}
	p.At = make([][]*time.Time, len(a.raw.at))
	for i := range a.raw.at {
		p.At[i] = make([]*time.Time, len(a.raw.at[i]))
		for j := range a.raw.at[i] {
			if a.raw.has[i][j] {
				t := a.raw.at[i][j].UTC()
				p.At[i][j] = &t
			}
		}
	}
	return p
}

func earlier(a, b *time.Time) *time.Time {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	case b.Before(*a):
		return b
	}
	return a
}

// merge folds later sightings of the same trace into p: the earliest
// sighting of each span wins, as minIf over the whole trace would give.
func (p *traceProgress) merge(q traceProgress) {
	p.StartAt = earlier(p.StartAt, q.StartAt)
	if p.TraceMin.IsZero() || (!q.TraceMin.IsZero() && q.TraceMin.Before(p.TraceMin)) {
		p.TraceMin = q.TraceMin
	}
	if q.Last.After(p.Last) {
		p.Last = q.Last
	}
	if q.Env > p.Env { // max(), as traceEnvironment reads it
		p.Env = q.Env
	}
	for i := range q.At {
		if i >= len(p.At) {
			p.At = append(p.At, make([]*time.Time, len(q.At[i])))
		}
		for j := range q.At[i] {
			if j >= len(p.At[i]) {
				p.At[i] = append(p.At[i], nil)
			}
			p.At[i][j] = earlier(p.At[i][j], q.At[i][j])
		}
	}
}

// agg turns stored sightings back into what classify reads.
func (p traceProgress) agg(traceID string, stages []EffectiveStage) traceAgg {
	a := traceAgg{TraceID: traceID, TraceMin: p.TraceMin, LastSpan: p.Last, Environment: p.Env}
	if p.StartAt != nil {
		a.StartAt, a.HasStart = *p.StartAt, true
	}
	sp := newSightings(stages)
	for i := range sp.at {
		for j := range sp.at[i] {
			if i < len(p.At) && j < len(p.At[i]) && p.At[i][j] != nil {
				sp.at[i][j], sp.has[i][j] = *p.At[i][j], true
			}
		}
	}
	a.foldStages(stages, sp)
	a.raw = sp
	return a
}

// ruleDefinition identifies what a rule's stored state was computed from:
// its spec, its environments and its integration's members. Any change
// rebuilds the state.
func ruleDefinition(rule Rule, services []string) string {
	sorted := append([]string(nil), services...)
	sort.Strings(sorted)
	body, _ := json.Marshal(struct {
		Spec     RuleSpec
		Mode     string
		Envs     []string
		Services []string
	}{rule.Spec, rule.EnvironmentMode, rule.Environments, sorted})
	h := sha256.Sum256(body)
	return hex.EncodeToString(h[:16])
}

// stateStore is where rule states are kept: Store in Postgres, or a map in
// tests.
type stateStore interface {
	loadProgress(ctx context.Context, ruleID uuid.UUID) (progress, bool, error)
	loadOpen(ctx context.Context, ruleID uuid.UUID) (map[string]*openTrace, error)
	commitTick(ctx context.Context, ruleID uuid.UUID, c tickChanges) error
	storedCounts(ctx context.Context, ruleID uuid.UUID, since time.Time) (Counts, error)
}

func (e *Evaluator) stateStore() stateStore {
	if e.state != nil {
		return e.state
	}
	return e.rules
}

func (e *Evaluator) setState(id uuid.UUID, st *ruleState) {
	if e.states == nil {
		e.states = map[uuid.UUID]*ruleState{}
	}
	e.states[id] = st
}

// ruleState is one rule's state as the evaluator holds it between ticks.
type ruleState struct {
	progress progress
	open     map[string]*openTrace
}

// needsRebuild reports whether a rule's state must be rebuilt by a full
// scan rather than advanced: none yet, another definition, a gap past the
// lookback, or an hour since the last rebuild.
func needsRebuild(st *ruleState, def string, lookback time.Duration, now time.Time) bool {
	return st == nil || st.progress.Definition != def ||
		now.Sub(st.progress.ScannedUntil) > lookback ||
		now.Sub(st.progress.ReconciledAt) >= reconcileEvery
}

// stateFor returns the rule's state, loading it from Postgres the first
// time this process asks.
func (e *Evaluator) stateFor(ctx context.Context, ruleID uuid.UUID) (*ruleState, error) {
	if st, ok := e.states[ruleID]; ok {
		return st, nil
	}
	p, ok, err := e.stateStore().loadProgress(ctx, ruleID)
	if err != nil || !ok {
		return nil, err
	}
	open, err := e.stateStore().loadOpen(ctx, ruleID)
	if err != nil {
		return nil, err
	}
	st := &ruleState{progress: p, open: open}
	e.setState(ruleID, st)
	return st, nil
}

func baselineOf(spec RuleSpec, a traceAgg) time.Time { return stageBaseline(spec, a).UTC() }

// rebuild classifies every message of the lookback from one full scan and
// replaces the rule's stored state, returning the delayed ones to fire.
func (e *Evaluator) rebuild(ctx context.Context, rule Rule, services []string, def string, now time.Time) ([]TraceClassification, error) {
	lookback := rule.Spec.Lookback()
	aggs, err := e.scanTraces(ctx, rule.Spec, services, now.Add(-lookback), now, nil)
	if err != nil {
		return nil, err
	}
	st := &ruleState{open: map[string]*openTrace{}}
	ch := tickChanges{Replace: true, Completed: map[countKey]int{}}
	var delayed []TraceClassification
	for _, a := range aggs {
		if !rule.Covers(a.Environment) {
			continue
		}
		c := classify(rule.Spec, a, now)
		b := baselineOf(rule.Spec, a)
		switch c.State {
		case StateCompleted:
			ch.Completed[countKey{b.Truncate(time.Minute), a.Environment}]++
			// Kept a little while so the next tick's overlap does not
			// count it again.
			if b.After(now.Add(-2 * overlap)) {
				st.open[a.TraceID] = &openTrace{TraceID: a.TraceID, Baseline: b, Env: a.Environment, State: openDone, Seen: progressOf(a)}
			}
		case StatePending:
			st.open[a.TraceID] = &openTrace{TraceID: a.TraceID, Baseline: b, Env: a.Environment, State: openPending, Stage: c.DelayedStage, Seen: progressOf(a)}
		case StateDelayed:
			st.open[a.TraceID] = &openTrace{TraceID: a.TraceID, Baseline: b, Env: a.Environment, State: openDelayed, Stage: c.DelayedStage, Seen: progressOf(a)}
			delayed = append(delayed, c)
		}
	}
	for _, o := range st.open {
		ch.Upserts = append(ch.Upserts, *o)
	}
	st.progress = progress{Definition: def, ScannedUntil: now, ReconciledAt: now}
	ch.Progress = st.progress
	if err := e.stateStore().commitTick(ctx, rule.ID, ch); err != nil {
		return nil, err
	}
	e.setState(rule.ID, st)
	return delayed, nil
}

// advance moves a rule's state forward by the spans since its last tick
// and returns the messages delayed as of now, to fire.
func (e *Evaluator) advance(ctx context.Context, rule Rule, services []string, st *ruleState, now time.Time) ([]TraceClassification, error) {
	spec := rule.Spec
	stages := spec.EffectiveStages()
	lookback := spec.Lookback()
	from := st.progress.ScannedUntil.Add(-overlap)

	window, err := e.scanTracesIn(ctx, spec, services, from, now, nil, true)
	if err != nil {
		return nil, err
	}
	dirty := map[string]bool{}
	var candidates []string
	for _, a := range window {
		if o, ok := st.open[a.TraceID]; ok {
			if o.State != openDone {
				o.Seen.merge(progressOf(a))
				dirty[a.TraceID] = true
			}
			continue
		}
		candidates = append(candidates, a.TraceID)
	}

	ch := tickChanges{Completed: map[countKey]int{}}
	complete := func(o *openTrace) {
		ch.Completed[countKey{o.Baseline.Truncate(time.Minute), o.Env}]++
		o.State, o.Stage = openDone, 0
		dirty[o.TraceID] = true
	}

	// New messages, confirmed over the lookback.
	if len(candidates) > 0 {
		found, err := e.lookup(ctx, spec, services, now.Add(-lookback), now, candidates)
		if err != nil {
			return nil, err
		}
		for _, a := range found {
			if spec.Gated() && !a.HasStart {
				continue
			}
			if !rule.Covers(a.Environment) {
				continue
			}
			b := baselineOf(spec, a)
			// Started before this tick's window: an earlier tick owned it.
			if !b.After(from) {
				continue
			}
			o := &openTrace{TraceID: a.TraceID, Baseline: b, Env: a.Environment, State: openPending, Seen: progressOf(a)}
			st.open[a.TraceID] = o
			dirty[a.TraceID] = true
		}
	}

	// Everything open, as of now. A message about to turn delayed, and one
	// already delayed, is read again by trace id before it is believed.
	var recheck []string
	for id, o := range st.open {
		if o.State == openDone {
			continue
		}
		c := classify(spec, o.Seen.agg(id, stages), now)
		switch {
		case c.State == StateCompleted:
			complete(o)
		case c.State == StateDelayed || o.State == openDelayed:
			recheck = append(recheck, id)
		default:
			if o.Stage != c.DelayedStage {
				o.Stage = c.DelayedStage
				dirty[id] = true
			}
		}
	}
	var delayed []TraceClassification
	if len(recheck) > 0 {
		found, err := e.lookup(ctx, spec, services, now.Add(-lookback), now, recheck)
		if err != nil {
			return nil, err
		}
		byID := make(map[string]traceAgg, len(found))
		for _, a := range found {
			byID[a.TraceID] = a
		}
		for _, id := range recheck {
			o := st.open[id]
			if a, ok := byID[id]; ok {
				o.Seen.merge(progressOf(a))
			}
			c := classify(spec, o.Seen.agg(id, stages), now)
			switch c.State {
			case StateCompleted:
				complete(o)
			case StateDelayed:
				if o.State != openDelayed || o.Stage != c.DelayedStage {
					o.State, o.Stage = openDelayed, c.DelayedStage
				}
				dirty[id] = true
				delayed = append(delayed, c)
			default:
				o.State, o.Stage = openPending, c.DelayedStage
				dirty[id] = true
			}
		}
	}

	// Drop what no longer needs following: completed messages past the
	// overlap, and anything that started before the lookback (a delayed
	// one's firing stays open, and the late sweep resolves it).
	for id, o := range st.open {
		if (o.State == openDone && o.Baseline.Before(now.Add(-2*overlap))) || o.Baseline.Before(now.Add(-lookback)) {
			ch.Deletes = append(ch.Deletes, id)
			delete(st.open, id)
			delete(dirty, id)
		}
	}
	for id := range dirty {
		ch.Upserts = append(ch.Upserts, *st.open[id])
	}
	st.progress.ScannedUntil = now
	ch.Progress = st.progress
	ch.PruneCountsBefore = now.Add(-lookback).Truncate(time.Minute)
	if err := e.stateStore().commitTick(ctx, rule.ID, ch); err != nil {
		// The stored state is behind what is held here; read it again.
		delete(e.states, rule.ID)
		return nil, err
	}
	return delayed, nil
}

// lookup reads whole traces by id over [from, to], in batches.
func (e *Evaluator) lookup(ctx context.Context, spec RuleSpec, services []string, from, to time.Time, ids []string) ([]traceAgg, error) {
	var out []traceAgg
	for i := 0; i < len(ids); i += lookupBatch {
		j := min(i+lookupBatch, len(ids))
		found, err := e.scanTraces(ctx, spec, services, from, to, ids[i:j])
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	return out, nil
}
