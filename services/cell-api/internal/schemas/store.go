// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Package schemas owns the data-schema catalogue, the schemas it learns from
// telemetry (discovery.go) and the per-service in and out links. A schema describes the shape of a
// message that a service consumes or produces; pinning schemas on
// services lets the UI surface a new dependency dimension ("which
// services share a schema", "whose out → whose in").
package schemas

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// Direction enumerates the two link directions a schema can have on
// a service.
type Direction string

const (
	// DirectionIn and DirectionOut are what a person can set; telemetry can
	// also say DirectionHandles.
	DirectionIn  Direction = "in"
	DirectionOut Direction = "out"
)

// Kind enumerates the artifact categories the catalogue holds. It's
// validated by a CHECK constraint in the schema; new values require a
// migration.
//
// Transformations (XSLT, jq, JSONata, Liquid, Mustache, Handlebars)
// used to live here under kind='mapping' / kind='template'. Those
// moved into the dedicated `maps` catalogue in migration 0016 and the
// constants are gone — Schemas is now strictly the shape catalogue.
const (
	KindSchema  = "schema"
	KindExample = "example"
	KindOther   = "other"
)

// Schema is one row in the schemas catalogue.
type Schema struct {
	ID             uuid.UUID `json:"id"`
	OrganizationID uuid.UUID `json:"organization_id,omitempty"`
	Name           string    `json:"name"`
	// Kind tells the UI what category of artifact this is: a
	// shape-description ("schema"), a transformation ("template" /
	// "mapping"), a sample document ("example"), or "other". Format
	// describes the syntax of the content (json/yaml/xml/liquid/…).
	Kind        string    `json:"kind"`
	Version     string    `json:"version"`
	Description string    `json:"description"`
	Format      string    `json:"format"`
	Content     string    `json:"content"`
	CreatedAt   time.Time `json:"created_at,omitempty"`
	UpdatedAt   time.Time `json:"updated_at,omitempty"`
	// Origin is who made it: "manual", "registry", or "discovered" from
	// telemetry (#52), in which case SourceAttribute is the span attribute it was read from.
	Origin          string `json:"origin"`
	SourceAttribute string `json:"source_attribute,omitempty"`
	// ObservedName is the name the telemetry uses, when it has been seen.
	// Renaming the schema does not change it.
	ObservedName string     `json:"observed_name,omitempty"`
	FirstSeenAt  *time.Time `json:"first_seen_at,omitempty"`
	LastSeenAt   *time.Time `json:"last_seen_at,omitempty"`
	// Registry is set on a schema a registry keeps (#44, Origin "registry").
	// It cannot be changed here. RemovedAt is when the registry no longer
	// had it; only then can it be deleted.
	Registry         *RegistryRef      `json:"registry,omitempty"`
	DocumentationURL string            `json:"documentation_url,omitempty"`
	Labels           map[string]string `json:"labels,omitempty"`
	RemovedAt        *time.Time        `json:"removed_at,omitempty"`
	// UsageCount is the number of entries in Usage. Populated on list
	// responses.
	UsageCount int `json:"usage_count,omitempty"`
	// Usage is the full per-service link list pointing at this schema,
	// populated on list responses so the table can render clickable
	// service chips without a per-row round-trip.
	Usage []Usage `json:"usage,omitempty"`
}

// schemaColumns is what every read of a schema selects, in schemaFields'
// order, from a table aliased s.
const schemaColumns = `s.id, s.organization_id, s.name, s.kind, s.version,
	       s.description, s.format, s.content, s.created_at, s.updated_at,
	       s.origin, s.source_attribute, COALESCE(s.observed_name, ''), s.first_seen_at, s.last_seen_at,
	       CASE WHEN s.origin = 'registry' THEN jsonb_strip_nulls(jsonb_build_object('id', s.registry_id,
	         'name', (SELECT r.name FROM schema_registries r WHERE r.id = s.registry_id), 'group', s.registry_group, 'schema', s.registry_schema,
	         'format', s.registry_format, 'url', s.registry_url, 'default', s.registry_default, 'modified_at', s.registry_modified_at)) END,
	       s.documentation_url, s.labels, s.removed_at`

func schemaFields(sch *Schema) []any {
	return []any{&sch.ID, &sch.OrganizationID, &sch.Name, &sch.Kind, &sch.Version,
		&sch.Description, &sch.Format, &sch.Content, &sch.CreatedAt, &sch.UpdatedAt,
		&sch.Origin, &sch.SourceAttribute, &sch.ObservedName, &sch.FirstSeenAt, &sch.LastSeenAt,
		&sch.Registry, &sch.DocumentationURL, &sch.Labels, &sch.RemovedAt}
}

