// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package schemas

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// The discovery job's rows in background_watermarks: one for the catalogue
// and one per integration with conditions, named after its definition so a
// changed integration is read again from the start.
const (
	discoveryMark   = "schemas"
	sliceMarkPrefix = "schema_slice:"
	// The topology's: which schema led to which, and the id matches.
	flowMark = "schema_flow"
	idMark   = "schema_ids"
)

// ownMarks are all of them, given the organization, sliceMarkPrefix and
// wholeMarks.
const ownMarks = `organization_id = $1 AND (pass LIKE $2 || '%' OR pass = ANY($3))`

var wholeMarks = []string{discoveryMark, flowMark, idMark}

// ErrDiscoveryChanged says the setting was saved while the job was reading
// with the previous one; what it read is dropped and read again.
var ErrDiscoveryChanged = errors.New("schemas: the discovery setting changed during the read")

// GetDiscovery returns the organization's setting and the job's report. An
// organization that never saved one has discovery off.
func (s *Store) GetDiscovery(ctx context.Context, orgID uuid.UUID) (DiscoveryState, error) {
	return getDiscovery(ctx, s.pool, orgID)
}

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func getDiscovery(ctx context.Context, q queryRower, orgID uuid.UUID) (DiscoveryState, error) {
	st := DiscoveryState{
		Config:  Discovery{Attributes: []DiscoveryAttribute{}, Aliases: map[string]string{}},
		Stopped: map[string]StoppedAttribute{},
	}
	var cfg, status []byte
	err := q.QueryRow(ctx, `SELECT config, status, last_run_at, updated_at FROM org_schema_discovery WHERE organization_id = $1`, orgID).
		Scan(&cfg, &status, &st.LastRunAt, &st.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return st, fmt.Errorf("get schema discovery: %w", err)
	}
	if err := json.Unmarshal(cfg, &st.Config); err != nil {
		return st, fmt.Errorf("decode schema discovery: %w", err)
	}
	if err := json.Unmarshal(status, &st.Stopped); err != nil {
		return st, fmt.Errorf("decode schema discovery status: %w", err)
	}
	return st, nil
}

// lockDiscovery serializes the job and the writes that change what it
// would do, per organization.
func lockDiscovery(ctx context.Context, tx pgx.Tx, orgID uuid.UUID) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('schema-discovery:' || $1::text))`, orgID.String())
	return err
}

// DiscoveryChange is what saving a setting did to the catalogue at once,
// from what had already been seen.
type DiscoveryChange struct {
	Created []string `json:"created"`
	Removed []string `json:"removed"`
}

// SaveDiscovery stores a normalized setting and applies it to what was
// already seen: sightings outside the new limits go, the rest are sorted
// onto schemas under the new aliases, and a discovered schema nobody has
// added anything to goes when nothing points at it any more. The job then
// reads the backfill window again.
func (s *Store) SaveDiscovery(ctx context.Context, orgID uuid.UUID, d Discovery) (DiscoveryChange, error) {
	var change DiscoveryChange
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockDiscovery(ctx, tx, orgID); err != nil {
			return err
		}
		raw, err := json.Marshal(d)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO org_schema_discovery (organization_id, config) VALUES ($1, $2)
			ON CONFLICT (organization_id) DO UPDATE SET config = $2, status = '{}'::jsonb, updated_at = clock_timestamp()`,
			orgID, raw); err != nil {
			return err
		}
		change, err = applyDiscovery(ctx, tx, orgID, d)
		return err
	})
	if err != nil {
		return DiscoveryChange{}, fmt.Errorf("save schema discovery: %w", err)
	}
	return change, nil
}

// ReapplyDiscovery applies the stored setting again, after a write that
// changed it or the catalogue outside this package (a configuration import).
func (s *Store) ReapplyDiscovery(ctx context.Context, orgID uuid.UUID) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockDiscovery(ctx, tx, orgID); err != nil {
			return err
		}
		st, err := getDiscovery(ctx, tx, orgID)
		if err != nil {
			return err
		}
		_, err = applyDiscovery(ctx, tx, orgID, st.Config)
		return err
	})
}

// sightingValue is one raw value of one attribute, with the schema its
// sightings point at.
type sightingValue struct {
	attribute, value string
	schemaID         uuid.UUID
}

