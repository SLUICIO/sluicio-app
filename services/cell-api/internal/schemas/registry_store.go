// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package schemas

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/xregistry"
)

const registryColumns = `r.id, r.name, r.source, r.url, r.auth, r.auth_header, r.auth_secret, r.groups, r.allowed_hosts,
	       r.interval_minutes, r.document IS NOT NULL, r.last_attempt_at, r.last_success_at, r.last_error, r.last_result,
	       r.created_at, r.updated_at,
	       (SELECT count(*) FROM schemas s WHERE s.registry_id = r.id AND s.removed_at IS NULL),
	       (SELECT count(*) FROM schemas s WHERE s.registry_id = r.id AND s.removed_at IS NOT NULL)`

func scanRegistry(row pgx.CollectableRow) (Registry, error) {
	var r Registry
	var result []byte
	err := row.Scan(&r.ID, &r.Name, &r.Source, &r.URL, &r.Auth, &r.AuthHeader, &r.secret, &r.Groups, &r.AllowedHosts,
		&r.IntervalMinutes, &r.DocumentSet, &r.LastAttemptAt, &r.LastSuccessAt, &r.LastError, &result,
		&r.CreatedAt, &r.UpdatedAt, &r.Schemas, &r.Removed)
	if err != nil {
		return r, err
	}
	r.SecretSet = r.secret != ""
	if len(result) > 0 {
		r.LastResult = &SyncResult{}
		err = json.Unmarshal(result, r.LastResult)
	}
	return r, err
}

// ListRegistries returns the organization's connections by name.
func (s *Store) ListRegistries(ctx context.Context, orgID uuid.UUID) ([]Registry, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+registryColumns+` FROM schema_registries r WHERE r.organization_id = $1 ORDER BY lower(r.name)`, orgID)
	if err != nil {
		return nil, fmt.Errorf("list schema registries: %w", err)
	}
	return pgx.CollectRows(rows, scanRegistry)
}

// GetRegistry returns one connection.
func (s *Store) GetRegistry(ctx context.Context, orgID, id uuid.UUID) (Registry, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+registryColumns+` FROM schema_registries r WHERE r.organization_id = $1 AND r.id = $2`, orgID, id)
	if err != nil {
		return Registry{}, fmt.Errorf("get schema registry: %w", err)
	}
	r, err := pgx.CollectExactlyOneRow(rows, scanRegistry)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrRegistryNotFound
	}
	return r, err
}

func registryNameClash(err error) error {
	if err != nil && strings.Contains(err.Error(), "schema_registries_organization_id_name_key") {
		return ErrRegistryNameExists
	}
	return err
}

func documentBytes(doc *string) []byte {
	if doc == nil {
		return nil
	}
	return []byte(*doc)
}

// CreateRegistry stores a normalized connection.
func (s *Store) CreateRegistry(ctx context.Context, orgID uuid.UUID, in RegistryInput) (Registry, error) {
	var id uuid.UUID
	if err := s.pool.QueryRow(ctx, `
		INSERT INTO schema_registries (organization_id, name, source, url, auth, auth_header, auth_secret, groups, allowed_hosts, interval_minutes, document)
		VALUES ($1, $2, $3, $4, $5, $6, COALESCE($7, ''), $8, $9, $10, $11) RETURNING id`,
		orgID, in.Name, in.Source, in.URL, in.Auth, in.AuthHeader, in.Secret, in.Groups, in.AllowedHosts, in.IntervalMinutes, documentBytes(in.Document)).Scan(&id); err != nil {
		return Registry{}, fmt.Errorf("create schema registry: %w", registryNameClash(err))
	}
	return s.GetRegistry(ctx, orgID, id)
}

