// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package configtransfer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/alerting"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/extlinks"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/payloadlinks"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/schemas"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/xregistry"
)

// ConflictError is a natural-key collision under ModeStrict. The
// handler maps it to 409; the transaction rolls back — by the
// atomicity contract the import then never happened.
type ConflictError struct {
	Section string
	Key     string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("configtransfer: %s %q already exists (strict mode)", e.Section, e.Key)
}

// ValidationError is a malformed or unresolvable bundle reference.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return "configtransfer: " + e.Msg }

// Import applies a bundle to the org. THE CALLER OWNS THE TRANSACTION:
// wrap this in exactly one pgx.Tx and commit only on nil error (or roll
// back unconditionally for a dry run). Nothing in here commits, saves
// points, or writes outside tx — that is what makes a failed import
// indistinguishable from no import.
func Import(ctx context.Context, tx pgx.Tx, orgID string, b *Bundle, opts Options, rep *Report) error {
	if b.FormatVersion != FormatVersion {
		return &ValidationError{Msg: fmt.Sprintf("bundle format_version %d, this cell supports %d", b.FormatVersion, FormatVersion)}
	}
	if opts.Mode != ModeStrict && opts.Mode != ModeReplace {
		return &ValidationError{Msg: "mode must be strict or replace"}
	}
	rep.Mode = opts.Mode

	// One import at a time per org — same advisory-lock idiom as the
	// audit chain. Scoped to the transaction.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('configtransfer:' || $1::text))`, orgID); err != nil {
		return fmt.Errorf("configtransfer: lock: %w", err)
	}

	r := &resolver{ctx: ctx, tx: tx, org: orgID, opts: opts, rep: rep}

	type step struct {
		name string
		fn   func() error
	}
	// Dependency order — referenced objects import before referrers.
	steps := []step{
		{"tags", r.importTags(b.Sections.Tags)},
		{"metadata_fields", r.importFields(b.Sections.MetadataFields)},
		{"schema_registries", r.importSchemaRegistries(b.Sections.SchemaRegistries)},
		{"schemas", r.importSchemas(b.Sections.Schemas)},
		{"maps", r.importMaps(b.Sections.Maps)},
		{"system_types", r.importSystemTypes(b.Sections.SystemTypes)},
		{"systems", r.importSystems(b.Sections.Systems)},
		{"service_facets", r.importFacets(b.Sections.ServiceFacets, b.Sections.FacetMappings, b.Sections.FacetOverrides)},
		{"groups", r.importGroups(b.Sections.Groups)},
		{"notification_channels", r.importChannels(b.Sections.Channels)},
		{"notification_profiles", r.importProfiles(b.Sections.Profiles)},
		{"integrations", r.importIntegrations(b.Sections.Integrations)},
		{"access_policies", r.importPolicies(b.Sections.AccessPolicies)},
		{"service_config", r.importServiceConfig(b.Sections.ServiceMetadata, b.Sections.ServiceTags, b.Sections.ServiceSchemas, b.Sections.ServiceLinks)},
		{"message_views", r.importMessageViews(b.Sections.MessageViews)},
		{"monitoring_templates", r.importTemplates(b.Sections.Templates)},
		{"alert_rules", r.importAlertRules(b.Sections.AlertRules)},
		{"dashboards", r.importDashboards(b.Sections.Dashboards)},
		{"cell_settings", r.importCellSettings(b.Sections.CellSettings)},
		{"payload_links", r.importPayloadLinks(b.Sections.PayloadLinks)},
		{"schema_discovery", r.importSchemaDiscovery(b.Sections.SchemaDiscovery)},
	}
	for _, s := range steps {
		if err := s.fn(); err != nil {
			return fmt.Errorf("configtransfer: import %s: %w", s.name, err)
		}
	}
	return nil
}

// resolver carries the transaction plus natural-key → id maps that fill
// as sections import. Lookups fall back to the target org's existing
// rows, so a bundle may reference objects that already live there.
type resolver struct {
	ctx  context.Context
	tx   pgx.Tx
	org  string
	opts Options
	rep  *Report

	tags     map[string]string
	fields   map[string]string
	schemas  map[string]string
	groups   map[string]string
	systems  map[string]string
	integs   map[string]string
	channels map[string]string
	profiles map[string]string
	// skippedChannels are the bundle's channels the target does not take
	// (email, when its email is turned off). References to them are left
	// out rather than failing the import as dangling.
	skippedChannels map[string]bool
}

// lookup resolves a natural key: imported map first, then the target
// org. A miss is a validation error — dangling references must not
// survive an import.
func (r *resolver) lookup(kind string, m map[string]string, key, query string, args ...any) (string, error) {
	if id, ok := m[key]; ok {
		return id, nil
	}
	var id string
	err := r.tx.QueryRow(r.ctx, query, args...).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", &ValidationError{Msg: fmt.Sprintf("%s %q referenced but not found in bundle or target org", kind, key)}
	}
	if err != nil {
		return "", err
	}
	m[key] = id
	return id, nil
}

func (r *resolver) tag(slug string) (string, error) {
	if r.tags == nil {
		r.tags = map[string]string{}
	}
	return r.lookup("tag", r.tags, slug, `SELECT id FROM tags WHERE organization_id=$1 AND slug=$2`, r.org, slug)
}
func (r *resolver) field(key string) (string, error) {
	if r.fields == nil {
		r.fields = map[string]string{}
	}
	return r.lookup("metadata field", r.fields, key, `SELECT id FROM metadata_fields WHERE organization_id=$1 AND key=$2`, r.org, key)
}
func (r *resolver) schema(nk string) (string, error) {
	if r.schemas == nil {
		r.schemas = map[string]string{}
	}
	name, version := nk, ""
	if i := strings.LastIndex(nk, "@"); i > 0 {
		name, version = nk[:i], nk[i+1:]
	}
	return r.lookup("schema", r.schemas, nk, `SELECT id FROM schemas WHERE organization_id=$1 AND name=$2 AND COALESCE(version,'')=$3`, r.org, name, version)
}
func (r *resolver) group(slug string) (string, error) {
	if r.groups == nil {
		r.groups = map[string]string{}
	}
	return r.lookup("group", r.groups, slug, `SELECT id FROM groups WHERE org_id=$1 AND slug=$2`, r.org, slug)
}
func (r *resolver) system(name string) (string, error) {
	if r.systems == nil {
		r.systems = map[string]string{}
	}
	return r.lookup("system", r.systems, name, `SELECT id FROM systems WHERE org_id=$1 AND name=$2`, r.org, name)
}
func (r *resolver) integration(slug string) (string, error) {
	if r.integs == nil {
		r.integs = map[string]string{}
	}
	return r.lookup("integration", r.integs, slug, `SELECT id FROM integrations WHERE organization_id=$1 AND slug=$2`, r.org, slug)
}
func (r *resolver) channel(name string) (string, error) {
	if r.channels == nil {
		r.channels = map[string]string{}
	}
	return r.lookup("notification channel", r.channels, name, `SELECT id FROM notification_channels WHERE organization_id=$1 AND name=$2`, r.org, name)
}

// withoutKeys returns a channel config minus keys. An empty config stays
// empty.
func withoutKeys(cfg json.RawMessage, keys []string) (json.RawMessage, error) {
	if len(cfg) == 0 {
		return cfg, nil
	}
	var m map[string]any
	if err := json.Unmarshal(cfg, &m); err != nil {
		return nil, err
	}
	for k := range m {
		if slices.Contains(keys, k) {
			delete(m, k)
		}
	}
	return json.Marshal(m)
}

