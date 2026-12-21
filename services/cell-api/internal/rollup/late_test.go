// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package rollup

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

type memMarks map[string]time.Time

func (m memMarks) LoadWatermarks(context.Context, uuid.UUID) (map[string]time.Time, error) {
	return m, nil
}
func (m memMarks) SaveWatermark(_ context.Context, _ uuid.UUID, pass string, at time.Time) error {
	m[pass] = at
	return nil
}

// Spans that came hours late have their minutes and hours rolled again,
// once, for the integrations with the service and no other.
func TestLateSpansAreCounted(t *testing.T) {
	orders, billing := uuid.New(), uuid.New()
	now := time.Date(2026, 12, 20, 15, 30, 0, 0, time.UTC)
	hour := now.Truncate(time.Hour)
	covered := func(svc string) State {
		return State{Definition: store.RollupDefinition([]string{svc}, nil), Shape: RowShape,
			From: hour.Add(-MaxHistory).Truncate(24 * time.Hour), CompleteFrom: hour.Add(-MaxHistory).Truncate(24 * time.Hour), Until: hour,
			MinutesFrom: now.Add(-store.MinuteRollupHistory), MinutesUntil: now}
	}
	st := memState{orders: covered("orders"), billing: covered("billing")}
	r, marks := &fakeRoller{}, memMarks{markLate: now.Add(-time.Hour)}
	w := worker(r, st, []Scope{{ID: orders, Services: []string{"orders"}}, {ID: billing, Services: []string{"billing"}}}, &now)
	arrived := now.Add(-time.Minute)
	fiveBack, twoDays := hour.Add(-5*time.Hour), hour.Add(-50*time.Hour)
	late := []store.LateMinute{
		{Service: "orders", Minute: fiveBack.Add(10 * time.Minute), Arrived: arrived},
		{Service: "orders", Minute: fiveBack.Add(11 * time.Minute), Arrived: arrived},
		{Service: "orders", Minute: twoDays, Arrived: arrived},
		{Service: "elsewhere", Minute: twoDays, Arrived: arrived},
	}
	w.Late = func(_ context.Context, _ string, since time.Time) ([]store.LateMinute, error) {
		if since.After(arrived) {
			return nil, nil
		}
		return late, nil
	}
	w.Marks = marks
	if err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Two days back has no minutes any more, only its hour.
	if len(r.minutes) != 1 || r.minutes[0] != (roll{fiveBack.Add(10 * time.Minute), fiveBack.Add(12 * time.Minute)}) {
		t.Errorf("minutes rolled again: %v", r.minutes)
	}
	if len(r.rolls) != 2 || r.rolls[0] != (roll{twoDays, twoDays.Add(time.Hour)}) || r.rolls[1] != (roll{fiveBack, fiveBack.Add(time.Hour)}) {
		t.Errorf("hours rolled again: %v", r.rolls)
	}
	for _, id := range r.ids {
		if id != orders.String() {
			t.Errorf("rolled %s, whose services had nothing late", id)
		}
	}
	if !marks[markLate].Equal(arrived) {
		t.Errorf("mark %s, want %s", marks[markLate], arrived)
	}

	// The overlap returns them once more: nothing is due.
	r.rolls, r.minutes = nil, nil
	if err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.rolls)+len(r.minutes) != 0 {
		t.Errorf("the same late spans were rolled twice: %v %v", r.rolls, r.minutes)
	}
}

// A roll that fails is kept, and the mark stays so a restart reads the
// late spans again.
func TestLateSpansWaitForAFailedRoll(t *testing.T) {
	id := uuid.New()
	now := time.Date(2026, 12, 20, 15, 30, 0, 0, time.UTC)
	hour := now.Truncate(time.Hour)
	oldest := hour.Add(-MaxHistory).Truncate(24 * time.Hour)
	st := memState{id: {Definition: store.RollupDefinition([]string{"orders"}, nil), Shape: RowShape,
		From: oldest, CompleteFrom: oldest, Until: hour, MinutesFrom: now.Add(-store.MinuteRollupHistory), MinutesUntil: now}}
	r, marks := &fakeRoller{refuse: id.String(), refuseBefore: hour}, memMarks{}
	w := worker(r, st, []Scope{{ID: id, Services: []string{"orders"}}}, &now)
	w.Late = func(context.Context, string, time.Time) ([]store.LateMinute, error) {
		return []store.LateMinute{{Service: "orders", Minute: hour.Add(-30 * time.Hour), Arrived: now}}, nil
	}
	w.Marks = marks
	_ = w.Tick(context.Background())
	if r.refused != 1 || len(marks) != 0 {
		t.Fatalf("refused %d, marks %v", r.refused, marks)
	}
	r.refuse = ""
	now = now.Add(failedStepHold + time.Minute)
	_ = w.Tick(context.Background())
	if len(marks) != 1 || len(w.late.due) != 0 {
		t.Errorf("still due %v, marks %v", w.late.due, marks)
	}
}

