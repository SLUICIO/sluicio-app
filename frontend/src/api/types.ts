// SPDX-License-Identifier: FSL-1.1-Apache-2.0
// TypeScript types matching the JSON shapes served by cell-api.

export interface Window {
  from: string;
  to: string;
}

// Usage report: ingested telemetry volume over a window.
export interface UsageVolumeCounts {
  spans: number;
  metric_points: number;
  metric_series: number;
  logs: number;
}
export interface UsageVolumeService extends UsageVolumeCounts {
  service: string;
}
// Actual on-disk (compressed) footprint of one signal's table, plus its
// row count — used to derive a bytes-per-row for per-service size estimates.
export interface UsageStorageSignal {
  bytes: number;
  rows: number;
}
export interface UsageStorage {
  spans: UsageStorageSignal;
  metric_points: UsageStorageSignal;
  logs: UsageStorageSignal;
}
export interface UsageVolumeResponse {
  window: Window;
  // false = totals at rest across the whole database; true = bounded to window.
  windowed: boolean;
  totals: UsageVolumeCounts;
  storage: UsageStorage;
  integrations: IntegrationUsage;
  services: UsageVolumeService[];
}

// Usage report (the Usage page): how much ingested data is actually
// watched by alert rules, and what the unused share costs in storage.
export interface UsageServiceRow {
  service_name: string;
  rows: number;
  est_bytes: number;
  covered: boolean;
}
export interface UsageSignalReport {
  total: number;
  unused: number;
  unused_rows: number;
  est_bytes_per_day: number;
  est_bytes_per_30d: number;
  services?: UsageServiceRow[];
}
export interface UsageReportResponse {
  window: Window;
  metrics: UsageSignalReport;
  logs: UsageSignalReport;
  traces: UsageSignalReport;
}

export type ServiceStatus = "ok" | "errors" | "quiet" | "unhealthy";

export interface IntegrationRef {
  id: string;
  slug: string;
  name: string;
}

// One facet a service plays — file-input, queue-output, http-input,
// db-output, email-output, etc. A service can carry many of these;
// the UI renders a chip per facet and the dashboard concatenates
// widgets from every matched facet.
export interface ServiceFacetRef {
  slug: string;
  name: string;
  // Why the facet is on the service: "auto" (detected from telemetry)
  // or "manual" (assigned via a facet override). Optional so older
  // payloads without the field still type-check.
  source?: FacetSource;
  // When this classification was FIRST seen, for auto-detected facets
  // read from the store. Absent for a manual override and for the live
  // fallback, which knows nothing before the window it read.
  detected_since?: string;
}

// FacetSource distinguishes telemetry-detected facets from ones a user
// assigned manually via a facet override.
export type FacetSource = "auto" | "manual";

export interface ServiceSummary {
  service_name: string;
  service_namespace: string;
  // first_seen is the all-time earliest timestamp for the service
  // (when present); last_seen is bounded by the listing's window.
  first_seen?: string;
  last_seen: string;
  // Counts are at trace granularity — one trace = one unit of work,
  // regardless of how many spans the service emitted within it.
  trace_count: number;
  error_trace_count: number;
  integrations: IntegrationRef[];
  // Every facet currently matching the service. Always present; the
  // always-on `core` facet means this is never empty for a service
  // that has any spans at all.
  service_facets: ServiceFacetRef[];
  // Tags attached to the service. Present on the services list (always,
  // possibly empty); other endpoints that build a service summary may
  // omit it, so it's optional here.
  tags?: Tag[];
  links?: ExternalLink[];
  status: ServiceStatus;
  // Custom metadata (field key → value), for the Services-list metadata
  // filter. Populated by the services list endpoint.
  metadata_values?: Record<string, string>;
  // In-/out-degree in the window's service dependency graph: how many
  // distinct services called this one (upstream callers) and how many it
  // called (downstream callees). Drives the dependency filter. Window-scoped.
  upstream_count?: number;
  downstream_count?: number;
  // Flagged as a monitored "system" (RabbitMQ, SQL Server, …) + which kind.
  // Drives the System badge in the services list and the Systems view.
  is_system?: boolean;
  system_kind?: string;
  /** Status per environment, worst first, when the list asked for it (issue #40). */
  environments?: EnvironmentStatus[];
}

export interface ServicesResponse {
  window: Window;
  services: ServiceSummary[];
}

// One firing health check on the Errors feed, attributed to the service
// or integration it guards. target_kind === "global" means the rule is
// org-wide (bound to no specific entity).
export interface FailingCheck {
  id: string;
  rule_id: string;
  rule_name: string;
  severity: AlertSeverity;
  started_at: string;
  handled_at?: string;
  summary?: string;
  target_kind: "service" | "integration" | "system" | "global";
  service_name?: string;
  integration_id?: string;
  integration_name?: string;
  system_id?: string;
  system_name?: string;
  // The rule's attribute filters. Several checks on one metric share the
  // default name "<metric> alert" and differ only by these, so without
  // them the rows on the Errors feed are indistinguishable.
  attrs?: RuleAttrFilter[];
  // The environment a per-environment check, or a delayed trace, fired in.
  environment?: string;
  // The trace a trace-completion check fired for.
  trace_id?: string;
}

// OpenServiceError — a persisted, unacknowledged error: a service that has
// produced error traces since it was last cleared. Surfaced regardless of
// the page time window so an error stays visible until acknowledged
// (acknowledging = clearing the service's errors, which bumps the
// watermark; new errors after that re-open it).
export interface OpenServiceError {
  service_name: string;
  error_traces: number;
  first_error_at: string;
  last_error_at: string;
  sample_trace_id?: string;
}

// The Errors feed: failing health checks + unacknowledged errors +
// affected services, already scoped to the caller's rights and respecting
// the "clear errors" acknowledgements.
export interface ErrorsFeedResponse {
  window: Window;
  failing_checks: FailingCheck[];
  open_errors: OpenServiceError[];
  services: ServiceSummary[];
  counts: {
    failing_checks: number;
    services_unhealthy: number;
    services_errors: number;
    open_errors: number;
  };
}

export interface ServiceStats {
  trace_count: number;
  error_trace_count: number;
  error_rate: number;
  p50_duration_ms: number;
  p95_duration_ms: number;
}

// ServiceStatsSeries — bucketed time series behind the golden-signal
// sparklines. error_rate is a fraction (0..1); latencies are ms.
export interface ServiceStatsSeries {
  // Bucket i starts at start + i * step_seconds.
  start: string;
  step_seconds: number;
  traces: number[];
  error_rate: number[];
  p50_ms: number[];
  p95_ms: number[];
}

export interface SpanSummary {
  timestamp: string;
  trace_id: string;
  span_id: string;
  parent_span_id?: string;
  service_name: string;
  span_name: string;
  span_kind: string;
  status_code: string;
  status_message?: string;
  duration_ms: number;
  // Merged view (resource + span attributes) — what most UI should render.
  attributes?: Record<string, string>;
  // Split views for the advanced panel, when the source matters.
  resource_attributes?: Record<string, string>;
  span_attributes?: Record<string, string>;
  /** Spans this one links to, usually in another trace: the
   *  ASYNCHRONOUS hand-offs (a queue, a scheduled retry, a delayed
   *  delivery) that a parent/child edge cannot express.
   *
   *  ABSENT means unknown, not "none". Links were not stored before
   *  v0.11.91 and there is no backfill, so a trace ingested earlier will
   *  never report any, and anything drawing hand-offs has to say so
   *  rather than presenting silence as an answer. */
  links?: SpanLink[];
  /** How many links the span carried before truncation at ingest.
   *  Greater than links.length means the rest were dropped, and the
   *  reader must be told "showing N of M". */
  links_total?: number;
  /** Events the span recorded while it ran, oldest first: most often an
   *  exception (name "exception", with exception.type, .message and
   *  .stacktrace), sometimes a log-like milestone.
   *
   *  ABSENT means none were stored, which for a trace ingested before
   *  events were kept (#42) says nothing about whether it had any. */
  events?: SpanEvent[];
  /** How many events the span carried before truncation at ingest.
   *  Greater than events.length means the rest were dropped. */
  events_total?: number;
  /** The span's own links to a payload, one per configured link
   *  attribute it carries. */
  payload_links?: SpanPayloadLink[];
  /** The type of message the span received or sent. */
  schema?: SpanSchema;
}

/** A schema one message carried, and what each service did with it. No
 *  version: the telemetry names a type, not which version was sent. */
export interface MessageSchema {
  /** Absent for a type that is not in the catalogue. */
  id?: string;
  name: string;
  services: { service: string; direction: SchemaDirection }[];
}

/** One message's schemas, the earliest first. */
export interface MessageSchemas {
  schemas: MessageSchema[];
  /** Schemas left out beyond the cap. */
  more?: number;
}

export interface SpanSchema {
  id?: string;
  name: string;
  direction: SchemaDirection;
  /** The type as the span carries it. */
  value: string;
}

/** One link attribute: a span attribute shown as a link to a message's
 *  payload. Without base_url the value must itself be an address. */
export interface PayloadLinkAttribute {
  attribute: string;
  label?: string;
  base_url?: string;
}

/** A span that carried a payload link. */
export interface PayloadLinkCarrier {
  span_id: string;
  service: string;
  span_name: string;
  /** io.role: input (received) or output (sent). */
  role?: string;
  time: string;
}

/** One distinct address of an attribute in a message. Without url the
 *  value is not an address and is shown as text. */
export interface PayloadLink {
  url?: string;
  value: string;
  spans: PayloadLinkCarrier[];
}

/** One attribute's links in one message, earliest first. */
export interface PayloadLinks {
  links: PayloadLink[];
  /** Distinct links left out beyond the cap. */
  more?: number;
}

/** One link on one span, as trace detail shows it. */
export interface SpanPayloadLink {
  attribute: string;
  label: string;
  url?: string;
  value: string;
}

/** One event recorded on a span (OpenTelemetry span event). Long
 *  attribute values, a stack trace in particular, may have been cut at
 *  ingest and then end with a "[truncated]" marker. */
export interface SpanEvent {
  timestamp: string;
  name: string;
  attributes?: Record<string, string>;
}

/** One reference from a span to another span, usually in another trace.
 *  Only the reference is kept; a link's attributes are where unbounded
 *  growth lives and nothing reads them today. */
export interface SpanLink {
  trace_id: string;
  span_id: string;
}

export interface ServiceMetadata {
  service_name: string;
  description: string;
  owner: string;
  on_call: string;
  team: string;
  repository: string;
  runbook_url: string;
  updated_at?: string;
  // User-defined metadata: definitions applicable to services
  // alongside the saved values (key → string). Returned by GET; the
  // PUT for builtins only touches the fixed fields.
  metadata_fields?: MetadataField[];
  metadata_values?: Record<string, string>;
  // Linked data schemas: what shape this service consumes (in) and
  // produces (out). Either may be null. Set via
  // PUT /services/{name}/schemas.
  in_schema?: Schema | null;
  out_schema?: Schema | null;
  // Every schema the service works with, set by hand or seen in its
  // telemetry. in_schema and out_schema are the first set by hand.
  schemas?: ServiceSchemaLink[];
}

// ── Data schemas ────────────────────────────────────────────────────────
// Transformations (mapping / template) used to live in this enum but
// have their own first-class entity now — see Map below.
export type SchemaKind = "schema" | "example" | "other";

export interface Schema {
  id: string;
  organization_id?: string;
  name: string;
  kind: SchemaKind;
  version: string;
  description: string;
  format: string;
  content: string;
  created_at?: string;
  updated_at?: string;
  // Number of (service, direction) rows pointing at this schema.
  // Populated on the list endpoint.
  usage_count?: number;
  // Full per-service link list, populated on the list endpoint so the
  // table can render clickable service chips without a per-row fetch.
  usage?: SchemaUsage[];
  // "discovered" is a schema telemetry named (Settings > System >
  // Schemas); it has no format and no content until somebody adds them.
  // "registry" is one a schema registry keeps: it is changed there.
  origin?: "manual" | "discovered" | "registry";
  registry?: {
    // Both are absent when the connection has been deleted.
    id?: string;
    name?: string;
    group: string;
    schema: string;
    format?: string;
    url?: string;
    default?: boolean;
    modified_at?: string;
  };
  documentation_url?: string;
  labels?: Record<string, string>;
  // When the registry no longer had it. Only then can it be deleted here.
  removed_at?: string;
  source_attribute?: string;
  // The name the telemetry uses, which stays when the schema is renamed.
  observed_name?: string;
  first_seen_at?: string;
  last_seen_at?: string;
}

// A connection to a schema registry (Settings > System > Schema
// registries). The credential is never returned: secret_set says whether
// there is one.
export interface SchemaRegistry {
  id: string;
  name: string;
  source: SchemaRegistrySource;
  url: string;
  auth: "none" | "bearer" | "header";
  auth_header?: string;
  secret_set: boolean;
  // Empty reads every group.
  groups: string[];
  allowed_hosts: string[];
  interval_minutes: number;
  document_set: boolean;
  schemas: number;
  removed: number;
  last_attempt_at?: string;
  last_success_at?: string;
  last_error?: string;
  last_result?: {
    schemas: number;
    added: number;
    changed: number;
    removed: number;
    /** Message definitions, which suggestions are made from. Absent before v0.11.257. */
    messages?: number;
    collisions: { group: string; schema: string; name: string; version: string; with?: string }[];
    collision_count: number;
    problems: string[];
    problem_count: number;
  };
  syncing: boolean;
}

export type SchemaRegistrySource = "api" | "document" | "upload";

// secret and document are left out to keep the ones that are stored.
export type SchemaRegistryInput = Pick<
  SchemaRegistry,
  "name" | "source" | "url" | "auth" | "groups" | "allowed_hosts" | "interval_minutes"
> & { auth_header: string; secret?: string; document?: string };

export interface SchemaRegistryGroup {
  id: string;
  name?: string;
  schemas: number;
}

export interface SchemaInput {
  name: string;
  kind: SchemaKind;
  version: string;
  description: string;
  format: string;
  content: string;
}

// "handles" is a link seen on a span that neither sends nor receives.
export type SchemaDirection = "in" | "out" | "handles";

// SchemaLink says how a service works with a schema, and who says so: a
// person (manual), its telemetry (observed) or both.
export interface SchemaLink {
  direction: SchemaDirection;
  manual: boolean;
  observed: boolean;
  environments?: string[];
  first_seen_at?: string;
  last_seen_at?: string;
}

export interface SchemaUsage extends SchemaLink {
  service_name: string;
}

