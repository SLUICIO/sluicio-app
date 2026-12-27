// SPDX-License-Identifier: FSL-1.1-Apache-2.0

// Package rollup keeps every integration's traffic per hour in
// ClickHouse's integration_hourly, so the integration list and the
// dashboard can show a day or a week without reading every span in it.
//
// Each tick rolls up the hours that have closed since the last one, and
// rolls the two before them again for spans that arrived late. Telemetry
// that came later than that (a collector replaying its buffer after an
// outage) names its minutes in late_spans, and those minutes and their hours
// are rolled again as it comes (late.go). It also
// works backwards a day at a time until the history reaches the retention,
// at most MaxHistory. An integration whose members, conditions or the
// cell's environment key changed has a new definition: its coverage starts
// over at the current hour and the history is rebuilt the same way, while
// readers read its spans until the rollups cover what they ask for. So does
// one whose trace-completion rules name other start spans: its rows also
// count its messages under that gate (store.GatedRollupDefinition).
//
// The same tick keeps integration_minutely for the windows under a day: the
// minutes closed since the last tick with lateMinutes before them again,
// and a backfill of the last MinuteRollupHistory a couple of hours at a
// time.
package rollup

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// MaxHistory is how far back the rollups go: the longest range the list
// and the dashboard offer, with a day to spare.
const MaxHistory = 31 * 24 * time.Hour

// lateHours is how many closed hours each roll writes again, for spans
// that arrive after their hour has closed.
const lateHours = 2

// lateMinutes is how many closed minutes each roll writes again. Spans
// usually land within seconds of their timestamp; a collector batching or
// retrying can hold them for a few minutes. An hour is closed only this long
// after it ended, so it is rolled with them; the readers take its minutes
// until then. Ingest records spans later than eight minutes (late_spans),
// so together they miss none.
const lateMinutes = 10

// minuteBackfillStep is how much minute history one backfill step
// rebuilds for one integration.
const minuteBackfillStep = 2 * time.Hour

// BackfillBudget is how long one tick may spend rolling history (the
// minutes of the last day, hours rolled before the current shape, older
// hours), after the forward rolls. The steps take turns across the
// integrations until it runs out or nothing is left, so the history fills
// as fast as the rolls are cheap and a busy cell slows down by itself: a
// step that takes longer leaves fewer for the tick. The reads run on one
// thread. On the 120M-span load test (32 integrations, a day's roll 0.2 s
// at p50 and 5.5 s at p95 where integrations share busy services) a
// month took about two and a half hours; a cell with a twentieth of that
// traffic takes minutes.
//
// It replaced a fixed five integration-days per tick, which took about
// three hours for 32 integrations' month whatever the traffic.
const BackfillBudget = 15 * time.Second

// backlogPause is how long the job waits before its next tick while history
// is still missing, instead of its interval: the backfill goes on nearly
// back to back on its one thread until the history is complete, yielding to
// page reads before each step (Worker.Busy). At a minute a tick the 120M
// load test's month took two and a half hours.
const backlogPause = 2 * time.Second

// maxBackfillRounds bounds a tick's turns whatever the clock says.
const maxBackfillRounds = 1000

// failedStepHold is how long an integration's history waits after a
// backfill step failed. The step asks for the same range again, so trying
// it at once mostly fails the same way: a day that would not fit one
// query's memory was asked for every half minute for over a day on one
// cell, each attempt reading gigabytes. The other integrations go on.
const failedStepHold = 10 * time.Minute

// RowShape is the version of the rows the job writes. Hours of an older
// shape lack columns the readers use (1: the newest error per service; 2:
// the member traces; 3: the calls between members; 4: the hand-offs between
// members, and calls read through the span that delivered them), so when a state's shape is behind, CompleteFrom
// moves to the newest hour, the hours before it are rebuilt backwards and
// the minutes start over. Bump it with every new rollup column. 5 has the
// columns of 4: hours written before late_spans existed lack the spans that
// came late, and those of a trace spread wider than one roll.
const RowShape = 5

// Scope is one integration as the rollups read it. StartSpans is the
// start-span gate of its trace-completion rules, nil for none.
type Scope struct {
	ID         uuid.UUID
	Services   []string
	Groups     [][]store.LogAttrFilter
	StartSpans []string
}