func (r *resolver) profile(name string) (string, error) {
	if r.profiles == nil {
		r.profiles = map[string]string{}
	}
	return r.lookup("notification profile", r.profiles, name, `SELECT id FROM notification_profiles WHERE organization_id=$1 AND name=$2`, r.org, name)
}

// upsert is the shared collision protocol: find an existing row by the
// natural-key query. strict + found → ConflictError. replace + found →
// run update, count updated. Not found → run insert, count created.
// Child collections of an updated parent are replaced wholesale by the
// caller — "the bundle wins for this object"; org-level objects the
// bundle doesn't mention are never touched.
func (r *resolver) upsert(sec *SectionReport, section, key, findQ string, findArgs []any,
	insert func() (string, error), update func(id string) error) (string, error) {
	var id string
	err := r.tx.QueryRow(r.ctx, findQ, findArgs...).Scan(&id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		nid, ierr := insert()
		if ierr != nil {
			return "", ierr
		}
		sec.Created++
		return nid, nil
	case err != nil:
		return "", err
	default:
		if r.opts.Mode == ModeStrict {
			return "", &ConflictError{Section: section, Key: key}
		}
		if err := update(id); err != nil {
			return "", err
		}
		sec.Updated++
		return id, nil
	}
}

func jsonArg(m json.RawMessage) any {
	if len(m) == 0 {
		return nil
	}
	return string(m)
}

// ── sections ─────────────────────────────────────────────────────────

func (r *resolver) importTags(tags []Tag) func() error {
	return func() error {
		sec := r.rep.section("tags")
		defer r.rep.save("tags", sec)
		if r.tags == nil {
			r.tags = map[string]string{}
		}
		for _, t := range tags {
			id, err := r.upsert(sec, "tag", t.Slug,
				`SELECT id FROM tags WHERE organization_id=$1 AND slug=$2`, []any{r.org, t.Slug},
				func() (string, error) {
					var id string
					err := r.tx.QueryRow(r.ctx, `INSERT INTO tags (organization_id, slug, name, color) VALUES ($1,$2,$3,$4) RETURNING id`,
						r.org, t.Slug, t.Name, t.Color).Scan(&id)
					return id, err
				},
				func(id string) error {
					_, err := r.tx.Exec(r.ctx, `UPDATE tags SET name=$2, color=$3, updated_at=now() WHERE id=$1`, id, t.Name, t.Color)
					return err
				})
			if err != nil {
				return err
			}
			r.tags[t.Slug] = id
		}
		return nil
	}
}

func (r *resolver) importFields(fields []MetadataField) func() error {
	return func() error {
		sec := r.rep.section("metadata_fields")
		defer r.rep.save("metadata_fields", sec)
		if r.fields == nil {
			r.fields = map[string]string{}
		}
		for _, f := range fields {
			id, err := r.upsert(sec, "metadata field", f.Key,
				`SELECT id FROM metadata_fields WHERE organization_id=$1 AND key=$2`, []any{r.org, f.Key},
				func() (string, error) {
					var id string
					err := r.tx.QueryRow(r.ctx, `
						INSERT INTO metadata_fields (organization_id, key, label, type, options, description,
						  applies_to_integration, applies_to_service, applies_to_system, required, system_type_key)
						VALUES ($1,$2,$3,$4,$5::jsonb,$6,$7,$8,$9,$10,$11) RETURNING id`,
						r.org, f.Key, f.Label, f.Type, jsonArg(f.Options), f.Description,
						f.AppliesToIntegration, f.AppliesToService, f.AppliesToSystem, f.Required, f.SystemTypeKey).Scan(&id)
					return id, err
				},
				func(id string) error {
					_, err := r.tx.Exec(r.ctx, `
						UPDATE metadata_fields SET label=$2, type=$3, options=$4::jsonb, description=$5,
						  applies_to_integration=$6, applies_to_service=$7, applies_to_system=$8, required=$9,
						  system_type_key=$10, updated_at=now() WHERE id=$1`,
						id, f.Label, f.Type, jsonArg(f.Options), f.Description,
						f.AppliesToIntegration, f.AppliesToService, f.AppliesToSystem, f.Required, f.SystemTypeKey)
					return err
				})
			if err != nil {
				return err
			}
			r.fields[f.Key] = id
		}
		return nil
	}
}

// importSchemaRegistries creates the connections, or updates the ones that
// go by the same name. The credential never travels: a connection that is
// here keeps its own unless the address is on another server now.
func (r *resolver) importSchemaRegistries(registries []SchemaRegistry) func() error {
	return func() error {
		sec := r.rep.section("schema_registries")
		defer r.rep.save("schema_registries", sec)
		for _, x := range registries {
			in := schemas.RegistryInput{
				Name: x.Name, Source: x.Source, URL: x.URL, Auth: x.Auth, AuthHeader: x.AuthHeader,
				Groups: x.Groups, AllowedHosts: x.AllowedHosts, IntervalMinutes: x.IntervalMinutes,
			}
			// The two things a bundle never has are stood in for, so that the
			// rest is held to the same rules as in the API.
			if in.Auth != "" && in.Auth != schemas.RegistryAuthNone {
				in.Secret = new(string)
				*in.Secret = "-"
			}
			if in.Source == schemas.RegistryUpload {
				in.Document = new(string)
			}
			in, err := in.Normalize(nil)
			if err != nil {
				return &ValidationError{Msg: fmt.Sprintf("schema registry %q: %v", x.Name, err)}
			}
			id, err := r.upsert(sec, "schema registry", in.Name,
				`SELECT id FROM schema_registries WHERE organization_id=$1 AND name=$2`, []any{r.org, in.Name},
				func() (string, error) {
					var id string
					err := r.tx.QueryRow(r.ctx, `
						INSERT INTO schema_registries (organization_id, name, source, url, auth, auth_header, groups, allowed_hosts, interval_minutes)
						VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING id`,
						r.org, in.Name, in.Source, in.URL, in.Auth, in.AuthHeader, in.Groups, in.AllowedHosts, in.IntervalMinutes).Scan(&id)
					return id, err
				},
				func(id string) error {
					var url string
					if err := r.tx.QueryRow(r.ctx, `SELECT url FROM schema_registries WHERE id=$1`, id).Scan(&url); err != nil {
						return err
					}
					_, err := r.tx.Exec(r.ctx, `
						UPDATE schema_registries SET source=$2, url=$3, auth=$4, auth_header=$5, groups=$6, allowed_hosts=$7, interval_minutes=$8,
						       auth_secret = CASE WHEN $9 THEN auth_secret ELSE '' END,
						       document = CASE WHEN $2 = 'upload' THEN document END, updated_at=clock_timestamp()
						WHERE id=$1`,
						id, in.Source, in.URL, in.Auth, in.AuthHeader, in.Groups, in.AllowedHosts, in.IntervalMinutes,
						in.Auth != schemas.RegistryAuthNone && xregistry.SameOrigin(url, in.URL))
					return err
				})
			if err != nil {
				return err
			}
			var noSecret, noDocument bool
			if err := r.tx.QueryRow(r.ctx, `
				SELECT auth <> 'none' AND auth_secret = '', source = 'upload' AND document IS NULL FROM schema_registries WHERE id=$1`, id).Scan(&noSecret, &noDocument); err != nil {
				return err
			}
			if noSecret {
				r.rep.NeedsCredentials = append(r.rep.NeedsCredentials, in.Name)
			}
			if noDocument {
				r.rep.warnf("schema registry %q reads an uploaded document, which is not in the bundle: upload it again to keep its schemas up to date", in.Name)
			}
		}
		return nil
	}
}

