<!-- SPDX-License-Identifier: Apache-2.0 -->

# Sluicio feature matrix

The canonical list of shipped features, split by edition. **Community**
is everything in the open-source product; **Enterprise** is the six
license-gated entitlements (`pkg/license`: `sso`, `rbac_advanced`,
`audit_log`, `retention_long`, `mfa_policy`, `advisor`, `state_export`). Each feature has a stable
slug — other trackers (docs, announcements, marketing) key off it, so
don't rename slugs; add new rows when features ship.

Maintenance rule: when a release adds a user-visible feature, add its
row here in the same change (the same convention as the use-case
catalog in docs/testing/protocols/).

## Community

### Telemetry ingest & exploration

| Slug | Feature | What it is |
|---|---|---|
| `otlp-ingest` | OTLP/HTTP ingest | Traces, logs, and metrics into ClickHouse via a dedicated stateless ingest service (protobuf OTLP) |
| `ingest-keys` | Per-org ingest keys | Mint/revoke keys; Bearer or `X-Sluicio-Ingest-Key`; anonymous mode for local dev |
| `ingest-5xx-normalize` | Treat HTTP 5xx as errors | Opt-in ingest-time span-status normalization for emitters (API gateways) that leave 5xx spans unmarked |
| `traces-explorer` | Trace search & detail | Full-trace view with span tree, origin-aware breadcrumbs |
| `logs-explorer` | Logs explorer | Severity/attribute/service filters, shareable filter URLs, log→trace blade |
| `metrics-explorer` | Metrics explorer | Metric catalog, series charts, usage view |
| `search` | Global search | Cross-signal search |

### Modelling your landscape

| Slug | Feature | What it is |
|---|---|---|
| `service-catalog` | Service catalog | Services auto-discovered from telemetry; metadata, ownership, facets |
| `integrations` | Integrations | Matcher-based grouping of services into business integrations; health rollup, per-integration messages/logs/errors |
| `systems` | Systems | Infrastructure entities (brokers, gateways) as first-class peers of integrations |
| `system-types` | System types & auto health checks | Built-in kinds (RabbitMQ, ActiveMQ Artemis, KrakenD, Azure Service Bus, OTel Collector, .NET service) with templated health checks; org-level overrides |
| `system-types-sharing` | Shareable system types | Export any system type (built-ins included) as a portable `.systemtype.yaml`/JSON, share it anywhere, import into another cell — docs/system-types-sharing.md |
| `monitoring-templates` | Monitoring templates | Reusable check bundles applied per system |
| `tags-metadata` | Tags & metadata fields | Org-defined tags, typed metadata fields; searchable (`meta:` filters) |
| `schemas` | Schemas | Catalogue of message types with the services that send and receive them, added by hand or read from chosen span attributes, with aliases, a limit per attribute and links per integration slice; messages show the schemas their telemetry names in a column, per step and in the CSV export, and can be filtered on one |
| `schema-registries` | Schema registries | Schemas kept in an xRegistry 1.0, read into the catalogue on a schedule from its API, a document at an address or an uploaded one: every version, read-only, with collisions and removals reported, credentials write-only and redacted in configuration transfer |
| `schema-topology` | Schema topology | How schemas lead to each other across services, seen in traces or assumed where a trace stops, with the reason for each assumption; a person confirms or dismisses it, and a confirmed one is drawn in the service topology and counts towards integration candidates |
| `service-facets` | Service facets | Facet classification with manual overrides |
| `topology` | Dependency graph & maps | Service dependency topology, visibility-filtered |

### Health & alerting