// State is one integration's row of integration_rollup_state: the hours
// covered, and the minutes (zero until the first minute is rolled).
// CompleteFrom is the first hour written in the current Shape: the hours
// before it are rebuilt backwards from it before the history reaches
// further back. Between From and Until, never before From. Minutes are
// always of the current shape.
type State struct {
	Definition                string
	From, Until               time.Time
	MinutesFrom, MinutesUntil time.Time
	CompleteFrom              time.Time
	Shape                     int
}

// Roller writes an integration's hourly and minute rows
// (store.Store.RollUpHours, RollUpMinutes).
type Roller interface {
	RollUpHours(ctx context.Context, org, integrationID, def string, services []string, groups [][]store.LogAttrFilter, startSpans []string, from, to time.Time) error
	RollUpMinutes(ctx context.Context, org, integrationID, def string, services []string, groups [][]store.LogAttrFilter, startSpans []string, from, to time.Time) error
}

// StateStore keeps what each integration's rollups cover.
type StateStore interface {
	Load(ctx context.Context, org uuid.UUID) (map[uuid.UUID]State, error)
	Save(ctx context.Context, id uuid.UUID, st State) error
}

// Worker runs the rollups for one organization.
type Worker struct {
	CH        Roller
	State     StateStore
	Org       uuid.UUID
	Scopes    func(ctx context.Context) ([]Scope, error)
	Retention func(ctx context.Context) time.Duration
	Log       *slog.Logger
	Interval  time.Duration
	// Budget overrides BackfillBudget (tests).
	Budget time.Duration
	// Busy reports that pages are being read (clickhouse.PagesBusy); a
	// backfill step waits for a gap before it starts. Nil never waits.
	Busy func() bool
	// Late names the minutes spans reached late (store.Store.LateMinutes)
	// and Marks keeps how far it was read. Nil counts no late spans.
	Late  func(ctx context.Context, org string, since time.Time) ([]store.LateMinute, error)
	Marks Watermarks
	late  lateQueue
	now   func() time.Time
	// rounds overrides maxBackfillRounds (tests).
	rounds int
	// turn is where the next tick's backfill turns start, so a budget that
	// runs out part way through a round does not leave the same
	// integrations without a turn tick after tick.
	turn int
	// backlog: the last tick's backfill stopped with history still missing.
	backlog bool
	// held: integrations whose last backfill step failed, until when their
	// history waits (failedStepHold).
	held map[uuid.UUID]time.Time
	// heldForward: the same for integrations whose forward roll was too
	// heavy for one query even an hour at a time.
	heldForward map[uuid.UUID]time.Time
	// sleep waits between backfill steps while pages are busy (tests).
	sleep func(time.Duration)
}

// Run ticks until ctx ends. ctx must carry the organization's ClickHouse
// table filter.
func (w *Worker) Run(ctx context.Context) {
	interval := w.Interval
	if interval <= 0 {
		interval = time.Minute
	}
	// Publish what is already built before the first tick, so a restart
	// does not send every long-range read back to spans.
	if states, err := w.State.Load(ctx, w.Org); err == nil {
		w.publish(states)
	}
	t := time.NewTimer(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := w.Tick(ctx); err != nil {
			w.Log.Warn("rollup tick failed; long ranges read spans until the next one", "err", err)
		}
		if w.backlog {
			t.Reset(backlogPause)
		} else {
			t.Reset(interval)
		}
	}
}

func (w *Worker) clock() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

// pending is one integration's state during a tick.
type pending struct {
	sc  Scope
	def string
	st  State
	// failed: its forward roll failed, so it is published as it was and
	// neither backfilled nor saved.
	failed bool
}