// UpdateRegistry stores a normalized change. Schemas in groups that are no
// longer read go when nothing uses them; the others are marked removed.
func (s *Store) UpdateRegistry(ctx context.Context, orgID, id uuid.UUID, in RegistryInput) (Registry, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockDiscovery(ctx, tx, orgID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE schema_registries SET name = $3, source = $4, url = $5, auth = $6, auth_header = $7,
			       auth_secret = COALESCE($8, auth_secret), groups = $9, allowed_hosts = $10, interval_minutes = $11,
			       document = CASE WHEN $4 = 'upload' THEN COALESCE($12, document) END,
			       updated_at = clock_timestamp()
			WHERE organization_id = $1 AND id = $2`,
			orgID, id, in.Name, in.Source, in.URL, in.Auth, in.AuthHeader, in.Secret, in.Groups, in.AllowedHosts, in.IntervalMinutes, documentBytes(in.Document))
		if err != nil {
			return registryNameClash(err)
		}
		if tag.RowsAffected() == 0 {
			return ErrRegistryNotFound
		}
		if len(in.Groups) == 0 {
			return nil
		}
		_, err = dropRegistrySchemas(ctx, tx, id, in.Groups)
		return err
	})
	if err != nil {
		return Registry{}, fmt.Errorf("update schema registry: %w", err)
	}
	return s.GetRegistry(ctx, orgID, id)
}

// DeleteRegistry removes a connection and the schemas from it that nothing
// uses. It returns how many stay, marked removed, because a service, a map
// or the telemetry still points at them.
func (s *Store) DeleteRegistry(ctx context.Context, orgID, id uuid.UUID) (kept int, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockDiscovery(ctx, tx, orgID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT id FROM schema_registries WHERE organization_id = $1 AND id = $2 FOR UPDATE`, orgID, id).Scan(&id); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrRegistryNotFound
			}
			return err
		}
		if kept, err = dropRegistrySchemas(ctx, tx, id, nil); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM schema_registries WHERE id = $1`, id)
		return err
	})
	if err != nil && !errors.Is(err, ErrRegistryNotFound) {
		return 0, fmt.Errorf("delete schema registry: %w", err)
	}
	return kept, err
}

// dropRegistrySchemas lets go of a registry's schemas outside the groups
// that are still read (nil lets go of all).
func dropRegistrySchemas(ctx context.Context, tx pgx.Tx, registryID uuid.UUID, groups []string) (kept int, err error) {
	if _, err := tx.Exec(ctx, `
		DELETE FROM schemas s
		WHERE s.registry_id = $1 AND ($2::text[] IS NULL OR NOT s.registry_group = ANY($2))
		  AND s.observed_name IS NULL
		  AND NOT EXISTS (SELECT 1 FROM schema_sightings x WHERE x.schema_id = s.id)
		  AND NOT EXISTS (SELECT 1 FROM service_schemas x WHERE x.schema_id = s.id)
		  AND NOT EXISTS (SELECT 1 FROM maps x WHERE x.from_schema_id = s.id OR x.to_schema_id = s.id)`, registryID, groups); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE schemas s SET removed_at = COALESCE(s.removed_at, now())
		WHERE s.registry_id = $1 AND ($2::text[] IS NULL OR NOT s.registry_group = ANY($2))`, registryID, groups)
	return int(tag.RowsAffected()), err
}

// RegistryDocument returns the uploaded document.
func (s *Store) RegistryDocument(ctx context.Context, orgID, id uuid.UUID) ([]byte, error) {
	var doc []byte
	err := s.pool.QueryRow(ctx, `SELECT document FROM schema_registries WHERE organization_id = $1 AND id = $2`, orgID, id).Scan(&doc)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrRegistryNotFound
	}
	return doc, err
}

// registryRow is a version from the registry as the catalogue has it.
type registryRow struct {
	id                     uuid.UUID
	name, description      string
	format, registryFormat string
	url, documentation     string
	content                string
	isDefault, removed     bool
	labels                 map[string]string
	epoch                  *int64
	modifiedAt             *time.Time
}

type versionKey = [3]string

