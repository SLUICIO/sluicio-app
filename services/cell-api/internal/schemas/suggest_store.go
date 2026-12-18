// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package schemas

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/xregistry"
)

// familyColumn names a registry schema whatever its version.
const familyColumn = `s.registry_id::text || '/' || s.registry_group || '/' || s.registry_schema`

// replaceDefinitions keeps what the registry says now.
func replaceDefinitions(ctx context.Context, tx pgx.Tx, registryID uuid.UUID, messages []xregistry.Message) error {
	if _, err := tx.Exec(ctx, `DELETE FROM schema_registry_messages WHERE registry_id = $1`, registryID); err != nil {
		return err
	}
	_, err := tx.CopyFrom(ctx, pgx.Identifier{"schema_registry_messages"},
		[]string{"registry_id", "message_group", "message", "name", "event_type", "destinations", "registry_group", "registry_schema", "version"},
		pgx.CopyFromSlice(len(messages), func(i int) ([]any, error) {
			m := messages[i]
			dest := m.Destinations
			if dest == nil {
				dest = []string{}
			}
			return []any{registryID, m.Group, m.ID, m.Name, m.Type, dest, m.SchemaGroup, m.Schema, m.Version}, nil
		}))
	return err
}

// Definitions returns the message definitions whose schema the catalogue
// has and the registry still does.
func (s *Store) Definitions(ctx context.Context, orgID uuid.UUID) ([]Definition, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT r.name, COALESCE(NULLIF(m.name, ''), m.message), m.event_type, m.destinations, s.id, s.name, s.version,
		       `+familyColumn+`, m.version <> '',
		       s.id IS NOT DISTINCT FROM (SELECT x.id FROM (`+schemaByTelemetryName("id", "$1", "s.name")+`) x)
		FROM schema_registry_messages m
		JOIN schema_registries r ON r.id = m.registry_id
		JOIN schemas s ON s.registry_id = m.registry_id AND s.registry_group = m.registry_group AND s.registry_schema = m.registry_schema
		 AND s.removed_at IS NULL AND CASE WHEN m.version = '' THEN s.registry_default ELSE s.version = m.version END
		WHERE r.organization_id = $1
		ORDER BY r.name, m.message_group, m.message, s.id`, orgID)
	if err != nil {
		return nil, fmt.Errorf("message definitions: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Definition, error) {
		var d Definition
		err := row.Scan(&d.Registry, &d.Message, &d.Type, &d.Destinations, &d.SchemaID, &d.Schema, &d.Version, &d.Family, &d.Pinned, &d.ByName)
		return d, err
	})
}

// knownFor reads what the catalogue says about the services and the names
// in rows.
func (s *Store) knownFor(ctx context.Context, orgID uuid.UUID, rows []store.SchemaValue) (known, error) {
	k := known{named: map[string]namedSchema{}, family: map[uuid.UUID]string{}, services: map[string]bool{}}
	values, services := map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		values[r.Value], services[r.ServiceName] = true, true
	}
	fail := func(err error) (known, error) { return known{}, fmt.Errorf("schema suggestions: %w", err) }

	named, err := s.pool.Query(ctx, `
		SELECT n.name, x.id, COALESCE(x.blank, false)
		FROM unnest($2::text[]) AS n(name)
		LEFT JOIN LATERAL (`+schemaByTelemetryName(`id, origin = 'discovered' AND content = '' AND description = '' AND version = '' AND name = observed_name AS blank`, "$1", "n.name")+`) x ON true
		WHERE x.id IS NOT NULL OR NOT EXISTS (SELECT 1 FROM schema_ignored_names i WHERE i.organization_id = $1 AND i.name = n.name)`, orgID, keysOf(values))
	if err != nil {
		return fail(err)
	}
	for named.Next() {
		var name string
		var id *uuid.UUID
		var n namedSchema
		if err := named.Scan(&name, &id, &n.blank); err != nil {
			named.Close()
			return fail(err)
		}
		if id != nil {
			n.id = *id
		}
		k.named[name] = n
	}
	if err := named.Err(); err != nil {
		return fail(err)
	}

	found, err := s.pool.Query(ctx, `SELECT service_name FROM services WHERE organization_id = $1 AND service_name = ANY($2)`, orgID, keysOf(services))
	if err != nil {
		return fail(err)
	}
	names, err := pgx.CollectRows(found, pgx.RowTo[string])
	if err != nil {
		return fail(err)
	}
	for _, n := range names {
		k.services[n] = true
	}
	if k.links, err = s.LinksFor(ctx, orgID, names, uuid.Nil, nil); err != nil {
		return fail(err)
	}

	families, err := s.pool.Query(ctx, `SELECT s.id, `+familyColumn+` FROM schemas s WHERE s.organization_id = $1 AND s.registry_id IS NOT NULL`, orgID)
	if err != nil {
		return fail(err)
	}
	defer families.Close()
	for families.Next() {
		var id uuid.UUID
		var family string
		if err := families.Scan(&id, &family); err != nil {
			return fail(err)
		}
		k.family[id] = family
	}
	if err := families.Err(); err != nil {
		return fail(err)
	}
	return k, nil
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func (s *Store) suggestedUntil(ctx context.Context, orgID uuid.UUID, mark string) (time.Time, error) {
	var at time.Time
	err := s.pool.QueryRow(ctx, `SELECT read_until FROM background_watermarks WHERE organization_id = $1 AND pass = $2`, orgID, mark).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return at, nil
	}
	return at, err
}

func (s *Store) markSuggested(ctx context.Context, orgID uuid.UUID, mark string, until time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM background_watermarks WHERE organization_id = $1 AND starts_with(pass, $2) AND pass <> $3`, orgID, suggestMark, mark); err != nil {
			return err
		}
		return saveMark(ctx, tx, orgID, mark, until)
	})
}
