// SPDX-License-Identifier: FSL-1.1-Apache-2.0
// Tiny typed fetch client for the cell-api. The Vite dev server
// proxies /api to localhost:8081 (see vite.config.ts) so callers can
// use relative paths from the browser.

import type {
  CompletionDryRun,
  RuleDelivery,
  RuleState,
  TraceCompletionStatus,
  PayloadLinkAttribute,
  PayloadLinks,
  IntegrationSource,
  IntegrationSourceView,
  EnvironmentRole,
  TelemetryEnvironmentSetting,
  IntegrationStats,
  LimitsStatus,
  RuleMatch,
  AdvisorLedger,
  Branding,
  CollectorTarget,
  NavigationReach,
  ErrorBreakdownResponse,
  AdvisorCollectorChange,
  AdvisorCollectorRow,
  TrimCondition,
  AdvisorSuggestion,
  AdvisorSuggestionsResponse,
  Announcement,
  ConfigImportReport,
  AnnouncementInput,
  MaintenanceWindow,
  MaintenanceWindowInput,
  MaintenanceSchedule,
  MaintenanceScheduleInput,
  IntegrationEnvironment,
  MessageColumn,
  CreateDashboardRequest,
  CreateIntegrationRequest,
  CreateMessageViewRequest,
  CreateTagRequest,
  CreateFacetMappingRequest,
  Dashboard,
  DashboardsResponse,
  FacetMapping,
  FacetMappingsResponse,
  FacetOverridesResponse,
  FlowResponse,
  IngestKey,
  IngestKeyCreated,
  CollectorsResponse,
  CollectorDetailResponse,
  CollectorConfigResponse,
  CollectorTeam,
  CollectorToken,
  CollectorTokenCreated,
  CollectorDeployment,
  CollectorDrift,
  CollectorValidation,
  CollectorSendResult,
  CollectorDeploymentDiff,
  CollectorDeploymentEffect,
  Integration,
  IntegrationDetail,
  LogAttrFilter,
  LogAttrValuesResponse,
  LogCursor,
  LogEntry,
  LogFieldsResponse,
  LogsResponse,
  LogAttrValue,
  LogVolumeResponse,
  LogServicesResponse,
  Matcher,
  MessageAttributeKey,
  MessageFieldsResponse,
  MessageSearchRequest,
  MessageView,
  MessageViewsResponse,
  MetadataField,
  MetadataFieldInput,
  Schema,
  SchemaInput,
  SchemaUsage,
  MapDoc,
  MapInput,
  MapExecuteRequest,
  MapExecuteResponse,
  AuthLoginResponse,
  AuthOrg,
  AuthUser,
  RetentionRequest,
  RetentionResponse,
  SystemSettings,
  SystemSettingsRequest,
  TraceCompletionCounts,
  TraceCompletionFiring,
  TraceCompletionRule,
  TraceCompletionRuleInput,
  MeResponse,
  MeAccess,
  AuthRole,
  OperatorOrg,
  OperatorUser,
  OperatorOrgMembersResponse,
  CreateTokenResponse,
  ListMembersResponse,
  ResourceGroup,
  ResourceShare,
  ListTokensResponse,
  ServiceAccount,
  ServiceAccountGroup,
  Group,
  GroupInput,
  ListGroupsResponse,
  AuthProvider,
  ClaimMapping,
  SsoProviderButton,
  MetaGraphResponse,
  ListGroupMembersResponse,
  ServiceGroupsResponse,
  AccessPolicy,
  AccessPolicyInput,
  AlertDelivery,
  AlertInstance,
  AlertPreview,
  AlertRule,
  AlertRuleInput,
  ChannelInput,
  LogGroupsResponse,
  MetricCatalogResponse,
  MetricCatalogRichResponse,
  MetricGroupsResponse,
  MetricRuleSpec,
  NotificationContent,
  MetricSeriesByServiceResponse,
  NotificationChannel,
  NotificationProfile,
  NotificationProfileInput,
  ServiceMetadata,
  NeighborsResponse,
  SearchResponse,
  GlobalSearchResponse,
  ServiceDetailResponse,
  ServiceErrorAck,
  ServiceLogsResponse,
  ServiceMetricNamesResponse,
  ServiceMetricSeriesResponse,
  ServiceReadingsResponse,
  ServicesResponse,
  ErrorsFeedResponse,
  LicenseStatus,
  AuditLogResponse,
  AuditVerifyResult,
  SMTPSettingsResponse,
  SMTPSettingsRequest,
  MFAStatusResponse,
  MFASetupResponse,
  MFAEnableResponse,
  SecuritySettingsResponse,
  ServiceTracesResponse,
  ServiceFacetDetailResponse,
  ServiceFacetsListResponse,
  ServiceWidgetsResponse,
  Tag,
  ExternalLink,
  TagWithUsage,
  TraceChainResponse,
  TraceDetailResponse,
  UpdateDashboardRequest,
  UpdateFacetOverridesRequest,
  UpdateMessageViewRequest,
  UpdateTagRequest,
  MonitoringTemplate,
  MonitoringTemplateCheck,
  SystemType,
  System,
  SystemDetailResponse,
  SystemMetadataResponse,
  DigestResponse,
  UsageVolumeResponse,
  UsageReportResponse,
  NotificationTemplateSet,
  TemplateVariable,
  EventSubscription,
  EventTypeEntry,
  Proposal,
  ProposalDetail,
  EventDelivery,
} from "./types";
import { getActiveOrgSlug } from "../lib/activeOrg";
import { envToParam, getActiveEnvironments, readsIntegrationData } from "../lib/activeEnvironment";

/** An API error: the HTTP status and the parsed body of the answer. */
export type ApiError = Error & { status?: number; body?: unknown };

const BASE = "/api/v1";

async function request<T>(
  path: string,
  init: RequestInit = {}
): Promise<T> {
  // Multi-org users pin their active org client-side; the cell-api
  // resolves scope per request from this header (membership-checked
  // server-side). Absent header = first membership.
  const activeOrg = getActiveOrgSlug();
  // The environment an integration page reads (issue #40) follows every
  // read of integration data made while it is on screen, unless the
  // caller already chose one.
  const envs = getActiveEnvironments();
  if (envs !== null && readsIntegrationData(path, init.method ?? "GET") && !/[?&]env=/.test(path)) {
    path += (path.includes("?") ? "&" : "?") + envs.map((e) => "env=" + encodeURIComponent(envToParam(e))).join("&");
  }
  const res = await fetch(BASE + path, {
    // Explicit "same-origin" so the session cookie set by the cell-api
    // (via the Vite proxy in dev, or directly in prod) is included on
    // every request. The fetch default IS same-origin in modern
    // browsers, but writing it out keeps the auth contract obvious.
    credentials: "same-origin",
    headers: {
      Accept: "application/json",
      ...(activeOrg ? { "X-Sluicio-Org": activeOrg } : {}),
      ...(init.body ? { "Content-Type": "application/json" } : {}),
      ...(init.headers ?? {}),
    },
    ...init,
  });
  if (!res.ok) {
    let detail = res.statusText;
    let body: unknown;
    try {
      body = await res.json();
      const msg = (body as { error?: { message?: string } } | null)?.error?.message;
      if (msg) detail = msg;
    } catch {
      /* ignore */
    }
    // Carry the status on the error object as well as in the message.
    // Callers that need to tell an entitlement gate (402) from a real
    // failure cannot parse it back out of a human-readable string, and
    // one that tries will silently fall through to an error banner —
    // which is exactly what the Advisor panel did, showing a raw
    // "402 Payment Required" where the upsell should have been.
    const err = new Error(`${res.status} ${detail}`) as ApiError;
    err.status = res.status;
    // The whole answer too, for an error that explains itself beyond its
    // message (a missing trace says how long traces are kept).
    err.body = body;
    throw err;
  }
  if (res.status === 204) return undefined as unknown as T;
  // Defensive: a 200 with no body (e.g. a backend that failed to encode
  // and silently dropped the response) used to surface here as a cryptic
  // "JSON.parse: unexpected end of data". Read as text first so we can
  // tell the difference between empty and parseable.
  const text = await res.text();
  if (text === "") {
    throw new Error(`${res.status} empty response body`);
  }
  try {
    return JSON.parse(text) as T;
  } catch {
    throw new Error(`${res.status} invalid JSON in response body`);
  }
}

const get = <T,>(p: string) => request<T>(p);
const post = <T,>(p: string, body: unknown) =>
  request<T>(p, { method: "POST", body: JSON.stringify(body) });
// postEmpty is for POSTs that take no body and return 204 — used by
// the idempotent tag-attach endpoints.
const postEmpty = (p: string) => request<void>(p, { method: "POST" });
const put = <T,>(p: string, body: unknown) =>
  request<T>(p, { method: "PUT", body: JSON.stringify(body) });
const patch = <T,>(p: string, body: unknown) =>
  request<T>(p, { method: "PATCH", body: JSON.stringify(body) });
const del = (p: string) => request<void>(p, { method: "DELETE" });

