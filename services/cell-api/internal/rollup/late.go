// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package rollup

import (
	"context"
	"sort"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// Watermarks keeps how far the late spans were read
// (catalog.Store: background_watermarks), so those that came while cell-api
// was down are counted when it is back.
type Watermarks interface {
	LoadWatermarks(ctx context.Context, org uuid.UUID) (map[string]time.Time, error)
	SaveWatermark(ctx context.Context, org uuid.UUID, pass string, at time.Time) error
}

// markLate is the watermark of the late spans: when the newest one counted
// arrived, by ClickHouse's clock.
const markLate = "rollup_late"

// lateOverlap is read again before the mark: an insert is stamped when it
// starts and seen when it is done.
const lateOverlap = time.Minute

// lateKept is how far back the record of late spans is relied on; the
// table keeps seven days.
const lateKept = 6 * 24 * time.Hour

// lateQueue is what late spans left to roll again, per integration.
type lateQueue struct {
	loaded bool
	// mark: when the newest late span read arrived. saved: the same, as
	// last stored; it follows once nothing is due.
	mark, saved time.Time
	// seen holds the minutes of the last read, whose overlap returns them.
	seen map[lateKey]time.Time
	due  map[uuid.UUID]*lateDue
}

type lateKey struct {
	service string
	minute  time.Time
}

type lateDue struct{ hours, minutes map[time.Time]bool }

// around queues, for an integration with a start-span gate, the minutes
// and hours a start span at minute makes messages of (store.StartSpanGates:
// from an hour before it to a day after). Its rows count a span of the
// slice as a message when a start span lies that close, so those rolled
// before a late start span came (a job's root span, exported when the job
// ends, hours after its children) are rolled again to count it.
//
// The record of late spans does not say which spans came late, so a late
// span of any name queues them. What it costs is bounded by how late the
// span came and not by the day: units after the newest one rolled are
// dropped (lateRanges) and counted by the forward rolls, so a span ten
// minutes late rolls about seventy minutes and two hours again, and one a
// day late at most a day of hours (one backfill step) and the minutes of
// the last day (twelve). Once per late minute and service, within half the
// tick's budget like every late roll.
func (d *lateDue) around(minute time.Time) {
	from, to := store.StartSpanGates(minute)
	to = to.Add(time.Minute)
	for t := from; t.Before(to); t = t.Add(time.Minute) {
		d.minutes[t] = true
	}
	for t := from.Truncate(time.Hour); t.Before(to); t = t.Add(time.Hour) {
		d.hours[t] = true
	}
}

// readLate queues the hours and minutes that spans reached late since the
// last read, for every integration with the service among its members.
func (w *Worker) readLate(ctx context.Context, org string, work []*pending) {
	if w.Late == nil {
		return
	}
	q := &w.late
	if !q.loaded {
		if w.Marks != nil {
			m, err := w.Marks.LoadWatermarks(ctx, w.Org)
			if err != nil {
				w.Log.Warn("late spans not read; tried again next tick", "err", err)
				return
			}
			q.mark = m[markLate]
			q.saved = q.mark
		}
		q.loaded = true
	}
	var since time.Time
	if !q.mark.IsZero() {
		since = q.mark.Add(-lateOverlap)
	} else {
		since = w.clock().Add(-lateKept)
	}
	rows, err := w.Late(ctx, org, since)
	if err != nil {
		w.Log.Warn("late spans not read; tried again next tick", "err", err)
		return
	}
	members := map[string][]*pending{}
	for _, p := range work {
		for _, s := range p.sc.Services {
			members[s] = append(members[s], p)
		}
	}
	seen := make(map[lateKey]time.Time, len(rows))
	for _, r := range rows {
		k := lateKey{r.Service, r.Minute}
		seen[k] = r.Arrived
		if r.Arrived.After(q.mark) {
			q.mark = r.Arrived
		}
		if !r.Arrived.After(q.seen[k]) {
			continue
		}
		for _, p := range members[r.Service] {
			if q.due == nil {
				q.due = map[uuid.UUID]*lateDue{}
			}
			d := q.due[p.sc.ID]
			if d == nil {
				d = &lateDue{hours: map[time.Time]bool{}, minutes: map[time.Time]bool{}}
				q.due[p.sc.ID] = d
			}
			d.hours[r.Minute.Truncate(time.Hour)] = true
			d.minutes[r.Minute] = true
			if len(p.sc.StartSpans) > 0 {
				d.around(r.Minute)
			}
		}
	}
	q.seen = seen
}

// rollLate rolls what readLate queued again, where the rollups already
// cover it (the rest is rolled when they reach it), for at most half the
// tick's budget so the history goes on being built. What is left, or
// failed, stays queued; behind reports that the budget ran out first.
func (w *Worker) rollLate(ctx context.Context, org string, work []*pending, started time.Time) (behind bool) {
	if len(w.late.due) == 0 {
		return false
	}
	budget := w.Budget
	if budget <= 0 {
		budget = BackfillBudget
	}
	known := make(map[uuid.UUID]bool, len(work))
	for _, p := range work {
		known[p.sc.ID] = true
		d := w.late.due[p.sc.ID]
		if d == nil || p.failed || started.Before(w.held[p.sc.ID]) {
			continue
		}
		type step struct {
			set      map[time.Time]bool
			unit     time.Duration
			max      time.Duration
			from, to time.Time
			roll     func(context.Context, string, string, string, []string, [][]store.LogAttrFilter, []string, time.Time, time.Time) error
		}
		rolled := false
		for _, s := range []step{
			{d.minutes, time.Minute, minuteBackfillStep, p.st.MinutesFrom, p.st.MinutesUntil, w.CH.RollUpMinutes},
			{d.hours, time.Hour, 24 * time.Hour, p.st.From, p.st.Until, w.CH.RollUpHours},
		} {
			for _, r := range lateRanges(s.set, s.unit, s.max, s.from, s.to) {
				if !w.waitForGap(ctx, started, budget/2) {
					if rolled {
						store.NoteRecounted(p.sc.Services)
					}
					return true
				}
				if err := s.roll(ctx, org, p.sc.ID.String(), p.def, p.sc.Services, p.sc.Groups, p.sc.StartSpans, r[0], r[1]); err != nil {
					w.Log.Warn("late spans not counted yet", "integration", p.sc.ID, "from", r[0], "to", r[1], "err", err)
					w.held = hold(w.held, p.sc.ID, started)
					break
				}
				for t := r[0]; t.Before(r[1]); t = t.Add(s.unit) {
					delete(s.set, t)
				}
				rolled = true
			}
		}
		// The cards show it now, not when their shared answers expire,
		// also where the rollups do not reach and the spans are read.
		store.NoteRecounted(p.sc.Services)
		if len(d.hours) == 0 && len(d.minutes) == 0 {
			delete(w.late.due, p.sc.ID)
		}
	}
	for id := range w.late.due {
		if !known[id] {
			delete(w.late.due, id)
		}
	}
	return false
}

// lateRanges drops from set what lies outside [from, to) and returns the
// rest as ranges of adjacent units, at most max long.
func lateRanges(set map[time.Time]bool, unit, max time.Duration, from, to time.Time) [][2]time.Time {
	at := make([]time.Time, 0, len(set))
	for t := range set {
		if t.Before(from) || !t.Before(to) {
			delete(set, t)
			continue
		}
		at = append(at, t)
	}
	sort.Slice(at, func(i, j int) bool { return at[i].Before(at[j]) })
	var out [][2]time.Time
	for _, t := range at {
		if n := len(out); n > 0 && out[n-1][1].Equal(t) && t.Sub(out[n-1][0]) < max {
			out[n-1][1] = t.Add(unit)
			continue
		}
		out = append(out, [2]time.Time{t, t.Add(unit)})
	}
	return out
}

// saveLateMark stores how far the late spans were counted, once none are
// due: a restart before that reads them again.
func (w *Worker) saveLateMark(ctx context.Context) {
	q := &w.late
	if w.Marks == nil || len(q.due) > 0 || !q.mark.After(q.saved) {
		return
	}
	if err := w.Marks.SaveWatermark(ctx, w.Org, markLate, q.mark); err != nil {
		w.Log.Warn("late span mark not saved; read again after a restart", "err", err)
		return
	}
	q.saved = q.mark
}