// setRegistryRef ties a schema that was just created to the registry it
// comes from, which the next sync then brings up to date.
func (r *resolver) setRegistryRef(id string, s Schema) error {
	if s.Origin != schemas.OriginRegistry {
		return nil
	}
	if s.Registry == nil {
		return &ValidationError{Msg: fmt.Sprintf("schema %q: one from a registry needs registry", schemaNK(s.Name, s.Version))}
	}
	_, err := r.tx.Exec(r.ctx, `
		UPDATE schemas SET registry_id = (SELECT x.id FROM schema_registries x WHERE x.organization_id=$1 AND x.name=$3),
		       registry_group=$4, registry_schema=$5, registry_format=$6, registry_url=$7, registry_default=$8,
		       removed_at = CASE WHEN $9 THEN now() END
		WHERE id=$2`, r.org, id, s.Registry.Name, s.Registry.Group, s.Registry.Schema, s.Registry.Format, s.Registry.URL, s.Registry.Default, s.Registry.Removed)
	return err
}

func (r *resolver) importSchemas(schemas []Schema) func() error {
	return func() error {
		sec := r.rep.section("schemas")
		defer r.rep.save("schemas", sec)
		if r.schemas == nil {
			r.schemas = map[string]string{}
		}
		for _, s := range schemas {
			nk := schemaNK(s.Name, s.Version)
			id, err := r.upsert(sec, "schema", nk,
				`SELECT id FROM schemas WHERE organization_id=$1 AND name=$2 AND COALESCE(version,'')=$3`,
				[]any{r.org, s.Name, s.Version},
				func() (string, error) {
					var id string
					err := r.tx.QueryRow(r.ctx, `
						INSERT INTO schemas (organization_id, name, version, kind, description, format, content, origin, source_attribute)
						VALUES ($1,$2,$3,COALESCE(NULLIF($4,''),'schema'),$5,$6,$7,COALESCE(NULLIF($8,''),'manual'),$9) RETURNING id`,
						r.org, s.Name, s.Version, s.Kind, s.Description, s.Format, s.Content, s.Origin, s.SourceAttribute).Scan(&id)
					if err != nil {
						return id, err
					}
					if err := r.setRegistryRef(id, s); err != nil {
						return id, err
					}
					return id, r.setObservedName(id, s.ObservedName)
				},
				func(id string) error {
					_, err := r.tx.Exec(r.ctx, `
						UPDATE schemas SET kind=COALESCE(NULLIF($2,''),'schema'), description=$3, format=$4, content=$5, updated_at=now()
						WHERE id=$1 AND origin <> 'registry'`, // what a registry keeps here is its own
						id, s.Kind, s.Description, s.Format, s.Content)
					if err != nil {
						return err
					}
					return r.setObservedName(id, s.ObservedName)
				})
			if err != nil {
				return err
			}
			r.schemas[nk] = id
		}
		return nil
	}
}

// setObservedName gives a schema the name telemetry knows it by, unless it
// has one here already or another schema here goes by that name.
func (r *resolver) setObservedName(id, name string) error {
	if name == "" {
		return nil
	}
	_, err := r.tx.Exec(r.ctx, `
		UPDATE schemas SET observed_name=$3
		WHERE id=$2 AND observed_name IS NULL
		  AND NOT EXISTS (SELECT 1 FROM schemas WHERE organization_id=$1 AND observed_name=$3)`, r.org, id, name)
	return err
}

func (r *resolver) importMaps(maps []MapDef) func() error {
	return func() error {
		sec := r.rep.section("maps")
		defer r.rep.save("maps", sec)
		for _, m := range maps {
			var fromID, toID any
			if m.FromSchema != nil {
				id, err := r.schema(*m.FromSchema)
				if err != nil {
					return err
				}
				fromID = id
			}
			if m.ToSchema != nil {
				id, err := r.schema(*m.ToSchema)
				if err != nil {
					return err
				}
				toID = id
			}
			nk := schemaNK(m.Name, m.Version)
			_, err := r.upsert(sec, "map", nk,
				`SELECT id FROM maps WHERE organization_id=$1 AND name=$2 AND COALESCE(version,'')=$3`,
				[]any{r.org, m.Name, m.Version},
				func() (string, error) {
					var id string
					err := r.tx.QueryRow(r.ctx, `
						INSERT INTO maps (organization_id, name, version, description, format, content, from_schema_id, to_schema_id)
						VALUES ($1,$2,NULLIF($3,''),$4,$5,$6,$7,$8) RETURNING id`,
						r.org, m.Name, m.Version, m.Description, m.Format, m.Content, fromID, toID).Scan(&id)
					return id, err
				},
				func(id string) error {
					_, err := r.tx.Exec(r.ctx, `
						UPDATE maps SET description=$2, format=$3, content=$4, from_schema_id=$5, to_schema_id=$6, updated_at=now() WHERE id=$1`,
						id, m.Description, m.Format, m.Content, fromID, toID)
					return err
				})
			if err != nil {
				return err
			}
		}
		return nil
	}
}

func (r *resolver) importSystemTypes(types []SystemType) func() error {
	return func() error {
		sec := r.rep.section("system_types")
		defer r.rep.save("system_types", sec)
		for _, t := range types {
			_, err := r.upsert(sec, "system type", t.Key,
				`SELECT id FROM system_types WHERE org_id=$1 AND key=$2`, []any{r.org, t.Key},
				func() (string, error) {
					var id string
					err := r.tx.QueryRow(r.ctx, `
						INSERT INTO system_types (org_id, key, label, is_system, detect_prefixes, detect_span_attrs, checks)
						VALUES ($1,$2,$3,$4,COALESCE($5::jsonb,'[]'::jsonb),COALESCE($6::jsonb,'[]'::jsonb),COALESCE($7::jsonb,'[]'::jsonb)) RETURNING id`,
						r.org, t.Key, t.Label, t.IsSystem, jsonArg(t.DetectPrefixes), jsonArg(t.DetectSpanAttrs), jsonArg(t.Checks)).Scan(&id)
					return id, err
				},
				func(id string) error {
					_, err := r.tx.Exec(r.ctx, `
						UPDATE system_types SET label=$2, is_system=$3, detect_prefixes=COALESCE($4::jsonb,'[]'::jsonb),
						  detect_span_attrs=COALESCE($5::jsonb,'[]'::jsonb),
						  checks=COALESCE($6::jsonb,'[]'::jsonb), updated_at=now() WHERE id=$1`,
						id, t.Label, t.IsSystem, jsonArg(t.DetectPrefixes), jsonArg(t.DetectSpanAttrs), jsonArg(t.Checks))
					return err
				})
			if err != nil {
				return err
			}
		}
		return nil
	}
}

func (r *resolver) importSystems(systems []System) func() error {
	return func() error {
		sec := r.rep.section("systems")
		defer r.rep.save("systems", sec)
		if r.systems == nil {
			r.systems = map[string]string{}
		}
		for _, s := range systems {
			id, err := r.upsert(sec, "system", s.Name,
				`SELECT id FROM systems WHERE org_id=$1 AND name=$2`, []any{r.org, s.Name},
				func() (string, error) {
					var id string
					err := r.tx.QueryRow(r.ctx, `
						INSERT INTO systems (org_id, name, type_key, description, badge_public)
						VALUES ($1,$2,$3,$4,$5) RETURNING id`,
						r.org, s.Name, s.TypeKey, s.Description, s.BadgePublic).Scan(&id)
					return id, err
				},
				func(id string) error {
					_, err := r.tx.Exec(r.ctx, `
						UPDATE systems SET type_key=$2, description=$3, badge_public=$4, updated_at=now() WHERE id=$1`,
						id, s.TypeKey, s.Description, s.BadgePublic)
					return err
				})
			if err != nil {
				return err
			}
			r.systems[s.Name] = id
			if len(s.Metadata) > 0 {
				if _, err := r.tx.Exec(r.ctx, `DELETE FROM system_metadata WHERE system_id=$1`, id); err != nil {
					return err
				}
				for k, v := range s.Metadata {
					fid, err := r.field(k)
					if err != nil {
						return err
					}
					if _, err := r.tx.Exec(r.ctx,
						`INSERT INTO system_metadata (system_id, field_id, value) VALUES ($1,$2,$3)`, id, fid, v); err != nil {
						return err
					}
				}
			}
			// Like metadata: a bundle without links leaves the target's alone.
			if len(s.Links) > 0 {
				if err := r.replaceLinks("system_id", id, s.Links); err != nil {
					return err
				}
			}
		}
		return nil
	}
}

