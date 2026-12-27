// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package rollup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/proto"
	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

type roll struct{ from, to time.Time }

type fakeRoller struct {
	rolls   []roll
	minutes []roll
	fail    bool
	// each runs on every roll (a clock that moves with the work).
	each func()
	// ids records which integration each hourly roll was for.
	ids []string
	// refuse fails the hourly rolls of this integration that start before
	// refuseBefore (its history, not its forward rolls); refused counts
	// them.
	refuse       string
	refuseBefore time.Time
	refused      int
	// heavy stops every hourly roll that ends after heavyAfter for its
	// time; stopped counts them.
	heavyAfter time.Time
	stopped    int
	// starts records the start spans of each hourly roll.
	starts [][]string
}

func (f *fakeRoller) RollUpMinutes(_ context.Context, _, _, _ string, _ []string, _ [][]store.LogAttrFilter, _ []string, from, to time.Time) error {
	if f.each != nil {
		f.each()
	}
	if f.fail {
		return errors.New("boom")
	}
	f.minutes = append(f.minutes, roll{from, to})
	return nil
}

func (f *fakeRoller) RollUpHours(_ context.Context, _, id, _ string, _ []string, _ [][]store.LogAttrFilter, starts []string, from, to time.Time) error {
	if f.each != nil {
		f.each()
	}
	if f.fail {
		return errors.New("boom")
	}
	if id == f.refuse && from.Before(f.refuseBefore) {
		f.refused++
		return errors.New("memory limit exceeded")
	}
	if !f.heavyAfter.IsZero() && to.After(f.heavyAfter) {
		f.stopped++
		return fmt.Errorf("roll up: %w", &proto.Exception{Code: 159})
	}
	f.rolls = append(f.rolls, roll{from, to})
	f.ids = append(f.ids, id)
	f.starts = append(f.starts, starts)
	return nil
}

type memState map[uuid.UUID]State

func (m memState) Load(context.Context, uuid.UUID) (map[uuid.UUID]State, error) {
	out := map[uuid.UUID]State{}
	for k, v := range m {
		out[k] = v
	}
	return out, nil
}

func (m memState) Save(_ context.Context, id uuid.UUID, st State) error { m[id] = st; return nil }