export interface ServiceSchemaLink extends SchemaLink {
  schema_id: string;
  name: string;
  version?: string;
  format?: string;
  origin: "manual" | "discovered";
}

// ── Schemas from telemetry ──────────────────────────────────────────────
export type SchemaSpanKind = "consumer" | "producer" | "server" | "client" | "internal";

export interface SchemaDiscoveryAttribute {
  key: string;
  services?: string[];
  kinds: SchemaSpanKind[];
}

export interface SchemaDiscoveryConfig {
  attributes: SchemaDiscoveryAttribute[];
  // A value as sent, in lower case, to the schema's name.
  aliases: Record<string, string>;
  // How long after one service sent a schema another may receive it and be
  // assumed to depend on it (issue #53). 24 when left out.
  assume_within_hours?: number;
}

export interface SchemaDiscovery extends SchemaDiscoveryConfig {
  // Attributes with more values than the limit, which create no more.
  stopped?: Record<string, { over: number; examples: string[] }>;
  last_run_at?: string;
  ignored?: { name: string; created_at: string }[];
  limit: number;
}

// ── Schema topology (issue #53) ─────────────────────────────────────────

export type SchemaDependencyState = "observed" | "assumed" | "confirmed" | "dismissed";

export interface TopologySchema {
  id: string;
  name: string;
  version?: string;
  senders: string[];
  receivers: string[];
  handlers?: string[];
  // Several senders and several receivers, and nothing tells which of them
  // belong together.
  unresolved?: boolean;
}

// A service that sent one schema while handling another.
export interface SchemaStep {
  from_schema_id: string;
  to_schema_id: string;
  service: string;
  count: number;
  last_seen_at: string;
}

// A service that receives what another sends.
export interface SchemaDependency {
  schema_id: string;
  source: string;
  target: string;
  state: SchemaDependencyState;
  joined: number;
  sent: number;
  received: number;
  environments?: string[];
  evidence?: string[];
  reason: string;
  last_seen_at?: string;
  decided_by?: string;
  decided_at?: string;
}

export interface SchemaTopology {
  enabled: boolean;
  schemas: TopologySchema[];
  steps: SchemaStep[];
  dependencies: SchemaDependency[];
  dismissed: SchemaDependency[];
  environments: string[];
  // By schema id.
  integrations: Record<string, { id: string; slug: string; name: string }[]>;
}

export interface SchemaDiscoveryPreview {
  values: {
    name: string;
    attribute: string;
    values?: string[];
    spans: number;
    services: string[];
    directions: SchemaDirection[];
  }[];
  totals: Record<string, number>;
  limit: number;
  days: number;
}

// ── Maps (data transformations) ─────────────────────────────────────────
// A Map is a transformation from one schema shape to another: XSLT, jq,
// JSONata, Liquid, Mustache, Handlebars, …  The optional `from_schema`
// and `to_schema` references describe the input and output shape; the
// `content` field holds the transformation source itself.

// SchemaRef is the thin handle hydrated alongside a Map — just enough
// to render a chip and link back to /schemas without paying for the
// full content body.
export interface SchemaRef {
  id: string;
  name: string;
  version: string;
  format: string;
  kind: SchemaKind;
}

// Named `MapDoc` (not `Map`) so importing this type doesn't shadow the
// built-in `Map<K, V>` generic in consumer files. The UI label is still
// "Map" / "Maps"; only the TS identifier carries the suffix.
export interface MapDoc {
  id: string;
  organization_id?: string;
  name: string;
  version: string;
  description: string;
  format: string;
  content: string;
  created_at?: string;
  updated_at?: string;
  from_schema_id?: string | null;
  to_schema_id?: string | null;
  // Hydrated by the API on list / get responses; null when the
  // corresponding *_id is null.
  from_schema?: SchemaRef | null;
  to_schema?: SchemaRef | null;
}

export interface MapInput {
  name: string;
  version: string;
  description: string;
  format: string;
  content: string;
  // Empty string clears the link in that direction.
  from_schema_id: string;
  to_schema_id: string;
}

// ── Map execution / testing ─────────────────────────────────────────────
// Backed by POST /api/v1/maps/{id}/execute. The endpoint runs the map's
// transformation against the sample input and optionally validates both
// sides against the pinned from / to schemas.

export interface MapExecuteRequest {
  input: string;
}

export interface MapValidationResult {
  skipped: boolean;
  skip_reason?: string;
  valid: boolean;
  errors?: string[];
  schema_name?: string;
}

export interface MapExecuteResponse {
  output: string;
  // Runtime-level diagnostic (libxslt parse error, Liquid syntax error).
  // Empty when execution succeeded.
  engine_error: string;
  input_validation: MapValidationResult;
  output_validation: MapValidationResult;
}

export interface ServiceDetailResponse {
  visible_signals?: string[];
  service_name: string;
  service_namespace: string;
  status?: ServiceStatus;
  window: Window;
  stats: ServiceStats;
  // Bucketed series behind the golden-signal sparklines. Absent if the
  // backend couldn't compute it (sparklines then render flat).
  stats_series?: ServiceStatsSeries;
  // Every facet matching the service, each tagged auto/manual. A set,
  // not a single kind — a service that consumes a queue AND collects
  // files carries both, and the header shows both.
  service_facets?: ServiceFacetRef[];
  integrations: IntegrationRef[];
  // Tags attached to the service. Always present (possibly empty).
  tags?: Tag[];
  links?: ExternalLink[];
  recent_spans: SpanSummary[];
  // Current "clear errors" acknowledgement, if the team has cleared
  // this service's errors. Absent when not cleared.
  error_ack?: ServiceErrorAck;
  // Whether this service is flagged as a monitored "system" + which kind.
  is_system?: boolean;
  system_kind?: string;
  badge_public?: boolean; // public status-badge opt-in
  // Persisted, unacknowledged error traces behind the built-in "error
  // span → unhealthy" check. >0 means that check is firing (the service
  // is unhealthy for this reason); the health-check view surfaces it and
  // links to the offending traces. 0 when none / acknowledged.
  open_error_count?: number;
}

// A service's "clear errors" acknowledgement: errors at or before
// acknowledged_until don't count toward health until new ones arrive.
export interface ServiceErrorAck {
  service_name: string;
  acknowledged_until: string;
  comment?: string;
  acknowledged_by?: string;
  acknowledged_by_name?: string;
  acknowledged_at: string;
}

export interface TraceDetailResponse {
  trace_id: string;
  /** When this cell began storing span links. A trace that ran entirely
   *  before it has UNKNOWN hand-offs; one that ran after has none. An
   *  empty link array cannot tell those apart on its own. */
  links_recorded_since?: string;
  spans: SpanSummary[];
  // truncated=true when the trace had more spans than the server-side
  // cap. UI renders a banner so a 50K-span runaway trace doesn't look
  // identical to a complete 5K-span trace.
  truncated?: boolean;
  /** Messages this one follows on from — read off this trace's own span
   *  links. An OTel link is written on the span that was CAUSED and
   *  points back at its cause, so a trace's own links are its
   *  predecessors. */
  continued_from?: LinkedTrace[];
  /** Messages that follow on from this one, found by searching for
   *  traces whose links point here. The direction "where did my message
   *  go" runs in, and the only one a trace cannot answer about itself. */
  continued_into?: LinkedTrace[];
  /** Hand-offs in either direction withheld because the caller cannot
   *  see any service in the other trace. Shown, never swallowed: a
   *  chain that is quietly short looks complete. */
  linked_traces_hidden?: number;
}

// One hand-off in a chain, always oriented along the FLOW: `from` ran
// first and handed to `into`. Not along the link pointer, which runs the
// other way.
export interface ChainEdge {
  from: string;
  into: string;
}

export interface ChainNode extends LinkedTrace {
  /** Hops from the origin; 0 is the origin itself. */
  depth: number;
}

// The whole reachable chain around one message — "Include all".
export interface TraceChainResponse {
  origin: string;
  nodes: ChainNode[];
  edges: ChainEdge[];
  /** Messages withheld by policy. Shown, never swallowed. */
  hidden?: number;
  /** Which bound stopped the walk. They mean different things to a
   *  reader: one says the chain is longer, the other that it is wider. */
  truncated_depth?: boolean;
  truncated_nodes?: boolean;
}

// The far side of a hand-off. A summary on purpose — one message is one
// trace, and inlining the other side's spans would erase the distinction
// the product's counting, SLAs and health all rest on. A doorway.
export interface LinkedTrace {
  trace_id: string;
  /** What STARTED over there: the linked trace's first span. */
  service_name: string;
  span_name: string;
  started_at: string;
  span_count: number;
  has_error: boolean;
  /** On a continued_into entry: the span in THIS trace that was linked
   *  to — the step that handed over. Lets the graph draw the hand-off
   *  leaving that step rather than the trace in general. */
  from_span_id?: string;
}

// Flow graph types (used for the integration-level service map and the
// trace-level "where did it fail" view).

export interface FlowNode {
  service_name: string;
  trace_count: number;
  error_trace_count: number;
  // Health ("ok" / "unhealthy"), driven by the service's configured health
  // checks. The integration graph colours nodes by this; absent in the
  // single-trace flow (which colours by that trace's own span errors).
  status?: ServiceStatus;
}

export interface FlowEdge {
  source: string;
  target: string;
  call_count: number;
  error_count: number;
  /** "link" when the dependency is an asynchronous hand-off (a span
   *  link to another trace) rather than a call. A queue and a function
   *  call are different facts about a dependency; drawing them the same
   *  says something false about latency and coupling. "confirmed" is a
   *  dependency no trace shows and a person confirmed in the schema
   *  topology (issue #53); it has no counts. */
  kind?: "link" | "confirmed";
  /** The message types a confirmed dependency rests on. */
  schemas?: string[];
  /** A call or hand-off the integration's rules selected in an earlier hour but not
   *  in the window on screen: part of its shape, with no counts.
   *  last_seen_at is the end of the last hour it was made in (or now,
   *  for the current hour): the rollups keep hours, not minutes. */
  remembered?: boolean;
  last_seen_at?: string;
}

// FlowSchemaRef — a schema pinned to a service with its direction
// ("in" = incoming/consumed, "out" = outgoing/produced, "handles" = seen
// on a span that does neither).
export interface FlowSchemaRef {
  schema_id: string;
  name: string;
  version?: string;
  format?: string;
  direction: SchemaDirection;
  observed?: boolean;
  manual?: boolean;
  // The schema registry that keeps it, and whether it no longer has it.
  registry?: string;
  removed?: boolean;
}

// FlowMap — a transformation relevant to the integration (its input or
// output schema is used by a member service).
export interface FlowMap {
  id: string;
  name: string;
  from_schema?: string;
  to_schema?: string;
  format?: string;
}

export interface FlowResponse {
  window: Window;
  nodes: FlowNode[];
  edges: FlowEdge[];
  // Data-shape overlay: schemas pinned per member service (in/out) and
  // the maps that transform between them. Absent when nothing is linked.
  service_schemas?: Record<string, FlowSchemaRef[]>;
  maps?: FlowMap[];
  // True when the user's selected window had no matching services
  // and the topology was filled from a wider historical window so the
  // graph still renders. Per-node counts reflect that historical
  // window in that case — the UI badges the panel accordingly.
  historical?: boolean;
  /**
   * A structural shape could be drawn from a wider historical window.
   * Reported without drawing it, because finding out costs a self-join
   * across ninety days of traces - the panel offers it instead.
   */
  historical_available?: boolean;
  // One message projected onto this graph, present only when the flow
  // was requested with a trace id.
  trace?: TraceProjection;
  // The projected trace ran outside the selected range. The projection
  // is still right (the graph's shape does not depend on the window),
  // but the counts on screen describe a period the message was not in.
  trace_outside_window?: boolean;
}

/** How one member service relates to one projected message.
 *
 *  There is deliberately no "waiting" or "in progress" state. A span is
 *  only stored once it has ENDED, so a node with no span could be still
 *  running, never sent, or crashed before export, and colouring that
 *  absence as activity would be a guess dressed up as an answer. */
export type TraceNodeStateKind =
  /** The message has spans here. */
  | "reached"
  /** Reached, and at least one span failed. Usually where it stopped. */
  | "failed"
  /** No span here, but an immediate upstream was reached: the frontier,
   *  and the place to look. Derived from the graph's edges. */
  | "next"
  /** No span, and no reached upstream. The message never got near it. */
  | "not_reached";

export interface TraceNodeState {
  service_name: string;
  state: TraceNodeStateKind;
  span_count: number;
  error_count: number;
  first_seen?: string;
  last_seen?: string;
  /** For state "next": the reached upstream this node follows. */
  after_service?: string;
}

export interface TraceProjection {
  trace_id: string;
  nodes: TraceNodeState[];
  /** "source|target" keys the message actually traversed. */
  traversed_edges: string[];
  /** Deepest service the message is known to have reached. */
  last_reached?: string;
  /** Spans belonging to services outside this integration. Surfaced
   *  rather than hidden: a high count means the graph is not the whole
   *  story for this message. */
  spans_outside_integration: number;
  started?: string;
  ended?: string;
}

// ServiceNeighbor is one direct caller or callee of a focal service
// in the trace graph. The neighbors endpoint groups them by direction;
// these rows are what the integration-builder UI iterates over when
// suggesting dependent services to add to a new or existing integration.
//
// Counts are at trace granularity, matching FlowEdge.
export interface ServiceNeighbor {
  service_name: string;
  /** CALL traffic: parent/child nesting inside one trace. */
  trace_count: number;
  error_count: number;
  /** HAND-OFF traffic: an asynchronous span link to another trace.
   *  Kept apart from the call counts rather than summed — one counts
   *  traces that crossed a service boundary, the other traces that
   *  handed off to a different trace, and a queue is not a call. */
  link_trace_count?: number;
  link_error_count?: number;
}

// NeighborsResponse is the body of GET /services/{name}/neighbors.
// Upstream are services that called into the focal service; downstream
// are services it called. Both lists are pre-sorted by trace_count
// descending and may be empty (orphan service, leaf, or quiet window).
export interface NeighborsResponse {
  service_name: string;
  window: Window;
  upstream: ServiceNeighbor[];
  downstream: ServiceNeighbor[];
}

// FacetMappingOperator mirrors the closed set the backend enforces.
// "exists" matches any span where the attribute is set and non-empty
// — for everything else the value is compared lexically.
export type FacetMappingOperator =
  | "equals"
  | "prefix"
  | "suffix"
  | "contains"
  | "exists";

// FacetMappingAttributeSource picks SpanAttributes vs ResourceAttributes
// on the underlying span. Both are populated by the OTel collector;
// resource attributes apply to every span the service emits while span
// attributes are per-operation.
export type FacetMappingAttributeSource = "span" | "resource";