func registryRows(ctx context.Context, q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, registryID uuid.UUID) (map[versionKey]registryRow, error) {
	rows, err := q.Query(ctx, `
		SELECT id, registry_group, registry_schema, version, name, description, format, registry_format, registry_url,
		       documentation_url, content, registry_default, removed_at IS NOT NULL, labels, registry_epoch, registry_modified_at
		FROM schemas WHERE registry_id = $1`, registryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[versionKey]registryRow{}
	for rows.Next() {
		var k versionKey
		var x registryRow
		if err := rows.Scan(&x.id, &k[0], &k[1], &k[2], &x.name, &x.description, &x.format, &x.registryFormat, &x.url,
			&x.documentation, &x.content, &x.isDefault, &x.removed, &x.labels, &x.epoch, &x.modifiedAt); err != nil {
			return nil, err
		}
		out[k] = x
	}
	return out, rows.Err()
}

// UnchangedVersions returns a check of whether the catalogue has a version
// as the registry has it now. One whose document could not be read has no
// epoch stored and is read again every time.
func (s *Store) UnchangedVersions(ctx context.Context, registryID uuid.UUID) (xregistry.Unchanged, error) {
	have, err := registryRows(ctx, s.pool, registryID)
	if err != nil {
		return nil, fmt.Errorf("schemas from the registry: %w", err)
	}
	return func(v xregistry.Version) bool {
		x, ok := have[v.Key()]
		return ok && sameRevision(x, v)
	}, nil
}

func sameRevision(x registryRow, v xregistry.Version) bool {
	if x.epoch == nil || (v.Epoch == 0 && v.ModifiedAt.IsZero()) || *x.epoch != v.Epoch {
		return false
	}
	if x.modifiedAt == nil {
		return v.ModifiedAt.IsZero()
	}
	return x.modifiedAt.Equal(v.ModifiedAt)
}

// FailRegistrySync records a sync that read nothing. The catalogue stays as
// it is: a registry that does not answer has not removed its schemas.
func (s *Store) FailRegistrySync(ctx context.Context, orgID, id uuid.UUID, at time.Time, cause string) error {
	_, err := s.pool.Exec(ctx, `UPDATE schema_registries SET last_attempt_at = $3, last_error = $4 WHERE organization_id = $1 AND id = $2`, orgID, id, at, cause)
	return err
}

// ApplyRegistry brings the catalogue in line with what was read from the
// registry. ErrRegistryChanged means the connection is no longer the one
// that was read.
func (s *Store) ApplyRegistry(ctx context.Context, orgID uuid.UUID, reg Registry, read xregistry.Read, at time.Time) (SyncResult, error) {
	res := SyncResult{Collisions: []Collision{}, Problems: []string{}, Messages: len(read.Messages)}
	for _, p := range read.Problems {
		res.problem(p)
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockDiscovery(ctx, tx, orgID); err != nil {
			return err
		}
		var updated time.Time
		err := tx.QueryRow(ctx, `SELECT updated_at FROM schema_registries WHERE organization_id = $1 AND id = $2 FOR UPDATE`, orgID, reg.ID).Scan(&updated)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !updated.Equal(reg.UpdatedAt)) {
			return ErrRegistryChanged
		}
		if err != nil {
			return err
		}
		// A connection that was deleted and made again finds what stayed.
		if _, err := tx.Exec(ctx, `
			UPDATE schemas s SET registry_id = $2
			FROM unnest($3::text[], $4::text[], $5::text[]) AS v(grp, schema, version)
			WHERE s.organization_id = $1 AND s.origin = 'registry' AND s.registry_id IS NULL
			  AND s.registry_group = v.grp AND s.registry_schema = v.schema AND s.version = v.version
			  AND NOT EXISTS (SELECT 1 FROM schemas x WHERE x.registry_id = $2 AND x.registry_group = v.grp AND x.registry_schema = v.schema AND x.version = v.version)`,
			orgID, reg.ID, column(read.Versions, 0), column(read.Versions, 1), column(read.Versions, 2)); err != nil {
			return err
		}
		have, err := registryRows(ctx, tx, reg.ID)
		if err != nil {
			return err
		}
		names := catalogueNames(read.Versions)
		current := make(map[versionKey]bool, len(read.Versions))
		for _, v := range read.Versions {
			current[v.Key()] = true
		}
		seen := map[versionKey]bool{}
		for _, v := range read.Versions {
			k := v.Key()
			if seen[k] {
				continue
			}
			seen[k] = true
			if v.Problem != "" {
				res.problem(fmt.Sprintf("%s/%s %s: %s", v.Group, v.Schema, v.Version, v.Problem))
			}
			old, exists := have[k]
			if !exists {
				// Moved to another group, or given another id: the one the
				// catalogue has is the same schema, with its pins.
				name := names[[2]string{v.Group, v.Schema}]
				for was, x := range have {
					if !current[was] && x.name == name && was[2] == v.Version {
						old, exists = x, true
						delete(have, was)
						break
					}
				}
			}
			next := old.with(v, names[[2]string{v.Group, v.Schema}])
			if exists && have[k].id == old.id && next.same(old) {
				res.Schemas++
				continue
			}
			taken, err := saveRegistryRow(ctx, tx, orgID, reg.ID, v, &next, exists)
			if err != nil {
				return err
			}
			if taken != nil {
				res.collision(Collision{Group: v.Group, Schema: v.Schema, Name: next.name, Version: v.Version, With: *taken})
				if !exists {
					continue
				}
				// It keeps the name it had, and takes the rest.
				next.name = old.name
				if next.same(old) {
					res.Schemas++
					continue
				}
				if _, err := saveRegistryRow(ctx, tx, orgID, reg.ID, v, &next, true); err != nil {
					return err
				}
			}
			res.Schemas++
			switch {
			case !exists || old.removed:
				res.Added++
			case !next.reads(old) || have[k].id != old.id:
				res.Changed++
			}
		}
		for k, x := range have {
			if seen[k] || x.removed {
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE schemas SET removed_at = $2, registry_default = false WHERE id = $1`, x.id, at); err != nil {
				return err
			}
			res.Removed++
		}
		if err := adoptTelemetry(ctx, tx, orgID, reg.ID); err != nil {
			return fmt.Errorf("telemetry names: %w", err)
		}
		// Nil when they could not be read: the ones from before stay.
		if read.Messages != nil {
			if err := replaceDefinitions(ctx, tx, reg.ID, read.Messages); err != nil {
				return fmt.Errorf("message definitions: %w", err)
			}
		}
		raw, err := json.Marshal(res)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE schema_registries SET last_attempt_at = $2, last_success_at = $2, last_error = '', last_result = $3 WHERE id = $1`, reg.ID, at, raw)
		return err
	})
	if err != nil {
		return SyncResult{}, fmt.Errorf("apply schema registry: %w", err)
	}
	return res, nil
}