func applyDiscovery(ctx context.Context, tx pgx.Tx, orgID uuid.UUID, d Discovery) (DiscoveryChange, error) {
	change := DiscoveryChange{Created: []string{}, Removed: []string{}}
	// Every schema a sighting pointed at before this: the only ones that
	// can lose their last one here. A discovered schema that lost its
	// sightings earlier, because the services are gone, is left alone.
	before := map[uuid.UUID]bool{}
	type tuple struct{ attribute, service, kind string }
	var outside []tuple
	seenTuple := map[tuple]bool{}
	rows, err := tx.Query(ctx, `SELECT DISTINCT schema_id, attribute, service_name, span_kind FROM schema_sightings WHERE organization_id = $1`, orgID)
	if err != nil {
		return change, err
	}
	for rows.Next() {
		var id uuid.UUID
		var t tuple
		if err := rows.Scan(&id, &t.attribute, &t.service, &t.kind); err != nil {
			rows.Close()
			return change, err
		}
		before[id] = true
		if !seenTuple[t] && !d.Covers(t.attribute, t.service, t.kind) {
			outside = append(outside, t)
		}
		seenTuple[t] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return change, err
	}
	for _, t := range outside {
		if _, err := tx.Exec(ctx, `
			DELETE FROM schema_sightings
			WHERE organization_id = $1 AND attribute = $2 AND service_name = $3 AND span_kind = $4`,
			orgID, t.attribute, t.service, t.kind); err != nil {
			return change, err
		}
	}

	vrows, err := tx.Query(ctx, `
		SELECT DISTINCT attribute, value, schema_id FROM schema_sightings
		WHERE organization_id = $1 ORDER BY attribute, value`, orgID)
	if err != nil {
		return change, err
	}
	values, err := pgx.CollectRows(vrows, func(row pgx.CollectableRow) (sightingValue, error) {
		var v sightingValue
		err := row.Scan(&v.attribute, &v.value, &v.schemaID)
		return v, err
	})
	if err != nil {
		return change, err
	}
	cat := &catalogue{tx: tx, org: orgID}
	moved := map[uuid.UUID]uuid.UUID{}
	for _, v := range values {
		id, created, err := cat.schemaFor(ctx, d.NameFor(v.value), v.attribute)
		if err != nil {
			return change, err
		}
		if created {
			change.Created = append(change.Created, d.NameFor(v.value))
		}
		switch {
		case id == uuid.Nil: // ignored, or no room
			_, err = tx.Exec(ctx, `DELETE FROM schema_sightings WHERE organization_id = $1 AND attribute = $2 AND value = $3`, orgID, v.attribute, v.value)
		case id != v.schemaID:
			moved[v.schemaID] = id
			_, err = tx.Exec(ctx, `UPDATE schema_sightings SET schema_id = $4 WHERE organization_id = $1 AND attribute = $2 AND value = $3`, orgID, v.attribute, v.value, id)
		}
		if err != nil {
			return change, err
		}
	}

	// What somebody said about a dependency follows a schema that became
	// part of another, or a dismissed one would come back under its name.
	for from, to := range moved {
		if _, err := tx.Exec(ctx, `
			INSERT INTO schema_dependencies (organization_id, schema_id, source_service, target_service, decision, decided_by, decided_at)
			SELECT organization_id, $2, source_service, target_service, decision, decided_by, decided_at
			FROM schema_dependencies
			WHERE schema_id = $1 AND NOT EXISTS (SELECT 1 FROM schema_sightings x WHERE x.schema_id = $1)
			ON CONFLICT DO NOTHING`, from, to); err != nil {
			return change, err
		}
	}

	ids := make([]uuid.UUID, 0, len(before))
	for id := range before {
		ids = append(ids, id)
	}
	// Only what discovery alone made: a body, a description, another name
	// or version, a link or a map means somebody uses it.
	drows, err := tx.Query(ctx, `
		DELETE FROM schemas s
		WHERE s.organization_id = $1 AND s.id = ANY($2) AND s.origin = 'discovered'
		  AND s.content = '' AND s.description = '' AND s.version = '' AND s.name = s.observed_name
		  AND NOT EXISTS (SELECT 1 FROM schema_sightings x WHERE x.schema_id = s.id)
		  AND NOT EXISTS (SELECT 1 FROM service_schemas x WHERE x.schema_id = s.id)
		  AND NOT EXISTS (SELECT 1 FROM maps x WHERE x.from_schema_id = s.id OR x.to_schema_id = s.id)
		RETURNING s.name`, orgID, ids)
	if err != nil {
		return change, err
	}
	removed, err := pgx.CollectRows(drows, pgx.RowTo[string])
	if err != nil {
		return change, err
	}
	slices.Sort(removed)
	change.Removed = append(change.Removed, removed...)

	// Joining or separating schemas moved sightings between them.
	if _, err := tx.Exec(ctx, `
		UPDATE schemas s SET first_seen_at = x.first_at, last_seen_at = x.last_at
		FROM (SELECT schema_id, min(first_seen_at) AS first_at, max(last_seen_at) AS last_at
		      FROM schema_sightings WHERE organization_id = $1 GROUP BY schema_id) x
		WHERE s.id = x.schema_id`, orgID); err != nil {
		return change, err
	}
	// Read the backfill window again: the setting may now cover spans the
	// previous one did not.
	_, err = tx.Exec(ctx, `
		DELETE FROM background_watermarks WHERE `+ownMarks, orgID, sliceMarkPrefix, wholeMarks)
	return change, err
}