// Tick rolls up what is due for every integration and publishes the
// coverage to the readers: first every integration forward to the current
// hour and minute, then history in turns while the budget lasts.
func (w *Worker) Tick(ctx context.Context) error {
	scopes, err := w.Scopes(ctx)
	if err != nil {
		return fmt.Errorf("integration scopes: %w", err)
	}
	states, err := w.State.Load(ctx, w.Org)
	if err != nil {
		return err
	}
	started := w.clock()
	now := started.UTC()
	current := now.Add(-lateMinutes * time.Minute).Truncate(time.Hour)
	currentMinute := now.Truncate(time.Minute)
	oldestMinute := currentMinute.Add(-store.MinuteRollupHistory)
	history := MaxHistory
	if w.Retention != nil {
		if r := w.Retention(ctx); r > 0 && r < history {
			history = r
		}
	}
	oldest := current.Add(-history).Truncate(24 * time.Hour)
	org := w.Org.String()

	var work []*pending
	for _, sc := range scopes {
		if len(sc.Services) == 0 {
			continue
		}
		p := &pending{sc: sc, def: store.GatedRollupDefinition(sc.Services, sc.Groups, sc.StartSpans)}
		st, ok := states[sc.ID]
		if ok && w.Late != nil && now.Sub(st.Until) > lateKept {
			// The record of late spans does not reach back to the last
			// roll: the hours are rebuilt.
			st.CompleteFrom = st.Until
		}
		if !ok || st.Definition != p.def {
			// New, or changed: the old rows are another definition's and
			// are never read again; start over at the current hour.
			st = State{Definition: p.def, From: current, Until: current, CompleteFrom: current, Shape: RowShape}
		}
		if st.Shape < RowShape {
			// Rolled in an older shape: the hours from now on are
			// complete, the older ones are rebuilt, the minutes (a day at
			// most) start over.
			st.CompleteFrom, st.Shape = st.Until, RowShape
			st.MinutesFrom, st.MinutesUntil = time.Time{}, time.Time{}
		}
		// No minutes yet, or none still inside the history (the cell was
		// down for longer): start at the current minute and backfill.
		if st.MinutesUntil.IsZero() || st.MinutesUntil.Before(oldestMinute) {
			st.MinutesFrom, st.MinutesUntil = currentMinute, currentMinute
		}
		p.st = st
		work = append(work, p)
		// Forward: the hours closed since the last roll, and the late ones.
		if st.Until.Before(current) && !started.Before(w.heldForward[sc.ID]) {
			if err := w.forward(ctx, org, p, current); store.QueryTooHeavy(err) {
				// It is asked for again after a while, not every tick:
				// the hours rolled so far count, the readers take the
				// rest from spans, and the minutes go on.
				w.Log.Warn("rollup too heavy; tried again later", "integration", sc.ID, "wait", failedStepHold, "err", err)
				w.heldForward = hold(w.heldForward, sc.ID, started)
			} else if err != nil {
				w.Log.Warn("rollup failed", "integration", sc.ID, "err", err)
				p.failed = true
				continue
			}
		}
		// Forward: the minutes closed since the last roll, with the late
		// ones. A failure leaves the minute coverage where it was, so
		// readers read those minutes live.
		if p.st.MinutesUntil.Before(currentMinute) {
			from := p.st.MinutesUntil.Add(-lateMinutes * time.Minute)
			if from.Before(p.st.MinutesFrom) {
				from = p.st.MinutesFrom
			}
			if err := w.CH.RollUpMinutes(ctx, org, sc.ID.String(), p.def, sc.Services, sc.Groups, sc.StartSpans, from, currentMinute); err != nil {
				w.Log.Warn("minute rollup failed", "integration", sc.ID, "err", err)
			} else {
				p.st.MinutesUntil = currentMinute
			}
		}
	}

	w.readLate(ctx, org, work)
	behind := w.rollLate(ctx, org, work, started)
	w.backfill(ctx, org, work, started, oldest, oldestMinute)
	w.backlog = w.backlog || behind

	live := make(map[uuid.UUID]State, len(work))
	for _, p := range work {
		if p.failed {
			if st, ok := states[p.sc.ID]; ok {
				live[p.sc.ID] = st
			}
			continue
		}
		st := &p.st
		// The retention moved: hours past it are no longer offered, nor
		// minutes older than the history (the table's TTL drops them).
		if st.From.Before(oldest) {
			st.From = oldest
		}
		if st.CompleteFrom.Before(st.From) {
			st.CompleteFrom = st.From
		}
		if st.MinutesFrom.Before(oldestMinute) {
			st.MinutesFrom = oldestMinute
		}
		// One integration's state not saved (deleted while the tick ran,
		// whose row the foreign key then refuses) leaves it unpublished
		// and its rolls to be done again; the others go on.
		if err := w.State.Save(ctx, p.sc.ID, *st); err != nil {
			w.Log.Warn("rollup state not saved; rolled again next tick", "integration", p.sc.ID, "err", err)
			continue
		}
		live[p.sc.ID] = *st
	}
	w.publish(live)
	w.saveLateMark(ctx)
	return nil
}

