// SPDX-License-Identifier: FSL-1.1-Apache-2.0

// Package attrkeys keeps which attribute keys the spans carried, per day,
// in Postgres, so the pages that offer an integration's attribute keys
// (the Messages tab's filters, the column and filter editors) read days of
// keys instead of days of spans.
//
// A background job (Worker) reads what arrived since its last pass: every
// service's keys, and the keys of each integration whose conditions select
// part of its members' traffic, from that integration's own spans.
package attrkeys

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// markPrefix names this job's watermarks in background_watermarks.
const markPrefix = "attribute_keys:"

const (
	servicesMarkPrefix = markPrefix + "services:"
	sliceMarkPrefix    = markPrefix + "integration:"
	lateMark           = markPrefix + "late"
)

// ServicesMark names the watermark of every service's keys. It carries the
// environment attribute the rows were read with, as the rollups'
// definition does: another one makes the stored environments wrong, and a
// new mark reads them again.
func ServicesMark() string {
	return servicesMarkPrefix + store.RollupDefinition(nil, nil)
}

// SliceMark names an integration's watermark after its definition, so
// changing its members or conditions reads its keys again from scratch.
//
// The job and the pages list an integration's matchers through different
// queries, and only one of them orders the conditions within a group. They
// are AND-ed, so their order means nothing, and it is taken out of the name
// here: otherwise a page would never find the job's mark.
func SliceMark(integrationID uuid.UUID, services []string, groups [][]store.LogAttrFilter) string {
	canonical := make([][]store.LogAttrFilter, len(groups))
	for i, g := range groups {
		keyed := make([]struct {
			key string
			f   store.LogAttrFilter
		}, len(g))
		for j, f := range g {
			b, _ := json.Marshal(f)
			keyed[j].key, keyed[j].f = string(b), f
		}
		sort.SliceStable(keyed, func(a, b int) bool { return keyed[a].key < keyed[b].key })
		canonical[i] = make([]store.LogAttrFilter, len(g))
		for j := range keyed {
			canonical[i][j] = keyed[j].f
		}
	}
	return sliceMarkPrefix + integrationID.String() + ":" + store.RollupDefinition(services, canonical)
}

// Store is the job's and the pages' side of the tables.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore returns a Store on pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// Marks returns how far the job has read, by mark.
func (s *Store) Marks(ctx context.Context, orgID uuid.UUID) (map[string]time.Time, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT pass, read_until FROM background_watermarks
		WHERE organization_id = $1 AND pass LIKE $2 || '%'`, orgID, markPrefix)
	if err != nil {
		return nil, fmt.Errorf("attribute key marks: %w", err)
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var pass string
		var at time.Time
		if err := rows.Scan(&pass, &at); err != nil {
			return nil, err
		}
		out[pass] = at.UTC()
	}
	return out, rows.Err()
}

// Mark returns one watermark; zero when the job has not read under it.
func (s *Store) Mark(ctx context.Context, orgID uuid.UUID, mark string) (time.Time, error) {
	var at time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT read_until FROM background_watermarks WHERE organization_id = $1 AND pass = $2`, orgID, mark).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("attribute key mark: %w", err)
	}
	return at.UTC(), nil
}