func (r *resolver) importFacets(facets []ServiceFacet, mappings []FacetMapping, overrides []FacetOverride) func() error {
	return func() error {
		sec := r.rep.section("service_facets")
		defer r.rep.save("service_facets", sec)
		for _, f := range facets {
			_, err := r.upsert(sec, "service facet", f.Slug,
				`SELECT id FROM service_facets WHERE org_id=$1 AND slug=$2`, []any{r.org, f.Slug},
				func() (string, error) {
					var id string
					err := r.tx.QueryRow(r.ctx,
						`INSERT INTO service_facets (org_id, slug, name, description) VALUES ($1,$2,$3,$4) RETURNING id`,
						r.org, f.Slug, f.Name, f.Description).Scan(&id)
					return id, err
				},
				func(id string) error {
					_, err := r.tx.Exec(r.ctx, `UPDATE service_facets SET name=$2, description=$3, updated_at=now() WHERE id=$1`, id, f.Name, f.Description)
					return err
				})
			if err != nil {
				return err
			}
		}
		for _, m := range mappings {
			key := strings.Join([]string{m.ServiceName, m.AttributeSource, m.AttributeKey, m.MatchOperator, m.MatchValue}, "|")
			_, err := r.upsert(sec, "facet mapping", key,
				`SELECT id FROM service_facet_mappings WHERE organization_id=$1 AND service_name=$2
				   AND attribute_source::text=$3 AND attribute_key=$4 AND match_operator::text=$5 AND match_value=$6`,
				[]any{r.org, m.ServiceName, m.AttributeSource, m.AttributeKey, m.MatchOperator, m.MatchValue},
				func() (string, error) {
					var id string
					err := r.tx.QueryRow(r.ctx, `
						INSERT INTO service_facet_mappings (organization_id, service_name, attribute_source, attribute_key,
						  match_operator, match_value, set_io_kind, set_io_role)
						VALUES ($1,$2,$3::facet_mapping_attr_source,$4,$5::facet_mapping_operator,$6,NULLIF($7,''),NULLIF($8,'')) RETURNING id`,
						r.org, m.ServiceName, m.AttributeSource, m.AttributeKey, m.MatchOperator, m.MatchValue, m.SetIOKind, m.SetIORole).Scan(&id)
					return id, err
				},
				func(id string) error {
					_, err := r.tx.Exec(r.ctx,
						`UPDATE service_facet_mappings SET set_io_kind=NULLIF($2,''), set_io_role=NULLIF($3,''), updated_at=now() WHERE id=$1`,
						id, m.SetIOKind, m.SetIORole)
					return err
				})
			if err != nil {
				return err
			}
		}
		for _, o := range overrides {
			key := o.ServiceName + "|" + o.FacetSlug
			_, err := r.upsert(sec, "facet override", key,
				`SELECT id FROM service_facet_overrides WHERE organization_id=$1 AND service_name=$2 AND facet_slug=$3`,
				[]any{r.org, o.ServiceName, o.FacetSlug},
				func() (string, error) {
					var id string
					err := r.tx.QueryRow(r.ctx, `
						INSERT INTO service_facet_overrides (organization_id, service_name, facet_slug, action)
						VALUES ($1,$2,$3,$4::service_facet_override_action) RETURNING id`,
						r.org, o.ServiceName, o.FacetSlug, o.Action).Scan(&id)
					return id, err
				},
				func(id string) error {
					_, err := r.tx.Exec(r.ctx,
						`UPDATE service_facet_overrides SET action=$2::service_facet_override_action, updated_at=now() WHERE id=$1`, id, o.Action)
					return err
				})
			if err != nil {
				return err
			}
		}
		return nil
	}
}

func (r *resolver) importGroups(groups []Group) func() error {
	return func() error {
		sec := r.rep.section("groups")
		defer r.rep.save("groups", sec)
		if r.groups == nil {
			r.groups = map[string]string{}
		}
		matched, skipped := 0, 0
		for _, g := range groups {
			id, err := r.upsert(sec, "group", g.Slug,
				`SELECT id FROM groups WHERE org_id=$1 AND slug=$2`, []any{r.org, g.Slug},
				func() (string, error) {
					var id string
					err := r.tx.QueryRow(r.ctx,
						`INSERT INTO groups (org_id, slug, name, description) VALUES ($1,$2,$3,$4) RETURNING id`,
						r.org, g.Slug, g.Name, g.Description).Scan(&id)
					return id, err
				},
				func(id string) error {
					_, err := r.tx.Exec(r.ctx, `UPDATE groups SET name=$2, description=$3, updated_at=now() WHERE id=$1`, id, g.Name, g.Description)
					return err
				})
			if err != nil {
				return err
			}
			r.groups[g.Slug] = id
			if r.opts.MatchMembersByEmail {
				for _, m := range g.Members {
					tag, err := r.tx.Exec(r.ctx, `
						INSERT INTO group_members (user_id, group_id, role)
						SELECT u.id, $1, $3::text
						FROM users u JOIN org_members om ON om.user_id = u.id AND om.org_id = $2
						WHERE lower(u.email) = lower($4)
						ON CONFLICT (user_id, group_id) DO UPDATE SET role = EXCLUDED.role`,
						id, r.org, m.Role, m.Email)
					if err != nil {
						return err
					}
					if tag.RowsAffected() > 0 {
						matched++
					} else {
						skipped++
					}
				}
			} else if len(g.Members) > 0 {
				skipped += len(g.Members)
			}
		}
		if skipped > 0 {
			r.rep.warnf("teams: %d member(s) not attached (no matching user in the target org, or email matching disabled)", skipped)
		}
		_ = matched
		return nil
	}
}

func (r *resolver) importChannels(channels []Channel) func() error {
	return func() error {
		sec := r.rep.section("notification_channels")
		defer r.rep.save("notification_channels", sec)
		if r.channels == nil {
			r.channels = map[string]string{}
		}
		for _, c := range channels {
			if c.Kind == alerting.ChannelEmail && r.opts.EmailDisabled {
				if r.skippedChannels == nil {
					r.skippedChannels = map[string]bool{}
				}
				r.skippedChannels[c.Name] = true
				r.rep.warnf("notification channel %q not imported: email is turned off on this instance; rules and profiles that used it keep their other channels", c.Name)
				continue
			}
			if c.Kind == alerting.ChannelEmail && r.opts.Managed {
				cfg, err := withoutKeys(c.Config, alerting.ChannelTransportKeys())
				if err != nil {
					return &ValidationError{Msg: fmt.Sprintf("notification channel %q: config: %v", c.Name, err)}
				}
				c.Config = cfg
			}
			id, err := r.upsert(sec, "notification channel", c.Name,
				`SELECT id FROM notification_channels WHERE organization_id=$1 AND name=$2`, []any{r.org, c.Name},
				func() (string, error) {
					var id string
					err := r.tx.QueryRow(r.ctx, `
						INSERT INTO notification_channels (organization_id, name, kind, config)
						VALUES ($1,$2,$3,COALESCE($4::jsonb,'{}'::jsonb)) RETURNING id`,
						r.org, c.Name, c.Kind, jsonArg(c.Config)).Scan(&id)
					return id, err
				},
				func(id string) error {
					// A redacted bundle config must not clobber real
					// credentials already present in the target: only
					// non-secret-bearing kinds update config.
					if c.NeedsCredentials {
						return nil
					}
					_, err := r.tx.Exec(r.ctx,
						`UPDATE notification_channels SET kind=$2, config=COALESCE($3::jsonb,'{}'::jsonb), updated_at=now() WHERE id=$1`,
						id, c.Kind, jsonArg(c.Config))
					return err
				})
			if err != nil {
				return err
			}
			r.channels[c.Name] = id
			if c.NeedsCredentials {
				r.rep.NeedsCredentials = append(r.rep.NeedsCredentials, c.Name)
			}
		}
		return nil
	}
}