export const api = {
  // --- Advisor (issue #1). Admin-only + EE-gated server-side; the UI
  // renders the 402 upsell rather than hiding the tab, so an evaluator
  // can see what the feature is.
  listAdvisorSuggestions: (advisor?: "telemetry" | "alerting", state?: string) => {
    const q = new URLSearchParams();
    if (advisor) q.set("advisor", advisor);
    if (state) q.set("state", state);
    const qs = q.toString();
    return get<AdvisorSuggestionsResponse>(`/advisor/suggestions${qs ? `?${qs}` : ""}`);
  },
  acceptAdvisorSuggestion: (id: string, note = "") =>
    post<AdvisorSuggestion>(`/advisor/suggestions/${encodeURIComponent(id)}/accept`, { note }),
  dismissAdvisorSuggestion: (id: string, note = "") =>
    post<AdvisorSuggestion>(`/advisor/suggestions/${encodeURIComponent(id)}/dismiss`, { note }),
  listAdvisorSuggestionCollectors: (id: string) =>
    get<{ collectors: AdvisorCollectorRow[]; window_hours?: number; unstamped?: number }>(
      `/advisor/suggestions/${encodeURIComponent(id)}/collectors`,
    ),
  // hash: a personal-data value (T6) is hashed instead of the attribute
  // deleted.
  previewAdvisorCollectorChange: (id: string, collectorId: string, hash = false) =>
    get<AdvisorCollectorChange>(
      `/advisor/suggestions/${encodeURIComponent(id)}/collectors/${encodeURIComponent(collectorId)}${hash ? "?hash=true" : ""}`,
    ),
  // A trim from the Trim ingestion panels as a change to collectors the
  // caller may change: where it would go, and one collector's change.
  listTrimCollectors: (conditions: TrimCondition[]) =>
    post<{ collectors: AdvisorCollectorRow[] }>(`/collectors/trim`, { conditions }),
  previewTrimCollectorChange: (collectorId: string, conditions: TrimCondition[]) =>
    post<AdvisorCollectorChange>(`/collectors/${encodeURIComponent(collectorId)}/trim`, { conditions }),
  runAdvisor: () =>
    post<{ open_suggestions: number; ledger: AdvisorLedger }>(`/advisor/run`, {}),
  // Records that somebody followed a notification's deep link. Fire and
  // forget: this is a measurement, and a failed measurement must never
  // interrupt the page the operator came to read.
  markAlertInstanceOpened: (id: string) =>
    post<void>(`/alert-instances/${encodeURIComponent(id)}/opened`, {}).catch(() => undefined),

  // withDependencies asks the cell to compute per-service dependency
  // degrees. Off by default: they cost a self-join of the traces table
  // across the window - seconds on a busy cell - and the only thing that
  // reads them is the Dependencies filter, which is usually not set.
  // env narrows every service's traffic and status to one environment
  // (issue #40; null = all), environments adds its status per
  // environment.
  listServices: (window: string = "1h", withDependencies = false, opts: { env?: string | null; environments?: boolean } = {}) =>
    get<ServicesResponse>(
      `/services?range=${encodeURIComponent(window)}${withDependencies ? "&dependencies=1" : ""}${
        opts.env !== undefined && opts.env !== null ? `&env=${encodeURIComponent(envToParam(opts.env))}` : ""
      }${opts.environments ? "&environments=1" : ""}`,
    ),

  // Services flagged as monitored "systems" (RabbitMQ, SQL Server, …).
  // System entities (phase 2). The list returns entities with visible members.
  listSystems: () => get<{ systems: System[] }>(`/systems`),
  getSystem: (id: string, window: string = "1h") =>
    get<SystemDetailResponse>(`/systems/${encodeURIComponent(id)}?range=${encodeURIComponent(window)}`),
  createSystem: (body: { name: string; type_key: string; description?: string }) =>
    post<System>(`/systems`, body),
  updateSystem: (id: string, body: { name: string; type_key: string; description?: string }) =>
    put<System>(`/systems/${encodeURIComponent(id)}`, body),
  deleteSystem: (id: string) => del(`/systems/${encodeURIComponent(id)}`),
  // External links: the whole list is saved at once, in order.
  putSystemLinks: (id: string, links: ExternalLink[]) =>
    put<{ links: ExternalLink[] }>(`/systems/${encodeURIComponent(id)}/links`, { links }),
  putIntegrationLinks: (id: string, links: ExternalLink[]) =>
    put<{ links: ExternalLink[] }>(`/integrations/${encodeURIComponent(id)}/links`, { links }),
  putServiceLinks: (name: string, links: ExternalLink[]) =>
    put<{ links: ExternalLink[] }>(`/services/${encodeURIComponent(name)}/links`, { links }),
  // How many health checks a delete would take with it, for the confirm.
  systemDeleteImpact: (id: string) =>
    get<{ health_checks: number }>(`/systems/${encodeURIComponent(id)}/delete-impact`),
  attachSystemService: (id: string, serviceName: string) =>
    post<{ attached: boolean }>(`/systems/${encodeURIComponent(id)}/services`, { service_name: serviceName }),
  detachSystemService: (id: string, serviceName: string) =>
    del(`/systems/${encodeURIComponent(id)}/services/${encodeURIComponent(serviceName)}`),
  getSystemMetadata: (id: string) =>
    get<SystemMetadataResponse>(`/systems/${encodeURIComponent(id)}/metadata`),
  putSystemMetadata: (id: string, values: Record<string, string>) =>
    put<SystemMetadataResponse>(`/systems/${encodeURIComponent(id)}/metadata`, values),
  applySystemTemplateAll: (id: string, channelIds: string[] = []) =>
    post<{ type_key: string; members: number; created: number; updated: number; skipped: number; message?: string }>(
      `/systems/${encodeURIComponent(id)}/apply-template`,
      { channel_ids: channelIds },
    ),

  // Mark/unmark a service as a system (+ its kind). Clearing is_system blanks
  // the kind server-side.
  setServiceSystem: (name: string, isSystem: boolean, systemKind: string) =>
    put<{ service_name: string; is_system: boolean; system_kind: string }>(
      `/services/${encodeURIComponent(name)}/system`,
      { is_system: isSystem, system_kind: systemKind },
    ),

  // Opt an entity into (or out of) its public status badge. `id` is the
  // integration/system id, or the service name.
  setBadgePublic: (kind: "integration" | "system" | "service", id: string, isPublic: boolean) =>
    put<{ badge_public: boolean }>(
      kind === "integration"
        ? `/integrations/${encodeURIComponent(id)}/badge`
        : kind === "system"
          ? `/systems/${encodeURIComponent(id)}/badge`
          : `/services/${encodeURIComponent(id)}/badge`,
      { public: isPublic },
    ),

  // Replace an integration's promoted message columns (issue #23).
  // Whole-list PUT: order is the column order, so every edit rewrites
  // it. The response is the STORED list, which can differ from what was
  // sent — labels get filled in, duplicate keys collapse.
  setMessageColumns: (integrationID: string, columns: MessageColumn[]) =>
    put<{ message_columns: MessageColumn[] }>(
      `/integrations/${encodeURIComponent(integrationID)}/message-columns`,
      { columns },
    ),

  // Apply the built-in monitoring template for the service's system kind —
  // creates its health checks (skipping any already present). channelIds, if
  // given, are routed onto every template check (new + existing) so they alert.
  applySystemTemplate: (name: string, channelIds: string[] = []) =>
    post<{ kind: string; created: number; updated: number; skipped: number; message?: string }>(
      `/services/${encodeURIComponent(name)}/system/apply-template`,
      { channel_ids: channelIds },
    ),

  // Apply any monitoring template kind to a service (not limited to systems).
  applyTemplate: (name: string, kind: string, channelIds: string[] = []) =>
    post<{ kind: string; created: number; updated: number; skipped: number; message?: string }>(
      `/services/${encodeURIComponent(name)}/apply-template`,
      { kind, channel_ids: channelIds },
    ),

  // Auto-detected template kinds for a service, from its emitted metric names.
  templateSuggestions: (name: string) =>
    get<{ suggestions: { kind: string; label: string; system: boolean; check_count: number; applied: boolean }[] }>(
      `/services/${encodeURIComponent(name)}/template-suggestions`,
    ),

  // Remove a template's checks from a service (by built-in kind or custom id).
  removeTemplate: (name: string, opts: { kind?: string; templateId?: string }) =>
    post<{ removed: number }>(`/services/${encodeURIComponent(name)}/remove-template`, {
      kind: opts.kind,
      template_id: opts.templateId,
    }),

  // Apply a custom (user-defined) template by id to a service.
  applyCustomTemplate: (name: string, templateId: string, channelIds: string[] = []) =>
    post<{ kind: string; created: number; updated: number; skipped: number; message?: string }>(
      `/services/${encodeURIComponent(name)}/apply-template`,
      { template_id: templateId, channel_ids: channelIds },
    ),

  // User-defined monitoring templates (custom + forks).
  listMonitoringTemplates: () =>
    get<{ templates: MonitoringTemplate[] }>(`/monitoring-templates`),
  createMonitoringTemplate: (body: {
    name: string;
    description?: string;
    from_service?: string;
    fork_kind?: string;
    checks?: MonitoringTemplateCheck[];
  }) => post<MonitoringTemplate>(`/monitoring-templates`, body),
  updateMonitoringTemplate: (id: string, body: { name: string; description?: string; checks: MonitoringTemplateCheck[] }) =>
    put<MonitoringTemplate>(`/monitoring-templates/${encodeURIComponent(id)}`, body),
  deleteMonitoringTemplate: (id: string) => del(`/monitoring-templates/${encodeURIComponent(id)}`),

  // System-types catalog (built-ins + org custom/overrides).
  listSystemTypes: () => get<{ system_types: SystemType[] }>(`/system-types`),
  createSystemType: (body: {
    key: string;
    label: string;
    is_system: boolean;
    detect_prefixes: string[];
    checks: MonitoringTemplateCheck[];
  }) => post<SystemType>(`/system-types`, body),
  updateSystemType: (
    id: string,
    body: { label: string; is_system: boolean; detect_prefixes: string[]; checks: MonitoringTemplateCheck[] },
  ) => put<SystemType>(`/system-types/${encodeURIComponent(id)}`, body),
  deleteSystemType: (id: string) => del(`/system-types/${encodeURIComponent(id)}`),

  errorsFeed: (window: string = "1h") =>
    get<ErrorsFeedResponse>(`/errors?range=${encodeURIComponent(window)}`),

  // "Since last visit" activity digest (RBAC-filtered) + mark-as-seen.
  getDigest: () => get<DigestResponse>(`/digest`),
  markDigestSeen: () => postEmpty(`/digest/seen`),

  serviceDetail: (name: string, window: string = "1h") =>
    get<ServiceDetailResponse>(
      `/services/${encodeURIComponent(name)}?range=${encodeURIComponent(window)}`
    ),

  search: (
    q: string,
    window: string = "1h",
    opts: { integrationId?: string; serviceName?: string; onlyFailed?: boolean } = {}
  ) => {
    const params = new URLSearchParams({ q, range: window });
    if (opts.serviceName) params.set("service", opts.serviceName);
    else if (opts.integrationId) params.set("integration", opts.integrationId);
    if (opts.onlyFailed) params.set("only_failed", "true");
    return get<SearchResponse>(`/search?${params.toString()}`);
  },

  // Global search — the top-navbar "search everything" finder (#28).
  // part: "names" (Postgres, at once) or "telemetry" (messages, logs and
  // metrics over the window). signal drops a search the next letter made
  // obsolete, which also stops its ClickHouse reads.
  globalSearch: (q: string, window: string, part: "names" | "telemetry", signal?: AbortSignal) =>
    request<GlobalSearchResponse>(
      `/global-search?q=${encodeURIComponent(q)}&range=${encodeURIComponent(window)}&part=${part}`,
      { signal },
    ),

  // integrationId: opened from inside an integration, the trace is that
  // integration's slice of it (its members' spans that meet its
  // conditions), not every service the message touched.
  traceDetail: (traceId: string, integrationId?: string) =>
    get<TraceDetailResponse>(
      `/traces/${encodeURIComponent(traceId)}${integrationId ? `?integration=${encodeURIComponent(integrationId)}` : ""}`,
    ),

  // The whole hand-off chain around a message — "Include all". Fetched
  // on demand rather than with the trace: the common case is one
  // message, and a walk in both directions is not worth paying for on
  // every trace anyone opens.
  traceChain: (traceId: string) =>
    get<TraceChainResponse>(`/traces/${encodeURIComponent(traceId)}/chain`),

  // Per-user UI preferences (column layouts, view defaults). Values are
  // small JSON blobs owned by the frontend; null means "nothing stored".
  getPreference: <T,>(key: string) =>
    get<{ key: string; value: T | null }>(`/me/preferences/${encodeURIComponent(key)}`),
  putPreference: (key: string, value: unknown) =>
    put<void>(`/me/preferences/${encodeURIComponent(key)}`, { value }),

  // Integrations. Pass { series: true } to include each integration's
  // traffic sparkline series (the dashboard); the plain list omits it to
  // avoid the extra per-row query.
  // `stats: "defer"` answers from Postgres alone: names, members, tags
  // and metadata, no telemetry. The caller then fills the numbers in
  // from integrationStats a batch at a time, so a cell with many
  // integrations renders at once instead of after every count is in.
  listIntegrations: (
    window: string = "1h",
    // env reads every integration in one environment or a set of them
    // (issue #40; null = all), environments adds each row's status per
    // environment.
    opts: { series?: boolean; stats?: "defer"; env?: string | string[] | null; environments?: boolean } = {},
  ) =>
    get<{
      integrations: Integration[];
      metadata_fields?: MetadataField[];
      stats_pending?: boolean;
    }>(
      `/integrations?range=${encodeURIComponent(window)}${opts.series ? "&series=1" : ""}${
        opts.stats === "defer" ? "&stats=defer" : ""
      }${(opts.env === undefined || opts.env === null ? [] : Array.isArray(opts.env) ? opts.env : [opts.env])
        .map((e) => `&env=${encodeURIComponent(envToParam(e))}`)
        .join("")}${
        opts.environments ? "&environments=1" : ""
      }`
    ),

  // The deferred half: the numbers for a handful of integrations. The
  // server caps the batch, so the caller chunks.
  // env as in listIntegrations: the dashboard reads its own
  // environments, which the page-wide one does not stamp.
  integrationStats: (
    ids: string[],
    window: string = "1h",
    opts: { series?: boolean; environments?: boolean; env?: string | string[] | null } = {},
  ) =>
    get<{ stats: IntegrationStats[] }>(
      `/integrations/stats?ids=${encodeURIComponent(ids.join(","))}&range=${encodeURIComponent(
        window,
      )}${opts.series ? "&series=1" : ""}${opts.environments ? "&environments=1" : ""}${(opts.env === undefined ||
      opts.env === null
        ? []
        : Array.isArray(opts.env)
          ? opts.env
          : [opts.env]
      )
        .map((e) => `&env=${encodeURIComponent(envToParam(e))}`)
        .join("")}`
    ),

  // Environments (issue #40).
  // The integration's environments with their status, for the picker,
  // and the environment its pages open on. Read across all environments
  // whatever the page is narrowed to, hence the explicit empty env.
  integrationEnvironments: (id: string, window: string = "1h") =>
    get<{ environments: IntegrationEnvironment[]; declared: string[]; open_on: "production" | "all" }>(
      `/integrations/${encodeURIComponent(id)}/environments?range=${encodeURIComponent(window)}&env=`
    ),
  // Metric and log sources (issue #43).
  setIntegrationSources: (id: string, sources: IntegrationSource[]) =>
    put<{ sources: IntegrationSourceView[] }>(`/integrations/${encodeURIComponent(id)}/sources`, { sources }),
  // A service's environments with its status in each, for its page's
  // picker; read across all, hence the explicit empty env.
  serviceEnvironments: (name: string, window: string = "1h") =>
    get<{ environments: IntegrationEnvironment[]; open_on: "production" | "all" }>(
      `/services/${encodeURIComponent(name)}/environments?range=${encodeURIComponent(window)}&env=`,
    ),
  setErrorNotifications: (id: string, enabled: boolean) =>
    put<{ notify_unacknowledged_errors: boolean }>(`/integrations/${encodeURIComponent(id)}/error-notifications`, { enabled }),
  setDeclaredEnvironments: (id: string, environments: string[]) =>
    put<{ declared: string[] }>(`/integrations/${encodeURIComponent(id)}/declared-environments`, { environments }),
  // Every environment seen across what the caller can see, for the
  // list-wide picker.
  listEnvironments: (window: string = "24h") =>
    get<{
      environments: string[];
      production: string[];
      roles: EnvironmentRole[];
      open_on: "production" | "all";
    }>(`/environments?range=${encodeURIComponent(window)}`),
  // roles: the operator's confirmed role per environment; open_on: what
  // an integration's page opens on.
  getTelemetryEnvironment: () =>
    get<TelemetryEnvironmentSetting & { default_keys: string[] }>(`/cell-settings/telemetry-environment`),
  setTelemetryEnvironment: (body: TelemetryEnvironmentSetting) =>
    put<TelemetryEnvironmentSetting>(`/cell-settings/telemetry-environment`, body),

  // What a draft rule would match right now, for the matcher editor's
  // live line. Same shape the create call takes, so the rehearsal and
  // the real thing cannot drift.
  previewIntegrationRules: (
    body: {
      matchers: { attribute?: string; operator: string; value: string; match_group?: number; include_descendants?: boolean; member?: number }[];
      rule_match?: RuleMatch;
    },
    window: string = "1h",
  ) =>
    post<{
      incomplete?: boolean;
      services?: string[];
      service_count?: number;
      trace_count?: number;
      error_trace_count?: number;
      metric_series?: number;
      metric_points?: number;
    }>(`/integrations/preview?range=${encodeURIComponent(window)}`, body),

  getIntegration: (id: string, window: string = "1h") =>
    get<IntegrationDetail>(
      `/integrations/${encodeURIComponent(id)}?range=${encodeURIComponent(window)}`
    ),

  createIntegration: (req: CreateIntegrationRequest) =>
    post<IntegrationDetail>(`/integrations`, req),

  updateIntegration: (
    id: string,
    body: { name: string; description: string; rule_match?: "any" | "all" },
  ) =>
    put<Integration>(`/integrations/${encodeURIComponent(id)}`, body),

  deleteIntegration: (id: string) =>
    del(`/integrations/${encodeURIComponent(id)}`),
  // How many health checks a delete would take with it, for the confirm.
  integrationDeleteImpact: (id: string) =>
    get<{ health_checks: number }>(`/integrations/${encodeURIComponent(id)}/delete-impact`),

  // copied_group_access reports whether the clone reproduced the source's
  // team grants — an editor's clone does not, and the UI has to say so
  // rather than let someone assume the scoping came along.
  cloneIntegration: (id: string, body: { name: string; slug: string }) =>
    post<{ integration: Integration; copied_group_access: boolean }>(
      `/integrations/${encodeURIComponent(id)}/clone`,
      body,
    ),

  addMatcher: (
    id: string,
    body: { operator: string; value: string; attribute?: string; match_group?: number; include_descendants?: boolean; member?: number },
  ) =>
    post<Matcher>(`/integrations/${encodeURIComponent(id)}/matchers`, body),

  removeMatcher: (id: string, matcherId: string) =>
    del(`/integrations/${encodeURIComponent(id)}/matchers/${encodeURIComponent(matcherId)}`),

  // The whole set, and optionally how it combines, in one transaction:
  // it lands whole or not at all. rule_match is left alone when omitted.
  replaceMatchers: (
    id: string,
    body: {
      matchers: { operator: string; value: string; attribute?: string; match_group?: number; include_descendants?: boolean; member?: number }[];
      rule_match?: RuleMatch;
    },
  ) => put<{ matchers: Matcher[]; rule_match: RuleMatch }>(`/integrations/${encodeURIComponent(id)}/matchers`, body),

  // Remove a service's direct (equals) link to an integration. Returns the
  // number of matchers removed; 0 means the service is matched by a broader
  // rule that this endpoint won't touch.
  removeServiceFromIntegration: (id: string, serviceName: string) =>
    request<{ removed: number }>(
      `/integrations/${encodeURIComponent(id)}/services/${encodeURIComponent(serviceName)}`,
      { method: "DELETE" }
    ),

  // Org-wide topology graph. view = "services" (default) | "integrations".
  // historical fills an empty window from a wide one. Off by default: it
  // is a self-join across ninety days of traces, over every service the
  // reader can see, and a quiet window is ordinary rather than
  // exceptional.
  getTopology: (
    window: string = "24h",
    view: "services" | "integrations" = "services",
    historical = false,
  ) =>
    get<FlowResponse>(
      `/topology?range=${encodeURIComponent(window)}&view=${view}` +
        (historical ? "&historical=1" : ""),
    ),
  // Metadata relationship graph: integrations ↔ metadata values + tags.
  getMetadataGraph: () => get<MetaGraphResponse>(`/metadata-graph`),
  // `trace` projects one message onto the graph (issue #15): the same
  // nodes and edges come back, plus a per-node state for that message.
  getNavigationReach: () => get<NavigationReach>(`/me/navigation`),
  getBranding: () => get<Branding>(`/cell-settings/branding`),
  // The login screen's copy: no session required, and no licence state in
  // the body. See publicBranding on the server.
  getLoginBranding: () => get<Branding>(`/branding/login`),
  setBranding: (body: Partial<Branding>) => put<Branding>(`/cell-settings/branding`, body),
  setIntegrationMessageFilters: (id: string, filters: { key: string; label: string }[]) =>
    put<{ filters: { key: string; label: string }[] }>(
      `/integrations/${encodeURIComponent(id)}/message-filters`,
      { filters },
    ),
  getCollectorTarget: () => get<CollectorTarget>(`/collector-target`),
  setCollectorTarget: (body: { version?: string; distribution?: string }) =>
    patch<CollectorTarget>(`/collector-target`, body),
  getServiceCollectorTarget: (service: string) =>
    get<CollectorTarget>(`/services/${encodeURIComponent(service)}/collector-target`),
  // Both fields null clears the override, which is how a service goes
  // back to following the org default.
  setServiceCollectorTarget: (
    service: string,
    body: { version?: string | null; distribution?: string | null },
  ) => patch<CollectorTarget>(`/services/${encodeURIComponent(service)}/collector-target`, body),
  integrationErrorBreakdown: (id: string, window: string = "1h") =>
    get<ErrorBreakdownResponse>(
      `/integrations/${encodeURIComponent(id)}/error-breakdown?range=${encodeURIComponent(window)}`
    ),
  // historical asks the cell to fill an empty window from a wide
  // historical one. Off by default: it is a self-join across ninety days
  // of traces, and a window with no hops is ordinary - an hour on an
  // integration that runs every four hours, a night, a weekend.
  integrationFlow: (id: string, window: string = "1h", trace?: string, historical = false) =>
    get<FlowResponse>(
      `/integrations/${encodeURIComponent(id)}/flow?range=${encodeURIComponent(window)}` +
        (trace ? `&trace=${encodeURIComponent(trace)}` : "") +
        (historical ? "&historical=1" : "")
    ),

  // Service facets — multi-facet classification of a service.
  listServiceFacets: () => get<ServiceFacetsListResponse>(`/service-facets`),

  getServiceFacet: (slug: string, window: string = "1h") =>
    get<ServiceFacetDetailResponse>(
      `/service-facets/${encodeURIComponent(slug)}?range=${encodeURIComponent(window)}`
    ),
  // Custom facet management (editor+).
  createServiceFacet: (body: { name: string; description?: string }) =>
    post<{ slug: string; name: string; description: string }>(`/service-facets`, body),
  updateServiceFacet: (slug: string, body: { name: string; description?: string }) =>
    put<{ slug: string; name: string; description: string }>(`/service-facets/${encodeURIComponent(slug)}`, body),
  deleteServiceFacet: (slug: string) => del(`/service-facets/${encodeURIComponent(slug)}`),

  serviceWidgets: (name: string, window: string = "1h") =>
    get<ServiceWidgetsResponse>(
      `/services/${encodeURIComponent(name)}/widgets?range=${encodeURIComponent(window)}`
    ),

  serviceTraces: (name: string, window: string = "1h", opts: { onlyFailed?: boolean } = {}) =>
    get<ServiceTracesResponse>(
      `/services/${encodeURIComponent(name)}/traces?range=${encodeURIComponent(window)}${
        opts.onlyFailed ? "&only_failed=1" : ""
      }`
    ),

  // serviceNeighbors returns the direct callers + callees of a service
  // in the trace graph over the supplied window. Used by the integration
  // builder to suggest dependent services when the user pins an `equals`
  // matcher to a known service.
  serviceNeighbors: (name: string, window: string = "1h") =>
    get<NeighborsResponse>(
      `/services/${encodeURIComponent(name)}/neighbors?range=${encodeURIComponent(window)}`
    ),

  // Editable service metadata (description/owner/on-call/team/repo/runbook).
  // GET also returns the org's user-defined metadata fields applicable
  // to services plus this service's saved values.
  getServiceMetadata: (name: string) =>
    get<ServiceMetadata>(`/services/${encodeURIComponent(name)}/metadata`),
  updateServiceMetadata: (name: string, body: Partial<ServiceMetadata>) =>
    put<ServiceMetadata>(`/services/${encodeURIComponent(name)}/metadata`, body),

  // User-defined metadata fields (the schema, org-scoped).
  listMetadataFields: () => get<{ fields: MetadataField[] }>("/metadata-fields"),
  createMetadataField: (body: MetadataFieldInput) =>
    post<MetadataField>("/metadata-fields", body),
  updateMetadataField: (id: string, body: MetadataFieldInput) =>
    patch<MetadataField>(`/metadata-fields/${encodeURIComponent(id)}`, body),
  deleteMetadataField: (id: string) =>
    del(`/metadata-fields/${encodeURIComponent(id)}`),

  // Per-target value setters. Body is a key → value map (boolean/number
  // values are accepted; the server coerces to TEXT for storage).
  setIntegrationMetadata: (id: string, values: Record<string, string | boolean | number | null>) =>
    put<{ metadata_values: Record<string, string> }>(
      `/integrations/${encodeURIComponent(id)}/metadata`, values),
  setServiceMetadataExtras: (name: string, values: Record<string, string | boolean | number | null>) =>
    put<{ metadata_values: Record<string, string> }>(
      `/services/${encodeURIComponent(name)}/metadata-extras`, values),

  // ── Data schemas ──────────────────────────────────────────────────
  listSchemas: () => get<{ schemas: Schema[] }>("/schemas"),
  getSchema: (id: string) =>
    get<{ schema: Schema; usage: SchemaUsage[] }>(`/schemas/${encodeURIComponent(id)}`),
  createSchema: (body: SchemaInput) => post<Schema>("/schemas", body),
  updateSchema: (id: string, body: SchemaInput) =>
    patch<Schema>(`/schemas/${encodeURIComponent(id)}`, body),
  deleteSchema: (id: string) => del(`/schemas/${encodeURIComponent(id)}`),
  // Set / clear a service's In-Schema and Out-Schema. Either id may be
  // null to clear that direction.
  setServiceSchemas: (name: string, body: { in_schema_id?: string | null; out_schema_id?: string | null }) =>
    put<{ in?: Schema; out?: Schema }>(`/services/${encodeURIComponent(name)}/schemas`, body),

  // ── Maps (data transformations) ───────────────────────────────────
  listMaps: () => get<{ maps: MapDoc[] }>("/maps"),
  getMap: (id: string) => get<{ map: MapDoc }>(`/maps/${encodeURIComponent(id)}`),
  createMap: (body: MapInput) => post<MapDoc>("/maps", body),
  updateMap: (id: string, body: MapInput) =>
    patch<MapDoc>(`/maps/${encodeURIComponent(id)}`, body),
  deleteMap: (id: string) => del(`/maps/${encodeURIComponent(id)}`),
  executeMap: (id: string, body: MapExecuteRequest) =>
    post<MapExecuteResponse>(`/maps/${encodeURIComponent(id)}/execute`, body),

  // Facet attribute mappings — user-defined rules that classify a
  // service into an I/O facet when io.kind / io.role aren't set on
  // its spans. CRUD only; the rules are applied implicitly inside
  // the service-widgets and facet-classification endpoints.
  listFacetMappings: (name: string) =>
    get<FacetMappingsResponse>(
      `/services/${encodeURIComponent(name)}/facet-mappings`,
    ),

  createFacetMapping: (name: string, req: CreateFacetMappingRequest) =>
    post<FacetMapping>(
      `/services/${encodeURIComponent(name)}/facet-mappings`,
      req,
    ),

  deleteFacetMapping: (name: string, id: string) =>
    del(
      `/services/${encodeURIComponent(name)}/facet-mappings/${encodeURIComponent(id)}`,
    ),

  // Manual facet overrides — direct include/exclude decisions for a
  // service's facets, layered on top of auto-detection. GET returns the
  // full facet vocabulary annotated for the editor; PUT replaces the
  // whole override set and returns the recomputed resolution.
  getServiceFacetOverrides: (name: string) =>
    get<FacetOverridesResponse>(
      `/services/${encodeURIComponent(name)}/facet-overrides`,
    ),

  updateServiceFacetOverrides: (
    name: string,
    req: UpdateFacetOverridesRequest,
  ) =>
    put<FacetOverridesResponse>(
      `/services/${encodeURIComponent(name)}/facet-overrides`,
      req,
    ),

  // Service-page value tiles: the "show on service page" health checks
  // bound to a service, each with its latest reading + breach state.
  serviceReadings: (name: string) =>
    get<ServiceReadingsResponse>(`/services/${encodeURIComponent(name)}/readings`),

  // Push an external observation to a pushed-source health check.
  pushHealthCheckValue: (name: string, id: string, value: number) =>
    post<void>(
      `/services/${encodeURIComponent(name)}/health-checks/${encodeURIComponent(id)}/value`,
      { value }
    ),

  // "Clear errors": mark a service's current failures reviewed (sets a
  // watermark + optional comment), or undo it.
  clearServiceErrors: (name: string, comment?: string) =>
    post<ServiceErrorAck>(`/services/${encodeURIComponent(name)}/clear-errors`, {
      comment: comment ?? "",
    }),
  unclearServiceErrors: (name: string) =>
    del(`/services/${encodeURIComponent(name)}/clear-errors`),

  // Ingested OTLP logs + metrics — the raw telemetry browse endpoints,
  // distinct from the custom-metrics (threshold) endpoints above.
  listServiceLogs: (
    name: string,
    window: string = "1h",
    opts: { q?: string; minSeverity?: number; traceId?: string; limit?: number; cursor?: LogCursor; attrs?: LogAttrFilter[] } = {}
  ) => {
    const params = new URLSearchParams({ range: window });
    if (opts.q) params.set("q", opts.q);
    if (opts.minSeverity) params.set("min_severity", String(opts.minSeverity));
    if (opts.traceId) params.set("trace_id", opts.traceId);
    if (opts.limit) params.set("limit", String(opts.limit));
    if (opts.cursor) {
      params.set("before_ts", opts.cursor.ts);
      params.set("before_ord", opts.cursor.ord);
    }
    (opts.attrs ?? []).forEach((a) => params.append("attr", JSON.stringify(a)));
    return get<ServiceLogsResponse>(
      `/services/${encodeURIComponent(name)}/logs?${params.toString()}`
    );
  },

  listServiceMetricNames: (name: string, window: string = "1h") =>
    get<ServiceMetricNamesResponse>(
      `/services/${encodeURIComponent(name)}/metric-names?range=${encodeURIComponent(window)}`
    ),

  serviceMetricSeries: (name: string, metric: string, window: string = "1h", transform?: string, stepSeconds?: number) => {
    const params = new URLSearchParams({ metric, range: window });
    if (transform) params.set("transform", transform);
    if (stepSeconds) params.set("step", String(stepSeconds));
    return get<ServiceMetricSeriesResponse>(
      `/services/${encodeURIComponent(name)}/metric-series?${params.toString()}`
    );
  },

  // Global logs + metrics — across all services, the dedicated Logs and
  // Metrics pages (not scoped to one service).
  searchLogs: (
    window: string = "1h",
    opts: { q?: string; minSeverity?: number; levels?: string[]; service?: string; integration?: string; traceId?: string; limit?: number; cursor?: LogCursor; attrs?: LogAttrFilter[] } = {}
  ) => {
    const params = new URLSearchParams({ range: window });
    if (opts.q) params.set("q", opts.q);
    if (opts.minSeverity) params.set("min_severity", String(opts.minSeverity));
    (opts.levels ?? []).forEach((l) => params.append("level", l));
    if (opts.service) params.set("service", opts.service);
    if (opts.integration) params.set("integration", opts.integration);
    if (opts.traceId) params.set("trace_id", opts.traceId);
    if (opts.limit) params.set("limit", String(opts.limit));
    if (opts.cursor) {
      params.set("before_ts", opts.cursor.ts);
      params.set("before_ord", opts.cursor.ord);
    }
    (opts.attrs ?? []).forEach((a) => params.append("attr", JSON.stringify(a)));
    return get<LogsResponse>(`/logs?${params.toString()}`);
  },

  // Fetch a single log by its LogId — backs the drawer deep link, which
  // re-opens the exact log regardless of the current window / filters.
  getLog: (id: string) => get<LogEntry>(`/logs/${encodeURIComponent(id)}`),

  logServices: (window: string = "1h") =>
    get<LogServicesResponse>(`/log-services?range=${encodeURIComponent(window)}`),

  // `integration` scopes the picker to that integration's slice, which is
  // also what a reader granted only the integration may read.
  logFields: (window: string = "1h", integration?: string) =>
    get<LogFieldsResponse>(
      `/log-fields?range=${encodeURIComponent(window)}${integration ? `&integration=${encodeURIComponent(integration)}` : ""}`,
    ),

  logAttrValues: (key: string, window: string = "1h", limit = 50, integration?: string) =>
    get<LogAttrValuesResponse>(
      `/log-attributes/${encodeURIComponent(key)}/values?range=${encodeURIComponent(window)}&limit=${limit}${
        integration ? `&integration=${encodeURIComponent(integration)}` : ""
      }`,
    ),

  logVolume: (
    window: string = "1h",
    opts: { q?: string; minSeverity?: number; levels?: string[]; service?: string; integration?: string; attrs?: LogAttrFilter[]; buckets?: number } = {},
  ) => {
    const params = new URLSearchParams({ range: window });
    if (opts.q) params.set("q", opts.q);
    if (opts.minSeverity) params.set("min_severity", String(opts.minSeverity));
    (opts.levels ?? []).forEach((l) => params.append("level", l));
    if (opts.service) params.set("service", opts.service);
    if (opts.integration) params.set("integration", opts.integration);
    if (opts.buckets) params.set("buckets", String(opts.buckets));
    (opts.attrs ?? []).forEach((a) => params.append("attr", JSON.stringify(a)));
    return get<LogVolumeResponse>(`/logs/volume?${params.toString()}`);
  },

  listMetricCatalog: (window: string = "1h") =>
    get<MetricCatalogResponse>(`/metric-names?range=${encodeURIComponent(window)}`),

  // Metric explorer: rich catalog (sparkline table) + attribute picker,
  // mirroring the Logs filter endpoints.
  metricCatalog: (
    window: string = "1h",
    opts: { q?: string; type?: string; attrs?: LogAttrFilter[]; service?: string; integration?: string; limit?: number } = {},
  ) => {
    const params = new URLSearchParams({ range: window });
    if (opts.q) params.set("q", opts.q);
    if (opts.type && opts.type !== "all") params.set("type", opts.type);
    if (opts.service) params.set("service", opts.service);
    if (opts.integration) params.set("integration", opts.integration);
    if (opts.limit) params.set("limit", String(opts.limit));
    (opts.attrs ?? []).forEach((a) => params.append("attr", JSON.stringify(a)));
    return get<MetricCatalogRichResponse>(`/metric-catalog?${params.toString()}`);
  },

  metricGroups: (
    window: string = "1h",
    by: string,
    opts: { key?: string; q?: string; type?: string; attrs?: LogAttrFilter[] } = {},
  ) => {
    const params = new URLSearchParams({ range: window, by });
    if (opts.key) params.set("key", opts.key);
    if (opts.q) params.set("q", opts.q);
    if (opts.type && opts.type !== "all") params.set("type", opts.type);
    (opts.attrs ?? []).forEach((a) => params.append("attr", JSON.stringify(a)));
    return get<MetricGroupsResponse>(`/metric-groups?${params.toString()}`);
  },

  logGroups: (
    window: string = "1h",
    by: string,
    opts: { key?: string; q?: string; minSeverity?: number; levels?: string[]; service?: string; integration?: string; attrs?: LogAttrFilter[] } = {},
  ) => {
    const params = new URLSearchParams({ range: window, by });
    if (opts.key) params.set("key", opts.key);
    if (opts.q) params.set("q", opts.q);
    if (opts.minSeverity) params.set("min_severity", String(opts.minSeverity));
    (opts.levels ?? []).forEach((l) => params.append("level", l));
    if (opts.service) params.set("service", opts.service);
    if (opts.integration) params.set("integration", opts.integration);
    (opts.attrs ?? []).forEach((a) => params.append("attr", JSON.stringify(a)));
    return get<LogGroupsResponse>(`/logs/groups?${params.toString()}`);
  },

  // Usage report: unused-by-alerts share per signal + storage estimates.
  usageReport: (window: string = "24h") =>
    get<UsageReportResponse>(`/reports/usage?range=${encodeURIComponent(window)}`),

  usageVolume: (window: string = "1h", windowed = false) =>
    get<UsageVolumeResponse>(
      `/usage/volume?range=${encodeURIComponent(window)}${windowed ? "&windowed=1" : ""}`,
    ),

  metricFields: (window: string = "1h", metric?: string, integration?: string) =>
    get<LogFieldsResponse>(
      `/metric-fields?range=${encodeURIComponent(window)}${metric ? `&metric=${encodeURIComponent(metric)}` : ""}${
        integration ? `&integration=${encodeURIComponent(integration)}` : ""
      }`,
    ),

  metricAttributeValues: (key: string, window: string = "1h", limit = 50, metric?: string, q?: string, integration?: string) =>
    get<LogAttrValuesResponse>(
      `/metric-attributes/${encodeURIComponent(key)}/values?range=${encodeURIComponent(window)}&limit=${limit}${
        metric ? `&metric=${encodeURIComponent(metric)}` : ""
      }${q ? `&q=${encodeURIComponent(q)}` : ""}${integration ? `&integration=${encodeURIComponent(integration)}` : ""}`,
    ),

  // Alerting: metric rules, would-fire preview, channels, instances ----
  listAlertRules: (opts: { service?: string; integration?: string; system?: string } = {}) => {
    const p = new URLSearchParams();
    if (opts.service) p.set("service", opts.service);
    if (opts.integration) p.set("integration", opts.integration);
    if (opts.system) p.set("system", opts.system);
    const qs = p.toString();
    return get<{ rules: AlertRule[]; states?: Record<string, RuleState>; delivery?: Record<string, RuleDelivery> }>(
      `/alert-rules${qs ? `?${qs}` : ""}`,
    );
  },
  createAlertRule: (body: AlertRuleInput) => post<AlertRule>(`/alert-rules`, body),
  updateAlertRule: (id: string, body: AlertRuleInput) =>
    put<AlertRule>(`/alert-rules/${encodeURIComponent(id)}`, body),
  deleteAlertRule: (id: string) => del(`/alert-rules/${encodeURIComponent(id)}`),
  // The scope must match how the saved rule will evaluate: a preview
  // that quietly widened to every visible service would show a number
  // the rule never produces.
  previewAlertRule: (
    spec: MetricRuleSpec,
    serviceName?: string,
    integrationId?: string,
    systemId?: string,
  ) =>
    post<AlertPreview>(`/alert-rules/preview`, {
      spec,
      service_name: serviceName,
      integration_id: integrationId,
      system_id: systemId,
    }),
  // Render a notification (email HTML / webhook JSON) against a sample firing
  // context for the given content config — preview, no send.
  // Notification message templates (org→team ladder, issue #5).
  getOrgNotificationTemplates: () => get<NotificationTemplateSet>(`/settings/notification-templates`),
  putOrgNotificationTemplates: (body: Partial<NotificationTemplateSet>) =>
    put<NotificationTemplateSet>(`/settings/notification-templates`, body),
  getGroupNotificationTemplate: (groupId: string) =>
    get<{ template: NotificationTemplateSet; org_default: NotificationTemplateSet; can_edit: boolean }>(
      `/settings/groups/${encodeURIComponent(groupId)}/notification-template`,
    ),
  putGroupNotificationTemplate: (groupId: string, body: Partial<NotificationTemplateSet>) =>
    put<NotificationTemplateSet>(`/settings/groups/${encodeURIComponent(groupId)}/notification-template`, body),
  // scope "webhook" adds the variables that only make sense in a webhook
  // body (email.*, the rendered mail). Omitted, the response is what the
  // email and Slack editors have always received.
  templateContextSchema: (scope?: string) =>
    get<{ variables: TemplateVariable[]; defaults?: Record<string, string> }>(
      `/alerting/template-context-schema${scope ? `?scope=${encodeURIComponent(scope)}` : ""}`,
    ),

  previewAlertTemplate: (kind: string, content: NotificationContent, bodyTemplate?: string) =>
    post<{ subject: string; body: string }>(`/alert-templates/preview`, {
      kind,
      content,
      // Webhook only: the structural body template. The server renders it
      // through the delivery path, so the preview is the payload.
      ...(bodyTemplate !== undefined ? { body_template: bodyTemplate } : {}),
    }),
  listAlertInstances: (limit = 100) => get<{ instances: AlertInstance[] }>(`/alert-instances?limit=${limit}`),

  // Config export & import (docs/config-transfer-design.md). Export
  // returns the whole bundle (the UI turns it into a download); import
  // returns the change report — with dryRun the server rolls the
  // transaction back after producing it, so nothing changes.
  exportConfigBundle: () => get<Record<string, unknown>>(`/settings/config-export`),
  importConfigBundle: (
    bundle: unknown,
    opts: { mode: "strict" | "replace"; dryRun: boolean; matchMembersByEmail?: boolean },
  ) =>
    post<ConfigImportReport>(
      `/settings/config-import?mode=${opts.mode}&dry_run=${opts.dryRun}&match_members_by_email=${opts.matchMembersByEmail ? "true" : "false"}`,
      bundle,
    ),

  // Announcements — persistent banners. The unprefixed pair is any authed
  // user (read + dismiss); /settings/* is org-admin; /operator/* manages
  // the cell-wide rows.
  listMyAnnouncements: () => get<{ announcements: Announcement[] }>(`/announcements`),
  dismissAnnouncement: (id: string) => post<void>(`/announcements/${encodeURIComponent(id)}/dismiss`, {}),
  listCellAnnouncements: () => get<{ announcements: Announcement[] }>(`/operator/announcements`),
  createCellAnnouncement: (body: AnnouncementInput) => post<Announcement>(`/operator/announcements`, body),
  deleteCellAnnouncement: (id: string) => del(`/operator/announcements/${encodeURIComponent(id)}`),

  // Maintenance windows — bounded alert-delivery suppression. DELETE ends
  // an active window now (or cancels a scheduled one).
  listMaintenanceWindows: () => get<{ windows: MaintenanceWindow[] }>(`/maintenance-windows`),
  createMaintenanceWindow: (body: MaintenanceWindowInput) =>
    post<MaintenanceWindow>(`/maintenance-windows`, body),
  updateMaintenanceWindow: (id: string, body: MaintenanceWindowInput) =>
    patch<MaintenanceWindow>(`/maintenance-windows/${encodeURIComponent(id)}`, body),
  endMaintenanceWindow: (id: string) => del(`/maintenance-windows/${encodeURIComponent(id)}`),
  // Recurring maintenance windows (issue #9). DELETE ends the series: an
  // occurrence in progress ends now, the next one is removed.
  listMaintenanceSchedules: () => get<{ schedules: MaintenanceSchedule[] }>(`/maintenance-schedules`),
  createMaintenanceSchedule: (body: MaintenanceScheduleInput) =>
    post<MaintenanceSchedule>(`/maintenance-schedules`, body),
  updateMaintenanceSchedule: (id: string, body: MaintenanceScheduleInput) =>
    patch<MaintenanceSchedule>(`/maintenance-schedules/${encodeURIComponent(id)}`, body),
  deleteMaintenanceSchedule: (id: string) => del(`/maintenance-schedules/${encodeURIComponent(id)}`),

  // Delivery history — what notifications have been sent, to which
  // channel, and whether they succeeded. Server-side filtered by the time
  // range plus optional service / integration / system / health-check name.
  // Queue a given-up delivery again, now. The window moves with it, so
  // a notification whose six hours ran out yesterday gets a fresh one.
  retryAlertDelivery: (id: string) =>
    post<{ status: string }>(`/alert-deliveries/${encodeURIComponent(id)}/retry`, {}),

  listAlertDeliveries: (
    opts: { range?: string; service?: string; integration?: string; system?: string; name?: string; limit?: number } = {},
  ) => {
    const p = new URLSearchParams();
    if (opts.range) p.set("range", opts.range);
    if (opts.service) p.set("service", opts.service);
    if (opts.integration) p.set("integration", opts.integration);
    if (opts.system) p.set("system", opts.system);
    if (opts.name) p.set("name", opts.name);
    p.set("limit", String(opts.limit ?? 500));
    return get<{ deliveries: AlertDelivery[] }>(`/alert-deliveries?${p.toString()}`);
  },
  // Acknowledge ("being worked on") / resolve ("closed") a firing alert.
  acknowledgeAlertInstance: (id: string) =>
    postEmpty(`/alert-instances/${encodeURIComponent(id)}/acknowledge`),
  resolveAlertInstance: (id: string) =>
    postEmpty(`/alert-instances/${encodeURIComponent(id)}/resolve`),
  // Per-org OTLP ingest keys. createIngestKey returns the full secret
  // once (IngestKeyCreated.key) — surface it immediately, then it's gone.
  listIngestKeys: () => get<{ keys: IngestKey[] }>(`/ingest-keys`),
  createIngestKey: (name: string) => post<IngestKeyCreated>(`/ingest-keys`, { name }),
  revokeIngestKey: (id: string) => del(`/ingest-keys/${encodeURIComponent(id)}`),

  // Collector management over OpAMP (Beta). Configurations come back
  // masked; there is no unmasked read.
  listCollectors: () => get<CollectorsResponse>(`/collectors`),
  getCollector: (id: string) => get<CollectorDetailResponse>(`/collectors/${encodeURIComponent(id)}`),
  getCollectorConfig: (id: string, version = "latest") =>
    get<CollectorConfigResponse>(`/collectors/${encodeURIComponent(id)}/configs/${encodeURIComponent(version)}`),
  deleteCollector: (id: string) => del(`/collectors/${encodeURIComponent(id)}`),
  validateCollectorConfig: (id: string, config: string, effective = false) =>
    // kept_by_local: settings the change removes that the collector's
    // local files set, so they stay in effect.
    // plain_secrets: where the text writes a secret in plain text instead
    // of an ${env:...} reference.
    post<{ checked: boolean; validation?: CollectorValidation; kept_by_local?: string[]; plain_secrets?: string[] }>(
      `/collectors/${encodeURIComponent(id)}/validate`,
      effective ? { config, effective } : { config },
    ),
  listCollectorDeployments: (id: string) =>
    get<{ deployments: CollectorDeployment[] }>(`/collectors/${encodeURIComponent(id)}/deployments`),
  sendCollectorConfig: (
    id: string,
    body: {
      config: string;
      message: string;
      force?: boolean;
      suggestion_id?: string;
      suggestion_hash?: boolean;
      duration_minutes?: number;
      stamp?: boolean;
    },
  ) =>
    post<CollectorSendResult>(`/collectors/${encodeURIComponent(id)}/deployments`, body),
  collectorDeploymentDiff: (id: string, dep: string) =>
    get<CollectorDeploymentDiff>(`/collectors/${encodeURIComponent(id)}/deployments/${encodeURIComponent(dep)}/diff`),
  collectorDeploymentEffect: (id: string, dep: string) =>
    get<CollectorDeploymentEffect>(
      `/collectors/${encodeURIComponent(id)}/deployments/${encodeURIComponent(dep)}/effect`,
    ),
  // Takes the collector's configuration as it is now as the baseline its
  // drift is measured from. Sends nothing to the collector.
  // The change that adds the collector stamp, against its configuration
  // as written (Enterprise).
  // What a stamped collector carried in the last 24 hours (Enterprise).
  collectorVolume: (id: string) =>
    get<{ volume: { spans: number; metric_points: number; log_records: number }; window_hours: number }>(
      `/collectors/${encodeURIComponent(id)}/volume`,
    ),
  previewCollectorStamp: (id: string) =>
    get<AdvisorCollectorChange>(`/collectors/${encodeURIComponent(id)}/stamp`),
  setCollectorOwner: (id: string, owner: "sluicio" | "pipeline") =>
    put<{ config_owner: string }>(`/collectors/${encodeURIComponent(id)}/owner`, { owner }),
  acceptCollectorDrift: (id: string) =>
    post<{ drift: CollectorDrift | null }>(`/collectors/${encodeURIComponent(id)}/drift/accept`, {}),
  endCollectorDeployment: (id: string, dep: string) =>
    post<{ base: CollectorDeployment; delivered: boolean }>(
      `/collectors/${encodeURIComponent(id)}/deployments/${encodeURIComponent(dep)}/end`,
      {},
    ),
  restoreCollectorDeployment: (id: string, dep: string) =>
    post<CollectorSendResult>(`/collectors/${encodeURIComponent(id)}/deployments/${encodeURIComponent(dep)}/rollback`, {}),
  getCollectorTeamSettings: (teamId: string) =>
    get<{ require_approval: boolean; entitled: boolean }>(`/settings/groups/${encodeURIComponent(teamId)}/collector-settings`),
  putCollectorTeamSettings: (teamId: string, requireApproval: boolean) =>
    put<{ require_approval: boolean }>(`/settings/groups/${encodeURIComponent(teamId)}/collector-settings`, { require_approval: requireApproval }),
  listCollectorTeams: () => get<{ teams: CollectorTeam[] }>(`/collector-teams`),
  listCollectorTokens: (teamId: string) =>
    get<{ tokens: CollectorToken[] }>(`/settings/groups/${encodeURIComponent(teamId)}/collector-tokens`),
  createCollectorToken: (teamId: string, name: string) =>
    post<CollectorTokenCreated>(`/settings/groups/${encodeURIComponent(teamId)}/collector-tokens`, { name }),
  regenerateCollectorToken: (teamId: string, tokenId: string) =>
    post<CollectorTokenCreated>(
      `/settings/groups/${encodeURIComponent(teamId)}/collector-tokens/${encodeURIComponent(tokenId)}/regenerate`,
      {},
    ),
  revokeCollectorToken: (teamId: string, tokenId: string) =>
    del(`/settings/groups/${encodeURIComponent(teamId)}/collector-tokens/${encodeURIComponent(tokenId)}`),

  listChannels: () => get<{ channels: NotificationChannel[] }>(`/notification-channels`),

  // Outbound event subscriptions (issue #4).
  listEventTypes: () => get<{ event_types: EventTypeEntry[] }>(`/event-types`),
  listEventSubscriptions: () => get<{ subscriptions: EventSubscription[] }>(`/event-subscriptions`),
  createEventSubscription: (body: { name: string; group_id?: string; enabled?: boolean; event_filters: string[]; channel_id: string }) =>
    post<EventSubscription>(`/event-subscriptions`, body),
  updateEventSubscription: (id: string, body: { name: string; enabled?: boolean; event_filters: string[]; channel_id: string }) =>
    put<EventSubscription>(`/event-subscriptions/${encodeURIComponent(id)}`, body),
  deleteEventSubscription: (id: string) => del(`/event-subscriptions/${encodeURIComponent(id)}`),

  // Proposals — the agent write path (issue #8, WS2). Approving applies
  // the change through the normal engine; `force` overrides the drift
  // guard when the target moved since the proposal was filed.
  listProposals: (state?: string) =>
    get<{ proposals: Proposal[]; pending_count: number }>(
      `/proposals${state ? `?state=${encodeURIComponent(state)}` : ""}`,
    ),
  getProposal: (id: string) => get<ProposalDetail>(`/proposals/${encodeURIComponent(id)}`),
  approveProposal: (id: string, body?: { note?: string; force?: boolean }) =>
    post<Proposal>(`/proposals/${encodeURIComponent(id)}/approve`, body ?? {}),
  rejectProposal: (id: string, body?: { note?: string }) =>
    post<Proposal>(`/proposals/${encodeURIComponent(id)}/reject`, body ?? {}),
  dryRunCompletionRule: (integrationID: string, body: { rule?: TraceCompletionRuleInput; rule_id?: string; hours?: number }) =>
    post<CompletionDryRun>(`/integrations/${encodeURIComponent(integrationID)}/completion-rules/dry-run`, body),
  approveProposalBatch: (batchID: string, body?: { note?: string; force?: boolean }) =>
    post<{ batch_id: string; applied: string[] }>(`/proposals/batches/${encodeURIComponent(batchID)}/approve`, body ?? {}),
  rejectProposalBatch: (batchID: string, body?: { note?: string }) =>
    post<{ batch_id: string; rejected: string[] }>(`/proposals/batches/${encodeURIComponent(batchID)}/reject`, body ?? {}),
  listEventDeliveries: (id: string) =>
    get<{ deliveries: EventDelivery[] }>(`/event-subscriptions/${encodeURIComponent(id)}/deliveries`),

  // Notification profiles: per-team (or org-wide) bundles of behaviour +
  // channels. An alert/error resolves to one profile, most-specific-first:
  // the integration's assigned profile → the owning team's default → the
  // org-wide default.
  listNotificationProfiles: () =>
    get<{ profiles: NotificationProfile[] }>(`/notification-profiles`),
  createNotificationProfile: (body: NotificationProfileInput) =>
    post<NotificationProfile>(`/notification-profiles`, body),
  updateNotificationProfile: (id: string, body: NotificationProfileInput) =>
    put<NotificationProfile>(`/notification-profiles/${encodeURIComponent(id)}`, body),
  deleteNotificationProfile: (id: string) =>
    del(`/notification-profiles/${encodeURIComponent(id)}`),
  setNotificationProfileChannels: (id: string, channelIDs: string[]) =>
    put<void>(`/notification-profiles/${encodeURIComponent(id)}/channels`, {
      channel_ids: channelIDs,
    }),
  getIntegrationProfile: (integrationID: string) =>
    get<{ profile_id: string | null }>(
      `/integrations/${encodeURIComponent(integrationID)}/notification-profile`,
    ),
  assignIntegrationProfile: (integrationID: string, profileID: string | null) =>
    put<void>(
      `/integrations/${encodeURIComponent(integrationID)}/notification-profile`,
      { profile_id: profileID ?? "" },
    ),
  createChannel: (body: ChannelInput) => post<NotificationChannel>(`/notification-channels`, body),
  updateChannel: (id: string, body: ChannelInput) =>
    put<NotificationChannel>(`/notification-channels/${encodeURIComponent(id)}`, body),
  deleteChannel: (id: string) => del(`/notification-channels/${encodeURIComponent(id)}`),

  metricSeriesByService: (metric: string, window: string = "1h", services?: string[], transform?: string, stepSeconds?: number) => {
    const params = new URLSearchParams({ metric, range: window });
    (services ?? []).forEach((s) => params.append("service", s));
    if (transform) params.set("transform", transform);
    if (stepSeconds) params.set("step", String(stepSeconds));
    return get<MetricSeriesByServiceResponse>(`/metric-series?${params.toString()}`);
  },

  // Messages: structured search + saved views ---------------------------
  //
  // The Messages page uses these endpoints in place of /search. The
  // body of /messages/search mirrors the FilterEditor's filter list
  // 1:1, and /message-views persists saved searches in Postgres.
  searchMessages: (req: MessageSearchRequest) =>
    post<SearchResponse>(`/messages/search`, req),

  messageFields: (window: string = "24h") =>
    get<MessageFieldsResponse>(
      `/messages/fields?range=${encodeURIComponent(window)}`
    ),

  listMessageViews: () => get<MessageViewsResponse>(`/message-views`),

  createMessageView: (req: CreateMessageViewRequest) =>
    post<MessageView>(`/message-views`, req),

  updateMessageView: (id: string, req: UpdateMessageViewRequest) =>
    put<MessageView>(`/message-views/${encodeURIComponent(id)}`, req),

  deleteMessageView: (id: string) =>
    del(`/message-views/${encodeURIComponent(id)}`),

  // Tags ----------------------------------------------------------------
  //
  // Org-scoped vocabulary. Tag attach/detach is idempotent on the
  // server (ON CONFLICT DO NOTHING) so the UI can fire requests
  // freely without tracking local state.
  listTags: () => get<{ tags: Tag[] }>(`/tags`),

  // Same endpoint, richer payload — used by the management page so
  // every row can show how many integrations / services it touches
  // without N+1.
  listTagsWithUsage: () =>
    get<{ tags: TagWithUsage[] }>(`/tags?include=usage`),

  createTag: (req: CreateTagRequest) => post<Tag>(`/tags`, req),

  updateTag: (id: string, req: UpdateTagRequest) =>
    patch<Tag>(`/tags/${encodeURIComponent(id)}`, req),

  deleteTag: (id: string) => del(`/tags/${encodeURIComponent(id)}`),

  listIntegrationTags: (id: string) =>
    get<{ tags: Tag[] }>(`/integrations/${encodeURIComponent(id)}/tags`),

  attachIntegrationTag: (id: string, tagId: string) =>
    postEmpty(
      `/integrations/${encodeURIComponent(id)}/tags/${encodeURIComponent(tagId)}`,
    ),

  detachIntegrationTag: (id: string, tagId: string) =>
    del(
      `/integrations/${encodeURIComponent(id)}/tags/${encodeURIComponent(tagId)}`,
    ),

  listServiceTags: (name: string) =>
    get<{ tags: Tag[] }>(`/services/${encodeURIComponent(name)}/tags`),

  attachServiceTag: (name: string, tagId: string) =>
    postEmpty(
      `/services/${encodeURIComponent(name)}/tags/${encodeURIComponent(tagId)}`,
    ),

  detachServiceTag: (name: string, tagId: string) =>
    del(
      `/services/${encodeURIComponent(name)}/tags/${encodeURIComponent(tagId)}`,
    ),

  // Dashboards ----------------------------------------------------------
  //
  // Per-user, named layouts for the Home page. The list call returns
  // every dashboard visible to the active org with items inlined, so a
  // single request gives the picker its menu *and* the currently-active
  // dashboard's contents.
  listDashboards: () => get<DashboardsResponse>(`/dashboards`),

  getDashboard: (id: string) =>
    get<Dashboard>(`/dashboards/${encodeURIComponent(id)}`),

  createDashboard: (req: CreateDashboardRequest) =>
    post<Dashboard>(`/dashboards`, req),

  updateDashboard: (id: string, req: UpdateDashboardRequest) =>
    put<Dashboard>(`/dashboards/${encodeURIComponent(id)}`, req),

  deleteDashboard: (id: string) =>
    del(`/dashboards/${encodeURIComponent(id)}`),

  // ── Auth ──────────────────────────────────────────────────────────
  // login mints a session cookie on success; the browser holds it
  // HTTP-only. The response carries the user + memberships so the
  // SPA can render its first frame post-login without a /me round-trip.
  login: (body: { email: string; password: string }) =>
    post<AuthLoginResponse>(`/auth/login`, body),
  logout: () => post<void>(`/auth/logout`, {}),

  // Self-service password reset (both public). forgotPassword always
  // resolves 200 regardless of whether the email exists.
  forgotPassword: (email: string) =>
    post<{ status: string }>(`/auth/forgot-password`, { email }),
  resetPassword: (token: string, newPassword: string) =>
    post<{ status: string }>(`/auth/reset-password`, { token, new_password: newPassword }),

  // MFA (TOTP). Account endpoints manage the current user's own 2FA;
  // mfaVerify is the public login second step.
  mfaStatus: () => get<MFAStatusResponse>(`/account/mfa`),
  mfaSetup: () => post<MFASetupResponse>(`/account/mfa/setup`, {}),
  mfaEnable: (code: string) => post<MFAEnableResponse>(`/account/mfa/enable`, { code }),
  mfaDisable: (code: string) => post<{ enabled: boolean }>(`/account/mfa/disable`, { code }),
  mfaVerify: (mfaToken: string, code: string) =>
    post<AuthLoginResponse>(`/auth/mfa-verify`, { mfa_token: mfaToken, code }),

  // Global SMTP settings (admin). Password is write-only — getSMTP never
  // returns it, only password_set. updateSMTP omits password to keep it.
  getSMTP: () => get<SMTPSettingsResponse>(`/cell-settings/smtp`),
  updateSMTP: (body: SMTPSettingsRequest) =>
    patch<SMTPSettingsResponse>(`/cell-settings/smtp`, body),
  testSMTP: (to?: string) =>
    post<{ sent: boolean; to: string }>(`/cell-settings/smtp/test`, to ? { to } : {}),

  // Org security policy (admin). Toggling MFA enforcement needs the
  // Enterprise mfa_policy entitlement (server returns 402 otherwise).
  getSecuritySettings: () => get<SecuritySettingsResponse>(`/cell-settings/security`),
  updateSecuritySettings: (mfaRequired: boolean) =>
    patch<SecuritySettingsResponse>(`/cell-settings/security`, { mfa_required: mfaRequired }),
  // meAccess mirrors scoped-manage capabilities for UI affordances.
  meAccess: () => get<MeAccess>(`/me/access`),

  // me is the bootstrap call on app open. 401 → "show login page";
  // 200 → render the app with this principal + memberships.
  me: () => get<MeResponse>(`/me`),

  // installState is public — the Login page calls it before anyone
  // has a session, to decide whether to show the "ships with a
  // default admin" hint. fresh=true on a first-boot install.
  // prefill is only present on demo cells (SLUICIO_LOGIN_PREFILL_*):
  // the login form seeds its fields from it.
  //
  // managed=true means an instance run by a platform on behalf of someone
  // else. There the first-run screen needs a claim token, and there is no
  // default admin password to hint at.
  installState: () =>
    get<{ fresh: boolean; managed?: boolean; can_send_mail?: boolean; prefill?: { email: string; password: string } }>(
      `/auth/install-state`,
    ),

  // bootstrapAdmin personalizes the seeded admin on a pristine install —
  // the first-run "create your admin account" screen. Public endpoint;
  // 409 once anyone has ever logged in.
  //
  // token claims a managed instance and comes from the setup link. It
  // travels in the BODY: a token in the query string would reach access
  // logs and Referer headers on its way, which is the whole reason the
  // link carries it in the fragment.
  bootstrapAdmin: (body: { name: string; email: string; password: string; token?: string }) =>
    post<void>(`/auth/bootstrap-admin`, body),

  // Self-service profile + password. updateMe returns the fresh
  // users row; the caller re-renders state. changePassword returns
  // 204 (or 401 if the current password is wrong).
  updateMe: (body: { name?: string; email?: string }) =>
    patch<AuthUser>(`/me`, body),
  changePassword: (body: { current_password: string; new_password: string }) =>
    post<void>(`/me/password`, body),

  // Organization profile. Any member can read; admins can edit /
  // delete. The active org id comes from useCurrentUser().
  getOrg: (id: string) => get<AuthOrg>(`/orgs/${encodeURIComponent(id)}`),
  updateOrg: (id: string, body: { name?: string; slug?: string }) =>
    patch<AuthOrg>(`/orgs/${encodeURIComponent(id)}`, body),

  // Cell-wide settings. Read is open to any signed-in user; PATCH is
  // Enterprise license status — drives feature gating + upsell in the UI.
  license: () => get<LicenseStatus>(`/license`),

  // Enterprise audit log (admin + audit_log entitlement gated server-side).
  // All filters optional: actor is a name/email substring, action a prefix
  // ("member." matches member.added …), from/to are RFC3339 bounds.
  listAuditLog: (
    opts: {
      limit?: number;
      before?: number;
      actor?: string;
      actorId?: string;
      action?: string;
      from?: string;
      to?: string;
    } = {},
  ) => {
    const p = new URLSearchParams({ limit: String(opts.limit ?? 100) });
    if (opts.before) p.set("before", String(opts.before));
    if (opts.actor) p.set("actor", opts.actor);
    if (opts.actorId) p.set("actor_id", opts.actorId);
    if (opts.action) p.set("action", opts.action);
    if (opts.from) p.set("from", opts.from);
    if (opts.to) p.set("to", opts.to);
    return get<AuditLogResponse>(`/audit-log?${p.toString()}`);
  },
  // Walk the org's tamper-evidence hash chain and report integrity.
  verifyAuditChain: () => get<AuditVerifyResult>(`/audit-log/verify`),

  // admin-only (server enforces). Retention is the only knob today.
  getRetention: () => get<RetentionResponse>(`/cell-settings/retention`),
  updateRetention: (body: RetentionRequest) =>
    patch<RetentionResponse>(`/cell-settings/retention`, body),
  // System settings (environment label). Read open; PATCH admin-only.
  getSystemSettings: () => get<SystemSettings>(`/cell-settings/system`),
  updateSystemSettings: (body: SystemSettingsRequest) =>
    patch<SystemSettings>(`/cell-settings/system`, body),

  // Trace completion rules per integration. Mutations are admin-only;
  // reads (rules + counts) are open to any signed-in member.
  listTraceCompletionRules: (integrationID: string) =>
    get<{ rules: TraceCompletionRule[] }>(
      `/integrations/${encodeURIComponent(integrationID)}/completion-rules`,
    ),
  // Distinct span names across the integration's traces, and its
  // services: suggestions for the start/stage span pickers in the rule
  // editor. service narrows the names to what that one member emits.
  // Where each listed message stands against the integration's
  // trace-completion rules: the completion column, fetched after the list.
  // Payload links: the organization's link attributes, and the links of
  // a page of messages, fetched after the list has rendered. With an
  // integration, only its members' spans count.
  getPayloadLinkAttributes: () => get<{ attributes: PayloadLinkAttribute[] }>(`/settings/payload-links`),
  putPayloadLinkAttributes: (attributes: PayloadLinkAttribute[]) =>
    put<{ attributes: PayloadLinkAttribute[] }>(`/settings/payload-links`, { attributes }),
  payloadLinks: (traceIDs: string[], from: string, integrationID?: string) =>
    post<{ links: Record<string, Record<string, PayloadLinks>> }>(`/payload-links`, {
      trace_ids: traceIDs,
      from,
      ...(integrationID ? { integration: integrationID } : {}),
    }),
  completionStatus: (integrationID: string, traceIDs: string[], from: string) =>
    post<{ statuses: Record<string, TraceCompletionStatus[]> }>(
      `/integrations/${encodeURIComponent(integrationID)}/completion-status`,
      { trace_ids: traceIDs, from },
    ),
  integrationSpanNames: (integrationID: string, range = "7d", service = "") =>
    get<{ span_names: string[]; services?: string[] }>(
      `/integrations/${encodeURIComponent(integrationID)}/span-names?range=${encodeURIComponent(range)}` +
        (service ? `&service=${encodeURIComponent(service)}` : ""),
    ),
  // Distinct payload attribute keys seen within this integration's traffic —
  // powers the payload-field typeahead on the integration Messages tab so the
  // user only sees attributes that actually appear in this integration.
  integrationAttributeKeys: (integrationID: string, range = "24h") =>
    get<{ attribute_keys: MessageAttributeKey[] }>(
      `/integrations/${encodeURIComponent(integrationID)}/attribute-keys?range=${encodeURIComponent(range)}`,
    ),
  // Top-N values for one attribute key within this integration's traffic —
  // powers the value typeahead on the integration Messages tab.
  integrationAttributeValues: (integrationID: string, key: string, range = "24h") =>
    get<{ key: string; values: LogAttrValue[] }>(
      `/integrations/${encodeURIComponent(integrationID)}/attribute-values?key=${encodeURIComponent(key)}&range=${encodeURIComponent(range)}`,
    ),
  createTraceCompletionRule: (integrationID: string, body: TraceCompletionRuleInput) =>
    post<TraceCompletionRule>(
      `/integrations/${encodeURIComponent(integrationID)}/completion-rules`,
      body,
    ),
  updateTraceCompletionRule: (integrationID: string, ruleID: string, body: TraceCompletionRuleInput) =>
    patch<TraceCompletionRule>(
      `/integrations/${encodeURIComponent(integrationID)}/completion-rules/${encodeURIComponent(ruleID)}`,
      body,
    ),
  deleteTraceCompletionRule: (integrationID: string, ruleID: string) =>
    del(
      `/integrations/${encodeURIComponent(integrationID)}/completion-rules/${encodeURIComponent(ruleID)}`,
    ),
  getCompletionCounts: (integrationID: string) =>
    get<TraceCompletionCounts>(
      `/integrations/${encodeURIComponent(integrationID)}/completion-counts`,
    ),
  listCompletionFirings: (integrationID: string, window: string = "1h") =>
    get<{ firings: TraceCompletionFiring[] }>(
      `/integrations/${encodeURIComponent(integrationID)}/completion-firings?range=${encodeURIComponent(window)}`,
    ),
  // The delayed traces still open, however long ago they fired.
  listOpenCompletionFirings: (integrationID: string) =>
    get<{ firings: TraceCompletionFiring[] }>(
      `/integrations/${encodeURIComponent(integrationID)}/completion-firings?open=1`,
    ),
  // Per-trace lookup — drives the trace-level StatusPip (warn/err)
  // on the TraceDetail header. Returns ALL firings (any state)
  // matching this trace_id across rules in the org.
  listCompletionFiringsForTrace: (traceID: string) =>
    get<{ firings: TraceCompletionFiring[] }>(
      `/traces/${encodeURIComponent(traceID)}/completion-firings`,
    ),

  // Send a sample notification to a channel to verify it works. Resolves
  // on 204; rejects with the delivery error (e.g. SMTP failure) otherwise.
  testChannel: (id: string) =>
    postEmpty(`/notification-channels/${encodeURIComponent(id)}/test`),

  // Mark a delayed trace's firing as operator-handled. It stays open
  // (never re-fires) but stops counting as delayed and renders benign.
  markCompletionFiringHandled: (integrationID: string, instanceID: string) =>
    postEmpty(
      `/integrations/${encodeURIComponent(integrationID)}/completion-firings/${encodeURIComponent(instanceID)}/handle`,
    ),

  // The deployment's limits (storage, integrations + systems), for the
  // banner. Any signed-in member.
  getLimits: () => get<LimitsStatus>(`/limits`),

  // ── Settings → Members (admin) ─────────────────────────────────
  listMembers: () => get<ListMembersResponse>(`/settings/members`),
  addMember: (body: { email: string; name: string; password: string; role: AuthRole }) =>
    post<{ user: unknown; role: AuthRole }>(`/settings/members`, body),
  updateMemberRole: (userId: string, role: AuthRole) =>
    patch<void>(`/settings/members/${encodeURIComponent(userId)}`, { role }),
  adminResetMemberPassword: (userId: string, newPassword: string, requireChange: boolean) =>
    post<void>(`/settings/members/${encodeURIComponent(userId)}/password`, {
      new_password: newPassword,
      require_change: requireChange,
    }),
  removeMember: (userId: string) =>
    del(`/settings/members/${encodeURIComponent(userId)}`),

  // ── Settings → Personal access tokens ───────────────────────────
  listTokens: () => get<ListTokensResponse>(`/settings/tokens`),
  createToken: (name: string, scopeRole = "", expiresInDays = 0) =>
    post<CreateTokenResponse>(`/settings/tokens`, { name, scope_role: scopeRole, expires_in_days: expiresInDays }),
  revokeToken: (id: string) => del(`/settings/tokens/${encodeURIComponent(id)}`),

  // ── Settings → Service accounts (machine identities + their tokens) ──
  listServiceAccounts: () => get<{ service_accounts: ServiceAccount[] }>(`/settings/service-accounts`),
  createServiceAccount: (body: { name: string; description?: string; role: string; scope?: string }) =>
    post<ServiceAccount>(`/settings/service-accounts`, body),
  updateServiceAccount: (id: string, body: { name: string; description?: string; role: string; scope?: string }) =>
    put<ServiceAccount>(`/settings/service-accounts/${encodeURIComponent(id)}`, body),
  deleteServiceAccount: (id: string) => del(`/settings/service-accounts/${encodeURIComponent(id)}`),
  listServiceAccountGroups: (id: string) =>
    get<{ groups: ServiceAccountGroup[] }>(`/settings/service-accounts/${encodeURIComponent(id)}/groups`),
  listServiceAccountTokens: (id: string) =>
    get<ListTokensResponse>(`/settings/service-accounts/${encodeURIComponent(id)}/tokens`),
  createServiceAccountToken: (id: string, name: string, scopeRole = "", expiresInDays = 0) =>
    post<CreateTokenResponse>(`/settings/service-accounts/${encodeURIComponent(id)}/tokens`, { name, scope_role: scopeRole, expires_in_days: expiresInDays }),
  revokeServiceAccountToken: (id: string, tid: string) =>
    del(`/settings/service-accounts/${encodeURIComponent(id)}/tokens/${encodeURIComponent(tid)}`),

  // ── Settings → SSO / OIDC (EE) ────────────────────────────────────
  listSsoProviders: () => get<{ providers: SsoProviderButton[] }>(`/auth/sso/providers`),
  // Email-first routing (pre-auth): where to start SSO for this address,
  // or nothing when its domain signs in with a password.
  discoverSso: (email: string) => post<{ sso_start?: string }>(`/auth/sso/discover`, { email }),
  // Operator-only: the email domains a provider speaks for.
  setAuthProviderDomains: (id: string, domains: string[]) =>
    put<{ domains: string[] }>(`/operator/auth-providers/${encodeURIComponent(id)}/domains`, { domains }),
  listAuthProviders: () => get<{ providers: AuthProvider[] }>(`/settings/auth-providers`),
  createAuthProvider: (body: Partial<AuthProvider> & { client_secret?: string }) =>
    post<AuthProvider>(`/settings/auth-providers`, body),
  updateAuthProvider: (id: string, body: Partial<AuthProvider> & { client_secret?: string }) =>
    put<AuthProvider>(`/settings/auth-providers/${encodeURIComponent(id)}`, body),
  deleteAuthProvider: (id: string) => del(`/settings/auth-providers/${encodeURIComponent(id)}`),
  listClaimMappings: (id: string) =>
    get<{ mappings: ClaimMapping[] }>(`/settings/auth-providers/${encodeURIComponent(id)}/mappings`),
  createClaimMapping: (
    id: string,
    body: { claim_value: string; org_role?: string; group_id?: string | null; group_role?: string },
  ) => post<ClaimMapping>(`/settings/auth-providers/${encodeURIComponent(id)}/mappings`, body),
  deleteClaimMapping: (id: string, mid: string) =>
    del(`/settings/auth-providers/${encodeURIComponent(id)}/mappings/${encodeURIComponent(mid)}`),

  // ── Settings → Teams (access-control axis under org) ─────────────
  listGroups: () => get<ListGroupsResponse>(`/settings/groups`),
  getGroup: (id: string) => get<Group>(`/settings/groups/${encodeURIComponent(id)}`),
  createGroup: (body: GroupInput) => post<Group>(`/settings/groups`, body),
  updateGroup: (id: string, body: GroupInput) =>
    patch<void>(`/settings/groups/${encodeURIComponent(id)}`, body),
  deleteGroup: (id: string) => del(`/settings/groups/${encodeURIComponent(id)}`),
  listGroupMembers: (groupId: string) =>
    get<ListGroupMembersResponse>(`/settings/groups/${encodeURIComponent(groupId)}/members`),
  addGroupMember: (groupId: string, body: { user_id?: string; service_account_id?: string; role: AuthRole }) =>
    post<void>(`/settings/groups/${encodeURIComponent(groupId)}/members`, body),
  updateGroupMemberRole: (groupId: string, userId: string, role: AuthRole) =>
    patch<void>(`/settings/groups/${encodeURIComponent(groupId)}/members/${encodeURIComponent(userId)}`, { role }),
  removeGroupMember: (groupId: string, userId: string) =>
    del(`/settings/groups/${encodeURIComponent(groupId)}/members/${encodeURIComponent(userId)}`),
  updateGroupServiceAccountRole: (groupId: string, saId: string, role: AuthRole) =>
    patch<void>(`/settings/groups/${encodeURIComponent(groupId)}/service-accounts/${encodeURIComponent(saId)}`, { role }),
  removeGroupServiceAccount: (groupId: string, saId: string) =>
    del(`/settings/groups/${encodeURIComponent(groupId)}/service-accounts/${encodeURIComponent(saId)}`),

  // Per-service group assignment surface.
  listServiceGroups: (name: string) =>
    get<ServiceGroupsResponse>(`/services/${encodeURIComponent(name)}/groups`),
  putServiceGroups: (name: string, groupIDs: string[]) =>
    put<void>(`/services/${encodeURIComponent(name)}/groups`, { group_ids: groupIDs }),

  // ── Access policies (the ABAC layer under groups) ───────────────
  listGroupPolicies: (groupId: string) =>
    get<{ policies: AccessPolicy[] }>(`/settings/groups/${encodeURIComponent(groupId)}/policies`),
  createGroupPolicy: (groupId: string, body: AccessPolicyInput) =>
    post<AccessPolicy>(`/settings/groups/${encodeURIComponent(groupId)}/policies`, body),
  // Rewritten in place rather than delete-then-create: a policy is
  // somebody's access, and the gap between two calls is a window where
  // they hold less than they should.
  updateGroupPolicy: (groupId: string, policyId: string, body: AccessPolicyInput) =>
    put<AccessPolicy>(
      `/settings/groups/${encodeURIComponent(groupId)}/policies/${encodeURIComponent(policyId)}`,
      body,
    ),
  deleteGroupPolicy: (groupId: string, policyId: string) =>
    del(`/settings/groups/${encodeURIComponent(groupId)}/policies/${encodeURIComponent(policyId)}`),

  // ── Resource ⇄ group attachment (RBAC v2 phase 1) ────────────────
  // "Which groups can view this integration/system" — the CE-facing
  // visibility grant. Reads open to members; PUT is org-admin.
  listIntegrationGroups: (id: string) =>
    get<{ groups: ResourceGroup[] }>(`/integrations/${encodeURIComponent(id)}/groups`),
  setIntegrationGroups: (id: string, groupIDs: string[]) =>
    put<{ group_ids: string[] }>(`/integrations/${encodeURIComponent(id)}/groups`, {
      group_ids: groupIDs,
    }),
  listSystemGroups: (id: string) =>
    get<{ groups: ResourceGroup[] }>(`/systems/${encodeURIComponent(id)}/groups`),
  setSystemGroups: (id: string, groupIDs: string[]) =>
    put<{ group_ids: string[] }>(`/systems/${encodeURIComponent(id)}/groups`, {
      group_ids: groupIDs,
    }),

  // ── Resource sharing (RBAC v2 phase 3, EE) ───────────────────────
  listResourceShares: (kind: "integrations" | "systems", id: string) =>
    get<{ shares: ResourceShare[] }>(`/${kind}/${encodeURIComponent(id)}/shares`),
  createResourceShare: (
    kind: "integrations" | "systems",
    id: string,
    body: { grantee_kind: "user" | "group"; grantee_email?: string; grantee_group_id?: string },
  ) => post<{ id: string }>(`/${kind}/${encodeURIComponent(id)}/shares`, body),
  deleteResourceShare: (kind: "integrations" | "systems", id: string, shareId: string) =>
    del(`/${kind}/${encodeURIComponent(id)}/shares/${encodeURIComponent(shareId)}`),

  // ── Operator surface (cell super-admin) ─────────────────────────
  // Org lifecycle + cross-org member assignment + operator management.
  // All operator-gated on the backend.
  operatorListOrgs: () => get<{ orgs: OperatorOrg[] }>(`/operator/orgs`),
  operatorCreateOrg: (body: { name: string; slug: string }) =>
    post<OperatorOrg>(`/operator/orgs`, body),
  operatorUpdateOrg: (id: string, body: { name?: string; slug?: string }) =>
    patch<OperatorOrg>(`/operator/orgs/${encodeURIComponent(id)}`, body),
  operatorDeleteOrg: (id: string) => del(`/operator/orgs/${encodeURIComponent(id)}`),
  operatorListOrgMembers: (id: string) =>
    get<OperatorOrgMembersResponse>(`/operator/orgs/${encodeURIComponent(id)}/members`),
  operatorAddOrgMember: (
    id: string,
    body: { email: string; name?: string; password?: string; role: AuthRole },
  ) => post<void>(`/operator/orgs/${encodeURIComponent(id)}/members`, body),
  operatorUpdateOrgMemberRole: (id: string, userId: string, role: AuthRole) =>
    patch<void>(
      `/operator/orgs/${encodeURIComponent(id)}/members/${encodeURIComponent(userId)}`,
      { role },
    ),
  operatorRemoveOrgMember: (id: string, userId: string) =>
    del(`/operator/orgs/${encodeURIComponent(id)}/members/${encodeURIComponent(userId)}`),
  operatorListUsers: (q = "", offset = 0, limit = 50) =>
    get<{ users: OperatorUser[]; total: number; limit: number; offset: number }>(
      `/operator/users?q=${encodeURIComponent(q)}&limit=${limit}&offset=${offset}`,
    ),
  operatorSetUserDemo: (userId: string, isDemo: boolean) =>
    put<void>(`/operator/users/${encodeURIComponent(userId)}/demo`, { is_demo: isDemo }),
  operatorSetUserOperator: (userId: string, isOperator: boolean) =>
    put<void>(`/operator/users/${encodeURIComponent(userId)}/operator`, {
      is_operator: isOperator,
    }),
};