// SaveMark records that a pass has read up to at.
func (s *Store) SaveMark(ctx context.Context, orgID uuid.UUID, mark string, at time.Time) error {
	return saveMark(ctx, s.pool, orgID, mark, at)
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func saveMark(ctx context.Context, db execer, orgID uuid.UUID, mark string, at time.Time) error {
	_, err := db.Exec(ctx, `
		INSERT INTO background_watermarks (organization_id, pass, read_until) VALUES ($1, $2, $3)
		ON CONFLICT (organization_id, pass) DO UPDATE SET read_until = EXCLUDED.read_until, updated_at = now()`,
		orgID, mark, at)
	if err != nil {
		return fmt.Errorf("save attribute key mark: %w", err)
	}
	return nil
}

// Record adds one read's rows: every service's when integrationID is
// uuid.Nil, else that integration's. Spans add up, so a read must count
// each span once (store.AttributeKeyRead.CountFrom); the last time seen
// takes the latest.
//
// first is the first read under mark: what an earlier definition stored is
// dropped with its marks, so a changed integration does not keep the keys
// of the spans it no longer selects. mark moves to until in the same
// transaction as the rows, so a failure between the two cannot count a
// read twice. An empty mark records presence only and moves nothing.
func (s *Store) Record(ctx context.Context, orgID, integrationID uuid.UUID, mark string, first bool, rows []store.AttributeKeyDay, until time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if first && mark != "" {
			prefix := servicesMarkPrefix
			drop := `DELETE FROM service_attribute_key_days WHERE organization_id = $1`
			args := []any{orgID}
			if integrationID != uuid.Nil {
				prefix = sliceMarkPrefix + integrationID.String() + ":"
				drop = `DELETE FROM integration_attribute_key_days WHERE organization_id = $1 AND integration_id = $2`
				args = append(args, integrationID)
			}
			if _, err := tx.Exec(ctx, drop, args...); err != nil {
				return fmt.Errorf("drop attribute key days: %w", err)
			}
			if _, err := tx.Exec(ctx, `
				DELETE FROM background_watermarks
				WHERE organization_id = $1 AND pass LIKE $2 || '%' AND pass <> $3`, orgID, prefix, mark); err != nil {
				return fmt.Errorf("drop attribute key marks: %w", err)
			}
		}
		if len(rows) > 0 {
			n := len(rows)
			svc, env, src, key := make([]string, n), make([]string, n), make([]string, n), make([]string, n)
			day, seen := make([]time.Time, n), make([]time.Time, n)
			spans := make([]int64, n)
			for i, r := range rows {
				svc[i], env[i], src[i], key[i] = r.ServiceName, r.Environment, r.Source, r.Key
				day[i], seen[i], spans[i] = r.Day.UTC(), r.LastSeen.UTC(), int64(r.Spans)
			}
			// One statement for the read: a backfill day of a busy cell is
			// thousands of rows. The read groups by every key column, so no
			// row meets another of the same statement.
			var err error
			if integrationID == uuid.Nil {
				_, err = tx.Exec(ctx, `
					INSERT INTO service_attribute_key_days (organization_id, service_name, environment, day, source, attr_key, spans, last_seen_at)
					SELECT $1, u.svc, u.env, u.day, u.src, u.key, u.spans, u.seen
					FROM unnest($2::text[], $3::text[], $4::date[], $5::text[], $6::text[], $7::bigint[], $8::timestamptz[])
					     AS u(svc, env, day, src, key, spans, seen)
					ON CONFLICT (organization_id, service_name, day, environment, source, attr_key) DO UPDATE SET
						spans = service_attribute_key_days.spans + EXCLUDED.spans,
						last_seen_at = GREATEST(service_attribute_key_days.last_seen_at, EXCLUDED.last_seen_at)`,
					orgID, svc, env, day, src, key, spans, seen)
			} else {
				// The integration may have been deleted since the job
				// listed it.
				_, err = tx.Exec(ctx, `
					INSERT INTO integration_attribute_key_days (organization_id, integration_id, service_name, environment, day, source, attr_key, spans, last_seen_at)
					SELECT $1, $9, u.svc, u.env, u.day, u.src, u.key, u.spans, u.seen
					FROM unnest($2::text[], $3::text[], $4::date[], $5::text[], $6::text[], $7::bigint[], $8::timestamptz[])
					     AS u(svc, env, day, src, key, spans, seen)
					WHERE EXISTS (SELECT 1 FROM integrations WHERE id = $9)
					ON CONFLICT (integration_id, day, service_name, environment, source, attr_key) DO UPDATE SET
						spans = integration_attribute_key_days.spans + EXCLUDED.spans,
						last_seen_at = GREATEST(integration_attribute_key_days.last_seen_at, EXCLUDED.last_seen_at)`,
					orgID, svc, env, day, src, key, spans, seen, integrationID)
			}
			if err != nil {
				return fmt.Errorf("record attribute key days: %w", err)
			}
		}
		if mark == "" {
			return nil
		}
		return saveMark(ctx, tx, orgID, mark, until)
	})
}