// FacetMappingIOKind / IORole mirror the closed set the built-in
// facets recognize. A mapping classifies matching spans as carrying
// the chosen (kind, role) pair, which then drives facet matching and
// per-facet widget filtering.
export type FacetMappingIOKind = "file" | "queue" | "stream" | "http" | "db" | "email";
export type FacetMappingIORole = "input" | "output";

// FacetMapping is one user-defined rule for a service: "treat spans
// where attribute X satisfies condition Y as having io.kind=K and
// io.role=R." Lets users bring services without io.kind/io.role
// attributes into the facet classification without re-instrumenting.
export interface FacetMapping {
  id: string;
  organization_id: string;
  service_name: string;
  attribute_source: FacetMappingAttributeSource;
  attribute_key: string;
  match_operator: FacetMappingOperator;
  // Empty string when match_operator === "exists".
  match_value: string;
  set_io_kind: FacetMappingIOKind;
  set_io_role: FacetMappingIORole;
  created_at: string;
  updated_at: string;
}

export interface FacetMappingsResponse {
  service_name: string;
  mappings: FacetMapping[];
}

export interface CreateFacetMappingRequest {
  attribute_source: FacetMappingAttributeSource;
  attribute_key: string;
  match_operator: FacetMappingOperator;
  match_value: string;
  set_io_kind: FacetMappingIOKind;
  set_io_role: FacetMappingIORole;
}

export interface TraceSummary {
  trace_id: string;
  trace_start: string;
  duration_ms: number;
  has_error: boolean;
  total_spans: number;
  service_count: number;
  first_span_name: string;
  attributes?: Record<string, string>;
}

export interface ServiceTracesResponse {
  service_name: string;
  window: Window;
  traces: TraceSummary[];
}

export type MatcherOperator =
  | "equals"
  | "prefix"
  | "suffix"
  | "contains"
  | "regex"
  | "not_equals"
  | "not_contains"
  // exists / not_exists ask whether the attribute is carried. Attribute
  // conditions only - the backend rejects them on the service name.
  | "exists"
  | "not_exists";

export interface Integration {
  id: string;
  /** The union of the member services' facets — what KINDS of work this
   *  integration does (HTTP input, file output, …). Present on the LIST
   *  endpoint. The always-on "core" facet is excluded server-side: it
   *  matches every service and would appear on every row. */
  service_facets?: ServiceFacetRef[];
  organization_id: string;
  slug: string;
  name: string;
  description: string;
  // Public status-badge opt-in. Present on single-integration (detail)
  // responses; absent on the list endpoint.
  badge_public?: boolean;
  /** How the matcher rules combine: "any" (the union, the default) or
   *  "all" (every rule, satisfied within one trace). */
  rule_match?: RuleMatch;
  // Span attributes promoted to columns in this integration's message
  // list, in column order. Detail responses only; empty/absent means
  // the default columns.
  message_columns?: MessageColumn[];
  /** Which attributes this integration may be filtered by, and the
   *  label each is shown under (issue #31). Empty = unrestricted. */
  message_filters?: { kind?: "builtin" | "attribute"; key: string; label: string }[];
  created_at: string;
  updated_at: string;
  // Present on the list endpoint (IntegrationSummary), absent on
  // single-integration responses where the status field appears at
  // the top level of the wrapper instead.
  status?: ServiceStatus;
  service_count?: number;
  // Member service names (persisted catalog membership) — present on the list
  // endpoint, independent of window traffic.
  services?: string[];
  unhealthy_count?: number;
  trace_count?: number;
  error_trace_count?: number;
  // Distinct traces that breached a trace-completion SLA in the window.
  // A missed-SLA failure, disjoint from error_trace_count; counts
  // against success rate and pulls status to at least "errors".
  delayed_trace_count?: number;
  // Per-integration traffic sparkline: distinct trace counts bucketed
  // across the window. Only present when the list is requested with
  // ?series=1 (the dashboard). All-zeros for a quiet integration.
  traffic_series?: number[];
  // Where traffic_series' buckets fall: bucket i starts at
  // traffic_series_start + i * traffic_series_step_seconds.
  traffic_series_start?: string;
  traffic_series_step_seconds?: number;
  /** 95th-percentile span duration in the window, with ?series=1.
   *  Absent when no span was timed. */
  p95_duration_ms?: number;
  // User-defined metadata values for this integration on the list
  // endpoint, keyed by field key. Only includes saved values; the
  // schema lives at the top-level metadata_fields on the response
  // wrapper.
  metadata_values?: Record<string, string>;
  // Tags are returned by the list endpoint (always present, possibly
  // empty). On single-integration responses they live at the top
  // level of the wrapper (see IntegrationDetail.tags).
  tags?: Tag[];
  /** Environments the integration is expected to run in (issue #40).
   *  "" is "(no environment)". A declared one with no traffic reads quiet. */
  declared_environments?: string[];
  /** A notification goes out, through the integration's profile, when its
   *  services record errors nobody has acknowledged. Off by default. */
  notify_unacknowledged_errors?: boolean;
  /** Status per environment, worst first, when the list was asked for it. */
  environments?: EnvironmentStatus[];
}

/** One integration's state in one environment (issue #40). */
export interface EnvironmentStatus {
  /** "" is "(no environment)". */
  environment: string;
  status: ServiceStatus;
  trace_count: number;
  error_trace_count: number;
  declared: boolean;
  /** Has the production role: confirmed in the settings, or suggested
   *  by its name. */
  production?: boolean;
}

/** One of an integration's environments, for the picker: its status
 *  plus whether logs and metrics came from it too. */
export interface IntegrationEnvironment extends EnvironmentStatus {
  log_records: number;
  metric_rows: number;
}

/** An environment's role (issue #40): production or not, confirmed by
 *  an operator or suggested by its name. */
export interface EnvironmentRole {
  environment: string;
  role: "production" | "non-production";
  confirmed: boolean;
  /** Telemetry came from it in the window. */
  seen: boolean;
}

/** The cell's telemetry-environment setting. */
export interface TelemetryEnvironmentSetting {
  key: string;
  aliases: Record<string, string>;
  /** Confirmed roles; an environment not in it has its suggested role. */
  roles: Record<string, "production" | "non-production">;
  /** What every page starts on until somebody chooses (#49). */
  open_on: "production" | "all";
}

export interface Matcher {
  id: string;
  integration_id: string;
  attribute: string;
  operator: MatcherOperator;
  value: string;
  match_group: number;
  // The group this matcher belongs to selects its matching spans plus
  // every span below them in the trace. Read per match_group.
  include_descendants?: boolean;
  /** The member (one entry on the Services tab) the group belongs to.
   *  "One trace through every service" requires one group per member. */
  member?: number;
  created_at: string;
}

/** A metric or log source of an integration (issue #43): telemetry from
 *  a service that is not a member, a broker's queue for instance, that is
 *  evidence about the integration. Never in its flow or message counts. */
/** A source condition's operator: a matcher's, or a numeric comparison
 *  of the attribute read as a number. */
export type SourceOperator = MatcherOperator | "gt" | "gte" | "lt" | "lte";

export interface IntegrationSource {
  signal: "metrics" | "logs";
  origin_kind: "service" | "system";
  /** A service name, or a system id. */
  origin: string;
  conditions: { attribute: string; operator: SourceOperator; value: string }[];
  /** Metric sources: which metrics, as globs; empty is all. */
  metric_names: string[];
}

/** A source as read back: a system origin's name and services now. */
export interface IntegrationSourceView extends IntegrationSource {
  id: string;
  origin_name: string;
  origin_services: string[];
}

export interface IntegrationDetail {
  can_manage?: boolean;
  integration: Integration;
  matchers: Matcher[];
  /** Metric and log sources (issue #43). */
  sources?: IntegrationSourceView[];
  // services, status, and window are returned by GET; absent on the
  // POST (create) response. The detail page is the canonical place
  // to see the matched services and aggregate health.
  services?: ServiceSummary[];
  status?: ServiceStatus;
  // tags attached to the integration. Always present on GET, omitted
  // on the create response (which the frontend follows up with an
  // explicit attach for any preselected tags).
  tags?: Tag[];
  // External links in their saved order (runbook, console, repository).
  links?: ExternalLink[];
  // What each member receives and sends, by service name.
  service_schemas?: Record<string, FlowSchemaRef[]>;
  window?: Window;
  // Integration-level distinct trace counts over the window. Unlike
  // summing per-service trace_count, a trace spanning two of the
  // integration's services is counted once — so this matches the
  // Messages tab (which groups by TraceId). Present on GET only.
  message_count?: number;
  error_message_count?: number;
  // Distinct traces that breached a trace-completion SLA in the window
  // (a missed-SLA failure, disjoint from error_message_count). Present
  // on GET only; zero when the integration has no completion rule.
  delayed_message_count?: number;
  // Firing health checks scoped to this integration's members (or the
  // integration itself), and unacknowledged errors on its members. Present
  // on GET only — these let the Errors tab badge reflect failing checks /
  // open errors, not just failed traces.
  failing_check_count?: number;
  open_error_count?: number;
  // User-defined metadata: definitions applicable to integrations
  // alongside the saved values (key → string).
  metadata_fields?: MetadataField[];
  metadata_values?: Record<string, string>;
}

// ── User-defined metadata fields ────────────────────────────────────────
export type MetadataFieldType = "text" | "boolean" | "number" | "select";

export interface MetadataField {
  id: string;
  key: string;
  label: string;
  type: MetadataFieldType;
  options?: string[]; // for type=select
  description: string;
  applies_to_integration: boolean;
  applies_to_service: boolean;
  applies_to_system: boolean;
  system_type_key: string; // "" = all systems; else only that type
  required: boolean;
  created_at?: string;
  updated_at?: string;
}

export interface MetadataFieldInput {
  key: string;
  label: string;
  type: MetadataFieldType;
  options?: string[];
  description: string;
  applies_to_integration: boolean;
  applies_to_service: boolean;
  applies_to_system: boolean;
  system_type_key: string;
  required: boolean;
}

export interface SystemMetadataResponse {
  fields: MetadataField[];
  metadata_values: Record<string, string>;
}

// Tags — flat, org-scoped vocabulary attachable to integrations and
// services. v1 carries only name + slug + color; categories may be
// added later as a separate field. See docs/tags.md.
// ExternalLink is a link to somewhere outside Sluicio: a runbook, a vendor
// console, a repository. An empty label shows the URL's host.
export interface ExternalLink {
  label: string;
  url: string;
}

// MemberLink is a member service's link, shown on its system.
export interface MemberLink extends ExternalLink {
  service: string;
}

export interface Tag {
  id: string;
  organization_id: string;
  slug: string;
  name: string;
  // Lowercase hex color, "#rgb" or "#rrggbb".
  color: string;
  created_at: string;
  updated_at: string;
}

export interface CreateTagRequest {
  slug: string;
  name: string;
  color: string;
}

export interface UpdateTagRequest {
  name: string;
  color: string;
}

// TagWithUsage is what /api/v1/tags?include=usage returns: a Tag
// plus the number of integrations and services it's attached to.
// The management page uses the counts to render informed delete
// confirmations.
export interface TagWithUsage extends Tag {
  integration_count: number;
  service_count: number;
}

export type RuleMatch = "any" | "all";

/** The deferred half of an integration row: everything that needs a
 *  telemetry read. Merged onto the row it names. */
export interface IntegrationStats {
  id: string;
  status?: ServiceStatus;
  service_count?: number;
  services?: string[];
  unhealthy_count?: number;
  trace_count?: number;
  error_trace_count?: number;
  delayed_trace_count?: number;
  traffic_series?: number[];
  traffic_series_start?: string;
  traffic_series_step_seconds?: number;
  p95_duration_ms?: number;
  environments?: EnvironmentStatus[];
}

export interface CreateIntegrationRequest {
  slug: string;
  name: string;
  description: string;
  matchers: {
    attribute?: string;
    operator: MatcherOperator;
    value: string;
    match_group?: number;
    include_descendants?: boolean;
    member?: number;
  }[];
  rule_match?: RuleMatch;
}

// Service facets and widgets --------------------------------------------

export type WidgetKind = "counter" | "throughput" | "error_rate" | "latency" | "breakdown";

// A facet's definition without widget data — name, description, the
// widget descriptors (kind/name/description, not their values), and
// the attribute keys the UI should highlight on every span tied to a
// service that has this facet.
// How Sluicio detects a facet — the OTel instrumentation a producer
// must emit for the facet to be applied to its service.
export interface FacetMatch {
  // (key=value) span-attribute pairs that must all be present on the
  // same span, e.g. io.kind=file AND io.role=input.
  span_attributes?: { key: string; value: string }[];
  // OTel span kinds that drive the match (e.g. Internal for Worker).
  span_kinds?: string[];
  // True for the baseline facet applied to every service.
  always?: boolean;
  // Optional human clarification (e.g. Worker's "and no I/O spans").
  note?: string;
}

export interface ServiceFacetShape {
  slug: string;
  name: string;
  description: string;
  widgets: { kind: WidgetKind; name: string; description: string }[];
  // Attribute keys the UI should highlight on every span belonging to
  // a service that has this facet. For file-input this is file.name +
  // transfer.source.host etc.
  key_attributes: string[];
  // What a service must emit for Sluicio to apply this facet.
  match: FacetMatch;
  // True for org-defined ("custom") facets — editable/deletable in the UI.
  // Built-in facets are read-only.
  custom?: boolean;
}

export interface ServiceFacetsListResponse {
  facets: ServiceFacetShape[];
}

export interface ServiceFacetDetailResponse {
  facet: ServiceFacetShape;
  services: ServiceSummary[];
  window: Window;
}

// Widget data shapes returned by /services/{name}/widgets ---------------

export interface CounterData {
  value: number;
  subtitle?: string;
}

export interface TimePointData {
  ts: string;
  value: number;
}

export interface ErrorRatePointData {
  ts: string;
  total: number;
  errors: number;
  rate: number;
}

export interface LatencyPointData {
  ts: string;
  p50_ms: number;
  p95_ms: number;
  p99_ms: number;
}

export interface BreakdownRowData {
  key: string;
  total: number;
  errors: number;
}

// A widget result. Data shape varies by kind; `data` is null if
// computation failed for that widget. UI should render an empty state.
export interface WidgetResult {
  kind: WidgetKind;
  name: string;
  description: string;
  data:
    | CounterData
    | TimePointData[]
    | ErrorRatePointData[]
    | LatencyPointData[]
    | BreakdownRowData[]
    | null;
}

