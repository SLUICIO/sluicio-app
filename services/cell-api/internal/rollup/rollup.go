// SPDX-License-Identifier: FSL-1.1-Apache-2.0

// Package rollup keeps every integration's traffic per hour in
// ClickHouse's integration_hourly, so the integration list and the
// dashboard can show a day or a week without reading every span in it.
//
// Each tick rolls up the hours that have closed since the last one, and
// rolls the two before them again for spans that arrived late. It also
// works backwards a day at a time until the history reaches the retention,
// at most MaxHistory. An integration whose members, conditions or the
// cell's environment key changed has a new definition: its coverage starts
// over at the current hour and the history is rebuilt the same way, while
// readers read its spans until the rollups cover what they ask for.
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

// backfillDaysPerTick bounds how many integration-days of history one tick
// rebuilds, so a fresh cell or a changed definition fills in over a few
// hours instead of putting a month of reads on the cell at once.
const backfillDaysPerTick = 5

// Scope is one integration as the rollups read it.
type Scope struct {
	ID       uuid.UUID
	Services []string
	Groups   [][]store.LogAttrFilter
}

// State is one integration's row of integration_rollup_state.
type State struct {
	Definition  string
	From, Until time.Time
}

// Roller writes an integration's hourly rows (store.Store.RollUpHours).
type Roller interface {
	RollUpHours(ctx context.Context, org, integrationID, def string, services []string, groups [][]store.LogAttrFilter, from, to time.Time) error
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
	now       func() time.Time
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
		t.Reset(interval)
	}
}

func (w *Worker) clock() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

// Tick rolls up what is due for every integration and publishes the
// coverage to the readers.
func (w *Worker) Tick(ctx context.Context) error {
	scopes, err := w.Scopes(ctx)
	if err != nil {
		return fmt.Errorf("integration scopes: %w", err)
	}
	states, err := w.State.Load(ctx, w.Org)
	if err != nil {
		return err
	}
	now := w.clock().UTC()
	current := now.Truncate(time.Hour)
	history := MaxHistory
	if w.Retention != nil {
		if r := w.Retention(ctx); r > 0 && r < history {
			history = r
		}
	}
	oldest := current.Add(-history).Truncate(24 * time.Hour)
	org := w.Org.String()
	budget := backfillDaysPerTick
	live := make(map[uuid.UUID]State, len(scopes))
	for _, sc := range scopes {
		if len(sc.Services) == 0 {
			continue
		}
		def := store.RollupDefinition(sc.Services, sc.Groups)
		st, ok := states[sc.ID]
		if !ok || st.Definition != def {
			// New, or changed: the old rows are another definition's and
			// are never read again; start over at the current hour.
			st = State{Definition: def, From: current, Until: current}
		}
		// Forward: the hours closed since the last roll, and the late ones.
		if st.Until.Before(current) {
			from := st.Until.Add(-lateHours * time.Hour)
			if from.Before(st.From) {
				from = st.From
			}
			if from.Before(current) {
				if err := w.CH.RollUpHours(ctx, org, sc.ID.String(), def, sc.Services, sc.Groups, from, current); err != nil {
					w.Log.Warn("rollup failed", "integration", sc.ID, "err", err)
					live[sc.ID] = st
					continue
				}
			}
			st.Until = current
		}
		// Backward: a day of history while the budget lasts.
		if st.From.After(oldest) && budget > 0 {
			from := st.From.Add(-24 * time.Hour).Truncate(24 * time.Hour)
			if from.Before(oldest) {
				from = oldest
			}
			if err := w.CH.RollUpHours(ctx, org, sc.ID.String(), def, sc.Services, sc.Groups, from, st.From); err != nil {
				w.Log.Warn("rollup backfill failed", "integration", sc.ID, "err", err)
			} else {
				st.From = from
				budget--
			}
		}
		// The retention moved: hours past it are no longer offered.
		if st.From.Before(oldest) {
			st.From = oldest
		}
		if err := w.State.Save(ctx, sc.ID, st); err != nil {
			return err
		}
		live[sc.ID] = st
	}
	w.publish(live)
	return nil
}

func (w *Worker) publish(states map[uuid.UUID]State) {
	cov := make(map[string]store.RollupCoverage, len(states))
	for id, st := range states {
		if st.Until.After(st.From) {
			cov[id.String()] = store.RollupCoverage{Definition: st.Definition, From: st.From, Until: st.Until}
		}
	}
	store.SetRollupCoverage(cov)
}

// PGState is the StateStore in Postgres (integration_rollup_state).
type PGState struct{ Pool *pgxpool.Pool }

func (p PGState) Load(ctx context.Context, org uuid.UUID) (map[uuid.UUID]State, error) {
	rows, err := p.Pool.Query(ctx, `
		SELECT s.integration_id, s.definition, s.covered_from, s.covered_until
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
		if err := rows.Scan(&id, &st.Definition, &st.From, &st.Until); err != nil {
			return nil, err
		}
		st.From, st.Until = st.From.UTC(), st.Until.UTC()
		out[id] = st
	}
	return out, rows.Err()
}

func (p PGState) Save(ctx context.Context, id uuid.UUID, st State) error {
	_, err := p.Pool.Exec(ctx, `
		INSERT INTO integration_rollup_state (integration_id, definition, covered_from, covered_until, updated_at)
		VALUES ($1, $2, $3, $4, now())
		ON CONFLICT (integration_id) DO UPDATE
		SET definition = EXCLUDED.definition, covered_from = EXCLUDED.covered_from,
		    covered_until = EXCLUDED.covered_until, updated_at = now()`, id, st.Definition, st.From, st.Until)
	if err != nil {
		return fmt.Errorf("save rollup state: %w", err)
	}
	return nil
}
