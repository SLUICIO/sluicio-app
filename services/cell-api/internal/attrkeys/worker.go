// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package attrkeys

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// Horizon is how far back the keys are kept, and read when there is no
// mark yet. The editors ask for thirty days, so a monthly flow's keys are
// offered between its runs; a longer period offers what this one holds.
const Horizon = 31 * 24 * time.Hour

// StaleAfter is how old a mark may be before a page stops trusting the
// rows and reads the spans itself: the job has stopped, or is still
// filling a new integration's history.
const StaleAfter = 30 * time.Minute

const (
	interval = 5 * time.Minute
	// overlap is how far each pass reads back past the previous one, for
	// spans that land a little after their timestamp. They are seen, not
	// counted again (store.AttributeKeyRead.CountFrom).
	overlap = 10 * time.Minute
	// settle is how far behind now a pass counts: spans younger than that
	// may still be on their way, and what is counted is never counted
	// again. They are seen by the next pass's overlap.
	settle = 2 * time.Minute
	// step bounds one read, so filling a month on a busy cell is several
	// reads that each keep their progress.
	step = 24 * time.Hour
	// maxLateHours bounds the hours one pass reads again for spans that
	// arrived late, newest first.
	maxLateHours = 48
	// lateOverlap reads the late-spans record a little back past the mark,
	// for inserts that became visible out of order. Re-reading is harmless.
	lateOverlap = time.Minute
)

// Reader reads the spans (store.Store).
type Reader interface {
	AttributeKeyDays(ctx context.Context, rd store.AttributeKeyRead) ([]store.AttributeKeyDay, error)
	LateMinutes(ctx context.Context, org string, since time.Time) ([]store.LateMinute, error)
}

// Recorder is the job's side of Store.
type Recorder interface {
	Marks(ctx context.Context, orgID uuid.UUID) (map[string]time.Time, error)
	SaveMark(ctx context.Context, orgID uuid.UUID, mark string, at time.Time) error
	Record(ctx context.Context, orgID, integrationID uuid.UUID, mark string, first bool, rows []store.AttributeKeyDay, until time.Time) error
	Prune(ctx context.Context, orgID uuid.UUID, before time.Time, keep []string) error
}

// Slice is an integration that selects part of its members' traffic.
type Slice struct {
	ID       uuid.UUID
	Services []string
	Groups   [][]store.LogAttrFilter
}

// Worker keeps the attribute keys of one organization.
type Worker struct {
	CH    Reader
	Store Recorder
	Org   uuid.UUID
	// Slices lists the integrations with conditions. The others are their
	// member services and read the services' rows.
	Slices func(ctx context.Context) ([]Slice, error)
	// Busy reports that pages are being read (clickhouse.PagesBusy); a read
	// waits for a gap before it starts. Nil never waits.
	Busy func() bool
	Log  *slog.Logger

	Interval time.Duration

	once sync.Once
	now  func() time.Time
}

func (w *Worker) init() {
	w.once.Do(func() {
		if w.now == nil {
			w.now = time.Now
		}
	})
}

// Run passes until ctx ends. ctx must carry the organization's ClickHouse
// table filter.
func (w *Worker) Run(ctx context.Context) {
	w.init()
	every := w.Interval
	if every <= 0 {
		every = interval
	}
	t := time.NewTimer(45 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := w.Pass(ctx); err != nil && ctx.Err() == nil {
			w.Log.Warn("attribute keys not read; carried on from here at the next pass", "err", err)
		}
		t.Reset(every)
	}
}

// Pass reads what arrived since the previous pass.
func (w *Worker) Pass(ctx context.Context) error {
	w.init()
	marks, err := w.Store.Marks(ctx, w.Org)
	if err != nil {
		return err
	}
	now := w.now().UTC()
	var failed error
	if err := w.read(ctx, nil, uuid.Nil, ServicesMark(), marks, now); err != nil {
		if ctx.Err() != nil {
			return err
		}
		failed = err
	}
	var slices []Slice
	if w.Slices != nil {
		if slices, err = w.Slices(ctx); err != nil {
			return errors.Join(failed, err)
		}
	}
	keep := make([]string, 0, len(slices))
	for _, sl := range slices {
		mark := SliceMark(sl.ID, sl.Services, sl.Groups)
		keep = append(keep, mark)
		is := &store.IntegrationSlice{Key: sl.ID.String(), Services: sl.Services, Groups: sl.Groups}
		if err := w.read(ctx, is, sl.ID, mark, marks, now); err != nil {
			if ctx.Err() != nil {
				return err
			}
			// One integration's conditions must not keep the rest from
			// being read.
			failed = errors.Join(failed, err)
		}
	}
	if err := w.readLate(ctx, marks[lateMark], now, slices); err != nil {
		failed = errors.Join(failed, err)
	}
	// Only once the slices were listed: keep names every one still read.
	if err := w.Store.Prune(ctx, w.Org, now.Add(-Horizon-24*time.Hour), keep); err != nil {
		failed = errors.Join(failed, err)
	}
	return failed
}