// One facet section on a service's dashboard: the facet identity plus
// the computed widget values that belong to it.
export interface FacetWidgetsResult {
  slug: string;
  name: string;
  description: string;
  // "auto" or "manual" — see ServiceFacetRef.source. A "manual" section
  // was assigned via a facet override and may have empty widgets when
  // the service emits no matching telemetry.
  source?: FacetSource;
  widgets: WidgetResult[];
}

// Facet overrides — manual include/exclude decisions layered on top of
// auto-detection. See docs and the ServiceFacetsEditor component.
export type FacetOverrideAction = "include" | "exclude";

// FacetOverrideRow is one facet in the editor's view of a service: its
// identity plus how it currently resolves. `effective` is the checkbox
// state; `removable` is false for the always-on core facet.
export interface FacetOverrideRow {
  slug: string;
  name: string;
  description: string;
  auto_detected: boolean;
  override: FacetOverrideAction | null;
  effective: boolean;
  removable: boolean;
}

export interface FacetOverridesResponse {
  service_name: string;
  window: Window;
  facets: FacetOverrideRow[];
}

// UpdateFacetOverridesRequest replaces a service's entire override set.
// Both arrays hold facet slugs; the server keeps them disjoint and
// ignores the core facet.
export interface UpdateFacetOverridesRequest {
  include: string[];
  exclude: string[];
}

export interface ServiceWidgetsResponse {
  service_name: string;
  window: Window;
  // Facet sections in the order returned by the cell, with the
  // always-on `core` facet last. Stack them top-to-bottom in the UI.
  facets: FacetWidgetsResult[];
}

// Custom metrics --------------------------------------------------------

export type MetricOperator = "gt" | "gte" | "lt" | "lte";

// One attribute predicate on a query-backed custom metric (AND-combined).
// ServiceReading is one "show on service page" health check with its
// latest value tile. Custom metrics are unified into health checks: a
// telemetry check's value is the one the evaluator computed; a pushed
// check's value is the last one POSTed in.
export interface ServiceReading {
  rule_id: string;
  name: string;
  unit: string;
  source: "telemetry" | "pushed";
  operator: AlertOperator;
  threshold: number;
  value?: number;
  observed_at?: string;
  has_value: boolean;
  breached: boolean;
}

export interface ServiceReadingsResponse {
  service_name: string;
  readings: ServiceReading[];
}

// Where a message stands against one of its integration's trace-completion
// rules (the completion column, and the MCP search).
export interface TraceCompletionStatus {
  rule_id: string;
  rule_name: string;
  state: "complete" | "waiting" | "delayed" | "not_started";
  stage?: number;
  stage_name?: string;
  stages: number;
  reached: number;
}

export interface TraceSearchResult {
  // Present when the completion column is shown, inside an integration.
  completion?: TraceCompletionStatus[];
  /** Present when the search asked for payload links inline (the CSV
   *  export); the lists fetch them after rendering. Keyed by attribute. */
  payload_links?: Record<string, PayloadLinks>;
  /** Present when the search asked for schemas inline, likewise. */
  schemas?: MessageSchemas;
  trace_id: string;
  trace_start: string;
  duration_ms: number;
  has_error: boolean;
  total_spans: number;
  service_count: number;
  matched_service: string;
  matched_span_name: string;
  attributes?: Record<string, string>;
  // The spans that satisfied the query, oldest first. Absent when the
  // search had no span-level predicate (e.g. "everything in the last
  // hour"), which means "no opinion" rather than "nothing matched" —
  // the trace view keeps its own default selection in that case.
  matched_span_ids?: string[];
  /** What failed: the first exception a failing span recorded (its
   *  exception event, else exception.* attributes). Absent when none did. */
  exception_type?: string;
  exception_message?: string;
  // The integration's promoted column values, keyed by attribute key.
  // Resolved against EVERY span of the trace, not only the matched one,
  // so a value set deep in a flow still reaches the list. A key no span
  // carried is absent; the column stays and the cell is blank.
  promoted?: Record<string, string>;
}

// MessageColumn is one column of an integration's message list: either
// a built-in fact or a promoted span attribute. Order is the column
// order. An entry with no `kind` is an attribute — that is what rows
// written before built-ins were configurable contain.
export interface MessageColumn {
  kind?: "builtin" | "attribute";
  key: string;
  label: string;
}

export const isAttributeColumn = (c: MessageColumn) => c.kind !== "builtin";

// The built-in column ids, mirroring the Go constants. The status pip,
// the timestamp and the "open" affordance are deliberately NOT here:
// they are not columns and cannot be removed. A message list with no
// time cannot be read and one with no way in cannot be used.
export const BUILTIN_COLUMNS = ["msg_id", "service", "step", "duration", "completion", "schema"] as const;
export type BuiltinColumnID = (typeof BUILTIN_COLUMNS)[number];

// The server's cap on ATTRIBUTE columns, mirrored so the picker can
// stop offering "add" before a request it knows will be refused.
// Built-ins do not count against it.
export const MAX_MESSAGE_COLUMNS = 5;

// Keyset cursor for the next page of message search results. Both
// fields are opaque strings the client round-trips unchanged.
export interface MessageCursor {
  ts: string;
  id: string;
}

export interface SearchResponse {
  // The free-text query that produced this result set. The
  // structured /messages/search endpoint emits an empty string here
  // since the request has no single needle — the filter list does
  // the work and is echoed back to the client through context.
  query: string;
  window: Window;
  total: number;
  results: TraceSearchResult[];
  // Set by /messages/search when more rows may follow; absent on the
  // free-text /search endpoint.
  next_cursor?: MessageCursor;
  // The promoted columns this result set was queried under, in column
  // order. Comes back with the rows so headers and values always agree;
  // taking them from a separately-fetched integration could label a
  // column from a configuration the rows were not queried with.
  message_columns?: MessageColumn[];
  // The steps one of which a trace needs to count as a message of the
  // integration searched, from its trace-completion rules. Only such
  // traces are listed unless all_traces was asked for.
  start_spans?: string[];
}

// Global search (top-navbar "search everything", #28) ------------------
//
// GET /global-search?q= returns hits grouped by source. Phase 1 covers
// integrations, services, messages (trace spans), logs (body contains)
// and metrics (by name); each group is capped, with has_more + a
// see_all_href driving the "click for the full list" affordance.
export type GlobalSearchType =
  | "integration"
  | "service"
  | "system"
  | "message"
  | "log"
  | "metric"
  | "facet"
  | "tag"
  | "metadata"
  | "map"
  | "schema";

export interface GlobalSearchHit {
  type: GlobalSearchType;
  label: string;
  sublabel?: string;
  href: string;
  // When a message or log happened.
  time?: string;
}

export interface GlobalSearchGroup {
  type: GlobalSearchType;
  label: string;
  hits: GlobalSearchHit[];
  has_more: boolean;
  see_all_href?: string;
  // Names that match but do not run in the environments being read.
  in_other_environments?: number;
}

export interface GlobalSearchResponse {
  query: string;
  groups: GlobalSearchGroup[];
  // Sources that failed or ran out of time. Not the same as no matches.
  unavailable?: GlobalSearchType[];
}

// Messages search & saved views ---------------------------------------
//
// The Messages page in the UI is driven by these endpoints. A
// MessageFilter is the wire-shape that mirrors the FilterEditor's
// Filter type — same field names, same op vocabulary — so the
// frontend can serialize its in-memory state directly.

export type MessageField =
  | "payload"
  | "time"
  | "integration"
  | "status"
  | "service"
  | "errorType"
  | "schema"
  | "traceId"
  | "spanId";

export type MessageOperator =
  | "equals"
  | "contains"
  | "is"
  | "in"
  | "matches"
  // Negations are universal over a message: the server compiles them to
  // an anti-join, so the row means "no step in this message satisfies
  // the positive form" rather than "some step does not".
  | "not_equals"
  | "not_contains"
  | "exists"
  | "not_exists";

export interface MessageFilter {
  id?: string;
  field: MessageField;
  fieldPath?: string;
  op: MessageOperator;
  value: string;
  removable?: boolean;
  // locked: the row is fixed by the page's scope (e.g. the integration
  // pill on /integrations/:id/messages). The editor renders it as a
  // read-only pill and the server ignores attempts to change it.
  locked?: boolean;
  // optional: the user has muted this row but kept it as a reminder.
  // The search engine treats optional rows as a no-op.
  optional?: boolean;
  // A positive payload row can ask for the steps below its matches too.
  // The rest of the query then picks the anchor steps and their children
  // follow whether or not they match.
  includeDescendants?: boolean;
}

// MessageViewScope pins a saved view to a specific entity. The frontend
// uses it to show "in <integration>" badges in the global search rail
// and to route the user back to the entity's Messages tab when they
// open a scoped view. nil/empty fields = global view.
export interface MessageViewScope {
  integrationId?: string;
  serviceId?: string;
}

/** Who sees a saved view: only the person who saved it, one team, or
 *  everyone in the organization. Fixed when the view is created. */
export type MessageViewVisibility = "private" | "team" | "org";

export interface MessageView {
  id: string;
  name: string;
  description?: string;
  mine: boolean;
  pinned: boolean;
  /** False for a private view. Kept for older clients; read visibility. */
  shared: boolean;
  visibility: MessageViewVisibility;
  /** The team of a team view, and its name. */
  groupId?: string;
  groupName?: string;
  /** Whether you may change or delete it. */
  canManage: boolean;
  filters: MessageFilter[];
  // Always emitted by the server (even when empty) so the UI can do
  // `view.scope.integrationId` without a presence check.
  scope: MessageViewScope;
  /** This view's own column set. Absent means the view has no opinion
   *  and inherits the integration's; an empty array means it
   *  deliberately shows only the fixed chrome. The two are different
   *  and both round-trip. */
  messageColumns?: MessageColumn[];
  resultCount?: number;
  lastEditedAt: string;
  createdAt: string;
  updatedAt: string;
}

export interface MessageViewsResponse {
  views: MessageView[];
}

export interface UpdateMessageViewRequest {
  name: string;
  description?: string;
  pinned: boolean;
  filters: MessageFilter[];
  scope?: MessageViewScope;
  /** Omit to leave the view inheriting; send [] to show no columns. */
  messageColumns?: MessageColumn[];
}

export interface CreateMessageViewRequest extends UpdateMessageViewRequest {
  visibility: MessageViewVisibility;
  /** Required for a team view. */
  groupId?: string;
}

export interface MessageAttributeKey {
  key: string;
  source: "span" | "resource";
  useCount: number;
  /** What to show instead of the raw key, when the integration has
   *  named this attribute (issue #31). Display only — the filter, the
   *  query and the audit trail all keep `key`. */
  label?: string;
}

export interface MessageFieldDescriptor {
  field: MessageField;
  label: string;
  description: string;
  operators: MessageOperator[];
  enumValues?: string[];
  attributeKeys?: MessageAttributeKey[];
}

export interface MessageFieldsResponse {
  window: Window;
  fields: MessageFieldDescriptor[];
}

export interface MessageSearchRequest {
  range?: string;
  limit?: number;
  filters: MessageFilter[];
  cursor?: MessageCursor;
  /** The saved view being run. Does not affect WHICH messages come
   *  back — the filters say that — only which columns. Sent as an id so
   *  the server resolves the set from stored state; a client echoing
   *  columns could label a heading the rows were not queried under. */
  viewId?: string;
  /** Fill each result's payload_links inline (the CSV export). */
  payload_links?: boolean;
  /** And each result's schemas. */
  schemas?: boolean;
  /** Also the traces an integration does not count as its messages. */
  all_traces?: boolean;
}

// Identity, organizations, roles --------------------------------------
//
// A user belongs to one or more organizations, and within each org
// they hold one or more roles. Roles — not users — carry permissions.
// The list below is the closed set for now; new roles should be added
// here and given a permission mapping in lib/useCurrentUser.ts.
//
//   org-admin               manage members, roles, billing, org settings
//   integration-contributor create/edit/archive integrations, service
//                           types, topology, alerts
//   operator                ack/replay/retry stuck messages, mute alerts
//   viewer                  read-only across everything
//
// Server-side the same role check must be enforced on the API — the
// UI gate is convenience, not security.

export type RoleSlug =
  | "org-admin"
  | "integration-contributor"
  | "operator"
  | "viewer";

export interface Role {
  slug: RoleSlug;
  name: string;
}

export interface Organization {
  id: string;
  slug: string;
  name: string;
}

export interface OrganizationMembership {
  organization: Organization;
  roles: Role[];
}

export interface User {
  id: string;
  email: string;
  name: string;
  // initials are precomputed so the avatar doesn't have to guess at
  // names like "Mary-Anne O'Connor".
  initials: string;
  // Cell operator (super-admin): gates the Operator surface + cell-wide
  // settings in the UI. The cell-api enforces the same on every route.
  isOperator: boolean;
  isDemo?: boolean;
  mustResetPassword?: boolean;
  memberships: OrganizationMembership[];
}

// ── Operator surface (cell super-admin) ────────────────────────────
// Org lifecycle + cross-org member assignment + operator management.
// Every endpoint is operator-gated on the backend (RequireOperator).

export interface OperatorOrg extends Organization {
  member_count: number;
  created_at?: string;
  updated_at?: string;
}

export interface OperatorUser {
  id: string;
  email: string;
  name: string;
  is_operator?: boolean;
  is_demo?: boolean;
}

// A member row as returned by the operator members endpoint — the same
// shape as the org-settings MemberRow (email/role/activity), reused.
export interface OperatorOrgMembersResponse {
  members: MemberRow[];
}

// Permission strings are stable identifiers checked from the UI and
// (eventually) the API. Keep them coarse — page-level, not field-level
// — and grow the list as features land.
export type Permission =
  | "integration.read"
  | "integration.write"
  | "integration.delete"
  | "stuck.replay"
  | "alert.mute"
  | "org.manage";

export interface CurrentUserResponse {
  user: User;
  // The currently active org. The avatar dropdown's org switcher
  // updates this; everything else reads it.
  active_organization_id: string;
  // True on an instance run by a platform on behalf of someone else: some
  // settings belong to the deployment, so the UI stops offering them. A
  // hint only - the server refuses them either way.
  managed?: boolean;
  // True when the org admin may set the white-label mark on this managed
  // instance (a partner's whose agreement includes it). A hint.
  managed_white_label?: boolean;
  // True when email is turned off for the instance: no email channels and
  // no mail settings. Also only a hint.
  email_disabled?: boolean;
  // True when the org's name and slug are fixed for the instance. A hint.
  org_management_disabled?: boolean;
  // What every page reads until the reader chooses environments (#49).
  environments_open_on?: "production" | "all";
  // Operators only: the orgs on the cell they are not a member of, which
  // the org switcher offers them to open as a viewer.
  other_orgs?: Organization[];
  // True while an operator is in an org they are not a member of.
  operator_visit?: boolean;
}