// Prune drops the days before before, and the rows and marks of the
// integrations that are no longer read from their own spans (deleted, or
// their conditions removed): keep is the marks of the ones that are.
func (s *Store) Prune(ctx context.Context, orgID uuid.UUID, before time.Time, keep []string) error {
	day := before.UTC().Truncate(24 * time.Hour)
	if keep == nil {
		// nil is sent as NULL, and NOT (x = ANY(NULL)) keeps everything.
		keep = []string{}
	}
	ids := make([]uuid.UUID, 0, len(keep))
	for _, m := range keep {
		if id, ok := sliceID(m); ok {
			ids = append(ids, id)
		}
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM service_attribute_key_days WHERE organization_id = $1 AND day < $2`, orgID, day); err != nil {
			return fmt.Errorf("prune service attribute key days: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			DELETE FROM integration_attribute_key_days
			WHERE organization_id = $1 AND (day < $2 OR NOT (integration_id = ANY($3)))`, orgID, day, ids); err != nil {
			return fmt.Errorf("prune integration attribute key days: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			DELETE FROM background_watermarks
			WHERE organization_id = $1 AND pass LIKE $2 || '%' AND NOT (pass = ANY($3))`, orgID, sliceMarkPrefix, keep); err != nil {
			return fmt.Errorf("prune attribute key marks: %w", err)
		}
		return nil
	})
}

// sliceID is the integration a slice mark names.
func sliceID(mark string) (uuid.UUID, bool) {
	rest, ok := strings.CutPrefix(mark, sliceMarkPrefix)
	if !ok || len(rest) < 36 {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(rest[:36])
	return id, err == nil
}

// Query is what a page asks for: the keys of some services' spans, or of
// one integration's own, over a period.
type Query struct {
	Org uuid.UUID
	// Integration reads the integration's own rows; uuid.Nil reads the
	// services' rows.
	Integration uuid.UUID
	// Services are the member services whose spans count. None reads
	// nothing: an empty list is never "every service".
	Services []string
	From, To time.Time
	// InEnvironment keeps the rows of these environments, after the
	// aliases; nil keeps them all.
	InEnvironment func(env string) bool
}

// Key is one attribute key over a period.
type Key struct {
	Key    string
	Source string
	// Spans is the spans that carried it in the days the period touches.
	Spans uint64
}

// Keys returns the attribute keys seen in the period, most spans first.
//
// A day is the finest the rows know: the spans of a key are those of the
// whole days the period touches, and a key is offered when it was seen at
// or after the period's start.
func (s *Store) Keys(ctx context.Context, q Query) ([]Key, error) {
	if len(q.Services) == 0 || !q.From.Before(q.To) {
		return []Key{}, nil
	}
	table, scope, args := "service_attribute_key_days", "", []any{q.Org, q.Services, q.From.UTC().Truncate(24 * time.Hour), q.To.UTC().Truncate(24 * time.Hour), q.From}
	if q.Integration != uuid.Nil {
		table, scope = "integration_attribute_key_days", " AND integration_id = $6"
		args = append(args, q.Integration)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT environment, source, attr_key, sum(spans)::bigint
		FROM `+table+`
		WHERE organization_id = $1 AND service_name = ANY($2) AND day >= $3 AND day <= $4`+scope+`
		GROUP BY environment, source, attr_key
		HAVING max(last_seen_at) >= $5`, args...)
	if err != nil {
		return nil, fmt.Errorf("attribute keys: %w", err)
	}
	defer rows.Close()
	type id struct{ source, key string }
	sums := map[id]uint64{}
	for rows.Next() {
		var env, source, key string
		var spans int64
		if err := rows.Scan(&env, &source, &key, &spans); err != nil {
			return nil, err
		}
		if q.InEnvironment != nil && !q.InEnvironment(store.CanonicalEnvironment(env)) {
			continue
		}
		sums[id{source, key}] += uint64(spans)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Key, 0, len(sums))
	for k, n := range sums {
		out = append(out, Key{Key: k.key, Source: k.source, Spans: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Spans != out[j].Spans {
			return out[i].Spans > out[j].Spans
		}
		if out[i].Key != out[j].Key {
			return out[i].Key < out[j].Key
		}
		return out[i].Source < out[j].Source
	})
	return out, nil
}