// worker takes one backfill round per tick, so the tests below can follow
// the history step by step; the budget tests lift that.
func worker(r Roller, st memState, scopes []Scope, now *time.Time) *Worker {
	return &Worker{
		CH: r, State: st, Org: uuid.New(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Scopes: func(context.Context) ([]Scope, error) { return scopes, nil },
		now:    func() time.Time { return *now },
		rounds: 1,
	}
}

// A new integration starts at the current hour, fills its history a day
// at a time, rolls each hour as it closes with the two before it again,
// and a changed definition starts it over.
func TestTick(t *testing.T) {
	id := uuid.New()
	scopes := []Scope{{ID: id, Services: []string{"orders"}}}
	now := time.Date(2026, 12, 4, 21, 20, 0, 0, time.UTC)
	r, st := &fakeRoller{}, memState{}
	w := worker(r, st, scopes, &now)
	ctx := context.Background()

	if err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	hour := time.Date(2026, 12, 4, 21, 0, 0, 0, time.UTC)
	// Nothing closed yet: one day of history back to midnight before.
	if len(r.rolls) != 1 || !r.rolls[0].to.Equal(hour) || !r.rolls[0].from.Equal(time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("first tick rolled %v", r.rolls)
	}
	if got := st[id]; !got.Until.Equal(hour) || !got.From.Equal(r.rolls[0].from) {
		t.Fatalf("state after the first tick: %+v", got)
	}

	// An hour later: the closed hour and the two before it, plus a day back.
	r.rolls = nil
	now = now.Add(time.Hour)
	if err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.rolls) != 2 || !r.rolls[0].from.Equal(hour.Add(-2*time.Hour)) || !r.rolls[0].to.Equal(hour.Add(time.Hour)) {
		t.Fatalf("second tick rolled %v", r.rolls)
	}

	// The history stops at MaxHistory.
	for i := 0; i < 40; i++ {
		if err := w.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	oldest := now.UTC().Truncate(time.Hour).Add(-MaxHistory).Truncate(24 * time.Hour)
	if got := st[id].From; !got.Equal(oldest) {
		t.Fatalf("history reaches %s, want %s", got, oldest)
	}
	// Every hour it rolled is of the current shape.
	if got := st[id]; !got.CompleteFrom.Equal(oldest) || got.Shape != RowShape {
		t.Fatalf("complete from %s in shape %d, want %s in %d", got.CompleteFrom, got.Shape, oldest, RowShape)
	}

	// A changed definition starts over at the current hour.
	r.rolls = nil
	w.Scopes = func(context.Context) ([]Scope, error) {
		return []Scope{{ID: id, Services: []string{"orders", "billing"}}}, nil
	}
	if err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	current := now.UTC().Truncate(time.Hour)
	want := State{
		Definition: store.RollupDefinition([]string{"orders", "billing"}, nil),
		From:       current.Add(-24 * time.Hour).Truncate(24 * time.Hour),
		Until:      current,
	}
	if got := st[id]; got.Definition != want.Definition || !got.From.Equal(want.From) || !got.Until.Equal(want.Until) {
		t.Fatalf("after a change: %+v, want %+v", got, want)
	}
	// Only the first day of the new history was read, nothing forward.
	if len(r.rolls) != 1 || !r.rolls[0].to.Equal(current) {
		t.Fatalf("after a change rolled %v", r.rolls)
	}
}

// A failed roll leaves the state as it was, so the next tick tries again.
func TestTickFailureKeepsState(t *testing.T) {
	id := uuid.New()
	now := time.Date(2026, 12, 4, 21, 20, 0, 0, time.UTC)
	before := State{Definition: store.RollupDefinition([]string{"orders"}, nil), From: now.Add(-48 * time.Hour).Truncate(time.Hour), Until: now.Add(-2 * time.Hour).Truncate(time.Hour)}
	st := memState{id: before}
	w := worker(&fakeRoller{fail: true}, st, []Scope{{ID: id, Services: []string{"orders"}}}, &now)
	if err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st[id] != before {
		t.Fatalf("state moved on a failed roll: %+v", st[id])
	}
}

// Minutes: a new integration starts at the current minute and backfills
// two hours a tick back to a day; each tick rolls the minutes closed since
// the last one with lateMinutes before them again.
func TestTickRollsMinutes(t *testing.T) {
	id := uuid.New()
	scopes := []Scope{{ID: id, Services: []string{"orders"}}}
	now := time.Date(2026, 12, 4, 21, 20, 30, 0, time.UTC)
	r, st := &fakeRoller{}, memState{}
	w := worker(r, st, scopes, &now)
	ctx := context.Background()
	minute := time.Date(2026, 12, 4, 21, 20, 0, 0, time.UTC)

	if err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.minutes) != 1 || !r.minutes[0].to.Equal(minute) || !r.minutes[0].from.Equal(minute.Add(-minuteBackfillStep)) {
		t.Fatalf("first tick rolled minutes %v, want one backfill step ending now", r.minutes)
	}
	if got := st[id]; !got.MinutesUntil.Equal(minute) || !got.MinutesFrom.Equal(minute.Add(-minuteBackfillStep)) {
		t.Fatalf("minute coverage after the first tick: %+v", got)
	}

	// A minute later: the closed minute with the late ones again, then
	// another backfill step.
	r.minutes = nil
	now = now.Add(time.Minute)
	if err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(r.minutes) != 2 || !r.minutes[0].from.Equal(minute.Add(-lateMinutes*time.Minute)) || !r.minutes[0].to.Equal(minute.Add(time.Minute)) {
		t.Fatalf("second tick rolled minutes %v", r.minutes)
	}

	// The backfill stops at a day.
	for i := 0; i < 20; i++ {
		if err := w.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	oldest := now.Truncate(time.Minute).Add(-store.MinuteRollupHistory)
	if got := st[id].MinutesFrom; !got.Equal(oldest) {
		t.Fatalf("minute history reaches %s, want %s", got, oldest)
	}
}

// A cell down for longer than the minute history does not roll every
// minute since it stopped: it starts over at the current minute.
func TestStaleMinuteCoverageStartsOver(t *testing.T) {
	id := uuid.New()
	now := time.Date(2026, 12, 4, 21, 20, 0, 0, time.UTC)
	def := store.RollupDefinition([]string{"orders"}, nil)
	st := memState{id: {Definition: def, From: now.Add(-48 * time.Hour).Truncate(time.Hour), Until: now.Truncate(time.Hour),
		MinutesFrom: now.Add(-80 * time.Hour), MinutesUntil: now.Add(-72 * time.Hour)}}
	r := &fakeRoller{}
	if err := worker(r, st, []Scope{{ID: id, Services: []string{"orders"}}}, &now).Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, m := range r.minutes {
		if m.from.Before(now.Add(-store.MinuteRollupHistory)) {
			t.Fatalf("rolled %v, older than the minute history", m)
		}
	}
	if got := st[id].MinutesUntil; !got.Equal(now) {
		t.Fatalf("minute coverage until %s, want the current minute", got)
	}
}

// Hours rolled in an older shape (here a state saved before shapes, as
// after an upgrade) are rebuilt backwards from the current coverage, a day
// at a time, before the history reaches further back.
func TestHoursWithoutErrorsAreRebuilt(t *testing.T) {
	id := uuid.New()
	now := time.Date(2026, 12, 4, 21, 20, 0, 0, time.UTC)
	current := now.Truncate(time.Hour)
	def := store.RollupDefinition([]string{"orders"}, nil)
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	st := memState{id: {Definition: def, From: from, Until: current, MinutesFrom: now.Add(-time.Hour).Truncate(time.Minute), MinutesUntil: now.Truncate(time.Minute)}}
	r := &fakeRoller{}
	w := worker(r, st, []Scope{{ID: id, Services: []string{"orders"}}}, &now)
	ctx := context.Background()

	if err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	// One rebuild step back from the current hour; the history waits.
	day := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	if len(r.rolls) != 1 || !r.rolls[0].from.Equal(day) || !r.rolls[0].to.Equal(current) {
		t.Fatalf("first tick rolled %v, want one rebuild step [%s, %s)", r.rolls, day, current)
	}
	if got := st[id]; !got.CompleteFrom.Equal(day) || !got.From.Equal(from) || got.Shape != RowShape {
		t.Fatalf("after the first tick: %+v", got)
	}
	for i := 0; i < 3; i++ {
		if err := w.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// Rebuilt down to where the hours start, never past it; then the
	// history goes on with both together.
	if got := st[id]; !got.CompleteFrom.Equal(got.From) {
		t.Fatalf("after the rebuild: %+v", got)
	}
	for _, rl := range r.rolls[:3] {
		if rl.from.Before(from) {
			t.Fatalf("rebuild rolled %v, before the hours start", rl)
		}
	}
	if got := st[id]; !got.From.Before(from) {
		t.Fatalf("history did not go on after the rebuild: %+v", got)
	}
}

// A state complete in an older shape is rebuilt like one from before
// shapes, and its minutes start over: they lack the new columns too.
func TestOlderShapeIsRebuilt(t *testing.T) {
	id := uuid.New()
	now := time.Date(2026, 12, 4, 21, 20, 0, 0, time.UTC)
	current := now.Truncate(time.Hour)
	def := store.RollupDefinition([]string{"orders"}, nil)
	from := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	st := memState{id: {Definition: def, From: from, Until: current, CompleteFrom: from, Shape: RowShape - 1,
		MinutesFrom: now.Add(-24 * time.Hour).Truncate(time.Minute), MinutesUntil: now.Truncate(time.Minute)}}
	r := &fakeRoller{}
	if err := worker(r, st, []Scope{{ID: id, Services: []string{"orders"}}}, &now).Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := st[id]
	if got.Shape != RowShape || !got.CompleteFrom.Equal(time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("after the first tick: %+v, want the rebuild a day back from %s", got, current)
	}
	if !got.MinutesUntil.Equal(now.Truncate(time.Minute)) || !got.MinutesFrom.Equal(now.Truncate(time.Minute).Add(-minuteBackfillStep)) {
		t.Fatalf("minutes did not start over: %+v", got)
	}
}

// With the clock standing still the budget never runs out: one tick
// fills the whole history, hours and minutes, and stops when nothing is
// left.
func TestOneTickFillsTheHistoryWhenTimeAllows(t *testing.T) {
	id := uuid.New()
	now := time.Date(2026, 12, 4, 21, 20, 0, 0, time.UTC)
	r, st := &fakeRoller{}, memState{}
	w := worker(r, st, []Scope{{ID: id, Services: []string{"orders"}}}, &now)
	w.rounds = 0
	if err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	oldest := now.Truncate(time.Hour).Add(-MaxHistory).Truncate(24 * time.Hour)
	got := st[id]
	if !got.From.Equal(oldest) || !got.CompleteFrom.Equal(oldest) {
		t.Fatalf("history reaches %s, want %s", got.From, oldest)
	}
	if want := now.Truncate(time.Minute).Add(-store.MinuteRollupHistory); !got.MinutesFrom.Equal(want) {
		t.Fatalf("minutes reach %s, want %s", got.MinutesFrom, want)
	}
	if n := len(r.rolls); n != 31 {
		t.Fatalf("%d hourly rolls, want 31 (from the midnight before, a day each back to %s)", n, oldest)
	}
}

// The budget stops the backfill, and the integrations take turns, so the
// first in the list does not take the whole tick.
func TestBudgetStopsTheBackfillAndTurnsAreShared(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	now := time.Date(2026, 12, 4, 21, 20, 0, 0, time.UTC)
	r, st := &fakeRoller{}, memState{}
	r.each = func() { now = now.Add(2 * time.Second) }
	w := worker(r, st, []Scope{{ID: a, Services: []string{"orders"}}, {ID: b, Services: []string{"billing"}}}, &now)
	w.rounds, w.Budget = 0, 15*time.Second
	if err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Each roll takes 2 s, so the tick stops after about eight of them.
	if total := len(r.rolls) + len(r.minutes); total < 6 || total > 9 {
		t.Fatalf("%d rolls in a 15 s budget at 2 s each", total)
	}
	seen := map[string]int{}
	for _, id := range r.ids {
		seen[id]++
	}
	if seen[a.String()] == 0 || seen[b.String()] == 0 {
		t.Fatalf("hourly rolls per integration %v: both should have had a turn", seen)
	}
}

// A budget that runs out part way through the integrations does not
// starve the ones after it: the next tick's turns start where it stopped.
func TestTurnsGoOnAcrossTicks(t *testing.T) {
	ids := []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
	var scopes []Scope
	for i, id := range ids {
		scopes = append(scopes, Scope{ID: id, Services: []string{fmt.Sprintf("svc-%d", i)}})
	}
	now := time.Date(2026, 12, 4, 21, 20, 0, 0, time.UTC)
	r, st := &fakeRoller{}, memState{}
	// Each roll takes 10 s and the budget is 15 s: a tick's backfill gets
	// one integration's turn (its minute step, then its hour step) and stops.
	r.each = func() { now = now.Add(10 * time.Second) }
	w := worker(r, st, scopes, &now)
	w.rounds, w.Budget = 0, 15*time.Second
	for i := 0; i < 3; i++ {
		if err := w.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range ids {
		if got := st[id]; !got.From.Before(now.Truncate(time.Hour)) {
			t.Errorf("integration %s had no hour step in three ticks: %+v", id, got)
		}
	}
}

// While pages are being read a backfill step waits for a gap, at most
// maxGapWait, and the job reports a backlog so it ticks again soon; once
// the history is complete the backlog clears.
func TestBackfillWaitsForPagesAndReportsBacklog(t *testing.T) {
	id := uuid.New()
	now := time.Date(2026, 12, 4, 21, 20, 0, 0, time.UTC)
	r, st := &fakeRoller{}, memState{}
	w := worker(r, st, []Scope{{ID: id, Services: []string{"orders"}}}, &now)
	busy, slept := true, time.Duration(0)
	w.Busy = func() bool { return busy }
	w.sleep = func(d time.Duration) {
		slept += d
		if slept >= 200*time.Millisecond {
			busy = false
		}
	}
	if err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if slept < 200*time.Millisecond || len(r.rolls) == 0 {
		t.Fatalf("waited %s for the pages, rolled %v", slept, r.rolls)
	}
	if !w.backlog {
		t.Error("a month left to fill, and no backlog reported")
	}

	// Pages busy the whole time: the step goes ahead after maxGapWait.
	busy, slept = true, 0
	w.sleep = func(d time.Duration) { slept += d }
	r.rolls = nil
	if err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.rolls) == 0 || slept < maxGapWait {
		t.Fatalf("pages never quiet: waited %s, rolled %v", slept, r.rolls)
	}

	// With the whole history filled the backlog clears.
	w.Busy, w.rounds = nil, 0
	if err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.backlog {
		t.Errorf("history complete (%+v), backlog still reported", st[id])
	}
}

type failingSave struct {
	memState
	fail uuid.UUID
}

func (f failingSave) Save(ctx context.Context, id uuid.UUID, st State) error {
	if id == f.fail {
		return errors.New("integration_rollup_state_integration_id_fkey")
	}
	return f.memState.Save(ctx, id, st)
}

// An integration deleted while a tick runs (its state row refused) does
// not stop the others' states being saved and published.
func TestOneStateNotSavedDoesNotStopTheTick(t *testing.T) {
	gone, kept := uuid.New(), uuid.New()
	now := time.Date(2026, 12, 4, 21, 20, 0, 0, time.UTC)
	st := failingSave{memState: memState{}, fail: gone}
	w := worker(&fakeRoller{}, st.memState, []Scope{{ID: gone, Services: []string{"a"}}, {ID: kept, Services: []string{"b"}}}, &now)
	w.State = st
	if err := w.Tick(context.Background()); err != nil {
		t.Fatalf("tick failed: %v", err)
	}
	if _, ok := st.memState[kept]; !ok {
		t.Error("the other integration's state was not saved")
	}
	if _, ok := st.memState[gone]; ok {
		t.Error("the refused state was saved")
	}
}

// A history step that fails is not asked for again at once: the
// integration's history waits failedStepHold, while its forward rolls and
// the other integrations' history go on.
func TestFailedBackfillStepWaits(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	scopes := []Scope{{ID: a, Services: []string{"orders"}}, {ID: b, Services: []string{"billing"}}}
	now := time.Date(2026, 12, 10, 5, 35, 0, 0, time.UTC)
	hour := now.Truncate(time.Hour)
	r, st := &fakeRoller{refuse: a.String(), refuseBefore: hour}, memState{}
	w := worker(r, st, scopes, &now)
	w.rounds = 10
	ctx := context.Background()

	if err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if r.refused != 1 {
		t.Fatalf("first tick: %d refused steps, want 1", r.refused)
	}
	bFrom := st[b].From
	if !bFrom.Before(hour) {
		t.Fatalf("the other integration's history did not go on: %+v", st[b])
	}

	// Ticks inside the hold: no new attempt, and the forward rolls go on.
	for i := 0; i < 5; i++ {
		now = now.Add(time.Minute)
		if err := w.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if r.refused != 1 {
		t.Fatalf("the failed step was asked for again within the hold: %d refusals", r.refused)
	}
	if !st[b].From.Before(bFrom) {
		t.Fatalf("the other integration's history stopped with it: %s, was %s", st[b].From, bFrom)
	}
	if got := st[a].Until; !got.Equal(hour) {
		t.Fatalf("the held integration's forward coverage: %s, want %s", got, hour)
	}

	// After the hold it is tried again.
	now = now.Add(failedStepHold)
	if err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if r.refused != 2 {
		t.Fatalf("after the hold: %d refusals, want 2", r.refused)
	}
}

// A cell that was down catches up a day per roll. A roll too heavy for one
// query keeps the days before it and is not asked for again every tick,
// while the minutes go on.
func TestForwardTooHeavyWaits(t *testing.T) {
	id := uuid.New()
	now := time.Date(2026, 12, 10, 5, 35, 0, 0, time.UTC)
	hour := now.Truncate(time.Hour)
	def := store.RollupDefinition([]string{"orders"}, nil)
	start := hour.Add(-70 * time.Hour)
	st := memState{id: {Definition: def, From: start, Until: start, CompleteFrom: start, Shape: RowShape}}
	r := &fakeRoller{heavyAfter: hour.Add(-10 * time.Hour)}
	w := worker(r, st, []Scope{{ID: id, Services: []string{"orders"}}}, &now)
	w.Retention = func(context.Context) time.Duration { return 24 * time.Hour }
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if err := w.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	if r.stopped != 1 {
		t.Fatalf("%d attempts at the heavy roll within the hold, want 1", r.stopped)
	}
	if got, want := st[id].Until, start.Add(48*time.Hour); !got.Equal(want) {
		t.Fatalf("covered until %s, want the two days before the heavy one, %s", got, want)
	}
	if got, want := st[id].MinutesUntil, now.Add(-time.Minute).Truncate(time.Minute); !got.Equal(want) {
		t.Fatalf("minutes until %s, want %s", got, want)
	}
	for _, x := range r.rolls {
		if x.to.Sub(x.from) > 24*time.Hour {
			t.Fatalf("a roll of %s", x.to.Sub(x.from))
		}
	}

	// After the hold it is asked for again, and done when it fits.
	r.heavyAfter = time.Time{}
	now = now.Add(failedStepHold)
	if err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if got := st[id].Until; !got.Equal(hour) {
		t.Fatalf("after the hold covered until %s, want %s", got, hour)
	}
}

// An integration whose rules name start spans is rolled with them under a
// definition of its own: other start spans start it over like another
// member would, and without them it is rolled as any other.
func TestGatedScope(t *testing.T) {
	id := uuid.New()
	now := time.Date(2026, 12, 4, 21, 20, 0, 0, time.UTC)
	r, st := &fakeRoller{}, memState{}
	scope := Scope{ID: id, Services: []string{"orders"}, StartSpans: []string{"Start"}}
	w := worker(r, st, []Scope{scope}, &now)
	ctx := context.Background()
	if err := w.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	gated := store.GatedRollupDefinition([]string{"orders"}, nil, []string{"Start"})
	if got := st[id].Definition; got != gated || got == store.RollupDefinition([]string{"orders"}, nil) {
		t.Fatalf("definition %q, want the gated %q", got, gated)
	}
	if len(r.starts) != 1 || len(r.starts[0]) != 1 || r.starts[0][0] != "Start" {
		t.Fatalf("rolled with start spans %v", r.starts)
	}
	for _, c := range []struct {
		name   string
		starts []string
	}{{"another start span", []string{"Begin"}}, {"no start span", nil}} {
		scope.StartSpans = c.starts
		w.Scopes = func(context.Context) ([]Scope, error) { return []Scope{scope}, nil }
		now = now.Add(time.Hour)
		if err := w.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		want := store.GatedRollupDefinition([]string{"orders"}, nil, c.starts)
		if got := st[id]; got.Definition != want || !got.Until.Equal(now.Add(-lateMinutes*time.Minute).Truncate(time.Hour)) || !got.From.Equal(got.Until.Add(-24*time.Hour).Truncate(24*time.Hour)) {
			t.Errorf("%s: %+v, want started over under %q", c.name, got, want)
		}
	}
}
