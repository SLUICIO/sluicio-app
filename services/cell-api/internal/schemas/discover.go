// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package schemas

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// DiscoveryBackfill is how far back the job reads when the setting is new
// or changed, and what the preview shows.
const DiscoveryBackfill = 7 * 24 * time.Hour

const (
	discoveryInterval = 5 * time.Minute
	// discoveryOverlap is how far each pass reads back past the previous
	// one, for spans that land after their timestamp and for services the
	// catalogue had not picked up yet. Reading a span twice changes nothing.
	discoveryOverlap = 10 * time.Minute
	// discoveryStep bounds one read, so a backfill on a busy cell is
	// several reads that each keep their progress.
	discoveryStep = 24 * time.Hour
)

const (
	// flowStep is one read of the flow: the hour the figures are kept by.
	flowStep = time.Hour
	// maxPendingLinks bounds the messages held until what they link to has
	// been read.
	maxPendingLinks = 10000
	// idInterval is how often message ids are compared. It reads what was
	// sent a whole window back, and the answer is only evidence.
	idInterval = time.Hour
)

// ValueReader reads message types from the spans (store.Store).
type ValueReader interface {
	SchemaSpans(ctx context.Context, attrs []store.SchemaAttribute, from, to time.Time, each func([]store.SchemaSpan) error) error
	LinkedSchemaSpans(ctx context.Context, attrs []store.SchemaAttribute, traceIDs []string, from, to time.Time) ([]store.LinkedSchemaSpan, error)
	SchemaIDMatches(ctx context.Context, attrs []store.SchemaAttribute, services []string, from, to time.Time, window time.Duration) ([]store.SchemaIDMatch, error)
	SchemaValues(ctx context.Context, attrs []store.SchemaAttribute, slice *store.IntegrationSlice, from, to time.Time) ([]store.SchemaValue, error)
}

// DiscoveryStore is the job's side of Store.
type DiscoveryStore interface {
	GetDiscovery(ctx context.Context, orgID uuid.UUID) (DiscoveryState, error)
	DiscoveryMarks(ctx context.Context, orgID uuid.UUID) (map[string]time.Time, error)
	KnownValues(ctx context.Context, orgID uuid.UUID, attributes []string) (map[string][]string, error)
	RecordSightings(ctx context.Context, orgID uuid.UUID, st DiscoveryState, rows []store.SchemaValue, until time.Time) ([]string, error)
	RecordSliceSightings(ctx context.Context, orgID, integrationID uuid.UUID, st DiscoveryState, mark string, first bool, rows []store.SchemaValue, until time.Time) error
	RecordFlow(ctx context.Context, orgID uuid.UUID, st DiscoveryState, f *Flow, until time.Time) error
	UnjoinedServices(ctx context.Context, orgID uuid.UUID) ([]string, error)
	RecordIDMatches(ctx context.Context, orgID uuid.UUID, st DiscoveryState, from, until time.Time, matches []store.SchemaIDMatch) error
}

// Slice is an integration that selects part of its members' traffic.
type Slice struct {
	ID       uuid.UUID
	Services []string
	Groups   [][]store.LogAttrFilter
}

// Discoverer turns message types in the telemetry into schemas, for one
// organization. Each pass reads only the spans since the previous one; the
// pages read what it stored.
type Discoverer struct {
	CH    ValueReader
	Store DiscoveryStore
	Org   uuid.UUID
	// Slices lists the integrations with conditions. The others are their
	// member services and need no reading of their own.
	Slices func(ctx context.Context) ([]Slice, error)
	// Busy reports that pages are being read (clickhouse.PagesBusy); a
	// backfill step waits for a gap before it starts. Nil never waits.
	Busy func() bool
	Log  *slog.Logger

	Interval time.Duration

	once sync.Once
	kick chan struct{}
	now  func() time.Time
}

func (d *Discoverer) init() {
	d.once.Do(func() {
		d.kick = make(chan struct{}, 1)
		if d.now == nil {
			d.now = time.Now
		}
	})
}