// catalogue finds or creates the schema a name belongs to, within one
// transaction.
type catalogue struct {
	tx    pgx.Tx
	org   uuid.UUID
	known map[string]uuid.UUID
	room  map[string]int // attribute -> schemas it may still create
}

// schemaFor returns the schema named by the telemetry, creating it when
// there is none. The id is nil for a name somebody deleted, and for a new
// one when the attribute has used up its limit (noRoom tells them apart).
func (c *catalogue) schemaFor(ctx context.Context, name, attribute string) (id uuid.UUID, created bool, err error) {
	id, created, _, err = c.find(ctx, name, attribute)
	return id, created, err
}

func (c *catalogue) find(ctx context.Context, name, attribute string) (id uuid.UUID, created, noRoom bool, err error) {
	if id, ok := c.known[name]; ok {
		return id, false, false, nil
	}
	if c.known == nil {
		c.known, c.room = map[string]uuid.UUID{}, map[string]int{}
	}
	// The name the telemetry uses comes first: it is how a renamed schema
	// is found. Then the catalogue's own name, or the id a registry has it
	// under; with several versions the one without a version, since the
	// telemetry names none, or the registry's default.
	err = c.tx.QueryRow(ctx, `
		SELECT id FROM schemas
		WHERE organization_id = $1 AND (observed_name = $2 OR name = $2 OR (origin = 'registry' AND registry_schema = $2))
		ORDER BY (observed_name IS NOT DISTINCT FROM $2) DESC, (version = '') DESC, (removed_at IS NULL) DESC, registry_default DESC, updated_at DESC, id
		LIMIT 1`, c.org, name).Scan(&id)
	if err == nil {
		c.known[name] = id
		_, err = c.tx.Exec(ctx, `
			UPDATE schemas SET observed_name = $2
			WHERE id = $1 AND observed_name IS NULL`, id, name)
		return id, false, false, err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, false, err
	}
	var ignored bool
	if err := c.tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_ignored_names WHERE organization_id = $1 AND name = $2)`, c.org, name).Scan(&ignored); err != nil {
		return uuid.Nil, false, false, err
	}
	if ignored {
		return uuid.Nil, false, false, nil
	}
	room, ok := c.room[attribute]
	if !ok {
		var have int
		if err := c.tx.QueryRow(ctx, `
			SELECT count(*) FROM schemas
			WHERE organization_id = $1 AND origin = 'discovered' AND source_attribute = $2`, c.org, attribute).Scan(&have); err != nil {
			return uuid.Nil, false, false, err
		}
		room = DiscoveryLimit - have
	}
	if room <= 0 {
		c.room[attribute] = 0
		return uuid.Nil, false, true, nil
	}
	c.room[attribute] = room - 1
	if err := c.tx.QueryRow(ctx, `
		INSERT INTO schemas (organization_id, name, kind, format, origin, source_attribute, observed_name)
		VALUES ($1, $2, 'schema', '', 'discovered', $3, $2) RETURNING id`, c.org, name, attribute).Scan(&id); err != nil {
		return uuid.Nil, false, false, err
	}
	c.known[name] = id
	return id, true, false, nil
}

// RecordSightings stores what the job read up to until under setting st,
// and returns the names of the schemas it created.
func (s *Store) RecordSightings(ctx context.Context, orgID uuid.UUID, st DiscoveryState, rows []store.SchemaValue, until time.Time) ([]string, error) {
	var created []string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockDiscovery(ctx, tx, orgID); err != nil {
			return err
		}
		now, err := getDiscovery(ctx, tx, orgID)
		if err != nil {
			return err
		}
		if !now.UpdatedAt.Equal(st.UpdatedAt) {
			return ErrDiscoveryChanged
		}
		// A service the catalogue has not picked up yet waits: the next
		// pass reads back past this one.
		srows, err := tx.Query(ctx, `SELECT service_name FROM services WHERE organization_id = $1`, orgID)
		if err != nil {
			return err
		}
		names, err := pgx.CollectRows(srows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		catalogued := make(map[string]bool, len(names))
		for _, n := range names {
			catalogued[n] = true
		}
		kept := make([]store.SchemaValue, 0, len(rows))
		spans := map[string]uint64{}
		for _, r := range rows {
			if catalogued[r.ServiceName] {
				kept = append(kept, r)
				spans[st.Config.NameFor(r.Value)] += r.Spans
			}
		}
		// The most used names first, so those are the ones that get in
		// when an attribute has more values than there is room for.
		slices.SortStableFunc(kept, func(a, b store.SchemaValue) int {
			na, nb := st.Config.NameFor(a.Value), st.Config.NameFor(b.Value)
			if spans[na] != spans[nb] {
				if spans[na] > spans[nb] {
					return -1
				}
				return 1
			}
			return strings.Compare(na, nb)
		})
		cat := &catalogue{tx: tx, org: orgID}
		over := map[string]map[string]bool{}
		batch := &pgx.Batch{}
		for _, r := range kept {
			name := st.Config.NameFor(r.Value)
			if over[r.Attribute][name] {
				continue
			}
			id, isNew, noRoom, err := cat.find(ctx, name, r.Attribute)
			if err != nil {
				return err
			}
			if noRoom {
				if over[r.Attribute] == nil {
					over[r.Attribute] = map[string]bool{}
				}
				over[r.Attribute][name] = true
				continue
			}
			if isNew {
				created = append(created, name)
			}
			if id == uuid.Nil {
				continue
			}
			batch.Queue(`
				INSERT INTO schema_sightings (organization_id, attribute, value, service_name, span_kind, environment, schema_id, first_seen_at, last_seen_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
				ON CONFLICT (organization_id, attribute, value, service_name, span_kind, environment) DO UPDATE SET
					schema_id = EXCLUDED.schema_id,
					first_seen_at = LEAST(schema_sightings.first_seen_at, EXCLUDED.first_seen_at),
					last_seen_at = GREATEST(schema_sightings.last_seen_at, EXCLUDED.last_seen_at)`,
				orgID, r.Attribute, r.Value, r.ServiceName, r.SpanKind, r.Environment, id, r.FirstSeenAt, r.LastSeenAt)
			batch.Queue(`
				UPDATE schemas SET first_seen_at = LEAST(first_seen_at, $2), last_seen_at = GREATEST(last_seen_at, $3)
				WHERE id = $1`, id, r.FirstSeenAt, r.LastSeenAt)
		}
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
		for attribute, names := range over {
			examples := make([]string, 0, len(names))
			for n := range names {
				examples = append(examples, n)
			}
			slices.Sort(examples)
			now.Stopped[attribute] = StoppedAttribute{Over: len(names), Examples: examples[:min(5, len(examples))]}
		}
		status, err := json.Marshal(now.Stopped)
		if err != nil {
			return err
		}
		// updated_at is the setting's, not the job's.
		if _, err := tx.Exec(ctx, `UPDATE org_schema_discovery SET status = $2, last_run_at = now() WHERE organization_id = $1`, orgID, status); err != nil {
			return err
		}
		return saveMark(ctx, tx, orgID, discoveryMark, until)
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// SliceMark names an integration's watermark after its definition.
func SliceMark(integrationID uuid.UUID, definition string) string {
	return sliceMarkPrefix + integrationID.String() + ":" + definition
}

// RecordSliceSightings stores which sightings one integration's own slice
// contains. A slice read for the first time under this mark replaces what
// its previous definition had.
func (s *Store) RecordSliceSightings(ctx context.Context, orgID, integrationID uuid.UUID, st DiscoveryState, mark string, first bool, rows []store.SchemaValue, until time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockDiscovery(ctx, tx, orgID); err != nil {
			return err
		}
		now, err := getDiscovery(ctx, tx, orgID)
		if err != nil {
			return err
		}
		if !now.UpdatedAt.Equal(st.UpdatedAt) {
			return ErrDiscoveryChanged
		}
		if first {
			if _, err := tx.Exec(ctx, `DELETE FROM integration_schema_sightings WHERE integration_id = $1`, integrationID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				DELETE FROM background_watermarks
				WHERE organization_id = $1 AND pass LIKE $2 || '%' AND pass <> $3`,
				orgID, SliceMark(integrationID, ""), mark); err != nil {
				return err
			}
		}
		batch := &pgx.Batch{}
		for _, r := range rows {
			// From the sighting itself: a value that was ignored or had no
			// room has none, and the integration then has none either. The
			// integration may have been deleted since the job listed it.
			batch.Queue(`
				INSERT INTO integration_schema_sightings (organization_id, integration_id, attribute, value, service_name, span_kind, environment, last_seen_at)
				SELECT organization_id, $2, attribute, value, service_name, span_kind, environment, $8
				FROM schema_sightings
				WHERE organization_id = $1 AND attribute = $3 AND value = $4 AND service_name = $5 AND span_kind = $6 AND environment = $7
				  AND EXISTS (SELECT 1 FROM integrations WHERE id = $2)
				ON CONFLICT (integration_id, attribute, value, service_name, span_kind, environment) DO UPDATE SET
					last_seen_at = GREATEST(integration_schema_sightings.last_seen_at, EXCLUDED.last_seen_at)`,
				orgID, integrationID, r.Attribute, r.Value, r.ServiceName, r.SpanKind, r.Environment, r.LastSeenAt)
		}
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
		return saveMark(ctx, tx, orgID, mark, until)
	})
}

