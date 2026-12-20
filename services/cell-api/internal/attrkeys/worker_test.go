// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package attrkeys

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

type fakeCH struct {
	reads []store.AttributeKeyRead
	late  []store.LateMinute
	since []time.Time
}

func (f *fakeCH) AttributeKeyDays(_ context.Context, rd store.AttributeKeyRead) ([]store.AttributeKeyDay, error) {
	f.reads = append(f.reads, rd)
	return []store.AttributeKeyDay{{ServiceName: "svc", Key: "k", Source: "span", Day: rd.From.Truncate(24 * time.Hour), LastSeen: rd.From}}, nil
}

func (f *fakeCH) LateMinutes(_ context.Context, _ string, since time.Time) ([]store.LateMinute, error) {
	f.since = append(f.since, since)
	return f.late, nil
}

type recorded struct {
	integration uuid.UUID
	mark        string
	first       bool
	until       time.Time
}

type fakeStore struct {
	marks    map[string]time.Time
	recorded []recorded
	kept     []string
}

func (f *fakeStore) Marks(context.Context, uuid.UUID) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	for k, v := range f.marks {
		out[k] = v
	}
	return out, nil
}

func (f *fakeStore) SaveMark(_ context.Context, _ uuid.UUID, mark string, at time.Time) error {
	f.marks[mark] = at
	return nil
}

func (f *fakeStore) Record(_ context.Context, _ uuid.UUID, integrationID uuid.UUID, mark string, first bool, _ []store.AttributeKeyDay, until time.Time) error {
	f.recorded = append(f.recorded, recorded{integrationID, mark, first, until})
	if mark != "" {
		f.marks[mark] = until
	}
	return nil
}

func (f *fakeStore) Prune(_ context.Context, _ uuid.UUID, _ time.Time, keep []string) error {
	f.kept = keep
	return nil
}