// Kick runs a pass now rather than at the next interval: the setting was
// just saved and somebody is looking at the result.
func (d *Discoverer) Kick() {
	if d == nil {
		return
	}
	d.init()
	select {
	case d.kick <- struct{}{}:
	default:
	}
}

// Run passes until ctx ends. ctx must carry the organization's ClickHouse
// table filter.
func (d *Discoverer) Run(ctx context.Context) {
	d.init()
	interval := d.Interval
	if interval <= 0 {
		interval = discoveryInterval
	}
	t := time.NewTimer(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-d.kick:
		}
		if err := d.Pass(ctx); errors.Is(err, ErrDiscoveryChanged) {
			d.Kick()
		} else if err != nil && ctx.Err() == nil {
			d.Log.Warn("schema discovery failed; it carries on from here at the next pass", "err", err)
		}
		t.Reset(interval)
	}
}

// Pass reads what arrived since the previous pass.
func (d *Discoverer) Pass(ctx context.Context) error {
	d.init()
	st, err := d.Store.GetDiscovery(ctx, d.Org)
	if err != nil || !st.Config.Enabled() {
		return err
	}
	marks, err := d.Store.DiscoveryMarks(ctx, d.Org)
	if err != nil {
		return err
	}
	now := d.now().UTC()
	err = d.read(ctx, st, nil, marks[discoveryMark], now, func(rows []store.SchemaValue, _ bool, until time.Time) error {
		created, err := d.Store.RecordSightings(ctx, d.Org, st, rows, until)
		if len(created) > 0 {
			d.Log.Info("schemas discovered", "count", len(created))
		}
		return err
	})
	if err != nil {
		return err
	}
	// After the catalogue: both point at its sightings. A read that fails
	// must not keep the others from being done.
	var failed error
	for _, read := range []func() error{
		func() error { return d.readFlow(ctx, st, marks[flowMark], now) },
		func() error { return d.matchIDs(ctx, st, marks[idMark], now) },
	} {
		if err := read(); errors.Is(err, ErrDiscoveryChanged) || ctx.Err() != nil {
			return err
		} else if err != nil {
			failed = errors.Join(failed, err)
		}
	}
	if d.Slices == nil {
		return failed
	}
	// After the catalogue, and up to the same moment: an integration's
	// sightings are a selection of the service's.
	slices, err := d.Slices(ctx)
	if err != nil {
		return errors.Join(failed, err)
	}
	for i := range slices {
		sl := store.IntegrationSlice{Key: slices[i].ID.String(), Services: slices[i].Services, Groups: slices[i].Groups}
		mark := SliceMark(slices[i].ID, store.RollupDefinition(sl.Services, sl.Groups))
		err := d.read(ctx, st, &sl, marks[mark], now, func(rows []store.SchemaValue, first bool, until time.Time) error {
			return d.Store.RecordSliceSightings(ctx, d.Org, slices[i].ID, st, mark, first, rows, until)
		})
		if errors.Is(err, ErrDiscoveryChanged) || ctx.Err() != nil {
			return err
		}
		if err != nil {
			// One integration's conditions must not keep the rest from
			// being read.
			failed = errors.Join(failed, err)
		}
	}
	return failed
}