// Input is the write payload accepted by Create / Update.
type Input struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Version     string `json:"version"`
	Description string `json:"description"`
	Format      string `json:"format"`
	Content     string `json:"content"`
}

// Link says how a service is linked to a schema: set by a person, seen in
// telemetry, or both.
type Link struct {
	Direction Direction `json:"direction"`
	Manual    bool      `json:"manual"`
	Observed  bool      `json:"observed"`
	// Environments are the ones it was seen in; "" is telemetry without an
	// environment. Set on observed links.
	Environments []string   `json:"environments,omitempty"`
	FirstSeenAt  *time.Time `json:"first_seen_at,omitempty"`
	LastSeenAt   *time.Time `json:"last_seen_at,omitempty"`
}

// Usage describes one service that points at a schema.
type Usage struct {
	ServiceName string `json:"service_name"`
	Link
}

// Errors surfaced to callers.
var (
	ErrNotFound = errors.New("schemas: not found")

	// ErrUnknownService is a link to a service no telemetry has named.
	ErrUnknownService = errors.New("service has not been seen")
	ErrNameExists     = errors.New("schemas: name and version already in use")
	ErrValidation     = errors.New("schemas: validation error")
	ErrBadDirection   = errors.New("schemas: direction must be 'in' or 'out'")
	ErrBadKind        = errors.New("schemas: kind must be schema|example|other (transformations belong in Maps)")
)

// validKinds is the allow-list mirrored from the CHECK constraint.
var validKinds = map[string]bool{
	KindSchema:  true,
	KindExample: true,
	KindOther:   true,
}

// Store is the Postgres-backed CRUD + link layer.
type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// ── schemas CRUD ────────────────────────────────────────────────────────

// List returns all schemas for the org, ordered by name, each
// decorated with its usage count. inEnvironment narrows the usage that was
// seen to some environments; nil takes them all.
func (s *Store) List(ctx context.Context, orgID uuid.UUID, inEnvironment func(env string) bool) ([]Schema, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+schemaColumns+`
		FROM schemas s
		WHERE s.organization_id = $1
		ORDER BY lower(s.name) ASC, s.version ASC`, orgID)
	if err != nil {
		return nil, fmt.Errorf("list schemas: %w", err)
	}
	defer rows.Close()
	out := make([]Schema, 0)
	for rows.Next() {
		var sch Schema
		if err := rows.Scan(schemaFields(&sch)...); err != nil {
			return nil, err
		}
		out = append(out, sch)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Every link of the org in one round-trip, fanned out onto the schemas,
	// so each row carries its clickable service chips without a per-row
	// request.
	links, err := s.links(ctx, linkFilter{org: orgID, inEnvironment: inEnvironment})
	if err != nil {
		return nil, err
	}
	usage := make(map[uuid.UUID][]Usage)
	for _, l := range links {
		usage[l.schemaID] = append(usage[l.schemaID], Usage{ServiceName: l.service, Link: l.Link})
	}
	for i := range out {
		out[i].Usage = usage[out[i].ID]
		out[i].UsageCount = len(out[i].Usage)
		if inEnvironment != nil {
			// When it was seen there, not when it was seen anywhere.
			out[i].FirstSeenAt, out[i].LastSeenAt = seenBetween(out[i].Usage)
		}
	}
	return out, nil
}

// seenBetween is the first and the last time any of the links was seen; nil
// when none was.
func seenBetween(usage []Usage) (first, last *time.Time) {
	for _, u := range usage {
		if u.FirstSeenAt != nil && (first == nil || u.FirstSeenAt.Before(*first)) {
			first = u.FirstSeenAt
		}
		if u.LastSeenAt != nil && (last == nil || u.LastSeenAt.After(*last)) {
			last = u.LastSeenAt
		}
	}
	return first, last
}

// Get returns one schema by id.
func (s *Store) Get(ctx context.Context, orgID, id uuid.UUID) (Schema, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+schemaColumns+` FROM schemas s WHERE s.organization_id = $1 AND s.id = $2`, orgID, id)
	var sch Schema
	if err := row.Scan(schemaFields(&sch)...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Schema{}, ErrNotFound
		}
		return Schema{}, err
	}
	return sch, nil
}

