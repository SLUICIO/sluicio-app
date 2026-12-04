// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package rollup

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

type roll struct{ from, to time.Time }

type fakeRoller struct {
	rolls []roll
	fail  bool
}

func (f *fakeRoller) RollUpHours(_ context.Context, _, _, _ string, _ []string, _ [][]store.LogAttrFilter, from, to time.Time) error {
	if f.fail {
		return errors.New("boom")
	}
	f.rolls = append(f.rolls, roll{from, to})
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

func worker(r Roller, st memState, scopes []Scope, now *time.Time) *Worker {
	return &Worker{
		CH: r, State: st, Org: uuid.New(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Scopes: func(context.Context) ([]Scope, error) { return scopes, nil },
		now:    func() time.Time { return *now },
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
	if got := st[id]; got != want {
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