// backfill rolls history in turns: each turn gives one integration a step
// of minutes (the last day, two hours at a time, newest first) and one of
// hours (first those rolled in an older shape, newest first, then a day
// further back), until nothing is left, the budget runs out or the rounds
// do. Turns go on across ticks from where the last one stopped. A failed
// step ends that integration's backfill for the tick.
func (w *Worker) backfill(ctx context.Context, org string, work []*pending, started, oldest, oldestMinute time.Time) {
	if len(work) == 0 {
		return
	}
	budget := w.Budget
	if budget <= 0 {
		budget = BackfillBudget
	}
	rounds := w.rounds
	if rounds <= 0 {
		rounds = maxBackfillRounds
	}
	stopped := make(map[*pending]bool)
	idle := 0 // turns in a row that found nothing to do
	w.backlog = true
	defer func() {
		if idle >= len(work) {
			w.backlog = false
		}
	}()
	for turns := 0; turns < rounds*len(work) && idle < len(work); turns++ {
		if ctx.Err() != nil || !w.waitForGap(ctx, started, budget) {
			return
		}
		p := work[w.turn%len(work)]
		w.turn++
		if p.failed || stopped[p] || started.Before(w.held[p.sc.ID]) {
			idle++
			continue
		}
		sc, st := p.sc, &p.st
		did := false
		if st.MinutesFrom.After(oldestMinute) {
			from := st.MinutesFrom.Add(-minuteBackfillStep)
			if from.Before(oldestMinute) {
				from = oldestMinute
			}
			if err := w.CH.RollUpMinutes(ctx, org, sc.ID.String(), p.def, sc.Services, sc.Groups, sc.StartSpans, from, st.MinutesFrom); err != nil {
				w.Log.Warn("minute rollup backfill failed", "integration", sc.ID, "err", err)
				w.held = hold(w.held, sc.ID, started)
				stopped[p] = true
				idle++
				continue
			}
			st.MinutesFrom, did = from, true
		}
		switch {
		case st.CompleteFrom.After(st.From):
			from := st.CompleteFrom.Add(-24 * time.Hour).Truncate(24 * time.Hour)
			if from.Before(st.From) {
				from = st.From
			}
			if err := w.CH.RollUpHours(ctx, org, sc.ID.String(), p.def, sc.Services, sc.Groups, sc.StartSpans, from, st.CompleteFrom); err != nil {
				w.Log.Warn("rollup rebuild failed", "integration", sc.ID, "err", err)
				w.held = hold(w.held, sc.ID, started)
				stopped[p] = true
			} else {
				st.CompleteFrom, did = from, true
			}
		case st.From.After(oldest):
			from := st.From.Add(-24 * time.Hour).Truncate(24 * time.Hour)
			if from.Before(oldest) {
				from = oldest
			}
			if err := w.CH.RollUpHours(ctx, org, sc.ID.String(), p.def, sc.Services, sc.Groups, sc.StartSpans, from, st.From); err != nil {
				w.Log.Warn("rollup backfill failed", "integration", sc.ID, "err", err)
				w.held = hold(w.held, sc.ID, started)
				stopped[p] = true
			} else {
				st.From, st.CompleteFrom, did = from, from, true
			}
		}
		if did {
			idle = 0
		} else {
			idle++
		}
	}
}

// forward rolls p's hours up to current, a day per roll at most, and moves
// its coverage with each: after a pause (a cell that was down, a roll held)
// the hours to catch up may be too many for one roll, and one that fails
// late must not cost those before it.
func (w *Worker) forward(ctx context.Context, org string, p *pending, current time.Time) error {
	from := p.st.Until.Add(-lateHours * time.Hour)
	if from.Before(p.st.From) {
		from = p.st.From
	}
	for from.Before(current) {
		to := from.Add(24 * time.Hour)
		if to.After(current) {
			to = current
		}
		if err := w.CH.RollUpHours(ctx, org, p.sc.ID.String(), p.def, p.sc.Services, p.sc.Groups, p.sc.StartSpans, from, to); err != nil {
			return err
		}
		if to.After(p.st.Until) {
			p.st.Until = to
		}
		from = to
	}
	return nil
}