// An hour is closed ten minutes after it ended, with the spans that came
// late for it.
func TestHourIsClosedWithItsLateSpans(t *testing.T) {
	id := uuid.New()
	now := time.Date(2026, 12, 20, 15, 5, 0, 0, time.UTC)
	r, st := &fakeRoller{}, memState{}
	w := worker(r, st, []Scope{{ID: id, Services: []string{"orders"}}}, &now)
	_ = w.Tick(context.Background())
	if got := st[id].Until; !got.Equal(time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)) {
		t.Errorf("at five past three the hours reach %s, want two o'clock", got)
	}
	now = now.Add(6 * time.Minute)
	_ = w.Tick(context.Background())
	if got := st[id].Until; !got.Equal(time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)) {
		t.Errorf("at eleven past three the hours reach %s, want three o'clock", got)
	}
}

func TestLateRanges(t *testing.T) {
	h := func(n int) time.Time { return time.Date(2026, 12, 20, n, 0, 0, 0, time.UTC) }
	set := map[time.Time]bool{h(1): true, h(3): true, h(4): true, h(5): true, h(9): true}
	got := lateRanges(set, time.Hour, 2*time.Hour, h(2), h(9))
	want := [][2]time.Time{{h(3), h(5)}, {h(5), h(6)}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] || len(set) != 3 {
		t.Errorf("ranges %v, left %v", got, set)
	}
}

// For an integration with a start-span gate the late minutes are rolled
// with the hour around them: spans of the slice rolled before a start span
// that came late (a root span, exported when the job ended) are messages
// once it is there.
func TestLateSpansAroundAGate(t *testing.T) {
	id := uuid.New()
	now := time.Date(2026, 12, 20, 15, 30, 0, 0, time.UTC)
	hour := now.Truncate(time.Hour)
	oldest := hour.Add(-MaxHistory).Truncate(24 * time.Hour)
	st := memState{id: {Definition: store.GatedRollupDefinition([]string{"orders"}, nil, []string{"Start"}), Shape: RowShape,
		From: oldest, CompleteFrom: oldest, Until: hour, MinutesFrom: now.Add(-store.MinuteRollupHistory), MinutesUntil: now}}
	r := &fakeRoller{}
	w := worker(r, st, []Scope{{ID: id, Services: []string{"orders"}, StartSpans: []string{"Start"}}}, &now)
	late := hour.Add(-5*time.Hour + 10*time.Minute)
	w.Late = func(context.Context, string, time.Time) ([]store.LateMinute, error) {
		return []store.LateMinute{{Service: "orders", Minute: late, Arrived: now}}, nil
	}
	w.Marks = memMarks{}
	if err := w.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	// 10:10 late: the minutes from 9:10 on, up to the newest rolled (a
	// day after it is later than that), in steps of two hours at most, and
	// the hours from 9 up to the newest closed one.
	from := late.Add(-store.StartSpanAfter)
	want := []roll{
		{from, from.Add(minuteBackfillStep)},
		{from.Add(minuteBackfillStep), from.Add(2 * minuteBackfillStep)},
		{from.Add(2 * minuteBackfillStep), from.Add(3 * minuteBackfillStep)},
		{from.Add(3 * minuteBackfillStep), now},
	}
	if !slices.Equal(r.minutes, want) {
		t.Errorf("minutes rolled again: %v, want %v", r.minutes, want)
	}
	if len(r.rolls) != 1 || r.rolls[0] != (roll{from.Truncate(time.Hour), hour}) {
		t.Errorf("hours rolled again: %v", r.rolls)
	}
}
