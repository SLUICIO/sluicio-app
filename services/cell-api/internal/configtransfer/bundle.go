// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Package configtransfer implements portable org-configuration bundles:
// export an org's product configuration as one JSON document, import it
// into any other org/cell. Design: docs/config-transfer-design.md.
//
// The two invariants everything here serves:
//
//  1. PORTABILITY — bundles carry natural keys (slugs/names), never
//     UUIDs. Import mints fresh ids and resolves references through
//     the natural keys, so a bundle survives landing in a different
//     environment.
//  2. ATOMICITY — the caller wraps Import in ONE transaction. Any
//     error aborts the whole thing; a failed import never happened.
//     Dry-run is the same code path with an unconditional rollback.
//
// Secrets never enter a bundle: notification-channel credentials are
// redacted on export (the import report flags those channels as
// needs_credentials), and secret-bearing domains (ingest keys, SSO,
// tokens) are out of scope entirely.
package configtransfer

import (
	"encoding/json"
	"time"
)

// FormatVersion gates importability: an importer only accepts bundles
// whose format matches. Bump only when the bundle SHAPE changes.
const FormatVersion = 1

// Bundle is the export envelope.
type Bundle struct {
	FormatVersion int       `json:"format_version"`
	AppVersion    string    `json:"app_version"`
	ExportedAt    time.Time `json:"exported_at"`
	Source        Source    `json:"source"`
	Sections      Sections  `json:"sections"`
}

type Source struct {
	OrgSlug string `json:"org_slug"`
	OrgName string `json:"org_name"`
}

// Sections holds every exported domain, in no particular order — the
// importer applies them in dependency order regardless.
type Sections struct {
	Tags            []Tag             `json:"tags,omitempty"`
	MetadataFields  []MetadataField   `json:"metadata_fields,omitempty"`
	Schemas         []Schema          `json:"schemas,omitempty"`
	Maps            []MapDef          `json:"maps,omitempty"`
	SystemTypes     []SystemType      `json:"system_types,omitempty"`
	Systems         []System          `json:"systems,omitempty"`
	ServiceFacets   []ServiceFacet    `json:"service_facets,omitempty"`
	FacetMappings   []FacetMapping    `json:"facet_mappings,omitempty"`
	FacetOverrides  []FacetOverride   `json:"facet_overrides,omitempty"`
	Groups          []Group           `json:"groups,omitempty"`
	Integrations    []Integration     `json:"integrations,omitempty"`
	AccessPolicies  []AccessPolicy    `json:"access_policies,omitempty"`
	ServiceMetadata []ServiceMetadata `json:"service_metadata,omitempty"`
	ServiceTags     []ServiceTag      `json:"service_tags,omitempty"`
	// ServiceLinks are the services' external links; omitted when none,
	// so older bundles stay byte-identical.
	ServiceLinks   []ServiceLinks  `json:"service_links,omitempty"`
	ServiceSchemas []ServiceSchema `json:"service_schemas,omitempty"`
	MessageViews   []MessageView   `json:"message_views,omitempty"`
	Templates      []Template      `json:"monitoring_templates,omitempty"`
	Channels       []Channel       `json:"notification_channels,omitempty"`
	Profiles       []Profile       `json:"notification_profiles,omitempty"`
	AlertRules     []AlertRule     `json:"alert_rules,omitempty"`
	Dashboards     []Dashboard     `json:"dashboards,omitempty"`
	CellSettings   []CellSetting   `json:"cell_settings,omitempty"`
	// PayloadLinks is the organization's list of link attributes. Absent
	// when the organization never changed the defaults, so the target
	// keeps its own; an empty list means every attribute was removed.
	PayloadLinks *[]PayloadLink `json:"payload_links,omitempty"`
	// SchemaDiscovery is which span attributes name a message type. Absent
	// when the organization never set it up, so the target keeps its own.
	// What was seen does not travel: the target sees its own telemetry.
	SchemaDiscovery *SchemaDiscovery `json:"schema_discovery,omitempty"`
	// SchemaRegistries are the connections to schema registries (#44).
	SchemaRegistries []SchemaRegistry `json:"schema_registries,omitempty"`
}