// Dashboards — per-user, named layouts for the Home page. The
// shape mirrors the Go dashboards.Dashboard / dashboards.Item types
// 1:1 so the wire format is a direct round-trip of the editor's
// in-memory state.
//
// autoIncludeAll = true reproduces the legacy "show every integration"
// behaviour and treats items[] as widget-type *overrides*.
// autoIncludeAll = false renders only integrations explicitly listed
// in items[].

export type DashboardWidgetType =
  | "traffic_sparkline"
  | "error_count"
  | "latency_p95"
  | "system_health";

// "system" is the ORIGINAL card: a service flagged is_system, keyed by
// name. "system_entity" is a row in `systems` — members plus its own
// health checks — keyed by id. Two different objects, so two kinds.
export type DashboardEntityKind = "integration" | "system" | "system_entity";

// Picker labels — kept beside the type so adding a new widget is a
// one-place change in the UI. system_health is omitted here: it's not an
// integration-card widget choice (system items always use it).
export const DASHBOARD_WIDGET_LABELS: Record<DashboardWidgetType, string> = {
  traffic_sparkline: "Traffic sparkline",
  error_count: "Error count",
  latency_p95: "Latency p95",
  system_health: "System health",
};

// The picker set — what a user may CHOOSE for an integration card or as
// the dashboard default. system_health is display-only (system items
// always use it; the backend rejects it everywhere else with a 400).
export const DASHBOARD_WIDGET_PICKER: DashboardWidgetType[] = [
  "traffic_sparkline",
  "error_count",
  "latency_p95",
];

export interface DashboardItem {
  id: string;
  entityKind: DashboardEntityKind;
  integrationId: string;
  systemName?: string;
  systemId?: string;
  widgetType: DashboardWidgetType;
  position: number;
  createdAt: string;
}

export interface Dashboard {
  canManage?: boolean;
  groupId?: string | null;
  id: string;
  name: string;
  isDefault: boolean;
  autoIncludeAll: boolean;
  defaultWidgetType: DashboardWidgetType;
  position: number;
  mine: boolean;
  /** Environments the dashboard reads (issue #40): empty = all, one
   *  narrows every card to it, several give each card a row per
   *  environment. "" is "(no environment)". */
  environments?: string[];
  /** Narrows "show every integration" to the ones matching a rule. */
  includeRule?: DashboardIncludeRule | null;
  // Always emitted (possibly empty) so callers never have to check
  // for presence.
  items: DashboardItem[];
  createdAt: string;
  updatedAt: string;
}

export interface DashboardsResponse {
  dashboards: Dashboard[];
}

export interface DashboardItemRequest {
  entityKind?: DashboardEntityKind;
  integrationId?: string;
  systemName?: string;
  systemId?: string;
  widgetType: DashboardWidgetType;
  position: number;
}

/** Picks a dashboard's integrations by what they are: a metadata
 *  field's value (Country = Sweden) or a tag. */
export interface DashboardIncludeRule {
  kind: "metadata" | "tag";
  /** Metadata field key; absent for a tag rule. */
  key?: string;
  /** The field's value, or the tag slug. */
  value: string;
}

export interface CreateDashboardRequest {
  groupId?: string | null;
  name: string;
  isDefault?: boolean;
  autoIncludeAll?: boolean;
  defaultWidgetType?: DashboardWidgetType;
  position?: number;
  items?: DashboardItemRequest[];
  environments?: string[];
  includeRule?: DashboardIncludeRule | null;
}

export interface UpdateDashboardRequest {
  name: string;
  isDefault: boolean;
  autoIncludeAll: boolean;
  defaultWidgetType: DashboardWidgetType;
  position: number;
  items: DashboardItemRequest[];
  environments: string[];
  includeRule?: DashboardIncludeRule | null;
}

// Ingested OTLP logs --------------------------------------------------
//
// The raw telemetry browse shapes, distinct from the custom-metrics
// (threshold) shapes above. attributes is the merged resource + log
// attribute view, matching SpanSummary.attributes.
export interface LogEntry {
  // Stable per-row id (ClickHouse LogId). Used to deep-link to a single
  // log — see client.getLog and the Logs `?log=` query param.
  log_id?: string;
  timestamp: string;
  observed_timestamp: string;
  trace_id?: string;
  span_id?: string;
  severity_number: number;
  severity_text: string;
  service_name: string;
  scope_name?: string;
  body: string;
  attributes?: Record<string, string>;
  resource_attributes?: Record<string, string>;
  log_attributes?: Record<string, string>;
}

// Keyset cursor for the next page of logs. ord is a string because the
// backing hash is a full uint64 that a JS number would round off.
export interface LogCursor {
  ts: string;
  ord: string;
}

export interface ServiceLogsResponse {
  service_name: string;
  window: Window;
  logs: LogEntry[];
  next_cursor?: LogCursor;
}

// Global Logs page.
export interface LogsResponse {
  window: Window;
  logs: LogEntry[];
  next_cursor?: LogCursor;
}

export interface LogServicesResponse {
  window: Window;
  services: string[];
}

// Attribute filtering on logs. Text ops apply to string attributes;
// the comparison ops (gt/gte/lt/lte) apply to numeric ones.
export type LogAttrOp =
  | "eq"
  | "neq"
  | "contains"
  | "not_contains"
  | "starts_with"
  | "ends_with"
  | "matches"
  // exists / not_exists ask whether the attribute is CARRIED, which is a
  // different question from what its value is: an absent attribute and
  // one set to the empty string read identically through every other
  // operator, and only these two tell them apart.
  | "exists"
  | "not_exists"
  | "gt"
  | "gte"
  | "lt"
  | "lte";

// Operators that take no value — the value input is hidden for these.
export const VALUELESS_ATTR_OPS: LogAttrOp[] = ["exists", "not_exists"];

export interface LogAttrFilter {
  key: string;
  op: LogAttrOp;
  value: string;
}

// One attribute key in the Logs filter catalog. type is "number" when
// every observed value parsed as a float, else "string".
export interface LogFieldEntry {
  key: string;
  type: "number" | "string";
  use_count: number;
  cardinality: number;
}

export interface LogFieldsResponse {
  window: Window;
  fields: LogFieldEntry[];
}

export interface LogAttrValue {
  value: string;
  events: number;
}

export interface LogAttrValuesResponse {
  key: string;
  window: Window;
  values: LogAttrValue[];
}

/** GET /integrations/{id}/traffic. The totals are the integration's own
 *  message counts; a message active in two buckets is in both. */
export interface IntegrationTrafficResponse {
  window: Window;
  step_seconds: number;
  messages: number;
  failed: number;
  buckets: { start: string; messages: number; failed: number }[];
}

export interface LogVolumeBucket {
  start: string;
  info: number;
  warn: number;
  err: number;
  fatal: number;
}

export interface LogVolumeResponse {
  window: Window;
  step_seconds: number;
  buckets: LogVolumeBucket[];
}

// Ingested OTLP metrics ----------------------------------------------
export interface MetricNameEntry {
  name: string;
  type: string; // OTLP metric type: "gauge" | "sum" | "histogram"
  unit?: string;
  point_count: number;
  service_count: number;
  last_seen: string;
}

export interface ServiceMetricNamesResponse {
  service_name: string;
  window: Window;
  metrics: MetricNameEntry[];
}

// Global metric catalog (across all services).
export interface MetricCatalogResponse {
  window: Window;
  metrics: MetricNameEntry[];
}

// Metric explorer catalog (GET /metric-catalog): one row per metric with
// a type-aware headline value, a sparkline, distinct-series count, and —
// joined from the alert engine — how many rules watch it + the tightest
// threshold (for the dashed sparkline line).
export interface MetricCatalogEntry {
  name: string;
  type: string; // "gauge" | "sum" | "histogram"
  unit?: string;
  aggregation: string; // "latest" | "rate" | "mean"
  value: number;
  spark: number[];
  series_count: number;
  point_count: number;
  last_seen: string;
  rule_count: number;
  threshold?: number;
  severity?: string;
}

export interface MetricCatalogRichResponse {
  window: Window;
  step_seconds: number;
  total_series: number;
  rule_count: number;
  metrics: MetricCatalogEntry[];
}

export interface MetricSeriesPoint {
  bucket: string;
  value: number;
}

export interface ServiceMetricSeriesResponse {
  service_name: string;
  metric: string;
  type: string;
  unit?: string;
  aggregation: string; // "avg" | "increase"
  step_seconds: number;
  window: Window;
  points: MetricSeriesPoint[];
}

// Global metric chart: one series per emitting service.
export interface MetricServiceSeries {
  service_name: string;
  points: MetricSeriesPoint[];
}

export interface MetricSeriesByServiceResponse {
  metric: string;
  type: string;
  unit?: string;
  aggregation: string; // "avg" | "increase"
  step_seconds: number;
  window: Window;
  series: MetricServiceSeries[];
}

// Alerting --------------------------------------------------------------
export type AlertSeverity = "info" | "warning" | "critical";
export type AlertAggregation = "last" | "max" | "avg" | "min" | "sum" | "p95" | "increase" | "rate" | "age";
export type AlertOperator = "gt" | "gte" | "lt" | "lte" | "eq" | "neq";

export interface RuleAttrFilter {
  key: string;
  op: string;
  value: string;
}

export interface MetricRuleSpec {
  metric_name: string;
  aggregation: AlertAggregation;
  operator: AlertOperator;
  threshold: number;
  for_window: string; // Go duration, e.g. "5m"
  attrs?: RuleAttrFilter[];
  // split_by, when set, breaks the rule down by the distinct values of
  // this metric attribute: each value is compared to the threshold on its
  // own and the firing enumerates every breaching value (e.g. "DLQ depth
  // > 0 split by queue_name" → the alert lists each backed-up queue).
  split_by?: string;
  // fire_on_no_data makes the ABSENCE of data a firing condition: the
  // rule alerts when the metric reported nothing over the window. Opt-in,
  // and armed by the rule's first reading — a check saved before its
  // exporter exists must not page immediately.
  fire_on_no_data?: boolean;
}

// LogRuleSpec is the rule_spec for a log-signal rule: fire when the
// count of logs matching {min_severity, body_contains, attrs} within the
// trailing window reaches threshold. threshold=1 = "alert on any match".
export interface LogRuleSpec {
  min_severity: number; // OTLP SeverityNumber floor; 0 = any (info≈9, warn≈13, error≈17, fatal≈21)
  body_contains: string; // case-insensitive substring of the body; "" = no text filter
  attrs?: RuleAttrFilter[];
  threshold: number; // fire when match count crosses this; min 1
  window_seconds: number; // trailing window matches are counted over
  // Direction the threshold is compared in. "at_least" (default) fires on a
  // flood (count >= threshold); "fewer_than" fires on a drought (count <
  // threshold), where zero matching logs is the canonical breach.
  comparison?: "at_least" | "fewer_than";
}

// trace_error rule spec: fire when the bound integration accumulates
// >= threshold failed traces (a trace with an error span) over the window.
export interface TraceErrorRuleSpec {
  threshold: number; // fire when failed-trace count >= this; min 1
  window_seconds: number; // trailing window failed traces are counted over
  // Optional predicates narrowing WHICH error spans make a trace count as
  // failed (AND-ed, same key/op vocabulary as log rules).
  attrs?: LogAttrFilter[];
}

// trace_latency rule spec: fire when the bound scope's windowed quantile
// span latency (p95 or max) reaches threshold_ms. Shares signal "trace"
// with the failed-trace spec; only one of the two is present on a rule.
export interface TraceLatencyRuleSpec {
  threshold_ms: number; // fire when latency_ms >= this; min 1
  window_seconds: number; // trailing window latency is aggregated over
  aggregation: "p95" | "max"; // "p95" (default) or worst-case "max"
}

// trace_volume rule spec: fire when the bound scope produces FEWER than
// threshold distinct traces over the window — a low-traffic / dead-man's-
// switch check. Zero traces counts as below. Shares signal "trace" with the
// failed-trace and latency specs; only one of the three is present on a rule.
export interface TraceVolumeRuleSpec {
  threshold: number; // fire when total trace count < this; min 1
  window_seconds: number; // trailing window traces are counted over
}

// trace_attribute rule spec: fire when >= threshold distinct traces carry a
// span whose attributes match, over the window — WITHOUT requiring that span
// to be an error.
//
// The difference from TraceErrorRuleSpec is the whole point of the kind.
// There, attrs narrow which ERROR spans count; a successful run reporting
// `documents.failed = 3` is invisible to it. Here the predicates are the
// entire condition, so a job that finished fine while reporting a number
// worth knowing about still trips the check. attrs is required.
export interface TraceAttributeRuleSpec {
  threshold: number; // fire when matching-trace count >= this; min 1
  window_seconds: number; // trailing window matching traces are counted over
  attrs: LogAttrFilter[]; // AND-ed predicates; must name at least one
}

// NotificationContent controls which enrichment blocks an alert's email +
// webhook include, plus an optional inline Liquid email override. All flags
// default off (back-compat). Mirrors the backend alerting.NotificationContent.
export interface NotificationContent {
  service?: boolean;
  integration?: boolean;
  service_metadata?: boolean;
  integration_metadata?: boolean;
  check?: boolean;
  email_subject?: string;
  email_body?: string;
  slack_title?: string;
  slack_body?: string;
}

// One scope's stored message-template set (org default or a team's
// override). Empty string = inherit down the ladder.
export interface NotificationTemplateSet {
  id?: string;
  group_id?: string;
  email_subject: string;
  email_body: string;
  slack_title: string;
  slack_body: string;
  updated_at?: string;
}

// One entry of the backend-reflected template variable palette.
export interface TemplateVariable {
  path: string;
  type: string;
  description: string;
  available: string;
  // What this path renders as against the preview's sample firing.
  sample?: string;
  // Where the variable is offered. Absent = everywhere; "webhook" = the
  // webhook body template only (email.*, the rendered alert mail, which
  // inside an email template would be the template asking for its own
  // output). The palette endpoint omits scoped variables unless asked.
  scope?: string;
}