func column(versions []xregistry.Version, i int) []string {
	out := make([]string, len(versions))
	for j, v := range versions {
		out[j] = v.Key()[i]
	}
	return out
}

// catalogueNames gives every version of a schema one name: the one the
// registry shows for its default version, or else the schema's id.
func catalogueNames(versions []xregistry.Version) map[[2]string]string {
	out := map[[2]string]string{}
	for _, v := range versions {
		k := [2]string{v.Group, v.Schema}
		if _, ok := out[k]; !ok {
			out[k] = v.Schema
		}
		if v.Default && v.Name != "" {
			out[k] = v.Name
		}
	}
	return out
}

// with is the row as the registry has it now. A document that was not read
// keeps the one the catalogue has.
func (x registryRow) with(v xregistry.Version, name string) registryRow {
	next := x
	next.name, next.description, next.documentation = name, v.Description, webAddress(v.Documentation)
	next.registryFormat, next.url, next.isDefault, next.removed = v.Format, v.URL, v.Default, false
	next.labels = v.Labels
	if v.Content != nil {
		next.content = *v.Content
	}
	if v.Content != nil || sameRevision(x, v) {
		next.epoch = &v.Epoch
		next.modifiedAt = nil
		if !v.ModifiedAt.IsZero() {
			next.modifiedAt = &v.ModifiedAt
		}
	} else {
		next.epoch, next.modifiedAt = nil, nil
	}
	next.format = xregistry.CatalogueFormat(v.Format, next.content)
	return next
}

// webAddress keeps only what can be a link: the registry's word ends up in
// an href.
func webAddress(s string) string {
	l := strings.ToLower(s)
	if strings.HasPrefix(l, "https://") || strings.HasPrefix(l, "http://") {
		return s
	}
	return ""
}

// reads says whether two rows read the same to a person. Where a version is
// and its epoch are the sync's own: they are kept, and make no change.
func (x registryRow) reads(o registryRow) bool {
	return x.name == o.name && x.description == o.description && x.format == o.format && x.registryFormat == o.registryFormat &&
		x.documentation == o.documentation && x.content == o.content && x.isDefault == o.isDefault &&
		x.removed == o.removed && maps.Equal(x.labels, o.labels)
}

// same says whether there is nothing to save.
func (x registryRow) same(o registryRow) bool {
	sameTime := (x.modifiedAt == nil) == (o.modifiedAt == nil) && (x.modifiedAt == nil || x.modifiedAt.Equal(*o.modifiedAt))
	sameEpoch := (x.epoch == nil) == (o.epoch == nil) && (x.epoch == nil || *x.epoch == *o.epoch)
	return x.reads(o) && x.url == o.url && sameTime && sameEpoch
}