// SchemaDiscovery is the setting that turns message types into schemas.
type SchemaDiscovery struct {
	Attributes []SchemaDiscoveryAttribute `json:"attributes"`
	Aliases    map[string]string          `json:"aliases,omitempty"`
	// Ignored are the names somebody deleted, which discovery leaves out.
	Ignored []string `json:"ignored,omitempty"`
	// AssumeWithinHours is how long after a service sent a schema another
	// may receive it and be assumed to depend on it.
	AssumeWithinHours int `json:"assume_within_hours,omitempty"`
	// Dependencies are the assumed ones somebody confirmed or dismissed.
	Dependencies []SchemaDependency `json:"dependencies,omitempty"`
}

// SchemaDependency is what a person said about one assumed dependency.
type SchemaDependency struct {
	Schema   string `json:"schema"` // "name@version"
	Source   string `json:"source"`
	Target   string `json:"target"`
	Decision string `json:"decision"` // confirmed | dismissed
}

type SchemaDiscoveryAttribute struct {
	Key      string   `json:"key"`
	Services []string `json:"services,omitempty"`
	Kinds    []string `json:"kinds,omitempty"`
}

// PayloadLink is one span attribute shown as a link to a message's payload.
type PayloadLink struct {
	Attribute string `json:"attribute"`
	Label     string `json:"label,omitempty"`
	BaseURL   string `json:"base_url,omitempty"`
}

// ── section shapes (natural-key references only) ─────────────────────

type Tag struct {
	Slug  string `json:"slug"`
	Name  string `json:"name"`
	Color string `json:"color,omitempty"`
}

type MetadataField struct {
	Key                  string          `json:"key"`
	Label                string          `json:"label"`
	Type                 string          `json:"type"`
	Options              json.RawMessage `json:"options,omitempty"`
	Description          string          `json:"description,omitempty"`
	AppliesToIntegration bool            `json:"applies_to_integration"`
	AppliesToService     bool            `json:"applies_to_service"`
	AppliesToSystem      bool            `json:"applies_to_system"`
	Required             bool            `json:"required"`
	SystemTypeKey        *string         `json:"system_type_key,omitempty"`
}