// read walks from the mark to now in steps, counting each span once.
//
// The mark is how far the spans were counted. A pass reads from overlap
// before it, so a span that landed late by less than that still has its
// key seen, and counts up to settle before now.
func (w *Worker) read(ctx context.Context, sl *store.IntegrationSlice, id uuid.UUID, mark string, marks map[string]time.Time, now time.Time) error {
	counted := marks[mark]
	first := counted.IsZero()
	from := counted.Add(-overlap)
	if oldest := now.Add(-Horizon); first || counted.Before(oldest) {
		counted, from = oldest, oldest
	}
	settled := now.Add(-settle)
	for from.Before(now) {
		to := from.Add(step)
		if to.After(now) {
			to = now
		}
		countTo := to
		if countTo.After(settled) {
			countTo = settled
		}
		if countTo.Before(counted) {
			countTo = counted
		}
		w.waitForPages(ctx)
		rows, err := w.CH.AttributeKeyDays(ctx, store.AttributeKeyRead{Slice: sl, From: from, To: to, CountFrom: counted, CountTo: countTo})
		if err != nil {
			return err
		}
		if err := w.Store.Record(ctx, w.Org, id, mark, first, rows, countTo); err != nil {
			return err
		}
		from, counted, first = to, countTo, false
	}
	return nil
}

// readLate reads again the hours that spans reached late, more than the
// overlap behind their timestamp: a long job's root span exported when it
// ends, a collector replaying its buffer after an outage. Without it the
// keys only such spans carry would never be offered.
//
// Their keys are seen, not counted: the hour's other spans were counted
// when they arrived, and telling the two apart would need every span read
// again. The counts rank the keys, and late spans are few.
func (w *Worker) readLate(ctx context.Context, mark, now time.Time, slices []Slice) error {
	if mark.IsZero() {
		// The first reads go back the whole horizon; lateness counts from
		// here.
		return w.Store.SaveMark(ctx, w.Org, lateMark, now)
	}
	late, err := w.CH.LateMinutes(ctx, w.Org.String(), mark.Add(-lateOverlap))
	if err != nil {
		return err
	}
	newest := mark
	oldest := now.Add(-Horizon)
	byService := map[string]map[time.Time]bool{}
	for _, m := range late {
		if m.Arrived.After(newest) {
			newest = m.Arrived
		}
		if m.Minute.Before(oldest) {
			continue
		}
		if byService[m.Service] == nil {
			byService[m.Service] = map[time.Time]bool{}
		}
		byService[m.Service][m.Minute.UTC().Truncate(time.Hour)] = true
	}
	if len(byService) > 0 {
		services := make([]string, 0, len(byService))
		all := map[time.Time]bool{}
		for svc, hours := range byService {
			services = append(services, svc)
			for h := range hours {
				all[h] = true
			}
		}
		sort.Strings(services)
		if err := w.reread(ctx, nil, uuid.Nil, services, all); err != nil {
			return err
		}
		for _, sl := range slices {
			hours := map[time.Time]bool{}
			for _, svc := range sl.Services {
				for h := range byService[svc] {
					hours[h] = true
				}
			}
			if len(hours) == 0 {
				continue
			}
			is := &store.IntegrationSlice{Key: sl.ID.String(), Services: sl.Services, Groups: sl.Groups}
			if err := w.reread(ctx, is, sl.ID, nil, hours); err != nil {
				return err
			}
		}
	}
	if newest.After(mark) {
		return w.Store.SaveMark(ctx, w.Org, lateMark, newest)
	}
	return nil
}

// reread reads some hours again for presence only.
func (w *Worker) reread(ctx context.Context, sl *store.IntegrationSlice, id uuid.UUID, services []string, set map[time.Time]bool) error {
	hours := make([]time.Time, 0, len(set))
	for h := range set {
		hours = append(hours, h)
	}
	sort.Slice(hours, func(i, j int) bool { return hours[i].After(hours[j]) })
	if len(hours) > maxLateHours {
		w.Log.Warn("late spans in more hours than one pass reads again; the oldest are left", "hours", len(hours), "read", maxLateHours)
		hours = hours[:maxLateHours]
	}
	from, to := hours[len(hours)-1], hours[0].Add(time.Hour)
	w.waitForPages(ctx)
	rows, err := w.CH.AttributeKeyDays(ctx, store.AttributeKeyRead{Slice: sl, Services: services, Hours: hours, From: from, To: to, CountFrom: from, CountTo: from})
	if err != nil {
		return err
	}
	return w.Store.Record(ctx, w.Org, id, "", false, rows, to)
}

// waitForPages holds a read back while pages are being read, at most a few
// seconds: the pass is never urgent, and never starved.
func (w *Worker) waitForPages(ctx context.Context) {
	if w.Busy == nil {
		return
	}
	for i := 0; i < 20 && w.Busy(); i++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}