// Create inserts a new schema. Name must be unique within the org.
func (s *Store) Create(ctx context.Context, orgID uuid.UUID, in Input) (Schema, error) {
	if err := normalise(&in); err != nil {
		return Schema{}, err
	}
	q := `
		INSERT INTO schemas AS s (organization_id, name, kind, version,
		                     description, format, content)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING ` + schemaColumns
	row := s.pool.QueryRow(ctx, q,
		orgID, in.Name, in.Kind, in.Version,
		in.Description, in.Format, in.Content)
	var sch Schema
	if err := row.Scan(schemaFields(&sch)...); err != nil {
		if isNameClash(err) {
			return Schema{}, ErrNameExists
		}
		return Schema{}, fmt.Errorf("create schema: %w", err)
	}
	return sch, nil
}

// Update changes the editable fields. Name is editable; if the new
// name collides with another schema, ErrNameExists is returned, and
// ErrReadOnly for one a registry keeps.
func (s *Store) Update(ctx context.Context, orgID, id uuid.UUID, in Input) (Schema, error) {
	if err := normalise(&in); err != nil {
		return Schema{}, err
	}
	q := `
		UPDATE schemas s
		SET name = $3, kind = $4, version = $5,
		    description = $6, format = $7, content = $8,
		    updated_at = now()
		WHERE organization_id = $1 AND id = $2 AND origin <> 'registry'
		RETURNING ` + schemaColumns
	row := s.pool.QueryRow(ctx, q,
		orgID, id, in.Name, in.Kind, in.Version,
		in.Description, in.Format, in.Content)
	var sch Schema
	if err := row.Scan(schemaFields(&sch)...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if _, err := s.Get(ctx, orgID, id); err != nil {
				return Schema{}, err
			}
			return Schema{}, ErrReadOnly
		}
		if isNameClash(err) {
			return Schema{}, ErrNameExists
		}
		return Schema{}, fmt.Errorf("update schema: %w", err)
	}
	return sch, nil
}

// normalise trims + defaults the input and validates the closed-set
// columns.
func normalise(in *Input) error {
	in.Name = strings.TrimSpace(in.Name)
	in.Version = strings.TrimSpace(in.Version)
	if in.Name == "" {
		return fmt.Errorf("%w: name is required", ErrValidation)
	}
	if in.Format == "" {
		in.Format = "json"
	}
	if in.Kind == "" {
		in.Kind = KindSchema
	}
	if !validKinds[in.Kind] {
		return ErrBadKind
	}
	return nil
}

// isNameClash returns true for both the legacy and the new
// (name, version) uniqueness violation; the error string contains
// the constraint name.
func isNameClash(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "schemas_organization_id_name_key") ||
		strings.Contains(msg, "schemas_organization_id_name_version_key")
}