type Schema struct {
	Name        string `json:"name"` // natural key: name + version
	Version     string `json:"version,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Description string `json:"description,omitempty"`
	Format      string `json:"format,omitempty"`
	Content     string `json:"content,omitempty"`
	// The rest is set on a schema telemetry has named. Origin is left out
	// for one a person made.
	Origin          string `json:"origin,omitempty"`
	SourceAttribute string `json:"source_attribute,omitempty"`
	ObservedName    string `json:"observed_name,omitempty"`
	// Registry is set on one a registry keeps. The schema travels with its
	// body, so that what points at it resolves before the first sync here.
	Registry *SchemaRegistryRef `json:"registry,omitempty"`
}

// SchemaRegistryRef is where in a registry a schema comes from.
type SchemaRegistryRef struct {
	// Name is the connection's, or empty when it has been deleted.
	Name    string `json:"name,omitempty"`
	Group   string `json:"group"`
	Schema  string `json:"schema"`
	Format  string `json:"format,omitempty"`
	URL     string `json:"url,omitempty"`
	Default bool   `json:"default,omitempty"`
	Removed bool   `json:"removed,omitempty"`
}

// SchemaRegistry is a connection to a registry, without its credential and
// without an uploaded document.
type SchemaRegistry struct {
	Name             string   `json:"name"`
	Source           string   `json:"source"`
	URL              string   `json:"url,omitempty"`
	Auth             string   `json:"auth,omitempty"`
	AuthHeader       string   `json:"auth_header,omitempty"`
	Groups           []string `json:"groups,omitempty"`
	AllowedHosts     []string `json:"allowed_hosts,omitempty"`
	IntervalMinutes  int      `json:"interval_minutes,omitempty"`
	NeedsCredentials bool     `json:"needs_credentials,omitempty"`
}

type MapDef struct {
	Name        string  `json:"name"` // natural key: name + version
	Version     string  `json:"version,omitempty"`
	Description string  `json:"description,omitempty"`
	Format      string  `json:"format,omitempty"`
	Content     string  `json:"content,omitempty"`
	FromSchema  *string `json:"from_schema,omitempty"` // "name@version"
	ToSchema    *string `json:"to_schema,omitempty"`
}

type SystemType struct {
	Key            string          `json:"key"`
	Label          string          `json:"label"`
	IsSystem       bool            `json:"is_system"`
	DetectPrefixes json.RawMessage `json:"detect_prefixes,omitempty"`
	// DetectSpanAttrs: recognition from span attribute keys rather than
	// metric names. Omitted when empty, so a bundle from a cell without
	// such a type is byte-identical to one made before the field.
	DetectSpanAttrs json.RawMessage `json:"detect_span_attrs,omitempty"`
	Checks          json.RawMessage `json:"checks,omitempty"`
}

type System struct {
	Name        string `json:"name"`
	TypeKey     string `json:"type_key"`
	Description string `json:"description,omitempty"`
	BadgePublic bool   `json:"badge_public"`
	// Metadata values keyed by metadata-field key.
	Metadata map[string]string `json:"metadata,omitempty"`
	// Links are the system's own external links, in order; omitted when
	// none, so older bundles stay byte-identical.
	Links []Link `json:"links,omitempty"`
}

type ServiceFacet struct {
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type FacetMapping struct {
	ServiceName     string `json:"service_name"`
	AttributeSource string `json:"attribute_source"`
	AttributeKey    string `json:"attribute_key"`
	MatchOperator   string `json:"match_operator"`
	MatchValue      string `json:"match_value"`
	SetIOKind       string `json:"set_io_kind,omitempty"`
	SetIORole       string `json:"set_io_role,omitempty"`
}

type FacetOverride struct {
	ServiceName string `json:"service_name"`
	FacetSlug   string `json:"facet_slug"`
	Action      string `json:"action"`
}

type Group struct {
	Slug        string        `json:"slug"`
	Name        string        `json:"name"`
	Description string        `json:"description,omitempty"`
	Members     []GroupMember `json:"members,omitempty"` // imported only with the email-match opt-in
}

type GroupMember struct {
	Email string `json:"email"`
	Role  string `json:"role"`
}

type Integration struct {
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	BadgePublic bool   `json:"badge_public"`
	// RuleMatch is "any" (the union) or "all" (every rule within one
	// trace). omitempty keeps older bundles byte-identical, and a bundle
	// without it imports as the union it was written under.
	RuleMatch string            `json:"rule_match,omitempty"`
	Profile   *string           `json:"notification_profile,omitempty"` // profile name
	Matchers  []Matcher         `json:"matchers,omitempty"`
	Tags      []string          `json:"tags,omitempty"`     // tag slugs
	Metadata  map[string]string `json:"metadata,omitempty"` // field key → value
	// DeclaredEnvironments (#40); omitted when none, so older bundles
	// stay byte-identical.
	DeclaredEnvironments []string `json:"declared_environments,omitempty"`
	// NotifyUnacknowledgedErrors; omitted when off, the default, so older
	// bundles stay byte-identical.
	NotifyUnacknowledgedErrors bool `json:"notify_unacknowledged_errors,omitempty"`
	// Sources (#43): metric and log sources, a system origin by name;
	// omitted when none, so older bundles stay byte-identical.
	Sources []IntegrationSource `json:"sources,omitempty"`
	// Links are the integration's external links, in order; omitted when
	// none, so older bundles stay byte-identical.
	Links []Link `json:"links,omitempty"`
}

// Link is an external link: a runbook, a console, a repository.
type Link struct {
	Label string `json:"label,omitempty"`
	URL   string `json:"url"`
}

// IntegrationSource is an integration's metric or log source. Origin is
// a service name, or for origin_kind "system" the system's name.
type IntegrationSource struct {
	Signal      string            `json:"signal"`
	OriginKind  string            `json:"origin_kind"`
	Origin      string            `json:"origin"`
	Conditions  []SourceCondition `json:"conditions,omitempty"`
	MetricNames []string          `json:"metric_names,omitempty"`
}

type SourceCondition struct {
	Attribute string `json:"attribute"`
	Operator  string `json:"operator"`
	Value     string `json:"value"`
}

type Matcher struct {
	Attribute  string `json:"attribute"`
	Operator   string `json:"operator"`
	Value      string `json:"value"`
	MatchGroup int16  `json:"match_group"`
	// omitempty keeps bundles written before the flag byte-identical, and
	// a bundle without it imports as the old span-by-span match.
	IncludeDescendants bool `json:"include_descendants,omitempty"`
	// Member is the integration member the group belongs to (#39). Only
	// written when it differs from match_group, so a bundle where every
	// group is its own member reads as before; a bundle without it - one
	// from an older version - imports with member = match_group, which is
	// what it meant there.
	Member *int16 `json:"member,omitempty"`
}

type AccessPolicy struct {
	Group             string          `json:"group"` // group slug
	Kind              string          `json:"kind"`
	TargetServiceName *string         `json:"target_service_name,omitempty"`
	TargetIntegration *string         `json:"target_integration,omitempty"` // slug
	TargetSystem      *string         `json:"target_system,omitempty"`      // system name
	TargetSystemKind  *string         `json:"target_system_kind,omitempty"`
	AttributeMatch    json.RawMessage `json:"attribute_match,omitempty"`
	Conditions        json.RawMessage `json:"conditions,omitempty"`
	Signals           []string        `json:"signals,omitempty"`
}

type ServiceMetadata struct {
	ServiceName string            `json:"service_name"`
	Description string            `json:"description,omitempty"`
	Owner       string            `json:"owner,omitempty"`
	OnCall      string            `json:"on_call,omitempty"`
	Team        string            `json:"team,omitempty"`
	Repository  string            `json:"repository,omitempty"`
	RunbookURL  string            `json:"runbook_url,omitempty"`
	Extras      map[string]string `json:"extras,omitempty"` // field key → value
}

// ServiceLinks is one service's external links, in order.
type ServiceLinks struct {
	ServiceName string `json:"service_name"`
	Links       []Link `json:"links"`
}

type ServiceTag struct {
	ServiceName string `json:"service_name"`
	Tag         string `json:"tag"` // slug
}

// ServiceSchema is a link set by hand; a service can have several in each
// direction.
type ServiceSchema struct {
	ServiceName string `json:"service_name"`
	Direction   string `json:"direction"`
	Schema      string `json:"schema"` // "name@version"
}

type MessageView struct {
	Name             string          `json:"name"` // team and org-wide views; private ones stay
	Description      string          `json:"description,omitempty"`
	Pinned           bool            `json:"pinned"`
	Group            *string         `json:"group,omitempty"` // slug of a team view's team
	Filters          json.RawMessage `json:"filters,omitempty"`
	ScopeIntegration *string         `json:"scope_integration,omitempty"` // slug
	ScopeServiceID   *string         `json:"scope_service_id,omitempty"`
}

type Template struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Source      string          `json:"source,omitempty"`
	Checks      json.RawMessage `json:"checks,omitempty"`
}

type Channel struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Config with credential fields redacted. Channels whose config
	// was redacted arrive needing credentials in the target env.
	Config           json.RawMessage `json:"config,omitempty"`
	NeedsCredentials bool            `json:"needs_credentials,omitempty"`
}

type Profile struct {
	Name            string   `json:"name"`
	Group           *string  `json:"group,omitempty"` // slug
	Grouping        string   `json:"grouping,omitempty"`
	RenotifyMinutes int      `json:"renotify_minutes"`
	IsDefault       bool     `json:"is_default"`
	Channels        []string `json:"channels,omitempty"` // channel names
	// Environment filter (#40); omitted for "any".
	EnvironmentMode string   `json:"environment_mode,omitempty"`
	Environments    []string `json:"environments,omitempty"`
}

type AlertRule struct {
	Name               string          `json:"name"`
	Description        string          `json:"description,omitempty"`
	Signal             string          `json:"signal"`
	RuleSpec           json.RawMessage `json:"rule_spec,omitempty"`
	Severity           string          `json:"severity"`
	EvaluationInterval string          `json:"evaluation_interval,omitempty"`
	Enabled            bool            `json:"enabled"`
	ServiceName        *string         `json:"service_name,omitempty"`
	Integration        *string         `json:"integration,omitempty"` // slug
	Group              *string         `json:"group,omitempty"`       // slug
	TitleTemplate      string          `json:"title_template,omitempty"`
	BodyTemplate       string          `json:"body_template,omitempty"`
	Source             string          `json:"source,omitempty"`
	DisplayOnService   bool            `json:"display_on_service"`
	Unit               string          `json:"unit,omitempty"`
	ResolveMode        string          `json:"resolve_mode,omitempty"`
	NotificationConfig json.RawMessage `json:"notification_config,omitempty"`
	Channels           []string        `json:"channels,omitempty"` // channel names (alert_rule_routes)
	// Environment scope (#40); omitted for the default, each environment.
	EnvironmentMode string   `json:"environment_mode,omitempty"`
	Environments    []string `json:"environments,omitempty"`
}

type Dashboard struct {
	Name              string          `json:"name"`
	IsDefault         bool            `json:"is_default"`
	AutoIncludeAll    bool            `json:"auto_include_all"`
	DefaultWidgetType string          `json:"default_widget_type,omitempty"`
	Position          int             `json:"position"`
	Group             *string         `json:"group,omitempty"` // slug
	Items             []DashboardItem `json:"items,omitempty"`
	// Environments and IncludeRule (#40); omitted when unset, so older
	// bundles stay byte-identical.
	Environments []string        `json:"environments,omitempty"`
	IncludeRule  json.RawMessage `json:"include_rule,omitempty"`
}

type DashboardItem struct {
	WidgetType  string  `json:"widget_type"`
	Position    int     `json:"position"`
	EntityKind  string  `json:"entity_kind,omitempty"`
	Integration *string `json:"integration,omitempty"` // slug
	// SystemName is the service a "system" item is about; System is the
	// name of the system a "system_entity" item is.
	SystemName *string `json:"system_name,omitempty"`
	System     *string `json:"system,omitempty"`
}

// CellSetting rows are cell-wide (retention, alert email template,
// environment label). They import only when the caller is a cell
// operator; otherwise the section is skipped with a report warning.
type CellSetting struct {
	Key         string          `json:"key"`
	Value       json.RawMessage `json:"value"`
	Description string          `json:"description,omitempty"`
}

// ── import options + report ──────────────────────────────────────────

// Mode controls collision behavior. Neither mode ever deletes.
type Mode string

const (
	// ModeStrict fails (→ rollback) on any natural-key collision.
	ModeStrict Mode = "strict"
	// ModeReplace upserts collisions; the bundle wins, extras stay.
	ModeReplace Mode = "replace"
)

type Options struct {
	Mode Mode
	// MatchMembersByEmail attaches exported group members to target
	// users with the same email (only when they're already members of
	// the target org). Off by default — people belong to environments.
	MatchMembersByEmail bool
	// ActorUserID owns imported owner-scoped rows (dashboards, views).
	ActorUserID string
	// IsOperator gates the cell_settings section.
	IsOperator bool
	// Managed: the target is run by a platform on behalf of someone else,
	// so an email channel chooses its recipients and never its server.
	// The server keys are dropped from imported email channels, as the
	// API refuses them on write.
	Managed bool
	// EmailDisabled: the target has email turned off. Email channels are
	// skipped, and the references to them left out, with a warning.
	EmailDisabled bool
}

// Report is what a dry-run (and a real import) returns.
type Report struct {
	Mode     Mode                     `json:"mode"`
	DryRun   bool                     `json:"dry_run"`
	Sections map[string]SectionReport `json:"sections"`
	// NeedsCredentials lists channels and schema registries imported
	// without secrets.
	NeedsCredentials []string `json:"needs_credentials,omitempty"`
	Warnings         []string `json:"warnings,omitempty"`
}

type SectionReport struct {
	Created int `json:"created"`
	Updated int `json:"updated"`
	Skipped int `json:"skipped"`
}

func (r *Report) section(name string) *SectionReport {
	if r.Sections == nil {
		r.Sections = map[string]SectionReport{}
	}
	s := r.Sections[name]
	return &s
}

func (r *Report) save(name string, s *SectionReport) { r.Sections[name] = *s }

func (r *Report) warnf(format string, args ...any) {
	r.Warnings = append(r.Warnings, sprintf(format, args...))
}