// saveRegistryRow writes one version. taken is set, and nothing written,
// when another schema has its name and version: the name of the registry
// that one is from, or empty.
func saveRegistryRow(ctx context.Context, tx pgx.Tx, orgID, registryID uuid.UUID, v xregistry.Version, x *registryRow, exists bool) (taken *string, err error) {
	var with string
	err = tx.QueryRow(ctx, `
		SELECT COALESCE(r.name, '') FROM schemas s LEFT JOIN schema_registries r ON r.id = s.registry_id
		WHERE s.organization_id = $1 AND s.name = $2 AND s.version = $3 AND s.id <> $4`, orgID, x.name, v.Version, x.id).Scan(&with)
	if err == nil {
		return &with, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	labels := x.labels
	if labels == nil {
		labels = map[string]string{}
	}
	args := []any{x.name, v.Version, x.description, x.format, x.content, v.Group, v.Schema, x.registryFormat, x.url, x.isDefault, x.epoch, x.modifiedAt, x.documentation, labels}
	if exists {
		_, err = tx.Exec(ctx, `
			UPDATE schemas SET name = $1, version = $2, description = $3, format = $4, content = $5, registry_group = $6, registry_schema = $7,
			       registry_format = $8, registry_url = $9, registry_default = $10, registry_epoch = $11, registry_modified_at = $12,
			       documentation_url = $13, labels = $14, removed_at = NULL, updated_at = now()
			WHERE id = $15`, append(args, x.id)...)
		return nil, err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO schemas (name, version, description, format, content, registry_group, registry_schema, registry_format, registry_url,
		       registry_default, registry_epoch, registry_modified_at, documentation_url, labels, organization_id, registry_id, kind, origin)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, 'schema', 'registry')`, append(args, orgID, registryID)...)
	return nil, err
}

// adoptTelemetry gives the registry's schemas the names telemetry knows
// them by, so that a message type that was seen and is in the registry is
// one schema and not two. The telemetry names no version, so the registry's
// default one has it. A discovered schema somebody has added something to
// is theirs and stays.
func adoptTelemetry(ctx context.Context, tx pgx.Tx, orgID, registryID uuid.UUID) error {
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT ON (d.id) d.id, r.id, d.observed_name, d.origin = 'discovered'
		FROM schemas r JOIN schemas d ON d.organization_id = r.organization_id AND d.id <> r.id AND d.observed_name IS NOT NULL
		WHERE r.organization_id = $1 AND r.registry_id = $2 AND r.registry_default AND r.removed_at IS NULL AND r.observed_name IS NULL
		  AND ((d.origin = 'discovered' AND d.observed_name IN (r.name, r.registry_schema)
		        AND d.content = '' AND d.description = '' AND d.version = '' AND d.name = d.observed_name
		        AND NOT EXISTS (SELECT 1 FROM maps x WHERE x.from_schema_id = d.id OR x.to_schema_id = d.id))
		    OR (d.registry_id = r.registry_id AND d.registry_group = r.registry_group AND d.registry_schema = r.registry_schema))
		ORDER BY d.id, (d.observed_name = r.name) DESC, r.registry_group, r.registry_schema`, orgID, registryID)
	if err != nil {
		return err
	}
	type move struct {
		from, to   uuid.UUID
		name       string
		discovered bool
	}
	moves, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (move, error) {
		var m move
		err := row.Scan(&m.from, &m.to, &m.name, &m.discovered)
		return m, err
	})
	if err != nil {
		return err
	}
	given := map[uuid.UUID]bool{}
	for _, m := range moves {
		if given[m.to] {
			continue
		}
		given[m.to] = true
		steps := []string{
			`UPDATE schemas SET observed_name = NULL WHERE id = $1 AND $2::uuid IS NOT NULL`,
			`UPDATE schema_sightings SET schema_id = $2 WHERE schema_id = $1`,
			`INSERT INTO schema_dependencies (organization_id, schema_id, source_service, target_service, decision, decided_by, decided_at)
			 SELECT organization_id, $2, source_service, target_service, decision, decided_by, decided_at FROM schema_dependencies WHERE schema_id = $1
			 ON CONFLICT DO NOTHING`,
			`UPDATE schemas s SET first_seen_at = o.first_seen_at, last_seen_at = o.last_seen_at FROM schemas o WHERE o.id = $1 AND s.id = $2`,
		}
		if m.discovered {
			steps = append(steps, `
				INSERT INTO service_schemas (organization_id, service_name, direction, schema_id)
				SELECT organization_id, service_name, direction, $2 FROM service_schemas WHERE schema_id = $1
				ON CONFLICT DO NOTHING`,
				`DELETE FROM schemas WHERE id = $1 AND $2::uuid IS NOT NULL`)
		} else {
			// A pin stays on the version somebody chose.
			steps = append(steps, `UPDATE schemas SET first_seen_at = NULL, last_seen_at = NULL WHERE id = $1 AND $2::uuid IS NOT NULL`)
		}
		for _, q := range steps {
			if _, err := tx.Exec(ctx, q, m.from, m.to); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE schemas SET observed_name = $2 WHERE id = $1`, m.to, m.name); err != nil {
			return err
		}
	}
	return nil
}