// hold makes an integration wait failedStepHold after a failed step.
func hold(held map[uuid.UUID]time.Time, id uuid.UUID, now time.Time) map[uuid.UUID]time.Time {
	if held == nil {
		held = map[uuid.UUID]time.Time{}
	}
	held[id] = now.Add(failedStepHold)
	return held
}

// maxGapWait is the longest a backfill step waits for a gap between page
// reads before it goes ahead: a cell that is never quiet still fills.
const maxGapWait = 2 * time.Second

// waitForGap waits, while pages are being read, for a moment when none
// is (at most maxGapWait), and reports whether the tick's budget still has
// time for a step.
func (w *Worker) waitForGap(ctx context.Context, started time.Time, budget time.Duration) bool {
	sleep := w.sleep
	if sleep == nil {
		sleep = time.Sleep
	}
	const step = 50 * time.Millisecond
	for waited := time.Duration(0); ; waited += step {
		if ctx.Err() != nil || w.clock().Sub(started) >= budget {
			return false
		}
		if w.Busy == nil || !w.Busy() || waited >= maxGapWait {
			return true
		}
		sleep(step)
	}
}

func (w *Worker) publish(states map[uuid.UUID]State) {
	hours := make(map[string]store.RollupCoverage, len(states))
	minutes := make(map[string]store.RollupCoverage, len(states))
	for id, st := range states {
		if st.Until.After(st.From) {
			hours[id.String()] = store.RollupCoverage{Definition: st.Definition, From: st.From, Until: st.Until, CompleteFrom: st.CompleteFrom}
		}
		if st.MinutesUntil.After(st.MinutesFrom) {
			minutes[id.String()] = store.RollupCoverage{Definition: st.Definition, From: st.MinutesFrom, Until: st.MinutesUntil, CompleteFrom: st.MinutesFrom}
		}
	}
	store.SetRollupCoverage(hours)
	store.SetMinuteRollupCoverage(minutes)
}

// PGState is the StateStore in Postgres (integration_rollup_state).
type PGState struct{ Pool *pgxpool.Pool }

func (p PGState) Load(ctx context.Context, org uuid.UUID) (map[uuid.UUID]State, error) {
	rows, err := p.Pool.Query(ctx, `
		SELECT s.integration_id, s.definition, s.covered_from, s.covered_until, s.minutes_from, s.minutes_until, s.complete_from, s.shape
		FROM integration_rollup_state s
		JOIN integrations i ON i.id = s.integration_id
		WHERE i.organization_id = $1`, org)
	if err != nil {
		return nil, fmt.Errorf("load rollup state: %w", err)
	}
	defer rows.Close()
	out := map[uuid.UUID]State{}
	for rows.Next() {
		var id uuid.UUID
		var st State
		var mFrom, mUntil, cFrom *time.Time
		var shape int16
		if err := rows.Scan(&id, &st.Definition, &st.From, &st.Until, &mFrom, &mUntil, &cFrom, &shape); err != nil {
			return nil, err
		}
		st.Shape = int(shape)
		if cFrom != nil {
			st.CompleteFrom = cFrom.UTC()
		}
		st.From, st.Until = st.From.UTC(), st.Until.UTC()
		if mFrom != nil && mUntil != nil {
			st.MinutesFrom, st.MinutesUntil = mFrom.UTC(), mUntil.UTC()
		}
		out[id] = st
	}
	return out, rows.Err()
}

func (p PGState) Save(ctx context.Context, id uuid.UUID, st State) error {
	_, err := p.Pool.Exec(ctx, `
		INSERT INTO integration_rollup_state (integration_id, definition, covered_from, covered_until, minutes_from, minutes_until, complete_from, shape, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())
		ON CONFLICT (integration_id) DO UPDATE
		SET definition = EXCLUDED.definition, covered_from = EXCLUDED.covered_from,
		    covered_until = EXCLUDED.covered_until, minutes_from = EXCLUDED.minutes_from,
		    minutes_until = EXCLUDED.minutes_until, complete_from = EXCLUDED.complete_from,
		    shape = EXCLUDED.shape, updated_at = now()`,
		id, st.Definition, st.From, st.Until, nullTime(st.MinutesFrom), nullTime(st.MinutesUntil), nullTime(st.CompleteFrom), int16(st.Shape))
	if err != nil {
		return fmt.Errorf("save rollup state: %w", err)
	}
	return nil
}

func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