| Slug | Feature | What it is |
|---|---|---|
| `health-dashboards` | Health dashboards | Card-based dashboards with per-integration widgets (traffic sparkline, error count, …); org-wide and team-scoped |
| `alert-rules` | Alert rules | Metric / log / trace signals; trace kinds: error, latency, volume (dead-man's switch), attribute (span attribute value on a span that need not be an error), completion; thresholds + windows; attribute predicates |
| `trace-completion` | Multi-stage trace completion | Start-gated chained SLA stages, delayed-in-success-rate |
| `notification-channels` | Notification channels | Email (SMTP), webhook (optional HMAC-SHA256 signing + optional CloudEvents 1.0 payload format), Slack, PagerDuty (US/EU); per-rule channel binding; delivery ledger |
| `notification-profiles` | Notification profiles | Per-integration recipient routing, org default fallback |
| `error-feed` | Errors feed & acknowledgements | Unacknowledged-error tracking per service with a periodic error notifier |
| `maintenance-windows` | Maintenance windows | Scheduled alert suppression with an announcement strip |
| `announcements` | Announcements | Org and cell-wide banners with per-user dismissal |
| `status-badges` | Public status badges | Shareable health badges that leak nothing beyond the badge |
| `digest` | Digest emails | Periodic summary including shared-resource notifications |

### Business lens

| Slug | Feature | What it is |
|---|---|---|
| `messages` | Message views | Business-level message lens over traces; saved shared views |
| `message-filter-fields` | Per-integration filter fields | Choose which attributes an integration's messages can be searched by, and what each is called; enforced in the API, not just the picker |
| `stuck-messages` | Stuck messages | Cross-integration stuck/failed message triage |

### Organisation & access (core)

| Slug | Feature | What it is |
|---|---|---|
| `multi-tenancy` | Multi-tenancy | Hard Postgres / logical ClickHouse isolation per org; operator surface for org lifecycle |
| `roles` | Roles | Admin / editor / viewer at org level; deny-by-default telemetry visibility for non-admins |
| `groups` | Groups (teams) | Group membership as the visibility grant vehicle; attach groups to integrations/systems (viewer) |
| `service-accounts` | Service accounts | Machine identities with own role and tokens; **scoped by default** — visibility via group membership; org-wide read is an explicit, audited opt-in with a cell-wide forbid knob |
| `personal-tokens` | Personal access tokens | Per-user API tokens with role caps and expiry |
| `mfa` | Two-factor auth (TOTP) | Per-user MFA enrolment (the org-wide *requirement* is Enterprise) |
| `demo-accounts` | Demo accounts | Read-only demo users blocked from mutations |
| `config-transfer` | Config export/import | Move org configuration between environments; strict/replace modes, dry-run, atomic |

### Platform & developer surface

| Slug | Feature | What it is |
|---|---|---|
| `api` | REST API | Full JSON API with OpenAPI spec, llms.txt (token-frugal AI format), and a live try-it reference |
| `mcp` | MCP server | Model Context Protocol tools over Streamable HTTP + stdio, with annotations and output schemas; read-only apart from filing a proposal a human must approve; inherits the caller token's RBAC |
| `helm-compose` | Deployment | Quickstart compose, Helm chart, single-binary services, embedded migrations |
| `retention` | Telemetry retention | Per-signal retention (free tier up to 14 days; beyond is Enterprise) |
| `cell-settings` | Cell settings | Environment label, ingest base URL, security knobs — operator-gated |

## Enterprise

| Slug | Feature | Entitlement | What it adds |
|---|---|---|---|
| `sso` | SSO / OIDC | `sso` | Per-org OIDC providers, claim → role/group mappings |
| `rbac-advanced` | Advanced RBAC | `rbac_advanced` | Expression-scoped policies, scoped manage (group-editor), resource sharing (viewer-only), per-signal visibility (traces/logs/metrics/messages), team-editor manage for dashboards |
| `audit-log` | Audit log | `audit_log` | Hash-chained, tamper-evident audit trail with UI verification, filters, CSV export, configurable retention |
| `retention-long` | Long retention | `retention_long` | Telemetry retention beyond the free 14-day cap |
| `mfa-policy` | Org-wide MFA policy | `mfa_policy` | Require MFA enrolment for every member (server-side enforcement) |
| `state-export` | OTLP state export | `state_export` | Pushes this cell's own judgement out as OTLP metrics on a schedule: `sluicio.integration.state`, `sluicio.integration.messages` (delta) and `sluicio.system.state`, for an estate that runs another monitoring tool alongside Sluicio. Configured by environment on cell-api (`SLUICIO_METRICS_EXPORT_*`) |
| `advisor` | Telemetry & Alert Fatigue advisors | `advisor` | What this cell collects that nothing consumes, and which alert rules nobody acts on — each with counted evidence, what would be lost, and a ready-to-paste collector config. The demand ledger underneath is Community and always recording, so the history is there on the day a licence is enabled |

Licensing note: `max_integrations` (integrations + systems) is an
advisory license field, not a hard gate; there are no seat caps.

## In design (not shipped — do not announce)

| Slug | Feature | Status |
|---|---|---|
| `otelflow-integration` | OTelFlow embedded (saved, RBAC-scoped collector configs) | Design in review — issue #3 |
| `event-subscriptions` | Outbound event subscriptions (CloudEvents domain events: integration.created, service.discovered, …) | Design in review — issue #4 |