func (r *resolver) importProfiles(profiles []Profile) func() error {
	return func() error {
		sec := r.rep.section("notification_profiles")
		defer r.rep.save("notification_profiles", sec)
		if r.profiles == nil {
			r.profiles = map[string]string{}
		}
		for _, p := range profiles {
			var gid any
			if p.Group != nil {
				id, err := r.group(*p.Group)
				if err != nil {
					return err
				}
				gid = id
			}
			id, err := r.upsert(sec, "notification profile", p.Name,
				`SELECT id FROM notification_profiles WHERE organization_id=$1 AND name=$2`, []any{r.org, p.Name},
				func() (string, error) {
					var id string
					// notification_profiles has no id default — mint one here.
					err := r.tx.QueryRow(r.ctx, `
						INSERT INTO notification_profiles (id, organization_id, group_id, name, grouping, renotify_minutes, is_default,
						  environment_mode, environments)
						VALUES (gen_random_uuid(),$1,$2,$3,NULLIF($4,''),$5,$6,COALESCE(NULLIF($7,''),'any'),COALESCE($8::text[],'{}')) RETURNING id`,
						r.org, gid, p.Name, p.Grouping, p.RenotifyMinutes, p.IsDefault, p.EnvironmentMode, p.Environments).Scan(&id)
					return id, err
				},
				func(id string) error {
					_, err := r.tx.Exec(r.ctx, `
						UPDATE notification_profiles SET group_id=$2, grouping=NULLIF($3,''), renotify_minutes=$4,
						  is_default=$5, environment_mode=COALESCE(NULLIF($6,''),'any'), environments=COALESCE($7::text[],'{}'),
						  updated_at=now() WHERE id=$1`,
						id, gid, p.Grouping, p.RenotifyMinutes, p.IsDefault, p.EnvironmentMode, p.Environments)
					return err
				})
			if err != nil {
				return err
			}
			r.profiles[p.Name] = id
			if _, err := r.tx.Exec(r.ctx, `DELETE FROM notification_profile_channels WHERE profile_id=$1`, id); err != nil {
				return err
			}
			for _, cn := range p.Channels {
				if r.skippedChannels[cn] {
					continue
				}
				cid, err := r.channel(cn)
				if err != nil {
					return err
				}
				if _, err := r.tx.Exec(r.ctx,
					`INSERT INTO notification_profile_channels (profile_id, channel_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, id, cid); err != nil {
					return err
				}
			}
		}
		return nil
	}
}

func (r *resolver) importIntegrations(integrations []Integration) func() error {
	return func() error {
		sec := r.rep.section("integrations")
		defer r.rep.save("integrations", sec)
		if r.integs == nil {
			r.integs = map[string]string{}
		}
		for _, in := range integrations {
			var pid any
			if in.Profile != nil {
				id, err := r.profile(*in.Profile)
				if err != nil {
					return err
				}
				pid = id
			}
			id, err := r.upsert(sec, "integration", in.Slug,
				`SELECT id FROM integrations WHERE organization_id=$1 AND slug=$2`, []any{r.org, in.Slug},
				func() (string, error) {
					var id string
					err := r.tx.QueryRow(r.ctx, `
						INSERT INTO integrations (organization_id, slug, name, description, badge_public, rule_match, notification_profile_id,
						  declared_environments, notify_unacknowledged_errors)
						VALUES ($1,$2,$3,$4,$5,COALESCE(NULLIF($6,''),'any'),$7,COALESCE($8::text[],'{}'),$9) RETURNING id`,
						r.org, in.Slug, in.Name, in.Description, in.BadgePublic, in.RuleMatch, pid, in.DeclaredEnvironments, in.NotifyUnacknowledgedErrors).Scan(&id)
					return id, err
				},
				func(id string) error {
					_, err := r.tx.Exec(r.ctx, `
						UPDATE integrations SET name=$2, description=$3, badge_public=$4, rule_match=COALESCE(NULLIF($5,''),'any'), notification_profile_id=$6,
						  declared_environments=COALESCE($7::text[],'{}'), notify_unacknowledged_errors=$8, updated_at=now() WHERE id=$1`,
						id, in.Name, in.Description, in.BadgePublic, in.RuleMatch, pid, in.DeclaredEnvironments, in.NotifyUnacknowledgedErrors)
					return err
				})
			if err != nil {
				return err
			}
			r.integs[in.Slug] = id

			// Child collections: bundle wins for this integration.
			if _, err := r.tx.Exec(r.ctx, `DELETE FROM integration_matchers WHERE integration_id=$1`, id); err != nil {
				return err
			}
			for _, m := range in.Matchers {
				if _, err := r.tx.Exec(r.ctx, `
					INSERT INTO integration_matchers (integration_id, attribute, operator, value, match_group, include_descendants, member)
					VALUES ($1,$2,$3::matcher_operator,$4,$5,$6,$7)`,
					id, m.Attribute, m.Operator, m.Value, m.MatchGroup, m.IncludeDescendants, m.Member); err != nil {
					return err
				}
			}
			if _, err := r.tx.Exec(r.ctx, `DELETE FROM integration_tags WHERE integration_id=$1`, id); err != nil {
				return err
			}
			for _, slug := range in.Tags {
				tid, err := r.tag(slug)
				if err != nil {
					return err
				}
				if _, err := r.tx.Exec(r.ctx,
					`INSERT INTO integration_tags (integration_id, tag_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, id, tid); err != nil {
					return err
				}
			}
			if _, err := r.tx.Exec(r.ctx, `DELETE FROM integration_sources WHERE integration_id=$1`, id); err != nil {
				return err
			}
			for pos, s := range in.Sources {
				origin := s.Origin
				if s.OriginKind == "system" {
					sid, err := r.system(s.Origin)
					if err != nil {
						return err
					}
					origin = sid
				}
				conds := s.Conditions
				if conds == nil {
					conds = []SourceCondition{}
				}
				rawConds, err := json.Marshal(conds)
				if err != nil {
					return err
				}
				names := s.MetricNames
				if names == nil {
					names = []string{}
				}
				if _, err := r.tx.Exec(r.ctx, `
					INSERT INTO integration_sources (integration_id, signal, origin_kind, origin, conditions, metric_names, position)
					VALUES ($1,$2,$3,$4,$5::jsonb,$6,$7)`,
					id, s.Signal, s.OriginKind, origin, string(rawConds), names, pos); err != nil {
					return err
				}
			}
			if err := r.replaceLinks("integration_id", id, in.Links); err != nil {
				return err
			}
			if _, err := r.tx.Exec(r.ctx, `DELETE FROM integration_metadata WHERE integration_id=$1`, id); err != nil {
				return err
			}
			for k, v := range in.Metadata {
				fid, err := r.field(k)
				if err != nil {
					return err
				}
				if _, err := r.tx.Exec(r.ctx,
					`INSERT INTO integration_metadata (integration_id, field_id, value) VALUES ($1,$2,$3)`, id, fid, v); err != nil {
					return err
				}
			}
		}
		return nil
	}
}

func (r *resolver) importPolicies(policies []AccessPolicy) func() error {
	return func() error {
		sec := r.rep.section("access_policies")
		defer r.rep.save("access_policies", sec)
		for _, p := range policies {
			gid, err := r.group(p.Group)
			if err != nil {
				return err
			}
			var integID, sysID any
			if p.TargetIntegration != nil {
				id, err := r.integration(*p.TargetIntegration)
				if err != nil {
					return err
				}
				integID = id
			}
			if p.TargetSystem != nil {
				id, err := r.system(*p.TargetSystem)
				if err != nil {
					return err
				}
				sysID = id
			}
			// Pseudo natural key: group + kind + targets + conditions.
			key := strings.Join([]string{p.Group, p.Kind, deref(p.TargetServiceName), deref(p.TargetIntegration),
				deref(p.TargetSystem), deref(p.TargetSystemKind), string(p.AttributeMatch), string(p.Conditions)}, "|")
			_, err = r.upsert(sec, "access policy", key,
				`SELECT id FROM group_access_policies
				 WHERE group_id=$1 AND kind=$2
				   AND COALESCE(target_service_name,'') = COALESCE($3,'')
				   AND COALESCE(target_integration_id::text,'') = COALESCE($4::text,'')
				   AND COALESCE(target_system_id::text,'') = COALESCE($5::text,'')
				   AND COALESCE(target_system_kind,'') = COALESCE($6,'')
				   AND COALESCE(attribute_match::text,'null') = COALESCE(NULLIF($7,'')::jsonb::text,'null')
				   AND COALESCE(conditions::text,'null') = COALESCE(NULLIF($8,'')::jsonb::text,'null')`,
				[]any{gid, p.Kind, p.TargetServiceName, integID, sysID, p.TargetSystemKind, string(p.AttributeMatch), string(p.Conditions)},
				func() (string, error) {
					var id string
					err := r.tx.QueryRow(r.ctx, `
						INSERT INTO group_access_policies (group_id, kind, target_service_name, target_integration_id,
						  attribute_match, target_system_kind, conditions, target_system_id, signals)
						VALUES ($1,$2,$3,$4,NULLIF($5,'')::jsonb,$6,NULLIF($7,'')::jsonb,$8,$9) RETURNING id`,
						gid, p.Kind, p.TargetServiceName, integID, string(p.AttributeMatch),
						p.TargetSystemKind, string(p.Conditions), sysID, p.Signals).Scan(&id)
					return id, err
				},
				func(id string) error {
					_, err := r.tx.Exec(r.ctx, `UPDATE group_access_policies SET signals=$2 WHERE id=$1`, id, p.Signals)
					return err
				})
			if err != nil {
				return err
			}
		}
		return nil
	}
}

func (r *resolver) importServiceConfig(meta []ServiceMetadata, tags []ServiceTag, schemas []ServiceSchema, links []ServiceLinks) func() error {
	return func() error {
		sec := r.rep.section("service_config")
		defer r.rep.save("service_config", sec)
		for _, m := range meta {
			_, err := r.upsert(sec, "service metadata", m.ServiceName,
				`SELECT service_name FROM service_metadata WHERE organization_id=$1 AND service_name=$2`,
				[]any{r.org, m.ServiceName},
				func() (string, error) {
					_, err := r.tx.Exec(r.ctx, `
						INSERT INTO service_metadata (organization_id, service_name, description, owner, on_call, team, repository, runbook_url)
						VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
						r.org, m.ServiceName, m.Description, m.Owner, m.OnCall, m.Team, m.Repository, m.RunbookURL)
					return m.ServiceName, err
				},
				func(string) error {
					_, err := r.tx.Exec(r.ctx, `
						UPDATE service_metadata SET description=$3, owner=$4, on_call=$5, team=$6, repository=$7, runbook_url=$8, updated_at=now()
						WHERE organization_id=$1 AND service_name=$2`,
						r.org, m.ServiceName, m.Description, m.Owner, m.OnCall, m.Team, m.Repository, m.RunbookURL)
					return err
				})
			if err != nil {
				return err
			}
			if len(m.Extras) > 0 {
				if _, err := r.tx.Exec(r.ctx,
					`DELETE FROM service_metadata_extras WHERE organization_id=$1 AND service_name=$2`, r.org, m.ServiceName); err != nil {
					return err
				}
				for k, v := range m.Extras {
					fid, err := r.field(k)
					if err != nil {
						return err
					}
					if _, err := r.tx.Exec(r.ctx, `
						INSERT INTO service_metadata_extras (organization_id, service_name, field_id, value)
						VALUES ($1,$2,$3,$4)`, r.org, m.ServiceName, fid, v); err != nil {
						return err
					}
				}
			}
		}
		for _, t := range tags {
			tid, err := r.tag(t.Tag)
			if err != nil {
				return err
			}
			ct, err := r.tx.Exec(r.ctx, `
				INSERT INTO service_tags (organization_id, service_name, tag_id)
				VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, r.org, t.ServiceName, tid)
			if err != nil {
				return err
			}
			if ct.RowsAffected() > 0 {
				sec.Created++
			}
		}
		for _, l := range links {
			if err := r.replaceLinks("service_name", l.ServiceName, l.Links); err != nil {
				return err
			}
		}
		// The links of one service in one direction are one object: a
		// replace sets them to the bundle's, as it does a parent's children.
		for i := 0; i < len(schemas); {
			svc, dir := schemas[i].ServiceName, schemas[i].Direction
			var ids []string
			for ; i < len(schemas) && schemas[i].ServiceName == svc && schemas[i].Direction == dir; i++ {
				sid, err := r.schema(schemas[i].Schema)
				if err != nil {
					return err
				}
				ids = append(ids, sid)
			}
			link := func() error {
				_, err := r.tx.Exec(r.ctx, `
					INSERT INTO service_schemas (organization_id, service_name, direction, schema_id)
					SELECT $1, $2, $3, unnest($4::uuid[]) ON CONFLICT DO NOTHING`, r.org, svc, dir, ids)
				return err
			}
			_, err := r.upsert(sec, "service schema", svc+"|"+dir,
				`SELECT service_name FROM service_schemas WHERE organization_id=$1 AND service_name=$2 AND direction=$3 LIMIT 1`,
				[]any{r.org, svc, dir},
				func() (string, error) { return svc, link() },
				func(string) error {
					if _, err := r.tx.Exec(r.ctx, `
						DELETE FROM service_schemas WHERE organization_id=$1 AND service_name=$2 AND direction=$3`, r.org, svc, dir); err != nil {
						return err
					}
					return link()
				})
			if err != nil {
				return err
			}
		}
		return nil
	}
}

func (r *resolver) importMessageViews(views []MessageView) func() error {
	return func() error {
		sec := r.rep.section("message_views")
		defer r.rep.save("message_views", sec)
		for _, v := range views {
			var integID, gid any
			if v.ScopeIntegration != nil {
				id, err := r.integration(*v.ScopeIntegration)
				if err != nil {
					return err
				}
				integID = id
			}
			if v.Group != nil {
				id, err := r.group(*v.Group)
				if err != nil {
					return err
				}
				gid = id
			}
			_, err := r.upsert(sec, "message view", v.Name,
				`SELECT id FROM message_views WHERE organization_id=$1 AND shared AND name=$2`, []any{r.org, v.Name},
				func() (string, error) {
					var id string
					err := r.tx.QueryRow(r.ctx, `
						INSERT INTO message_views (organization_id, owner_user_id, name, description, pinned, shared, filters, scope_integration_id, scope_service_id, group_id)
						VALUES ($1,$2,$3,$4,$5,true,COALESCE($6::jsonb,'{}'::jsonb),$7,$8,$9) RETURNING id`,
						r.org, r.opts.ActorUserID, v.Name, v.Description, v.Pinned, jsonArg(v.Filters), integID, v.ScopeServiceID, gid).Scan(&id)
					return id, err
				},
				func(id string) error {
					_, err := r.tx.Exec(r.ctx, `
						UPDATE message_views SET description=$2, pinned=$3, filters=COALESCE($4::jsonb,'{}'::jsonb),
						  scope_integration_id=$5, scope_service_id=$6, group_id=$7, updated_at=now() WHERE id=$1`,
						id, v.Description, v.Pinned, jsonArg(v.Filters), integID, v.ScopeServiceID, gid)
					return err
				})
			if err != nil {
				return err
			}
		}
		return nil
	}
}

func (r *resolver) importTemplates(templates []Template) func() error {
	return func() error {
		sec := r.rep.section("monitoring_templates")
		defer r.rep.save("monitoring_templates", sec)
		for _, t := range templates {
			_, err := r.upsert(sec, "monitoring template", t.Name,
				`SELECT id FROM monitoring_templates WHERE org_id=$1 AND name=$2`, []any{r.org, t.Name},
				func() (string, error) {
					var id string
					err := r.tx.QueryRow(r.ctx, `
						INSERT INTO monitoring_templates (org_id, name, description, source, checks)
						VALUES ($1,$2,$3,NULLIF($4,''),COALESCE($5::jsonb,'[]'::jsonb)) RETURNING id`,
						r.org, t.Name, t.Description, t.Source, jsonArg(t.Checks)).Scan(&id)
					return id, err
				},
				func(id string) error {
					_, err := r.tx.Exec(r.ctx, `
						UPDATE monitoring_templates SET description=$2, source=NULLIF($3,''), checks=COALESCE($4::jsonb,'[]'::jsonb), updated_at=now() WHERE id=$1`,
						id, t.Description, t.Source, jsonArg(t.Checks))
					return err
				})
			if err != nil {
				return err
			}
		}
		return nil
	}
}

func (r *resolver) importAlertRules(rules []AlertRule) func() error {
	return func() error {
		sec := r.rep.section("alert_rules")
		defer r.rep.save("alert_rules", sec)
		for _, a := range rules {
			var integID, gid any
			if a.Integration != nil {
				id, err := r.integration(*a.Integration)
				if err != nil {
					return err
				}
				integID = id
			}
			if a.Group != nil {
				id, err := r.group(*a.Group)
				if err != nil {
					return err
				}
				gid = id
			}
			key := strings.Join([]string{a.Name, a.Signal, deref(a.ServiceName), deref(a.Integration), deref(a.Group)}, "|")
			interval := a.EvaluationInterval
			if interval == "" {
				interval = "1 minute"
			}
			id, err := r.upsert(sec, "alert rule", key,
				`SELECT id FROM alert_rules
				 WHERE organization_id=$1 AND name=$2 AND signal::text=$3
				   AND COALESCE(service_name,'') = COALESCE($4,'')
				   AND COALESCE(integration_id::text,'') = COALESCE($5::text,'')
				   AND COALESCE(group_id::text,'') = COALESCE($6::text,'')`,
				[]any{r.org, a.Name, a.Signal, a.ServiceName, integID, gid},
				func() (string, error) {
					var id string
					err := r.tx.QueryRow(r.ctx, `
						INSERT INTO alert_rules (organization_id, integration_id, name, description, signal, rule_spec,
						  severity, evaluation_interval, enabled, service_name, group_id, title_template, body_template,
						  source, display_on_service, unit, resolve_mode, notification_config, environment_mode, environments)
						VALUES ($1,$2,$3,$4,$5::alert_signal,COALESCE($6::jsonb,'{}'::jsonb),$7::alert_severity,$8::interval,
						  $9,$10,$11,$12,$13,COALESCE(NULLIF($14,''),'custom'),$15,$16,NULLIF($17,''),NULLIF($18,'')::jsonb,
						  COALESCE(NULLIF($19,''),'each'),COALESCE($20::text[],'{}')) RETURNING id`,
						r.org, integID, a.Name, a.Description, a.Signal, jsonArg(a.RuleSpec), a.Severity, interval,
						a.Enabled, a.ServiceName, gid, a.TitleTemplate, a.BodyTemplate, a.Source,
						a.DisplayOnService, a.Unit, a.ResolveMode, string(a.NotificationConfig), a.EnvironmentMode, a.Environments).Scan(&id)
					return id, err
				},
				func(id string) error {
					_, err := r.tx.Exec(r.ctx, `
						UPDATE alert_rules SET description=$2, rule_spec=COALESCE($3::jsonb,'{}'::jsonb), severity=$4::alert_severity,
						  evaluation_interval=$5::interval, enabled=$6, title_template=$7, body_template=$8,
						  display_on_service=$9, unit=$10, resolve_mode=NULLIF($11,''), notification_config=NULLIF($12,'')::jsonb,
						  environment_mode=COALESCE(NULLIF($13,''),'each'), environments=COALESCE($14::text[],'{}'),
						  updated_at=now() WHERE id=$1`,
						id, a.Description, jsonArg(a.RuleSpec), a.Severity, interval, a.Enabled,
						a.TitleTemplate, a.BodyTemplate, a.DisplayOnService, a.Unit, a.ResolveMode, string(a.NotificationConfig),
						a.EnvironmentMode, a.Environments)
					return err
				})
			if err != nil {
				return err
			}
			if _, err := r.tx.Exec(r.ctx, `DELETE FROM alert_rule_routes WHERE alert_rule_id=$1`, id); err != nil {
				return err
			}
			for _, cn := range a.Channels {
				if r.skippedChannels[cn] {
					continue
				}
				cid, err := r.channel(cn)
				if err != nil {
					return err
				}
				if _, err := r.tx.Exec(r.ctx,
					`INSERT INTO alert_rule_routes (alert_rule_id, channel_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, id, cid); err != nil {
					return err
				}
			}
		}
		return nil
	}
}

func (r *resolver) importDashboards(dashboards []Dashboard) func() error {
	return func() error {
		sec := r.rep.section("dashboards")
		defer r.rep.save("dashboards", sec)
		for _, d := range dashboards {
			var gid any
			if d.Group != nil {
				id, err := r.group(*d.Group)
				if err != nil {
					return err
				}
				gid = id
			}
			id, err := r.upsert(sec, "dashboard", d.Name,
				`SELECT id FROM dashboards WHERE organization_id=$1 AND name=$2`, []any{r.org, d.Name},
				func() (string, error) {
					var id string
					err := r.tx.QueryRow(r.ctx, `
						INSERT INTO dashboards (organization_id, owner_user_id, name, is_default, auto_include_all, default_widget_type, position, group_id,
						  environments, include_rule)
						VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),$7,$8,COALESCE($9::text[],'{}'),NULLIF($10,'')::jsonb) RETURNING id`,
						r.org, r.opts.ActorUserID, d.Name, d.IsDefault, d.AutoIncludeAll, d.DefaultWidgetType, d.Position, gid,
						d.Environments, string(d.IncludeRule)).Scan(&id)
					return id, err
				},
				func(id string) error {
					_, err := r.tx.Exec(r.ctx, `
						UPDATE dashboards SET is_default=$2, auto_include_all=$3, default_widget_type=NULLIF($4,''), position=$5, group_id=$6,
						  environments=COALESCE($7::text[],'{}'), include_rule=NULLIF($8,'')::jsonb, updated_at=now() WHERE id=$1`,
						id, d.IsDefault, d.AutoIncludeAll, d.DefaultWidgetType, d.Position, gid, d.Environments, string(d.IncludeRule))
					return err
				})
			if err != nil {
				return err
			}
			if _, err := r.tx.Exec(r.ctx, `DELETE FROM dashboard_items WHERE dashboard_id=$1`, id); err != nil {
				return err
			}
			for _, it := range d.Items {
				var integID any
				if it.Integration != nil {
					iid, err := r.integration(*it.Integration)
					if err != nil {
						return err
					}
					integID = iid
				}
				var sysID any
				if it.System != nil {
					sid, err := r.system(*it.System)
					if err != nil {
						return err
					}
					sysID = sid
				}
				if it.EntityKind == "system_entity" && sysID == nil {
					// A file from before the system was exported. The rest
					// of it is still good.
					r.rep.warnf("dashboard %q: a pinned system is left out, the file does not name it", d.Name)
					continue
				}
				if _, err := r.tx.Exec(r.ctx, `
					INSERT INTO dashboard_items (dashboard_id, integration_id, widget_type, position, entity_kind, system_name, system_id)
					VALUES ($1,$2,$3,$4,NULLIF($5,''),$6,$7)`,
					id, integID, it.WidgetType, it.Position, it.EntityKind, it.SystemName, sysID); err != nil {
					return err
				}
			}
		}
		return nil
	}
}

// importCellSettings applies cell-wide settings (retention, alert email
// template, environment label). Cell settings affect every org, so the
// section imports only for operators; the mfa/security policy is always
// skipped — importing an MFA requirement could lock people out.
func (r *resolver) importCellSettings(settings []CellSetting) func() error {
	return func() error {
		sec := r.rep.section("cell_settings")
		defer r.rep.save("cell_settings", sec)
		if len(settings) == 0 {
			return nil
		}
		if !r.opts.IsOperator {
			sec.Skipped = len(settings)
			r.rep.warnf("cell_settings: skipped %d setting(s) — importing them requires a cell operator", len(settings))
			return nil
		}
		for _, s := range settings {
			if strings.Contains(s.Key, "security") || strings.Contains(s.Key, "mfa") {
				sec.Skipped++
				r.rep.warnf("cell_settings: skipped %q — security policies are never imported", s.Key)
				continue
			}
			ct, err := r.tx.Exec(r.ctx, `
				INSERT INTO cell_settings (key, value, description)
				VALUES ($1, $2::jsonb, $3)
				ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`,
				s.Key, string(s.Value), s.Description)
			if err != nil {
				return err
			}
			_ = ct
			sec.Updated++
		}
		return nil
	}
}

// importPayloadLinks replaces the organization's link attributes with the
// bundle's, validated as a save from the settings page is. One list per
// organization, so both modes replace it.
func (r *resolver) importPayloadLinks(links *[]PayloadLink) func() error {
	return func() error {
		sec := r.rep.section("payload_links")
		defer r.rep.save("payload_links", sec)
		if links == nil {
			return nil
		}
		attrs := make([]payloadlinks.Attribute, 0, len(*links))
		for _, l := range *links {
			attrs = append(attrs, payloadlinks.Attribute{Attribute: l.Attribute, Label: l.Label, BaseURL: l.BaseURL})
		}
		attrs, err := payloadlinks.Normalize(attrs)
		if err != nil {
			return &ValidationError{Msg: "payload_links: " + err.Error()}
		}
		raw, err := json.Marshal(attrs)
		if err != nil {
			return err
		}
		if _, err := r.tx.Exec(r.ctx, `
			INSERT INTO org_payload_links (organization_id, attributes) VALUES ($1, $2)
			ON CONFLICT (organization_id) DO UPDATE SET attributes = EXCLUDED.attributes, updated_at = now()`,
			r.org, raw); err != nil {
			return err
		}
		sec.Updated++
		return nil
	}
}

// importSchemaDiscovery replaces the organization's setting with the
// bundle's, validated as a save from the settings page is, and adds the
// bundle's ignored names and answers about dependencies. The caller applies it to the catalogue after the
// commit (schemas.Store.ReapplyDiscovery).
func (r *resolver) importSchemaDiscovery(d *SchemaDiscovery) func() error {
	return func() error {
		sec := r.rep.section("schema_discovery")
		defer r.rep.save("schema_discovery", sec)
		if d == nil {
			return nil
		}
		in := schemas.Discovery{Aliases: d.Aliases, AssumeWithinHours: d.AssumeWithinHours}
		for _, a := range d.Attributes {
			in.Attributes = append(in.Attributes, schemas.DiscoveryAttribute{Key: a.Key, Services: a.Services, Kinds: a.Kinds})
		}
		norm, err := in.Normalize()
		if err != nil {
			return &ValidationError{Msg: "schema_discovery: " + err.Error()}
		}
		raw, err := json.Marshal(norm)
		if err != nil {
			return err
		}
		if _, err := r.tx.Exec(r.ctx, `
			INSERT INTO org_schema_discovery (organization_id, config) VALUES ($1, $2)
			ON CONFLICT (organization_id) DO UPDATE SET config = EXCLUDED.config, status = '{}'::jsonb, updated_at = clock_timestamp()`,
			r.org, raw); err != nil {
			return err
		}
		for _, name := range d.Ignored {
			if _, err := r.tx.Exec(r.ctx, `
				INSERT INTO schema_ignored_names (organization_id, name) VALUES ($1, $2) ON CONFLICT DO NOTHING`, r.org, name); err != nil {
				return err
			}
		}
		for _, x := range d.Dependencies {
			if x.Source == "" || x.Target == "" || (x.Decision != schemas.DependencyConfirmed && x.Decision != schemas.DependencyDismissed) {
				return &ValidationError{Msg: fmt.Sprintf("schema_discovery: the dependency on %q needs two services and confirmed or dismissed", x.Schema)}
			}
			sid, err := r.schema(x.Schema)
			if err != nil {
				return err
			}
			if _, err := r.tx.Exec(r.ctx, `
				INSERT INTO schema_dependencies (organization_id, schema_id, source_service, target_service, decision, decided_by)
				VALUES ($1, $2, $3, $4, $5, 'configuration import')
				ON CONFLICT (organization_id, schema_id, source_service, target_service)
				DO UPDATE SET decision = EXCLUDED.decision, decided_by = EXCLUDED.decided_by, decided_at = now()`,
				r.org, sid, x.Source, x.Target, x.Decision); err != nil {
				return err
			}
		}
		sec.Updated++
		return nil
	}
}

// replaceLinks sets one subject's external links to the bundle's, in
// order. column is one of the three subject columns, named by the caller
// in this file. The links go through the same check as the API, so a
// hand-edited bundle cannot plant a javascript: link.
func (r *resolver) replaceLinks(column string, subject any, links []Link) error {
	in := make([]extlinks.Link, 0, len(links))
	for _, l := range links {
		in = append(in, extlinks.Link{Label: l.Label, URL: l.URL})
	}
	norm, err := extlinks.Normalize(in)
	if err != nil {
		return &ValidationError{Msg: fmt.Sprintf("links of %v: %v", subject, err)}
	}
	if _, err := r.tx.Exec(r.ctx,
		`DELETE FROM external_links WHERE organization_id=$1 AND `+column+`=$2`, r.org, subject); err != nil {
		return err
	}
	for pos, l := range norm {
		if _, err := r.tx.Exec(r.ctx,
			`INSERT INTO external_links (organization_id, `+column+`, label, url, position) VALUES ($1,$2,$3,$4,$5)`,
			r.org, subject, l.Label, l.URL, pos); err != nil {
			return err
		}
	}
	return nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
