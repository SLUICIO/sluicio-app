// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package schemas

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// MaxSchemasPerMessage bounds the schemas listed for one message. A trace
// over a whole batch can carry more; what is left out is counted.
const MaxSchemasPerMessage = 20

// MessageSchema is a schema one message carried. It has no version: the
// telemetry names a type, and which version was sent is not known.
type MessageSchema struct {
	// ID is the schema in the catalogue; absent for a type that is not in
	// it, because it is too new or its attribute is at its limit.
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
	// Services are the ones that carried it, in the order they did.
	Services []MessageSchemaUse `json:"services"`
}

// MessageSchemaUse is what one service did with a schema.
type MessageSchemaUse struct {
	Service   string    `json:"service"`
	Direction Direction `json:"direction"`
}

// MessageSchemas are one message's schemas, the earliest first.
type MessageSchemas struct {
	Schemas []MessageSchema `json:"schemas"`
	More    int             `json:"more,omitempty"`
}

// SpanSchema is the schema of one span.
type SpanSchema struct {
	ID        string    `json:"id,omitempty"`
	Name      string    `json:"name"`
	Direction Direction `json:"direction"`
	// Value is the type as the span carries it.
	Value string `json:"value"`
}

// Named is the schema a name in the telemetry belongs to.
type Named struct {
	ID   string
	Name string
}

// ValueOn is the message type a span carries: the first attribute of the
// setting that applies to it, as store.SchemaValues reads it.
func (d Discovery) ValueOn(attrs map[string]string, service, spanKind string) string {
	kind := store.SchemaSpanKind(spanKind)
	for _, a := range d.Attributes {
		v := strings.TrimSpace(attrs[a.Key])
		if v == "" || !d.Covers(a.Key, service, kind) {
			continue
		}
		if len(v) > store.MaxSchemaValueLen {
			return ""
		}
		return v
	}
	return ""
}

// CollectMessages groups what was read by trace. A name missing from names
// is one somebody deleted, and is left out.
func (d Discovery) CollectMessages(rows []store.MessageSchemaValue, names map[string]Named) map[string]MessageSchemas {
	out := map[string]MessageSchemas{}
	type key struct{ trace, name string }
	dropped := map[key]bool{}
	for _, r := range rows {
		n, ok := names[d.NameFor(r.Value)]
		if !ok {
			continue
		}
		m := out[r.TraceID]
		i := slices.IndexFunc(m.Schemas, func(s MessageSchema) bool { return s.ID == n.ID && s.Name == n.Name })
		if i < 0 {
			if len(m.Schemas) >= MaxSchemasPerMessage {
				if k := (key{r.TraceID, n.ID + "\x00" + n.Name}); !dropped[k] {
					dropped[k] = true
					m.More++
					out[r.TraceID] = m
				}
				continue
			}
			i = len(m.Schemas)
			m.Schemas = append(m.Schemas, MessageSchema{ID: n.ID, Name: n.Name})
		}
		use := MessageSchemaUse{Service: r.ServiceName, Direction: DirectionOf(r.SpanKind)}
		if !slices.Contains(m.Schemas[i].Services, use) {
			m.Schemas[i].Services = append(m.Schemas[i].Services, use)
		}
		out[r.TraceID] = m
	}
	return out
}

// schemaByTelemetryName picks the schema a name in the telemetry belongs to. The name the telemetry uses comes first: it is
// how a renamed schema is found. Then the catalogue's own name, or the id a
// registry has it under; with several versions the one without a version,
// since the telemetry names none, or the registry's default.
func schemaByTelemetryName(columns, org, name string) string {
	return strings.NewReplacer("{org}", org, "{name}", name).Replace(`
		SELECT ` + columns + ` FROM schemas
		WHERE organization_id = {org} AND (observed_name = {name} OR name = {name} OR (origin = 'registry' AND registry_schema = {name}))
		ORDER BY (observed_name IS NOT DISTINCT FROM {name}) DESC, (version = '') DESC, (removed_at IS NULL) DESC, registry_default DESC, updated_at DESC, id
		LIMIT 1`)
}

// Named resolves names in the telemetry (Discovery.NameFor) to schemas. One
// that is not in the catalogue answers itself without an id; one somebody
// deleted is absent.
func (s *Store) Named(ctx context.Context, orgID uuid.UUID, names []string) (map[string]Named, error) {
	out := map[string]Named{}
	if len(names) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT n.name, COALESCE(s.id::text, ''), COALESCE(s.name, n.name)
		FROM (SELECT DISTINCT unnest($2::text[]) AS name) n
		LEFT JOIN LATERAL (`+schemaByTelemetryName("id, name", "$1", "n.name")+`) s ON true
		WHERE s.id IS NOT NULL
		   OR NOT EXISTS (SELECT 1 FROM schema_ignored_names i WHERE i.organization_id = $1 AND i.name = n.name)`, orgID, names)
	if err != nil {
		return nil, fmt.Errorf("schemas by name: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var sent string
		var n Named
		if err := rows.Scan(&sent, &n.ID, &n.Name); err != nil {
			return nil, err
		}
		out[sent] = n
	}
	return out, rows.Err()
}

// ValuesOf is what the telemetry sends for the schemas with these names:
// values as they are, and folded the aliases, which match in any case.
func (s *Store) ValuesOf(ctx context.Context, orgID uuid.UUID, d Discovery, names []string) (exact, folded []string, err error) {
	rows, err := s.pool.Query(ctx, `
		SELECT unnest($2::text[])
		UNION
		SELECT x FROM schemas s, unnest(ARRAY[s.observed_name, NULLIF(s.registry_schema, '')]) x
		WHERE s.organization_id = $1 AND s.name = ANY($2) AND x IS NOT NULL`, orgID, names)
	if err != nil {
		return nil, nil, fmt.Errorf("schema values: %w", err)
	}
	defer rows.Close()
	var sent []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, nil, err
		}
		sent = append(sent, n)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	// A name can belong to another schema in the telemetry than the one it
	// is in the catalogue, after a rename; then it is not what was asked for.
	named, err := s.Named(ctx, orgID, sent)
	if err != nil {
		return nil, nil, err
	}
	for _, n := range sent {
		if got, ok := named[n]; !ok || !slices.Contains(names, got.Name) {
			continue
		}
		if d.NameFor(n) == n {
			exact = append(exact, n)
		}
		for alias, to := range d.Aliases {
			if to == n {
				folded = append(folded, alias)
			}
		}
	}
	slices.Sort(exact)
	slices.Sort(folded)
	return exact, folded, nil
}

// AnySeen says whether the telemetry names a message type on any of these
// services, in any environment. slice is as in LinksFor.
func (s *Store) AnySeen(ctx context.Context, orgID uuid.UUID, services []string, slice uuid.UUID) (bool, error) {
	names, err := s.SeenNames(ctx, orgID, services, slice, nil)
	return len(names) > 0, err
}

// SeenNames lists the schemas the telemetry names on these services, by name.
func (s *Store) SeenNames(ctx context.Context, orgID uuid.UUID, services []string, slice uuid.UUID, inEnvironment func(env string) bool) ([]string, error) {
	links, err := s.LinksFor(ctx, orgID, services, slice, inEnvironment)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, list := range links {
		for _, l := range list {
			if l.Observed {
				out = append(out, l.Name)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