// readFlow reads which schema led to which, an hour at a time. Each hour is
// read whole and replaces what was stored for it, so the counts stay right
// however often the job reads back.
func (d *Discoverer) readFlow(ctx context.Context, st DiscoveryState, mark, now time.Time) error {
	from := mark.Add(-discoveryOverlap)
	if oldest := now.Add(-DiscoveryBackfill); from.Before(oldest) {
		from = oldest
	}
	for from = from.Truncate(flowStep); from.Before(now); from = from.Add(flowStep) {
		to := from.Add(flowStep)
		d.waitForPages(ctx)
		known, err := d.stoppedValues(ctx)
		if err != nil {
			return err
		}
		attrs := st.Config.readAttributes(known)
		flow := NewFlow(from, to, st.Config.NameFor)
		follow := func() error {
			traces := flow.LinkedTraces()
			if len(traces) == 0 {
				return nil
			}
			spans, err := d.CH.LinkedSchemaSpans(ctx, attrs, traces, from.Add(-st.Config.Window()), to)
			if err != nil {
				return err
			}
			flow.ResolveLinks(spans)
			return nil
		}
		err = d.CH.SchemaSpans(ctx, attrs, from, to, func(trace []store.SchemaSpan) error {
			flow.AddTrace(trace)
			if len(flow.pending) >= maxPendingLinks {
				return follow()
			}
			return nil
		})
		if err == nil {
			err = follow()
		}
		if err != nil {
			return err
		}
		if to.After(now) {
			to = now
		}
		if err := d.Store.RecordFlow(ctx, d.Org, st, flow, to); err != nil {
			return err
		}
	}
	return nil
}

// matchIDs looks for message ids on both sides of the services no trace
// joins.
func (d *Discoverer) matchIDs(ctx context.Context, st DiscoveryState, mark, now time.Time) error {
	if now.Sub(mark) < idInterval {
		return nil
	}
	services, err := d.Store.UnjoinedServices(ctx, d.Org)
	if err != nil {
		return err
	}
	from := mark.Add(-discoveryOverlap)
	if oldest := now.Add(-DiscoveryBackfill); from.Before(oldest) {
		from = oldest
	}
	for from = from.Truncate(time.Hour); from.Before(now); {
		to := from.Add(discoveryStep)
		if to.After(now) {
			to = now
		}
		var matches []store.SchemaIDMatch
		if len(services) > 0 {
			d.waitForPages(ctx)
			known, err := d.stoppedValues(ctx)
			if err != nil {
				return err
			}
			if matches, err = d.CH.SchemaIDMatches(ctx, st.Config.readAttributes(known), services, from, to, st.Config.Window()); err != nil {
				return err
			}
		}
		if err := d.Store.RecordIDMatches(ctx, d.Org, st, from, to, matches); err != nil {
			return err
		}
		from = to
	}
	return nil
}

// read walks from the mark to now in steps and hands each step's rows to
// record. first is true for the first step of a read without a mark.
func (d *Discoverer) read(ctx context.Context, st DiscoveryState, sl *store.IntegrationSlice, mark, now time.Time, record func(rows []store.SchemaValue, first bool, until time.Time) error) error {
	from, first := mark.Add(-discoveryOverlap), mark.IsZero()
	if oldest := now.Add(-DiscoveryBackfill); from.Before(oldest) {
		from = oldest
	}
	for from.Before(now) {
		to := from.Add(discoveryStep)
		if to.After(now) {
			to = now
		}
		d.waitForPages(ctx)
		// Asked before every step: the previous one may have been the one
		// that reached the limit.
		known, err := d.stoppedValues(ctx)
		if err != nil {
			return err
		}
		rows, err := d.CH.SchemaValues(ctx, st.Config.readAttributes(known), sl, from, to)
		if err != nil {
			return err
		}
		if err := record(rows, first, to); err != nil {
			return err
		}
		from, first = to, false
	}
	return nil
}

// stoppedValues is what is still followed of the attributes at their limit.
func (d *Discoverer) stoppedValues(ctx context.Context) (map[string][]string, error) {
	st, err := d.Store.GetDiscovery(ctx, d.Org)
	if err != nil || len(st.Stopped) == 0 {
		return nil, err
	}
	keys := make([]string, 0, len(st.Stopped))
	for k := range st.Stopped {
		keys = append(keys, k)
	}
	return d.Store.KnownValues(ctx, d.Org, keys)
}

// waitForPages holds a read back while pages are being read, at most a few
// seconds: the pass is never urgent, and never starved.
func (d *Discoverer) waitForPages(ctx context.Context) {
	if d.Busy == nil {
		return
	}
	for i := 0; i < 20 && d.Busy(); i++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}