export interface AlertRule {
  id: string;
  /** Environment scope of a check bound to an integration (issue #40). */
  environment_mode?: "each" | "only";
  environments?: string[];
  organization_id: string;
  integration_id?: string;
  // Bound system. Resolved to the system's member services at evaluation
  // time, the way integration_id resolves to an integration's members.
  system_id?: string;
  service_name?: string;
  group_id?: string; // owning team; absent = org-wide
  name: string;
  description: string;
  // What to DO when this fires. Travels in notification and event
  // payloads and MCP responses, so a responder — human or agent — gets
  // the org's playbook without a second lookup.
  runbook?: string;
  signal: string; // "metric" | "log" | "trace" (failed-trace)
  spec: MetricRuleSpec;
  log_spec?: LogRuleSpec; // present when signal === "log"
  trace_error_spec?: TraceErrorRuleSpec; // signal "trace" + failed-trace flavour
  trace_latency_spec?: TraceLatencyRuleSpec; // signal "trace" + response-time flavour
  trace_volume_spec?: TraceVolumeRuleSpec; // signal "trace" + low-traffic flavour
  trace_attribute_spec?: TraceAttributeRuleSpec; // signal "trace" + span-attribute flavour
  severity: AlertSeverity;
  evaluation_seconds: number;
  enabled: boolean;
  // "telemetry" (aggregate an OTLP metric, default) or "pushed" (value
  // fed in by an external scraper). Metric rules only.
  source: "telemetry" | "pushed";
  // When set, the check's latest reading shows as a value tile on its
  // bound service page; unit is that tile's display unit.
  display_on_service: boolean;
  unit?: string;
  // "auto" = self-recovering; "manual" = stays firing until acknowledged.
  resolve_mode: "auto" | "manual";
  channel_ids: string[];
  title_template?: string; // Go text/template; empty = built-in summary
  body_template?: string;
  notification_config?: NotificationContent;
  created_at: string;
  updated_at: string;
}

// One row of the delivery history ("what's been sent"): a notification
// job joined to its channel + the rule/instance it notified about.
export interface AlertDelivery {
  job_id: string;
  channel_name: string;
  channel_kind: string;
  rule_name: string;
  severity: AlertSeverity;
  alert_state: string; // instance state: "firing" | "resolved"
  job_state: string; // "pending" | "running" | "succeeded" | "failed"
  attempts: number;
  last_error?: string;
  subject?: string; // rendered, exactly as sent
  body?: string;
  summary: string;
  created_at: string;
  updated_at: string; // delivery / last-attempt time
  group_id?: string;
}

export interface AlertRuleInput {
  name: string;
  description?: string;
  severity: AlertSeverity;
  enabled?: boolean;
  channel_ids: string[];
  signal?: "metric" | "log" | "trace"; // default "metric"; "trace" = failed-trace rule
  spec?: MetricRuleSpec; // required for metric rules
  log_spec?: LogRuleSpec; // required for log rules
  // for a "trace" rule, supply exactly one: trace_error_spec (fire on
  // >= threshold failed traces over the window), trace_latency_spec (fire
  // when windowed p95/max response time reaches threshold_ms),
  // trace_volume_spec (fire when fewer than threshold traces in the
  // window), or trace_attribute_spec (fire on traces carrying a span whose
  // attributes match, error or not).
  trace_error_spec?: TraceErrorRuleSpec;
  trace_latency_spec?: TraceLatencyRuleSpec;
  trace_volume_spec?: TraceVolumeRuleSpec;
  trace_attribute_spec?: TraceAttributeRuleSpec;
  service_name?: string; // when set, the rule defines that service's health
  integration_id?: string; // bind to an integration's health
  system_id?: string; // bind to a system's health (e.g. a Kafka cluster)
  group_id?: string; // owning team; omit / "" = org-wide
  runbook?: string; // what to do when this fires; rides along in payloads
  title_template?: string; // Go text/template for the notification title
  body_template?: string; // Go text/template for the notification body
  notification_config?: NotificationContent;
  source?: "telemetry" | "pushed"; // default "telemetry"; "pushed" = value fed in externally
  display_on_service?: boolean; // show the latest reading as a tile on the service page
  unit?: string; // display unit for the value tile
  // "auto" = self-recovering; "manual" = stays firing until acknowledged.
  // Omit to let the server default by signal (metric→auto, log/trace→manual).
  resolve_mode?: "auto" | "manual";
  // Checks bound to an integration (issue #40): "each" environment
  // separately (default) or "only" the listed ones.
  environment_mode?: "each" | "only";
  environments?: string[];
}

// One outbound event subscription (issue #4): type-filter globs fanned
// out to a webhook channel; group_id scopes it to a team (absent =
// org-wide, admin-only).
export interface EventSubscription {
  id: string;
  group_id?: string;
  name: string;
  enabled: boolean;
  event_filters: string[];
  channel_id: string;
  created_at: string;
  updated_at: string;
  can_manage?: boolean;
}

// One row of a subscription's delivery ledger.
export interface EventDelivery {
  id: string;
  event_type: string;
  subject?: string;
  occurred_at: string;
  state: "pending" | "running" | "done" | "failed";
  attempts: number;
  last_error?: string;
  next_attempt_at: string;
}

export interface EventTypeEntry {
  type: string;
  description: string;
  kind: "operational" | "config";
}

export interface NotificationChannel {
  id: string;
  organization_id: string;
  name: string;
  kind: string; // "webhook" | "slack" | "pagerduty"
  config: Record<string, string>;
  created_at: string;
  updated_at: string;
  /** Deliveries to this channel the cell gave up on in the last hour.
   *  Absent when there are none. A channel whose token expired looks
   *  exactly like a working one until this says otherwise. */
  recent_failures?: number;
  last_failure_error?: string;
  last_failure_at?: string;
}

export interface ChannelInput {
  name: string;
  kind: string;
  config: Record<string, string>;
}

// NotificationProfile — a per-team (group_id set) or org-wide (group_id
// null) bundle of delivery behaviour + channels. An alert/error resolves
// to one profile: integration's assigned → team default → org default.
export type ProfileGrouping = "per_check" | "per_integration";

export interface NotificationProfile {
  id: string;
  organization_id: string;
  group_id?: string | null; // null = org-wide
  name: string;
  grouping: ProfileGrouping;
  renotify_minutes: number; // 0 = no recurring re-notification
  is_default: boolean; // the default for its scope (team or org)
  channel_ids: string[];
  /** Routing by environment (issue #40): "any" (default), "only" these,
   *  or every one "except" these. A profile that does not apply to an
   *  alert's environment is passed over for the next one down. */
  environment_mode?: ProfileEnvironmentMode;
  environments?: string[];
  created_at: string;
  updated_at: string;
}

export type ProfileEnvironmentMode = "any" | "only" | "except";

export interface NotificationProfileInput {
  group_id?: string | null;
  name: string;
  grouping: ProfileGrouping;
  renotify_minutes: number;
  is_default: boolean;
  channel_ids?: string[];
  environment_mode?: ProfileEnvironmentMode;
  environments?: string[];
}

// ConfigImportReport is what config-import returns (dry-run and real).
export interface ConfigImportReport {
  mode: "strict" | "replace";
  dry_run: boolean;
  sections: Record<string, { created: number; updated: number; skipped: number }>;
  needs_credentials?: string[];
  warnings?: string[];
}

// Announcement is one persistent banner (org-scoped, or cell-wide when
// org_id is absent). See docs/maintenance-and-announcements-design.md.
export interface Announcement {
  id: string;
  org_id?: string;
  message: string;
  severity: "info" | "warning" | "critical";
  starts_at: string;
  ends_at?: string;
  dismissible: boolean;
  // Cell-wide only: also shown on the unauthenticated sign-in page.
  show_on_login?: boolean;
  created_at: string;
}

export interface AnnouncementInput {
  message: string;
  severity?: "info" | "warning" | "critical";
  ends_at?: string;
  dismissible?: boolean;
  // Only honoured on cell-wide (operator) announcements.
  show_on_login?: boolean;
}

// MaintenanceWindowScope says which alert rules a window silences:
// everything, an explicit entity list, or one team's rules.
export interface MaintenanceWindowScope {
  kind: "all_org" | "entities" | "group";
  integration_ids?: string[];
  system_ids?: string[];
  service_names?: string[];
  // Write-time snapshot of the systems' member services (server-set).
  service_names_expanded?: string[];
  group_id?: string;
}

export interface MaintenanceWindow {
  id: string;
  org_id: string;
  name: string;
  reason?: string;
  starts_at: string;
  ends_at: string;
  scope: MaintenanceWindowScope;
  announcement_id?: string;
  /** Set when this window is one occurrence of a recurring series. */
  schedule_id?: string;
  created_at: string;
  active: boolean;
}

/** When a recurring maintenance window happens (issue #9). Wall-clock
 *  start time in a named timezone; the duration applies to each
 *  occurrence (at most 7 days). */
export interface MaintenanceRecurrence {
  frequency: "weekly" | "monthly";
  /** weekly: 0 = Sunday … 6 = Saturday */
  weekdays?: number[];
  /** monthly: 1-4, or -1 for the last */
  month_week?: number;
  /** monthly: 0 = Sunday … 6 = Saturday */
  month_weekday?: number;
  /** "HH:MM", 24-hour, in `timezone` */
  start_time: string;
  duration_minutes: number;
  timezone: string;
  /** Last local date ("YYYY-MM-DD") an occurrence may start on. */
  ends_on?: string;
}

export interface MaintenanceOccurrence {
  starts_at: string;
  ends_at: string;
}

/** A recurring maintenance window: the series. Each occurrence appears
 *  among the windows (with schedule_id) when it is next. */
export interface MaintenanceSchedule {
  id: string;
  org_id: string;
  name: string;
  reason?: string;
  scope: MaintenanceWindowScope;
  recurrence: MaintenanceRecurrence;
  announce: boolean;
  skipped_starts: string[];
  created_at: string;
  updated_at: string;
  /** The next few occurrences, skipped ones left out; the first may be
   *  in progress. */
  next: MaintenanceOccurrence[];
}

export interface MaintenanceScheduleInput {
  name: string;
  reason?: string;
  scope: MaintenanceWindowScope;
  recurrence: MaintenanceRecurrence;
  announce?: boolean;
}

export interface MaintenanceWindowInput {
  name: string;
  reason?: string;
  starts_at?: string;
  ends_at: string;
  scope: MaintenanceWindowScope;
  announce?: boolean;
}

export interface AlertInstance {
  id: string;
  alert_rule_id: string;
  rule_name: string;
  severity: AlertSeverity;
  state: string; // "firing" | "resolved" | "pending"
  started_at: string;
  ended_at?: string;
  summary: string;
  // Set once a user has acknowledged the alert ("being worked on").
  handled_at?: string;
  service_name?: string;
  integration_id?: string;
  system_id?: string;
  // The environment the alert is about; absent for one about every
  // environment of its scope.
  environment?: string;
  // The trace a trace-completion alert waits on.
  trace_id?: string;
}

export interface AlertPreview {
  value: number;
  samples: number;
  has_data: boolean;
  breached: boolean;
  threshold: number;
  window: Window;
  // Present only for split-by rules: the per-value breakdown plus how
  // many of those values currently breach the threshold.
  split_by?: string;
  breach_count?: number;
  groups?: AlertPreviewGroup[];
  // How many distinct series the filter left in the group. Sent only
  // for aggregations that pick one sample by timestamp (last, age),
  // where more than one series means the pick is arbitrary. Absent for
  // every other aggregation, and absent when the count query failed.
  series?: number;
  // Why a check on an integration reads nothing, when the cause is its
  // scope (the members never report the metric, or the integration's
  // conditions exclude every point) rather than a quiet window.
  no_data_reason?: string;
}

// AlertPreviewGroup is one split-by value's reading in a preview.
export interface AlertPreviewGroup {
  label: string;
  value: number;
  breached: boolean;
}

// Group-by rollups ------------------------------------------------------
export interface MetricGroup {
  key: string;
  metric_count: number;
  series_count: number;
  point_count: number;
}
export interface MetricGroupsResponse {
  window: Window;
  by: string;
  groups: MetricGroup[];
}
export interface LogGroup {
  key: string;
  count: number;
  error_count: number;
}
export interface LogGroupsResponse {
  window: Window;
  by: string;
  groups: LogGroup[];
}

// ── Auth (mirrors cell-api's internal/identity types) ─────────────────
// These are the wire shapes Sluicio's own login + me endpoints return.
// Distinct from the user / org / RoleSlug types higher in this file
// which the UI uses internally — the adapter in UserProvider.tsx
// converts between the two.

export type AuthRole = "admin" | "editor" | "viewer";

// A per-org OTLP ingest API key. The full secret is only returned once,
// at creation (see IngestKeyCreated); listing shows the masked prefix.
export interface IngestKey {
  id: string;
  name: string;
  prefix: string;
  created_at: string;
  last_used_at?: string;
}

export interface IngestKeyCreated {
  key: string; // full secret — shown once, never retrievable again
  meta: IngestKey;
}

// ── Trace completion rules ──────────────────────────────────────────
//
// Per-integration SLA rules: "a trace is done when a span with name X
// appears; if not within timeout, flip the trace to 'delayed' and fire
// the integration's alert channels." Stored server-side as alert_rules
// with signal='trace'; the UI works against a typed projection.

// One hop in a completion pipeline: the trace must emit the stage's
// spans within timeout_seconds of the previous stage (or the start span,
// for the first stage). require "any" (default): one of spans will do;
// "all": every one must arrive, as when a message fans out to several
// subscribers. timeout_seconds omitted / 0 → inherit the rule's
// default_timeout_seconds. span_names is the earlier shape (names from
// any service); the server mirrors spans' names into it.
export interface TraceCompletionStage {
  spans?: TraceCompletionSpan[];
  require?: "any" | "all";
  span_names?: string[];
  timeout_seconds?: number;
}

// One span a stage waits for. A service narrows it to the span that
// service emits; without one, any of the integration's services will do.
export interface TraceCompletionSpan {
  service?: string;
  span_name: string;
}

// Where a check's firings go, beside the rule lists (cell-api ruleDelivery).
// Where a rule stands now (GET /alert-rules states). no_data is a metric
// check whose last evaluation found nothing to read: it cannot fire.
export interface RuleState {
  state: "firing" | "ok" | "no_data" | "disabled";
  firing_instances: number;
  firing_since?: string;
  last_evaluated_at?: string;
  value?: number;
}

export interface RuleDelivery {
  // "channels": the rule's own. "profile": the profile that applies.
  // "none": no channels of its own and no profile.
  via: "channels" | "profile" | "none" | "unknown";
  profile_id?: string;
  profile_name?: string;
  channel_ids: string[];
  // The profile applies to some environments only.
  restricted?: boolean;
}

