// SPDX-License-Identifier: FSL-1.1-Apache-2.0

// Package errordays keeps the open-error stats of finished days in
// Postgres (open_error_days), so the Errors page's and the error notifier's
// thirty-day history outlives a restart of cell-api (store.ErrorDayStore).
package errordays

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// keepDays is how long a stored day is kept: twice the longest lookback
// that reads them, so a day is never read twice while it is asked for.
const keepDays = 62

// PG is the store.ErrorDayStore in Postgres.
type PG struct{ Pool *pgxpool.Pool }

// LoadErrorDays returns the days in [from, to) that were read for key, with
// their stats.
func (p PG) LoadErrorDays(ctx context.Context, key string, from, to time.Time) (map[time.Time][]store.ServiceErrorStat, error) {
	out := map[time.Time][]store.ServiceErrorStat{}
	rows, err := p.Pool.Query(ctx, `
		SELECT day FROM open_error_days_read
		WHERE filter_key = $1 AND day >= $2 AND day < $3`, key, from, to)
	if err != nil {
		return nil, fmt.Errorf("load open-error days: %w", err)
	}
	for rows.Next() {
		var d time.Time
		if err := rows.Scan(&d); err != nil {
			rows.Close()
			return nil, err
		}
		out[utcDay(d)] = []store.ServiceErrorStat{}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = p.Pool.Query(ctx, `
		SELECT day, service_name, errors, first_at, last_at, sample_trace FROM open_error_days
		WHERE filter_key = $1 AND day >= $2 AND day < $3`, key, from, to)
	if err != nil {
		return nil, fmt.Errorf("load open-error day stats: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var d time.Time
		var st store.ServiceErrorStat
		var errs int64
		if err := rows.Scan(&d, &st.ServiceName, &errs, &st.FirstErrorAt, &st.LastErrorAt, &st.SampleTraceID); err != nil {
			return nil, err
		}
		day := utcDay(d)
		if _, read := out[day]; !read {
			continue // rows without their read mark: a save cut short
		}
		st.ErrorTraces = uint64(errs)
		st.FirstErrorAt, st.LastErrorAt = st.FirstErrorAt.UTC(), st.LastErrorAt.UTC()
		out[day] = append(out[day], st)
	}
	return out, rows.Err()
}

// SaveErrorDays records days as read for key, replacing what was stored
// for them, and drops the key's days older than keepDays.
func (p PG) SaveErrorDays(ctx context.Context, key string, days map[time.Time][]store.ServiceErrorStat) error {
	return pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		for day, stats := range days {
			if _, err := tx.Exec(ctx, `DELETE FROM open_error_days WHERE filter_key = $1 AND day = $2`, key, day); err != nil {
				return err
			}
			for _, st := range stats {
				if _, err := tx.Exec(ctx, `
					INSERT INTO open_error_days (filter_key, day, service_name, errors, first_at, last_at, sample_trace)
					VALUES ($1, $2, $3, $4, $5, $6, $7)`,
					key, day, st.ServiceName, int64(st.ErrorTraces), st.FirstErrorAt, st.LastErrorAt, st.SampleTraceID); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO open_error_days_read (filter_key, day) VALUES ($1, $2)
				ON CONFLICT (filter_key, day) DO UPDATE SET read_at = now()`, key, day); err != nil {
				return err
			}
		}
		cutoff := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -keepDays)
		if _, err := tx.Exec(ctx, `DELETE FROM open_error_days WHERE filter_key = $1 AND day < $2`, key, cutoff); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM open_error_days_read WHERE filter_key = $1 AND day < $2`, key, cutoff)
		return err
	})
}

func utcDay(d time.Time) time.Time {
	return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
}