// Delete removes a schema and its links. One that telemetry had named is
// remembered as ignored, so discovery does not create it again; ignored is
// then the name it was seen under. One a registry still has would come back
// at the next sync: ErrReadOnly.
func (s *Store) Delete(ctx context.Context, orgID, id uuid.UUID) (ignored string, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// The discovery job may be about to link it.
		if err := lockDiscovery(ctx, tx, orgID); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `
			DELETE FROM schemas WHERE organization_id = $1 AND id = $2 AND (origin <> 'registry' OR removed_at IS NOT NULL)
			RETURNING COALESCE(observed_name, '')`, orgID, id).Scan(&ignored)
		if errors.Is(err, pgx.ErrNoRows) {
			if _, err := s.Get(ctx, orgID, id); err != nil {
				return err
			}
			return ErrReadOnly
		}
		if err != nil || ignored == "" {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO schema_ignored_names (organization_id, name) VALUES ($1, $2)
			ON CONFLICT DO NOTHING`, orgID, ignored)
		return err
	})
	if err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrReadOnly) {
		return "", fmt.Errorf("delete schema: %w", err)
	}
	return ignored, err
}

// UsageFor returns every service linked to the given schema, or only those
// seen using it where inEnvironment says; links people set have no
// environment and stay.
func (s *Store) UsageFor(ctx context.Context, orgID, schemaID uuid.UUID, inEnvironment func(env string) bool) ([]Usage, error) {
	links, err := s.links(ctx, linkFilter{org: orgID, schema: schemaID, inEnvironment: inEnvironment})
	if err != nil {
		return nil, err
	}
	out := make([]Usage, 0, len(links))
	for _, l := range links {
		out = append(out, Usage{ServiceName: l.service, Link: l.Link})
	}
	return out, nil
}

// ── per-service links ───────────────────────────────────────────────────

// linkRow is one (schema, service, direction), however it was learned.
type linkRow struct {
	schemaID uuid.UUID
	service  string
	Link
}

// linkFilter picks the links to read. Zero fields do not filter.
type linkFilter struct {
	org      uuid.UUID
	schema   uuid.UUID
	services []string
	// slice reads the observed links from the integration's own sightings
	// instead of from the services'.
	slice uuid.UUID
	// inEnvironment keeps the sightings from these environments.
	inEnvironment func(env string) bool
}

// links merges the links people set with the ones telemetry shows, ordered
// by service, direction and schema.
func (s *Store) links(ctx context.Context, f linkFilter) ([]linkRow, error) {
	type key struct {
		schema    uuid.UUID
		service   string
		direction Direction
	}
	index := map[key]int{}
	var out []linkRow
	at := func(schema uuid.UUID, service string, dir Direction) *linkRow {
		k := key{schema, service, dir}
		i, ok := index[k]
		if !ok {
			i = len(out)
			index[k] = i
			out = append(out, linkRow{schemaID: schema, service: service, Link: Link{Direction: dir}})
		}
		return &out[i]
	}
	var schema *uuid.UUID
	if f.schema != uuid.Nil {
		schema = &f.schema
	}
	const narrow = ` WHERE x.organization_id = $1 AND ($2::uuid IS NULL OR x.schema_id = $2) AND ($3::text[] IS NULL OR x.service_name = ANY($3))`

	rows, err := s.pool.Query(ctx, `SELECT x.schema_id, x.service_name, x.direction FROM service_schemas x`+narrow, f.org, schema, f.services)
	if err != nil {
		return nil, fmt.Errorf("schema links: %w", err)
	}
	for rows.Next() {
		var id uuid.UUID
		var service string
		var dir Direction
		if err := rows.Scan(&id, &service, &dir); err != nil {
			rows.Close()
			return nil, err
		}
		at(id, service, dir).Manual = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	from, args := ` FROM schema_sightings x`+narrow, []any{f.org, schema, f.services}
	last := "x.last_seen_at"
	if f.slice != uuid.Nil {
		from = ` FROM schema_sightings x JOIN integration_schema_sightings i
			  ON i.integration_id = $4 AND i.organization_id = x.organization_id AND i.attribute = x.attribute AND i.value = x.value
			 AND i.service_name = x.service_name AND i.span_kind = x.span_kind AND i.environment = x.environment` + narrow
		args = append(args, f.slice)
		last = "i.last_seen_at"
	}
	rows, err = s.pool.Query(ctx, `SELECT x.schema_id, x.service_name, x.span_kind, x.environment, x.first_seen_at, `+last+from, args...)
	if err != nil {
		return nil, fmt.Errorf("schema sightings: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var service, kind, env string
		var first, last time.Time
		if err := rows.Scan(&id, &service, &kind, &env, &first, &last); err != nil {
			return nil, err
		}
		env = store.CanonicalEnvironment(env)
		if f.inEnvironment != nil && !f.inEnvironment(env) {
			continue
		}
		l := at(id, service, DirectionOf(kind))
		l.Observed = true
		if !slices.Contains(l.Environments, env) {
			l.Environments = append(l.Environments, env)
		}
		if l.FirstSeenAt == nil || first.Before(*l.FirstSeenAt) {
			l.FirstSeenAt = &first
		}
		if l.LastSeenAt == nil || last.After(*l.LastSeenAt) {
			l.LastSeenAt = &last
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		slices.Sort(out[i].Environments)
	}
	slices.SortFunc(out, func(a, b linkRow) int {
		if c := strings.Compare(a.service, b.service); c != 0 {
			return c
		}
		if c := compareDirections(a.Direction, b.Direction); c != 0 {
			return c
		}
		return bytes.Compare(a.schemaID[:], b.schemaID[:])
	})
	return out, nil
}

// SchemaLink is one schema on a service, with how it is linked.
type SchemaLink struct {
	SchemaID uuid.UUID `json:"schema_id"`
	Name     string    `json:"name"`
	Version  string    `json:"version,omitempty"`
	Format   string    `json:"format,omitempty"`
	Origin   string    `json:"origin"`
	// Registry is the connection a registry schema comes from, and Removed
	// says the registry no longer has it.
	Registry string `json:"registry,omitempty"`
	Removed  bool   `json:"removed,omitempty"`
	Link
}

// LinksFor returns the schemas of the given services, by service, each
// service's in direction and then name order. inEnvironment narrows what
// was seen to some environments; nil takes them all. slice, when set, is an
// integration that selects part of its members' traffic: what was seen then
// comes from its own spans, because a member can serve other integrations
// with other messages.
func (s *Store) LinksFor(ctx context.Context, orgID uuid.UUID, services []string, slice uuid.UUID, inEnvironment func(env string) bool) (map[string][]SchemaLink, error) {
	out := map[string][]SchemaLink{}
	if len(services) == 0 {
		return out, nil
	}
	links, err := s.links(ctx, linkFilter{org: orgID, services: services, slice: slice, inEnvironment: inEnvironment})
	if err != nil || len(links) == 0 {
		return out, err
	}
	ids := make([]uuid.UUID, 0, len(links))
	for _, l := range links {
		ids = append(ids, l.schemaID)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT s.id, s.name, s.version, s.format, s.origin, COALESCE(r.name, ''), s.removed_at IS NOT NULL
		FROM schemas s LEFT JOIN schema_registries r ON r.id = s.registry_id
		WHERE s.organization_id = $1 AND s.id = ANY($2)`, orgID, ids)
	if err != nil {
		return nil, fmt.Errorf("linked schemas: %w", err)
	}
	defer rows.Close()
	byID := map[uuid.UUID]SchemaLink{}
	for rows.Next() {
		var l SchemaLink
		if err := rows.Scan(&l.SchemaID, &l.Name, &l.Version, &l.Format, &l.Origin, &l.Registry, &l.Removed); err != nil {
			return nil, err
		}
		byID[l.SchemaID] = l
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, l := range links {
		if sl, ok := byID[l.schemaID]; ok {
			sl.Link = l.Link
			out[l.service] = append(out[l.service], sl)
		}
	}
	for _, list := range out {
		slices.SortStableFunc(list, func(a, b SchemaLink) int {
			if c := compareDirections(a.Direction, b.Direction); c != 0 {
				return c
			}
			return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
		})
	}
	return out, nil
}