// What a draft completion rule would have made of the stored traces
// (POST /integrations/{id}/completion-rules/dry-run).
export interface CompletionDryRun {
  from: string;
  to: string;
  traces: number;
  traces_on_services: number;
  completed: number;
  pending: number;
  delayed: number;
  reached_stage: number[];
  delayed_at_stage: number[];
  delayed_samples: { trace_id: string; stage: number; waiting_for: string; stage_started_at: string }[];
}

export interface TraceCompletionRule {
  id: string;
  integration_id: string;
  name: string;
  description: string;
  severity: "info" | "warning" | "critical";
  enabled: boolean;
  // start_span_name gates the rule: only traces containing this span are
  // evaluated and counted as the integration's messages. Empty = ungated
  // (legacy). stages is the ordered chain of hops after the start span.
  start_span_name?: string;
  stages?: TraceCompletionStage[];
  default_timeout_seconds?: number;
  // Legacy: flat OR-list of "done" span names + single timeout. The
  // server mirrors the final stage's names here for back-compat.
  closing_span_names: string[];
  timeout_seconds: number;
  lookback_seconds: number;
  channel_ids: string[];
  /** The messages it follows: "each" environment's, or "only" the listed ones'. */
  environment_mode?: "each" | "only";
  environments?: string[];
  created_at: string;
  updated_at: string;
  /** Where a delayed trace is sent: its own channels or the profile. On the list only. */
  delivery?: RuleDelivery;
}

export interface TraceCompletionRuleInput {
  name: string;
  description: string;
  severity: "info" | "warning" | "critical";
  enabled: boolean;
  start_span_name?: string;
  stages?: TraceCompletionStage[];
  default_timeout_seconds?: number;
  // Legacy fields still accepted; the server folds them into a single
  // stage when stages is empty.
  closing_span_names?: string[];
  timeout_seconds?: number;
  lookback_seconds?: number;
  channel_ids: string[];
  environment_mode?: "each" | "only";
  environments?: string[];
}

export interface TraceCompletionCounts {
  completed: number;
  pending: number;
  delayed: number;
}

// One firing — an alert_instance opened because a trace breached
// the completion SLA. Sticky: a 'firing' state never auto-resolves
// just because the closing span shows up late.
export interface TraceCompletionFiring {
  instance_id: string;
  rule_id: string;
  rule_name: string;
  // Integration the firing belongs to. Used by the TraceDetail page
  // to scope status to the integration context the user is browsing
  // in — a trace late in one integration may be fine in another.
  integration_id: string;
  // Severity inherited from the rule that opened the firing.
  // Drives the trace's StatusPip kind: 'warning' → warn (yellow),
  // 'critical' → err (red, same as a real error span).
  severity: "info" | "warning" | "critical";
  trace_id: string;
  state: "firing" | "resolved" | "pending";
  started_at: string;          // when the firing opened
  last_evaluated_at: string;
  ended_at?: string;
  summary: string;
  trace_started_at?: string;   // when the trace itself began
  // Set when an operator marked this delayed trace as handled (e.g. the
  // message was manually resent). A handled firing no longer counts as
  // delayed and is rendered benign (not warning/error).
  handled_at?: string;
  // The delayed trace's environment; absent on firings opened before
  // firings named one.
  environment?: string;
}

// Cell-wide settings — telemetry retention today, more knobs as they
// land. min_days / max_days are echoed by the server so the UI's
// input bounds match the validation floor / ceiling without hard-
// coding it on the client.
export interface RetentionEntry {
  days: number;
  /** When somebody last CHOSE this policy — provenance, not liveness.
   *  Does not move when the hourly enforcer re-asserts an unchanged TTL. */
  last_applied_at?: string;
  /** When the enforcer last re-asserted the TTL on ClickHouse. This is
   *  the liveness signal: a policy set months ago is fine, enforcement
   *  that stopped last week is not. */
  last_enforced_at?: string;
}

// One Enterprise feature key, mirrored from ee/license.Feature.
export type LicenseFeature =
  | "sso"
  | "rbac_advanced"
  | "audit_log"
  | "retention_long"
  | "mfa_policy"
  | "advisor";

// The /api/v1/license read model. `features` always carries every gate so
// the UI can branch without optional-chaining. `licensed` is true only for a
// valid, in-force license (signature good, not past the grace period).
// Monitored-entity count vs the licensed cap. A monitored entity is an
// integration flow or a first-class system (broker, DB, …) — both count, so
// used = integration_count + system_count. limit 0 / unlimited = no cap
// (Community, Enterprise, or no in-force license). over_limit = cap reached.
export interface IntegrationUsage {
  used: number;
  integration_count: number;
  system_count: number;
  limit: number;
  unlimited: boolean;
  over_limit: boolean;
}

export interface LicenseStatus {
  licensed: boolean;
  plan?: string;
  customer?: string;
  license_id?: string;
  expires_at?: string;
  expired: boolean;
  in_grace: boolean;
  entitlements: string[];
  features: Record<LicenseFeature, boolean>;
  limits?: { max_retention_days?: number; max_integrations?: number };
  integration_usage?: IntegrationUsage;
  warning?: string;
}

export interface RetentionResponse {
  traces: RetentionEntry;
  logs: RetentionEntry;
  metrics: RetentionEntry;
  min_days: number;
  // Effective ceiling: the free-tier cap unless long_retention is unlocked.
  max_days: number;
  // Whether the Enterprise long-retention entitlement is active. When false,
  // max_days is the free cap and the UI shows an upgrade prompt.
  long_retention?: boolean;
  // Optional — populated only on PATCH responses when the Postgres
  // write succeeded but the synchronous ClickHouse ALTER didn't. UI
  // surfaces this as a yellow banner so the user knows the change
  // will land at the next enforcer tick rather than instantly.
  apply_warning?: string;
  // Audit-log retention (Postgres prune, not a ClickHouse TTL).
  // audit_configurable mirrors the audit_log entitlement; without it the
  // field is pinned to the free cap and the UI shows the upgrade prompt.
  audit_days: number;
  audit_max_days: number;
  audit_configurable?: boolean;
  // "deployment" when retention belongs to whoever runs the instance rather
  // than to anyone signed in, so every field here is read-only and a write
  // is refused. Absent on an instance that owns its own settings.
  source?: "deployment";
}

export interface RetentionRequest {
  traces_days?: number;
  logs_days?: number;
  metrics_days?: number;
  audit_days?: number;
}

// AuditVerifyResult is the outcome of a tamper-evidence chain walk
// (GET /api/v1/audit-log/verify).
export interface AuditVerifyResult {
  ok: boolean;
  entries_checked: number;
  legacy_unhashed: number;
  first_broken_id?: number;
  detail?: string;
}

// One Enterprise audit-log entry (GET /api/v1/audit-log).
export interface AuditEntry {
  id: number;
  actor_user_id?: string;
  actor_name: string;
  actor_email?: string;
  action: string;
  target_type?: string;
  target_id?: string;
  metadata?: Record<string, unknown>;
  ip?: string;
  created_at: string;
}

export interface AuditLogResponse {
  entries: AuditEntry[];
}

// Global SMTP transport (Settings → System). The password is never
// returned — only password_set. `configured` reflects the effective
// transport (env + settings), i.e. whether email will actually send.
export interface SMTPSettingsResponse {
  host: string;
  port: string;
  username: string;
  from: string;
  from_name: string;
  password_set: boolean;
  configured: boolean;
  // "deployment" when the transport comes from the environment and cannot
  // be changed here. The server details are withheld in that case.
  source?: "deployment";
  // Email is turned off for the instance: nothing else is returned, and
  // nothing can be set or tested.
  disabled?: boolean;
}

// PATCH body. Omit `password` to keep the stored one; send "" to clear it.
export interface SMTPSettingsRequest {
  host: string;
  port: string;
  username: string;
  password?: string;
  from: string;
  from_name: string;
}

// Cell-wide system settings. environment is the label shown in the top
// nav (e.g. "production", "staging") — set by an org/system admin.
export interface SystemSettings {
  environment: string;
  // External OTLP/HTTP base URL of this cell's ingest endpoint, e.g.
  // "https://ingest.acme.example.com". "" when unset — the UI then falls
  // back to the browser origin for the ready-to-paste exporter snippets.
  ingest_base_url: string;
  // "env" = deployment-managed (SLUICIO_INGEST_URL, read-only here),
  // "setting" = admin-editable cell setting, "unset" = origin fallback.
  ingest_url_source?: "env" | "setting" | "unset";
  // "env" = the deployment owns the environment name; read-only here.
  environment_source?: "env";
  // Normalize span status at ingest: spans carrying an HTTP 5xx attribute
  // but a non-Error span status are stored as error spans.
  map_http_5xx_to_error?: boolean;
  // Compliance posture: refuse org-wide service accounts — every SA must
  // resolve visibility through group memberships (scoped).
  forbid_org_wide_service_accounts?: boolean;
}
export interface SystemSettingsRequest {
  environment?: string;
  ingest_base_url?: string;
  map_http_5xx_to_error?: boolean;
  forbid_org_wide_service_accounts?: boolean;
}

export interface AuthUser {
  id: string;
  email: string;
  name: string;
  // Cell operator (super-admin above the org roles). Omitted when false.
  is_operator?: boolean;
  is_demo?: boolean;
  must_reset_password: boolean;
  last_login_at?: string | null;
  created_at?: string;
  updated_at?: string;
  // Per-user activity stats (Settings → Members). Omitted by the API when
  // zero/false, so treat absent as 0 / false.
  login_count?: number;
  failed_login_count?: number;
  last_active_at?: string | null;
  mfa_enabled?: boolean;
}

export interface AuthOrg {
  id: string;
  slug: string;
  name: string;
  created_at?: string;
  updated_at?: string;
}

export interface AuthMembership {
  org: AuthOrg;
  role: AuthRole;
  joined_at?: string;
}

export interface AuthPrincipal {
  kind: "user" | "service_account";
  user_id?: string;
  service_account_id?: string;
  org_id: string;
  role: AuthRole;
  email?: string;
  name?: string;
  // An operator in an org they are not a member of, reading it as a viewer.
  operator_visit?: boolean;
}

export interface AuthLoginResponse {
  // When MFA is enabled the first /auth/login response carries no user —
  // just mfa_required + a short-lived mfa_token to pass to /auth/mfa-verify.
  user?: AuthUser;
  memberships?: AuthMembership[];
  must_reset_password?: boolean;
  mfa_required?: boolean;
  mfa_token?: string;
}

// Per-user MFA (TOTP).
export interface MFAStatusResponse {
  enabled: boolean;
  pending: boolean;
  available: boolean; // server has an encryption key configured
}
export interface MFASetupResponse {
  secret: string;
  otpauth_uri: string;
}
export interface MFAEnableResponse {
  enabled: boolean;
  backup_codes: string[];
}

export interface MeResponse {
  user: AuthUser;
  memberships: AuthMembership[];
  principal: AuthPrincipal;
  // True when org-wide MFA enforcement is on (Enterprise) and this user
  // hasn't enabled MFA yet — the UI nudges them to enrol.
  mfa_enrollment_required?: boolean;
  // True on an instance run by a platform on behalf of someone else. The
  // UI uses it to stop offering settings the deployment owns; the server
  // refuses them regardless, so this only decides what is shown.
  managed?: boolean;
  // True when the org admin may set the white-label mark on this managed
  // instance.
  managed_white_label?: boolean;
  // True when email is turned off for the instance.
  email_disabled?: boolean;
  // True when the org's name and slug can't be changed from inside the
  // instance.
  org_management_disabled?: boolean;
  // What every page reads until the reader chooses environments (#49).
  environments_open_on?: "production" | "all";
  // Operators only: every org on the cell they are not a member of.
  other_orgs?: { id: string; slug: string; name: string }[];
}

// Org security policy (Settings → System). mfa_policy_entitled reflects the
// Enterprise entitlement that gates toggling enforcement.
export interface SecuritySettingsResponse {
  mfa_required: boolean;
  mfa_policy_entitled: boolean;
}

// ── Settings → Members + Tokens ──────────────────────────────────────

export interface MemberRow {
  user: AuthUser;
  role: AuthRole;
  joined_at: string;
  /** True when the user can sign in with a local password. */
  has_password: boolean;
  /** Names of the IdPs the user signs in through (empty = password-only). */
  sso_providers: string[];
}

export interface ListMembersResponse {
  members: MemberRow[];
}

export interface ApiToken {
  id: string;
  owner_type: "user" | "service_account";
  owner_id: string;
  name: string;
  prefix: string;
  last_used_at?: string | null;
  created_at: string;
  revoked_at?: string | null;
  // Optional role cap (least-privilege): "" / absent = full owner role.
  scope_role?: string;
  // Optional expiry; absent/null = never expires.
  expires_at?: string | null;
}

export interface ListTokensResponse {
  tokens: ApiToken[];
}

// A service account — a machine identity with its own role, owning
// service-account tokens (owner_type='service_account').
export interface ServiceAccount {
  id: string;
  org_id: string;
  name: string;
  description: string;
  role: "admin" | "editor" | "viewer";
  // Visibility model: "scoped" (default) resolves what the SA can see
  // from its group memberships, deny-by-default like a user; "org_wide"
  // is the explicit, audited opt-in to read the whole org.
  scope: "scoped" | "org_wide";
  created_by?: string;
  created_at?: string;
}

// One group a service account belongs to (its visibility scope).
export interface ServiceAccountGroup {
  group: Group;
  role: AuthRole;
  joined_at: string;
}

export interface CreateTokenResponse {
  token: ApiToken;
  // Returned ONCE by the cell-api at mint time. Frontend must
  // surface this in a copy-to-clipboard dialog and never persist it.
  plaintext: string;
}

// ── Groups (access-control axis under org) ────────────────────────────

export interface Group {
  id: string;
  org_id: string;
  slug: string;
  name: string;
  description: string;
  created_at?: string;
  updated_at?: string;
  member_count: number;
  service_count: number;
}

// ── Metadata relationship graph ────────────────────────────────────────
export interface MetaGraphNode {
  id: string;
  kind: "integration" | "value" | "tag";
  label: string;
  integration_id?: string;
  field?: string;
  field_label?: string;
  value?: string;
}
export interface MetaGraphEdge {
  source: string;
  target: string;
}
export interface MetaGraphResponse {
  nodes: MetaGraphNode[];
  edges: MetaGraphEdge[];
  fields: { key: string; label: string }[];
}

// ── SSO / OIDC (EE) ────────────────────────────────────────────────────
export type OrgRole = "admin" | "editor" | "viewer";

export interface AuthProvider {
  id: string;
  org_id: string;
  name: string;
  kind: string;
  issuer_url: string;
  client_id: string;
  claim_email: string;
  claim_name: string;
  claim_sub: string;
  claim_groups: string;
  scopes: string;
  default_role: OrgRole;
  jit_provisioning: boolean;
  enabled: boolean;
  // Email domains this provider speaks for, assigned by an operator.
  domains?: string[];
  created_at?: string;
  updated_at?: string;
}