func saveMark(ctx context.Context, tx pgx.Tx, orgID uuid.UUID, pass string, until time.Time) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO background_watermarks (organization_id, pass, read_until) VALUES ($1, $2, $3)
		ON CONFLICT (organization_id, pass) DO UPDATE SET read_until = EXCLUDED.read_until, updated_at = now()`,
		orgID, pass, until)
	return err
}

// DiscoveryMarks returns how far the job has read, by mark.
func (s *Store) DiscoveryMarks(ctx context.Context, orgID uuid.UUID) (map[string]time.Time, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT pass, read_until FROM background_watermarks WHERE `+ownMarks, orgID, sliceMarkPrefix, wholeMarks)
	if err != nil {
		return nil, fmt.Errorf("schema discovery marks: %w", err)
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var pass string
		var at time.Time
		if err := rows.Scan(&pass, &at); err != nil {
			return nil, err
		}
		out[pass] = at
	}
	return out, rows.Err()
}

// KnownValues returns the values already followed per attribute, for the
// ones that have stopped creating.
func (s *Store) KnownValues(ctx context.Context, orgID uuid.UUID, attributes []string) (map[string][]string, error) {
	out := map[string][]string{}
	for _, a := range attributes {
		rows, err := s.pool.Query(ctx, `SELECT DISTINCT value FROM schema_sightings WHERE organization_id = $1 AND attribute = $2 ORDER BY value`, orgID, a)
		if err != nil {
			return nil, err
		}
		vals, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		if vals == nil {
			vals = []string{}
		}
		out[a] = vals
	}
	return out, nil
}

// IgnoredName is a discovered name somebody deleted.
type IgnoredName struct {
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

// IgnoredNames lists the names discovery leaves out.
func (s *Store) IgnoredNames(ctx context.Context, orgID uuid.UUID) ([]IgnoredName, error) {
	rows, err := s.pool.Query(ctx, `SELECT name, created_at FROM schema_ignored_names WHERE organization_id = $1 ORDER BY lower(name), name`, orgID)
	if err != nil {
		return nil, fmt.Errorf("ignored schema names: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[IgnoredName])
	if out == nil {
		out = []IgnoredName{}
	}
	return out, err
}

// Unignore lets discovery create a name again, and has the job read the
// backfill window once more so it comes back without waiting to be sent.
func (s *Store) Unignore(ctx context.Context, orgID uuid.UUID, name string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockDiscovery(ctx, tx, orgID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM schema_ignored_names WHERE organization_id = $1 AND name = $2`, orgID, name)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		_, err = tx.Exec(ctx, `
			DELETE FROM background_watermarks WHERE `+ownMarks, orgID, sliceMarkPrefix, wholeMarks)
		return err
	})
}