// ServiceSchemas is the schemas of one service.
type ServiceSchemas struct {
	// In and Out are the first schema a person set in each direction: what
	// the API returned when a service could have only one.
	In  *Schema `json:"in,omitempty"`
	Out *Schema `json:"out,omitempty"`
	// Schemas is every link, set or seen.
	Schemas []SchemaLink `json:"schemas"`
}

// ForService returns one service's schemas, inEnvironment as in LinksFor.
func (s *Store) ForService(ctx context.Context, orgID uuid.UUID, service string, inEnvironment func(env string) bool) (ServiceSchemas, error) {
	out := ServiceSchemas{Schemas: []SchemaLink{}}
	byService, err := s.LinksFor(ctx, orgID, []string{service}, uuid.Nil, inEnvironment)
	if err != nil {
		return out, err
	}
	if l := byService[service]; l != nil {
		out.Schemas = l
	}
	for _, l := range out.Schemas {
		var side **Schema
		switch {
		case !l.Manual:
			continue
		case l.Direction == DirectionIn:
			side = &out.In
		case l.Direction == DirectionOut:
			side = &out.Out
		}
		if side == nil || *side != nil {
			continue
		}
		sch, err := s.Get(ctx, orgID, l.SchemaID)
		if err != nil {
			return out, err
		}
		*side = &sch
	}
	return out, nil
}

// SetServiceSchemas replaces the links set by hand on one service, in one
// transaction. What telemetry shows is kept apart and is not touched. The
// service must have been seen (ErrUnknownService), or a misspelt name would
// be kept; only configuration transfer brings links ahead of the telemetry.
func (s *Store) SetServiceSchemas(ctx context.Context, orgID uuid.UUID, service string, in, out []uuid.UUID) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if len(in)+len(out) > 0 {
			var seen bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM services WHERE organization_id = $1 AND service_name = $2)`, orgID, service).Scan(&seen); err != nil {
				return err
			}
			if !seen {
				return ErrUnknownService
			}
		}
		for dir, ids := range map[Direction][]uuid.UUID{DirectionIn: in, DirectionOut: out} {
			if ids == nil {
				ids = []uuid.UUID{}
			}
			if _, err := tx.Exec(ctx, `
				DELETE FROM service_schemas
				WHERE organization_id = $1 AND service_name = $2 AND direction = $3 AND schema_id <> ALL($4)`,
				orgID, service, dir, ids); err != nil {
				return fmt.Errorf("clear %s: %w", dir, err)
			}
			for _, id := range ids {
				var mine bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schemas WHERE organization_id = $1 AND id = $2)`, orgID, id).Scan(&mine); err != nil {
					return err
				}
				if !mine {
					return ErrNotFound
				}
				if _, err := tx.Exec(ctx, `
					INSERT INTO service_schemas (organization_id, service_name, direction, schema_id)
					VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`, orgID, service, dir, id); err != nil {
					return fmt.Errorf("set %s: %w", dir, err)
				}
			}
		}
		return nil
	})
}