func newWorker(now time.Time, slices ...Slice) (*Worker, *fakeCH, *fakeStore) {
	ch, st := &fakeCH{}, &fakeStore{marks: map[string]time.Time{}}
	w := &Worker{
		CH: ch, Store: st, Org: uuid.New(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Slices: func(context.Context) ([]Slice, error) { return slices, nil },
		now:    func() time.Time { return now },
	}
	return w, ch, st
}

// The first pass fills the whole horizon a day at a time, each day's spans
// counted once, and the mark lands a little behind now: what may still be
// on its way is counted by the next pass, not lost.
func TestFirstPassFillsTheHorizonOnce(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	w, ch, st := newWorker(now)
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(ch.reads) != 31 {
		t.Fatalf("%d reads, want 31 (a day each over %s)", len(ch.reads), Horizon)
	}
	if got := ch.reads[0].From; !got.Equal(now.Add(-Horizon)) {
		t.Errorf("first read from %s, want the horizon %s", got, now.Add(-Horizon))
	}
	for i, rd := range ch.reads {
		if !rd.CountFrom.Equal(rd.From) {
			t.Errorf("read %d counts from %s but reads from %s: spans counted twice or never", i, rd.CountFrom, rd.From)
		}
		if i > 0 && !rd.From.Equal(ch.reads[i-1].To) {
			t.Errorf("read %d starts at %s, the previous ended at %s", i, rd.From, ch.reads[i-1].To)
		}
	}
	last := ch.reads[len(ch.reads)-1]
	if !last.To.Equal(now) || !last.CountTo.Equal(now.Add(-settle)) {
		t.Errorf("last read [%s, %s) counted to %s, want to now and counted to now-%s", last.From, last.To, last.CountTo, settle)
	}
	for i, r := range st.recorded {
		if r.first != (i == 0) {
			t.Errorf("record %d first=%v: only the first step of a new mark drops what an earlier one stored", i, r.first)
		}
	}
	if got := st.marks[ServicesMark()]; !got.Equal(now.Add(-settle)) {
		t.Errorf("mark %s, want %s", got, now.Add(-settle))
	}
	// Lateness is followed from here; nothing before it was missed.
	if got := st.marks[lateMark]; !got.Equal(now) {
		t.Errorf("late mark %s, want %s", got, now)
	}
}

// The next pass reads back over the overlap so a span that landed late
// still has its keys seen, but counts only from where the last one stopped.
func TestNextPassSeesTheOverlapAndCountsOnce(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	w, ch, st := newWorker(now)
	mark := now.Add(-7 * time.Minute)
	st.marks[ServicesMark()] = mark
	st.marks[lateMark] = mark
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(ch.reads) != 1 {
		t.Fatalf("%d reads, want 1", len(ch.reads))
	}
	rd := ch.reads[0]
	if !rd.From.Equal(mark.Add(-overlap)) || !rd.To.Equal(now) {
		t.Errorf("read [%s, %s), want [%s, %s)", rd.From, rd.To, mark.Add(-overlap), now)
	}
	if !rd.CountFrom.Equal(mark) || !rd.CountTo.Equal(now.Add(-settle)) {
		t.Errorf("counted [%s, %s), want [%s, %s)", rd.CountFrom, rd.CountTo, mark, now.Add(-settle))
	}
	if st.recorded[0].first {
		t.Error("an incremental read dropped what was stored")
	}
}

// An integration with conditions is read from its own spans under a mark
// named after its definition: a new member or condition is a new mark, and
// the first read under it replaces what the old definition stored.
func TestSliceReadUnderItsDefinition(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	id := uuid.New()
	groups := [][]store.LogAttrFilter{{{Key: "flow", Op: store.AttrOpEq, Value: "orders"}}}
	sl := Slice{ID: id, Services: []string{"node-red"}, Groups: groups}
	w, ch, st := newWorker(now, sl)
	st.marks[ServicesMark()] = now.Add(-3 * time.Minute)
	st.marks[lateMark] = now
	old := SliceMark(id, []string{"node-red"}, nil)
	st.marks[old] = now.Add(-3 * time.Minute)
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	mark := SliceMark(id, sl.Services, groups)
	var sliceReads int
	for _, rd := range ch.reads {
		if rd.Slice != nil {
			sliceReads++
			if rd.Slice.Key != id.String() || !slices.Equal(rd.Slice.Services, sl.Services) {
				t.Errorf("slice read %+v, want the integration's", rd.Slice)
			}
		}
	}
	if sliceReads != 31 {
		t.Errorf("%d slice reads, want the horizon filled under the new definition", sliceReads)
	}
	firsts := 0
	for _, r := range st.recorded {
		if r.integration == id && r.first {
			firsts++
			if r.mark != mark {
				t.Errorf("first record under %q, want %q", r.mark, mark)
			}
		}
	}
	if firsts != 1 {
		t.Errorf("%d first records for the integration, want 1", firsts)
	}
	if !slices.Equal(st.kept, []string{mark}) {
		t.Errorf("prune keeps %v, want only the current definition %q", st.kept, mark)
	}
}

// Spans that arrive later than the overlap are read again for the hours
// they landed in, for the services that sent them and the integrations
// those services are in, and counted nowhere: the hour's other spans were
// counted when they came.
func TestLateSpansAreSeenNotCounted(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	in := Slice{ID: uuid.New(), Services: []string{"airflow"}, Groups: [][]store.LogAttrFilter{{{Key: "dag", Op: store.AttrOpEq, Value: "nightly"}}}}
	out := Slice{ID: uuid.New(), Services: []string{"other"}, Groups: [][]store.LogAttrFilter{{{Key: "x", Op: store.AttrOpEq, Value: "y"}}}}
	w, ch, st := newWorker(now, in, out)
	recent := now.Add(-3 * time.Minute)
	st.marks[ServicesMark()] = recent
	st.marks[SliceMark(in.ID, in.Services, in.Groups)] = recent
	st.marks[SliceMark(out.ID, out.Services, out.Groups)] = recent
	lateMarkAt := now.Add(-4 * time.Minute)
	st.marks[lateMark] = lateMarkAt
	arrived := now.Add(-time.Minute)
	ch.late = []store.LateMinute{
		{Service: "airflow", Minute: time.Date(2026, 12, 21, 9, 17, 0, 0, time.UTC), Arrived: arrived},
		{Service: "airflow", Minute: time.Date(2026, 12, 21, 9, 48, 0, 0, time.UTC), Arrived: arrived},
		{Service: "airflow", Minute: time.Date(2026, 12, 20, 23, 5, 0, 0, time.UTC), Arrived: arrived},
		// Past the horizon: nothing is kept for it.
		{Service: "airflow", Minute: now.Add(-Horizon - time.Hour), Arrived: arrived},
	}
	if err := w.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(ch.since) != 1 || !ch.since[0].Equal(lateMarkAt.Add(-lateOverlap)) {
		t.Errorf("late spans read since %v, want %s", ch.since, lateMarkAt.Add(-lateOverlap))
	}
	var rereads []store.AttributeKeyRead
	for _, rd := range ch.reads {
		if len(rd.Hours) > 0 {
			rereads = append(rereads, rd)
		}
	}
	if len(rereads) != 2 {
		t.Fatalf("%d re-reads, want the services' and the one integration with airflow in it: %+v", len(rereads), rereads)
	}
	wantHours := []time.Time{time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 20, 23, 0, 0, 0, time.UTC)}
	for _, rd := range rereads {
		if !slices.EqualFunc(rd.Hours, wantHours, time.Time.Equal) {
			t.Errorf("re-read hours %v, want %v", rd.Hours, wantHours)
		}
		if rd.CountTo.After(rd.CountFrom) {
			t.Errorf("a re-read counted [%s, %s): late spans would be counted with their hour's others again", rd.CountFrom, rd.CountTo)
		}
		if !rd.From.Equal(wantHours[1]) || !rd.To.Equal(wantHours[0].Add(time.Hour)) {
			t.Errorf("re-read [%s, %s), want the hours' span", rd.From, rd.To)
		}
	}
	if rereads[0].Slice != nil || !slices.Equal(rereads[0].Services, []string{"airflow"}) {
		t.Errorf("services re-read %+v, want airflow alone", rereads[0])
	}
	if rereads[1].Slice == nil || rereads[1].Slice.Key != in.ID.String() {
		t.Errorf("slice re-read %+v, want the integration with airflow", rereads[1].Slice)
	}
	for _, r := range st.recorded {
		if r.mark == "" && r.first {
			t.Error("a re-read dropped what was stored")
		}
	}
	if got := st.marks[lateMark]; !got.Equal(arrived) {
		t.Errorf("late mark %s, want the newest arrival %s", got, arrived)
	}
}

// The job and the pages list an integration's matchers through queries
// that order the conditions of a group differently; both must name the
// same mark.
func TestSliceMarkIgnoresConditionOrder(t *testing.T) {
	id := uuid.New()
	a := store.LogAttrFilter{Key: "flow", Op: store.AttrOpEq, Value: "orders"}
	b := store.LogAttrFilter{Key: "service.name", Op: store.AttrOpEq, Value: "node-red"}
	c := store.LogAttrFilter{Key: "flow", Op: store.AttrOpEq, Value: "invoices"}
	one := SliceMark(id, []string{"node-red"}, [][]store.LogAttrFilter{{a, b}, {c}})
	two := SliceMark(id, []string{"node-red"}, [][]store.LogAttrFilter{{b, a}, {c}})
	if one != two {
		t.Errorf("the same conditions in another order name another mark: %q, %q", one, two)
	}
	if other := SliceMark(id, []string{"node-red"}, [][]store.LogAttrFilter{{a, b}}); other == one {
		t.Error("a removed condition kept the mark: the old keys would be trusted")
	}
	if id2, ok := sliceID(one); !ok || id2 != id {
		t.Errorf("sliceID(%q) = %s, %v", one, id2, ok)
	}
}