export interface ClaimMapping {
  id: string;
  provider_id: string;
  claim_value: string;
  org_role?: OrgRole | "";
  group_id?: string | null;
  group_role?: OrgRole;
  created_at?: string;
}

// SsoProviderButton is the pre-auth login-page shape (no secrets).
export interface SsoProviderButton {
  id: string;
  name: string;
}

export interface GroupInput {
  name: string;
  slug: string;
  description: string;
}

// Exactly one of user / service_account is set — group memberships are
// polymorphic (service accounts join groups to gain scoped visibility).
export interface GroupMember {
  user?: AuthUser;
  service_account?: ServiceAccount;
  role: AuthRole;
  joined_at: string;
}

export interface ListGroupsResponse {
  groups: Group[];
}

export interface ListGroupMembersResponse {
  members: GroupMember[];
}

export interface ServiceGroupsResponse {
  groups: Group[];
}

// ── Access policies (ABAC layer on groups) ───────────────────────────

// User-defined monitoring template — a named, org-owned bundle of health-check
// specs (metric + log), created from a service / forked from a built-in / built
// by hand, and applied like a built-in.
export interface MonitoringTemplateCheck {
  name: string;
  description?: string;
  signal?: string; // "" | "metric" | "log" | "trace_error" | "trace_latency" | "trace_volume" | "trace_attribute"
  metric?: string;
  agg?: string;
  op?: string;
  threshold?: number;
  attrs?: { key: string; op: string; value: string }[];
  min_severity?: number;
  body_contains?: string;
  log_threshold?: number;
  split_by?: string; // metric checks: evaluate per distinct attribute value
  // trace-signal fields
  trace_threshold?: number; // trace_error / trace_volume / trace_attribute
  threshold_ms?: number; // trace_latency (p95)
  window_seconds?: number; // trace checks
  severity?: string;
  unit?: string;
  display?: boolean;
}

export interface MonitoringTemplate {
  id: string;
  name: string;
  description: string;
  source: string; // 'custom' | 'fork:<kind>' | 'service:<name>'
  checks: MonitoringTemplateCheck[];
  created_at: string;
  updated_at: string;
}

// A system type in the managed catalog: detection prefixes + starter checks per
// kind. Built-ins are read-only (built_in=true, id=""); org rows are editable.
export interface SystemType {
  id: string; // "" for a pure built-in (read-only)
  key: string;
  label: string;
  is_system: boolean;
  detect_prefixes: string[];
  checks: MonitoringTemplateCheck[];
  built_in: boolean;
}

// A system instance (phase 2): an entity of a given type spanning member
// services. `members` are service names; on the list endpoint they're the
// visible members.
export interface System {
  id: string;
  name: string;
  type_key: string;
  description: string;
  members: string[];
  member_count: number;
  // Health as the SERVER computes it: member rollup folded together with
  // the checks bound to the system itself. Prefer it over recomputing —
  // a client cannot see system-bound checks and will call a system with a
  // firing check "quiet".
  status?: string; // ok / errors / unhealthy / quiet
  badge_public?: boolean; // public status-badge opt-in (detail response)
}

export interface SystemDetailResponse {
  can_manage?: boolean;
  window: string;
  system: System;
  members: ServiceSummary[];
  // The system's own links, and those of its member services: a service
  // made into a system keeps showing its links here.
  links?: ExternalLink[];
  member_links?: MemberLink[];
}

// "Since last visit" digest — RBAC-filtered per user.
export interface DigestNewService {
  service_name: string;
  namespace?: string;
  first_seen_at: string;
  suggested_kind?: string;
  suggested_label?: string;
}
export interface DigestFailure {
  service_name?: string;
  integration_id?: string;
  integration_name?: string;
  rule_name: string;
  severity: string;
  state: string;
  started_at: string;
}
export interface DigestShared {
  resource_kind: "integration" | "system";
  resource_id: string;
  resource_name: string;
  shared_by?: string;
  shared_at: string;
}

export interface DigestResponse {
  since: string;
  new_services: DigestNewService[];
  failures: DigestFailure[];
  shared?: DigestShared[];
  // other_environments: what is new outside the environments being read.
  counts: { new_services: number; failures: number; shared?: number; other_environments?: number };
}

// One viewer-only share of an integration/system (RBAC v2 phase 3).
export interface ResourceShare {
  id: string;
  resource_kind: "integration" | "system";
  resource_id: string;
  grantee_kind: "user" | "group";
  grantee_id: string;
  grantee_name: string;
  created_by?: string;
  created_at: string;
  // True only on integration shares made before the grant became
  // integration-only: those also grant the member services. New shares
  // are always false.
  grant_services?: boolean;
}

export type PolicyKind =
  | "service"
  | "integration"
  | "attributes"
  | "compound"
  | "all_org"
  | "system"
  | "expression";

// PolicyExpr is one node of an expression policy's boolean tree. A node
// is an operator (op + children); a leaf carries a match op. A leaf with
// no `attr` matches the service name, else the named resource attribute.
export type PolicyExprOp = "and" | "or" | "not";
export type PolicyExprMatch =
  | "equals"
  | "not_equals"
  | "prefix"
  | "suffix"
  | "contains"
  | "regex"
  | "in"
  | "exists"
  | "not_exists";

export interface PolicyExpr {
  op?: PolicyExprOp;
  children?: PolicyExpr[];
  attr?: string;
  match?: PolicyExprMatch;
  value?: string;
  values?: string[];
}

export interface AccessPolicy {
  id: string;
  group_id: string;
  kind: PolicyKind;
  target_service_name?: string | null;
  target_integration_id?: string | null;
  target_system_kind?: string | null;
  target_system_id?: string | null;
  attribute_match: Record<string, string>;
  conditions?: PolicyExpr | null;
  signals?: ("traces" | "logs" | "metrics" | "messages")[];
  /** kind="integration": whether the grant carries the member services
   *  too. Returned by the server all along; the type omitted it, so the
   *  UI could not have shown or preserved it. */
  grant_services?: boolean;
  created_at?: string;
}

// MeAccess mirrors the caller's scoped-manage capabilities (RBAC v2 §5,
// GET /api/v1/me/access). Server gates stay authoritative.
export interface MeAccess {
  write_anywhere: boolean;
  manage_all: boolean;
  managed_services: string[];
  editor_groups: { id: string; slug: string; name: string }[];
}

// ResourceGroup is one group attached to an integration/system via the
// "Group access" card (RBAC v2 phase 1 — the CE visibility grant).
export interface ResourceGroup {
  group_id: string;
  slug: string;
  name: string;
}

export interface AccessPolicyInput {
  kind: PolicyKind;
  target_service_name: string;
  target_integration_id: string;
  target_system_kind: string;
  attribute_match: Record<string, string>;
  conditions?: PolicyExpr;
  signals?: ("traces" | "logs" | "metrics" | "messages")[];
  /** kind=integration only: also grant the member services as objects.
   *  Omitted means false, the least-privilege default. */
  grant_services?: boolean;
}

// ── Proposals (issue #8, WS2) ────────────────────────────────────────
// Agent-filed change requests awaiting human review. A proposal changes
// nothing until someone with the rights to make that edit approves it.

export interface ProposalChange {
  field: string;
  /** What the proposer observed. Snapshotted server-side, never trusted
   *  from the caller — it's the input to the drift check. */
  before: unknown;
  after: unknown;
}

export type ProposalState = "pending" | "approved" | "rejected" | "expired" | "superseded";

export interface Proposal {
  id: string;
  target_kind: string;
  target_id?: string;
  target_label: string;
  changes: ProposalChange[];
  rationale: string;
  /** cell: found by Sluicio itself. */
  proposed_by_kind: "service_account" | "user" | "cell";
  proposed_by_id?: string;
  proposed_by_label: string;
  /** How it arrived: "mcp" for an agent, "api" for a direct call. */
  via: string;
  state: ProposalState;
  decided_by?: string;
  decided_at?: string;
  decision_note: string;
  /** Set when it was filed with others as one batch, reviewed together. */
  batch_id?: string;
  batch_index?: number;
  expires_at: string;
  created_at: string;
  updated_at: string;
}

export interface ProposalDetail {
  proposal: Proposal;
  /** Fields whose current value no longer matches what was proposed
   *  against — approving would overwrite somebody's edit. */
  drifted_fields?: string[];
  target_missing?: boolean;
}

// --- Advisor (issue #1) -------------------------------------------------

// One finding the advisor stands behind. Recomputed nightly from counted
// facts; `state` is the only part a human writes.
export interface AdvisorSuggestion {
  id: string;
  fingerprint: string;
  /** T1…T6 (telemetry) or F1…F5 (alerting). */
  class: string;
  advisor: "telemetry" | "alerting";
  scope_kind?: string;
  scope_id?: string;
  title: string;
  /** What you give up by acting — rendered next to what you save. */
  loss?: string;
  /** Ready-to-paste collector config. Empty for alerting findings, where
   *  the change is inside Sluicio rather than in a collector. */
  snippet?: string;
  /** The collector version the snippet was written for. Collector
   *  configuration is not version-stable, so a snippet only means
   *  something alongside the version it targets. */
  snippet_target?: string;
  /** Why there is no snippet, when the change cannot be expressed for
   *  the target collector. The finding still stands. */
  snippet_unavailable?: string;
  evidence: Record<string, unknown>;
  /** Ranking key: est. bytes/day (telemetry) or firings (alerting). */
  weight: number;
  state: "open" | "accepted" | "verified" | "dismissed";
  decided_by?: string;
  decided_at?: string;
  decision_note?: string;
  first_seen_at: string;
  last_seen_at: string;
}

export interface AdvisorSuggestionsResponse {
  suggestions: AdvisorSuggestion[];
  /** The observation window the findings were measured over. A number
   *  without its period is not evidence. */
  window_days: number;
  /** How much demand history exists. "Nothing to suggest" and "we have
   *  not been watching long enough to say" look identical on screen and
   *  mean opposite things — this tells them apart. */
  ledger: AdvisorLedger;
}

/** Which collector the snippets Sluicio generates are written for
 *  (issue #16). Collector configuration is not version-stable, so YAML
 *  written without a target is right for some customers and refuses to
 *  start for others. */
/** Which monitor surfaces hold something for the caller (issue #30).
 *  Every field answers "is there anything here for you", not "may you
 *  write". A HINT for the navigation: the server remains the gate. */
export interface NavigationReach {
  integrations: boolean;
  services: boolean;
  systems: boolean;
  topology: boolean;
  messages: boolean;
  metrics: boolean;
  logs: boolean;
  errors: boolean;
  /** Admin or a wildcard policy: every field above is true. */
  unrestricted: boolean;
  /**
   * Integration ids whose own slice of metrics / logs the caller reaches
   * through a grant of the integration itself. `metrics` and `logs` above
   * answer for the global pages; these answer for one integration's tabs.
   */
  integration_metrics?: string[];
  integration_logs?: string[];
}

/** The cell's mark, when a partner runs Sluicio under their own brand
 *  (issue #29). Every field is optional and falls back to the Sluicio
 *  default independently. An unentitled cell always reads back empty,
 *  whatever is stored, so the presence of a logo IS the licence check. */
export interface Branding {
  logo: string;
  logo_dark?: string;
  wordmark?: string;
  favicon?: string;
  /** Whether white-labelling is licensed, for the operator form. */
  entitled: boolean;
}

export interface CollectorTarget {
  version: string;
  distribution: string;
  /** False when nothing is set and the newest known version is being
   *  assumed. A snippet generated against an assumption needs a
   *  different sentence beside it than one generated against a stated
   *  version. */
  configured: boolean;
  newest_known: string;
  /** The configured version is newer than this Sluicio release can
   *  reason about. A limit of ours, never a fault of theirs. */
  beyond_known?: boolean;

  /** Service-scoped reads only: which service this is for. */
  service?: string;
  /** The value comes from this service rather than the org. Distinct
   *  from "set to the same value as the org", which looks identical on
   *  screen and behaves differently the next time the org default
   *  moves. */
  overridden?: boolean;
  /** The org default this service would fall back to. */
  org_version?: string;
}

/** One bucket of an integration's error attribution (issue #12). */
export interface ErrorBreakdownBucket {
  value: string;
  errors: number;
}

/** Where an integration's failures are coming from, attributed to
 *  something more specific than the service they ran on.
 *
 *  `dimension` is NOT fixed. An integration spanning several services is
 *  split by service; one carried by a single service is split by its
 *  defining attribute when that discriminates, and otherwise by the
 *  operation that failed. `reason` says which, because a number whose
 *  meaning changes between integrations is not interpretable without it. */
export interface ErrorBreakdownResponse {
  window: Window;
  dimension: "service" | "attribute" | "span";
  attribute_key?: string;
  reason: string;
  buckets: ErrorBreakdownBucket[];
  /** Distinct failing traces. The buckets can sum to MORE than this: a
   *  trace that failed at two operations is counted at both, because the
   *  question is where it failed. Never derive a total by adding rows. */
  error_traces: number;
  /** The same failing traces split by WHAT failed: the exception type the
   *  erroring span recorded. Independent of `dimension`, which says where.
   *  Empty when no failing span recorded an exception; like `buckets` it
   *  can sum to more than error_traces. Absent from older servers. */
  exceptions?: ErrorBreakdownBucket[];
}

/** The advisor's demand-history status.
 *
 *  `days` alone is not enough to write a sentence with, because zero has
 *  two meanings: a ledger that is filling and will be ready on a known
 *  date, and one that is empty because nobody has opened a view yet and
 *  which will read zero forever. `empty` separates them; `unavailable`
 *  covers the third case, where the ledger could not be read at all. */
export interface AdvisorLedger {
  ready: boolean;
  days: number;
  needs_days: number;
  empty?: boolean;
  unavailable?: boolean;
}

/** The deployment's limits on the instance (GET /limits). Each half is
 *  absent when no such limit is set. */
export interface LimitsStatus {
  /** Where the customer changes plan, when the deployment names one. */
  plan_url?: string;
  storage?: {
    limit_bytes: number;
    used_bytes?: number;
    /** What a full instance does: delete its oldest day of telemetry to
     *  make room (the default), or pause, refusing new telemetry. */
    action?: "delete_oldest" | "pause";
    /** Usage is at the limit. With pause, telemetry is being refused. */
    at_limit?: boolean;
    resumes_below_bytes?: number;
  };
  monitored_entities?: { used: number; limit: number };
}
