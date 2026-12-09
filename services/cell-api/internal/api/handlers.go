// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package api

import (
	"context"
	"fmt"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/payloadlinks"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sluicio/sluicio-app/pkg/audit"
	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
	"github.com/sluicio/sluicio-app/pkg/httpserver"
	"github.com/sluicio/sluicio-app/pkg/license"
	"github.com/sluicio/sluicio-app/pkg/mail"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/advisor"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/alerting"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/catalog"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/collectors"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/dashboards"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/demand"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/deploymentlimits"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/envctx"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/envrole"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/erroracks"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/eventsubs"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/extlinks"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/facetmappings"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/facetoverrides"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/identity"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/ingestkeys"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/integrations"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/maintenance"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/maps"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/messageviews"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/metadata"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/monitoringtemplates"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/notifyprofiles"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/notifytemplates"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/oauth"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/opamp"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/proposals"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/retention"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/schemas"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/servicefacets"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/servicemeta"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/servicetypes"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/settings"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/systemtypes"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/tags"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/tracecompletion"
)

// Handlers groups the cell-api HTTP handlers and their dependencies.
type Handlers struct {
	// mfaPolicy caches the org-wide mfa_required flag for the per-request
	// enforcement wrap (see mfa_enforce.go).
	mfaPolicy mfaPolicyCache

	Store          *store.Store
	ClickHouseConn driver.Conn
	Integrations   *integrations.Store
	Resolver       *integrations.Resolver
	ServiceFacets  *servicetypes.Registry
	// ServiceFacetsCustom holds the org's user-defined facets, merged with the
	// built-in ServiceFacets registry on read (see mergedFacets).
	ServiceFacetsCustom *servicefacets.Store
	FacetMappings       *facetmappings.Store
	FacetOverrides      *facetoverrides.Store
	MessageViews        *messageviews.Store
	Dashboards          *dashboards.Store
	Tags                *tags.Store
	// ExtLinks holds the external links of integrations, services and
	// systems (see handlers_links.go).
	ExtLinks *extlinks.Store
	Alerts   *alerting.Store
	// Maintenance backs announcements + maintenance windows (see
	// handlers_maintenance.go).
	Maintenance *maintenance.Store
	// NotifyTemplates backs the org→team notification message-template
	// ladder (issue #5, handlers_notification_templates.go).
	NotifyTemplates *notifytemplates.Store
	// PayloadLinks keeps each organization's link attributes: the span
	// attributes shown as links to a message's payload.
	PayloadLinks *payloadlinks.Store
	// Events fans domain events out to event subscriptions (issue #4,
	// handlers_events.go). Nil = feature dormant, emission no-ops.
	Events *eventsubs.Emitter
	// EventSubs is the subscriptions store behind the CRUD endpoints.
	EventSubs *eventsubs.Store
	// Proposals backs the agent write path: agents file reviewable
	// change requests instead of mutating config (issue #8, WS2). nil on
	// a cell that hasn't enabled them — the handlers degrade rather than
	// panic, so the endpoints answer honestly instead of 500ing.
	Proposals *proposals.Store
	// Advisor stores the Telemetry / Alert Fatigue findings; AdvisorEngine
	// evaluates them. Both nil on a cell without ClickHouse.
	Advisor       *advisor.Store
	AdvisorEngine *advisor.Engine
	// AlertEngine dry-runs a check against stored telemetry
	// (POST /alert-rules/backtest). nil disables that route.
	AlertEngine *alerting.Engine
	// mux is the router Mount filled, kept so an approved proposal can
	// replay the request a person would have made, through the same
	// route and the same permission gates.
	mux *http.ServeMux
	// advisorRunAt rate-limits manual evaluations per org — a full run
	// samples a month of spans.
	advisorRunMu sync.Mutex
	advisorRunAt map[uuid.UUID]time.Time
	// PGPool is the raw Postgres pool for the few handlers that need
	// transaction ownership across many domains (config export/import —
	// the whole-bundle atomicity contract lives on one tx).
	PGPool      *pgxpool.Pool
	ServiceMeta *servicemeta.Store
	Metadata    *metadata.Store
	Catalog     *catalog.Store
	Schemas     *schemas.Store
	Maps        *maps.Store
	Identity    *identity.Store
	// Settings is the cell-wide key/value store (retention policy and
	// future global knobs). Nil-safe at the handler level — the cell-
	// settings endpoints return 503 if it's not wired.
	Settings *settings.Store
	// TraceCompletion is the store for integration trace-completion
	// rules. Rules live in the existing alert_rules table with
	// signal='trace'; the store is a typed view over them with the
	// right JSON shape for the spec. Nil-safe at the handler level —
	// the trace-completion endpoints return 503 when nil.
	TraceCompletion *tracecompletion.Store
	// TraceCompletionEvaluator runs the periodic CH classification
	// query + fires sticky-delayed alert instances through the
	// existing alerting machinery. Nil-safe: the read endpoints
	// degrade to "zero counts" when the evaluator is absent.
	TraceCompletionEvaluator *tracecompletion.Evaluator
	// Demand records which telemetry the read paths actually consume,
	// feeding the Telemetry Advisor's demand ledger. Aggregate-only and
	// nil-safe by design: every method is safe on a nil receiver, so
	// handlers record unconditionally without guarding.
	Demand *demand.Writer
	// IngestKeys manages per-org OTLP ingest API keys (cell-ingest
	// authenticates batches against these). Nil-safe — the endpoints
	// return 503 when not wired.
	IngestKeys *ingestkeys.Store
	// Collectors is collector management over OpAMP (Beta). Nil when the
	// cell has not turned it on (SLUICIO_COLLECTORS_ENABLED): no routes,
	// no endpoint, no navigation entry.
	Collectors *collectors.Store
	// OpAMP holds the live agent connections, so revoking a token closes
	// them. Nil exactly when Collectors is.
	OpAMP *opamp.Server
	// OtelflowURL is where the cell serves the OTelFlow designer that a
	// collector's configuration is drawn with (SLUICIO_OTELFLOW_URL,
	// normally "/otelflow/"). Empty: the configuration is shown as YAML
	// only. Never defaulted to a public instance: the configuration it is
	// handed must not leave the cell.
	OtelflowURL string
	// OtelflowValidator checks a configuration with the cell's OTelFlow
	// before it is sent (SLUICIO_OTELFLOW_INTERNAL_URL). Nil: not checked
	// here; the collector still checks it when it applies it.
	OtelflowValidator *collectors.Validator
	// ErrorAcks holds per-service "clear errors" watermarks. When set,
	// service health/error-count ignores error traces at or before a
	// service's watermark. Nil-safe — handlers treat nil as "no acks".
	ErrorAcks *erroracks.Store
	// Profiles is the notification-profile store: per-team / org-wide
	// bundles of channels + behaviour, resolved per alert. Nil-safe.
	Profiles *notifyprofiles.Store
	// Templates is the user-defined monitoring-template store (custom +
	// forked templates of health checks).
	Templates *monitoringtemplates.Store
	// SystemTypes is the org-customisable system-types catalog (detection
	// prefixes + starter checks per type). Built-ins stay code-defined.
	SystemTypes *systemtypes.Store
	// Limiter caps how fast one token caller may hit the API (see
	// ratelimit.go). nil disables limiting.
	Limiter *RateLimiter
	// ViaToken is the per-process secret that marks MCP loopback calls so
	// the audit log can attribute them (see audit_via.go). Empty disables
	// the distinction rather than making it forgeable.
	ViaToken string
	// SelfBaseURL is cell-api's own loopback base (e.g. http://127.0.0.1:8081).
	// The HTTP MCP endpoint re-dispatches tool calls here, forwarding the
	// caller's token, so they reuse the exact REST + auth + RBAC.
	SelfBaseURL string
	// OAuth backs the OAuth 2.1 authorization server cell-api runs in front of
	// the MCP endpoint (DCR + authorization-code/PKCE), for OAuth-only clients.
	OAuth *oauth.Store
	// RetentionEnforcer pushes telemetry.retention.* into ClickHouse.
	// The PATCH handler calls ApplyOnce synchronously so the user
	// sees their change reflected immediately; the periodic Run loop
	// (started in main) repairs drift. Nil-safe — without it the
	// PATCH still persists, only the synchronous CH apply is skipped.
	RetentionEnforcer *retention.Enforcer
	// AuthMW is the auth resolver used by Mount() to gate protected
	// routes. Nil-safe — routes can also be registered un-gated for
	// the unauthenticated phase (P2 keeps the existing surface open;
	// P3 turns it on everywhere).
	AuthMW *middleware.Resolver
	// CatalogReconciler is invoked synchronously after integration /
	// matcher edits so the materialised integration_services rows
	// reflect the change immediately, without waiting for the next
	// reconcile tick. Nil-safe: handlers fall back to the tick if it's
	// not wired (e.g. in unit tests).
	CatalogReconciler *catalog.Reconciler
	// License is the Enterprise license manager (ee/license). It answers
	// feature-gate questions via requireFeature/Entitled and powers
	// GET /api/v1/license. Nil-safe: a nil manager — or no/expired key —
	// means every Enterprise feature is gated off while the core API keeps
	// working. The product never blocks core flows on licensing.
	License *license.Manager
	// Mail is the global transactional-email sender (password resets, …).
	// Nil-safe: handlers that need email check Configured() and degrade
	// gracefully when SMTP isn't set up.
	Mail *mail.Sender
	// Audit records security-relevant admin actions. The core holds only
	// the audit.Recorder interface (pkg/audit); the Enterprise edition wires
	// the persistent ee/audit store, a community build the no-op. Nil-safe:
	// the audit handlers no-op when it's unwired or the audit_log entitlement
	// is inactive, so the core never depends on Enterprise code.
	Audit  audit.Recorder
	Logger *slog.Logger

	// Managed marks an instance run by a platform on behalf of someone
	// else, rather than by the people using it (SLUICIO_MANAGED). False is
	// a self-hosted install, which behaves exactly as it always has.
	Managed bool
	// ManagedWhiteLabel (SLUICIO_MANAGED_WHITE_LABEL) lets the org admin of
	// a managed instance set its white-label mark. The deployment turns it
	// on for an instance run for a partner whose agreement includes
	// white-label (PFA 6.1); every other managed instance keeps the
	// Sluicio mark, since it has no operator to set one.
	ManagedWhiteLabel bool
	// EmailDisabled turns email off for the whole instance
	// (SLUICIO_EMAIL_DISABLED): no email channels, no mail server to set,
	// no mail sent. Independent of Managed.
	EmailDisabled bool
	// OrgManagementDisabled fixes each organization's name and slug
	// (SLUICIO_ORG_MANAGEMENT_DISABLED): whoever runs the instance names
	// the org, and nobody signed in can rename or re-slug it. Independent
	// of Managed.
	OrgManagementDisabled bool
	// MonitoredEntityLimit caps integrations and systems combined
	// (SLUICIO_MONITORED_ENTITY_LIMIT); 0 is no cap. Enforced in Postgres;
	// kept here for the refusal message and the usage report.
	MonitoredEntityLimit int
	// PlanURL is where the customer changes plan (SLUICIO_PLAN_URL), for
	// the instance to point to when a limit is reached. Empty: no link.
	PlanURL string
	// StorageLimit caps the telemetry database's size on disk
	// (SLUICIO_STORAGE_LIMIT_GB). cell-ingest enforces it; cell-api
	// reports it.
	StorageLimit imclickhouse.StorageLimit
	// DeploymentToken authenticates the deployment's read of the
	// instance's usage (SLUICIO_DEPLOYMENT_TOKEN). Empty disables that
	// endpoint.
	DeploymentToken string
	// Limits reads the counts the monitored-entity limit is measured on.
	Limits *deploymentlimits.Store
	// storage caches the storage measurement (see storageUsage).
	storageMu sync.Mutex
	storage   storageCache
	// BootstrapToken gates the first-user claim on a managed instance
	// (SLUICIO_BOOTSTRAP_TOKEN). A managed instance is reachable before
	// anyone has opened it, so without this the first visitor to find the
	// address would own it. Empty on a managed instance means the claim is
	// refused outright rather than left open.
	//
	// Ignored on a self-hosted install, where the first-run screen is
	// reached by whoever just installed the thing.
	BootstrapToken string
	// BootstrapTokenExpiresAt stops the token working after a moment,
	// whether or not the instance was ever claimed. Zero means no expiry.
	//
	// Defence in depth rather than the mechanism: the platform that issues
	// the token owns its lifetime, and a new setup link is a new token. But
	// a link that was emailed and never used should not stay good for ever,
	// and this bounds it without anything else having to remember to.
	BootstrapTokenExpiresAt time.Time

	// audit_log.viewed throttle state (see recordAuditViewed). Guarded by
	// auditViewMu; keyed user/org.
	auditViewMu   sync.Mutex
	auditViewSeen map[string]time.Time
}

// operatorOrOrgAdmin gates a route on the operator normally, and on an
// org admin when the instance is managed.
//
// It exists for settings that are instance-wide but belong to the PEOPLE
// using the instance rather than to whoever runs it. A managed instance
// has no operator, so an operator-only route there is a setting nobody
// can reach; handing it to the org's admin keeps the decision with the
// org it is about.
// brandingEditor gates the white-label mark: the operator's on a
// self-hosted instance; on a managed one the org admin's where the
// deployment allows it (ManagedWhiteLabel), and nobody's otherwise.
func (h *Handlers) brandingEditor(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.Managed {
			h.AuthMW.RequireOperator(next).ServeHTTP(w, r)
			return
		}
		if !h.ManagedWhiteLabel {
			httpserver.WriteError(w, http.StatusForbidden, "white-label is not available on this instance")
			return
		}
		h.AuthMW.RequireRole(identity.Role.CanAdmin, next).ServeHTTP(w, r)
	}
}

func (h *Handlers) operatorOrOrgAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.Managed {
			h.AuthMW.RequireRole(identity.Role.CanAdmin, next).ServeHTTP(w, r)
			return
		}
		h.AuthMW.RequireOperator(next).ServeHTTP(w, r)
	}
}

// ioResolverFor loads the user-defined facet attribute mappings for a
// service and compiles them into an IO attribute resolver. The
// resolver is used by every code path that reads io.kind / io.role
// from spans (widget queries, service-profile classification) so a
// service without those attributes can still be classified via UI
// rules. A fetch failure logs a warning and falls back to the
// identity resolver — the worst case is that classification reverts
// to the un-overridden behaviour for one request, which is fine.
// withOrg puts an org onto a background context.
//
// Everything below the HTTP layer reads the org from the principal in
// the context, which a request carries and a reconciler tick does not.
// Without this the detection pass looked up the org's facet MAPPINGS
// under the nil UUID, found none, and classified every service as if no
// mapping existed — so a service whose spans carry no io.kind / io.role
// (Node-RED, most homegrown instrumentation) could never be classified
// at all, however many rules were configured. It read as "the rules do
// nothing", because since the classification was persisted the stored
// answer is what the UI shows.
func withOrg(ctx context.Context, orgID uuid.UUID) context.Context {
	return middleware.WithPrincipal(ctx, identity.Principal{OrgID: orgID})
}

func (h *Handlers) ioResolverFor(ctx context.Context, serviceName string) facetmappings.Resolver {
	if h.FacetMappings == nil {
		return facetmappings.IdentityResolver()
	}
	rules, err := h.FacetMappings.ListForService(ctx, middleware.OrgIDFromContext(ctx), serviceName)
	if err != nil {
		h.Logger.Warn("load facet mappings failed", "err", err, "service", serviceName)
		return facetmappings.IdentityResolver()
	}
	return facetmappings.BuildResolver(rules)
}

// facetOverridesFor loads a service's manual facet overrides. A fetch
// failure logs a warning and falls back to an empty set — the worst
// case is the service shows its un-overridden, auto-detected facets for
// one request, which is safe.
func (h *Handlers) facetOverridesFor(ctx context.Context, serviceName string) facetoverrides.Set {
	if h.FacetOverrides == nil {
		return facetoverrides.NewSet(nil)
	}
	rows, err := h.FacetOverrides.ListForService(ctx, middleware.OrgIDFromContext(ctx), serviceName)
	if err != nil {
		h.Logger.Warn("load facet overrides failed", "err", err, "service", serviceName)
		return facetoverrides.NewSet(nil)
	}
	return facetoverrides.NewSet(rows)
}

// resolvedFacet pairs a facet with the reason it's on a service, so the
// widget path can both compute the facet's widgets and tag the section
// auto / manual in the response.
type resolvedFacet struct {
	facet  servicetypes.ServiceFacet
	source string
}

// gateServiceRoute wraps a per-service handler with the policy
// visibility check. Every route that takes a {name} path parameter
// for a service should go through this — it 404's the request
// before the handler runs if the user can't see the service.
//
// 404 (not 403) is intentional: it doesn't leak whether a service
// exists or not. Same rationale as `canSeeService`.
//
// Org admins and wildcard-policy holders bypass automatically via
// `canSeeService`. Skips the check on requests with no path-value
// (defensive — shouldn't happen on real routes).
func (h *Handlers) gateServiceRoute(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if name != "" && !h.canSeeService(r, name) {
			httpserver.WriteError(w, http.StatusNotFound, "service not found")
			return
		}
		next.ServeHTTP(w, r)
	}
}

// writeService gates a per-service WRITE handler: the caller must be an
// editor+ (viewers are read-only) AND be able to see the service. The
// visibility check (gateServiceRoute) alone is for reads — it does not stop
// a viewer from mutating a service they can see, which is why config writes
// must layer the write-role gate on top. No-auth mode (AuthMW nil, dev/test)
// keeps the visibility-only behaviour.
func (h *Handlers) writeService(next http.HandlerFunc) http.HandlerFunc {
	// Visibility 404s first (out-of-scope reads as nonexistent), then the
	// scoped-manage 403 (RBAC v2 §5.2): org editors/admins manage all;
	// group-editors manage exactly their groups' scopes; viewers nothing.
	gated := h.gateServiceRoute(h.requireManageService(next))
	if h.AuthMW == nil {
		return gated
	}
	return h.AuthMW.Require(gated)
}

// writeOrg gates class-A org-global config (tags, schemas, channels,
// templates…): org editor/admin ONLY — group-editor roles deliberately
// do not count here (spec §5.2, the phase-2 tightening).
func (h *Handlers) writeOrg(next http.HandlerFunc) http.HandlerFunc {
	if h.AuthMW == nil {
		return next
	}
	return h.AuthMW.RequireRole(identity.Role.CanWrite, next)
}

// writeAnywhere gates a scoped-resource write handler: org editor+, or —
// Enterprise only (spec §3) — editor in any group. In CE a group role
// above viewer has no effect, so the gate collapses to the org role.
// No-auth mode is a pass-through.
func (h *Handlers) writeAnywhere(next http.HandlerFunc) http.HandlerFunc {
	if h.AuthMW == nil {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if h.featureEntitled(license.FeatureRBACAdvanced) {
			h.AuthMW.RequireWriteAnywhere(next).ServeHTTP(w, r)
			return
		}
		h.AuthMW.RequireRole(identity.Role.CanWrite, next).ServeHTTP(w, r)
	}
}

// policyResolution is the merged result of policy + request-param
// filtering for a cross-service handler. The handler short-circuits
// on Blocked / EmptyAccess and uses ServiceIn as its store-call
// filter.
type policyResolution struct {
	// ServiceIn is the final ServiceName IN (...) allowlist. nil
	// means "no restriction" (admin / wildcard). Empty AND EmptyAccess
	// means "match nothing."
	ServiceIn []string
	// Service is the sanitised ?service= parameter, empty if not
	// specified or already merged into ServiceIn.
	Service string
	// Blocked is true when the request explicitly asked for a service
	// the caller can't see. Handler should return 404.
	Blocked bool
	// EmptyAccess is true when the caller has zero policy reach.
	// Handler should return an empty response without hitting ClickHouse.
	EmptyAccess bool
}

// resolveServiceFilter merges the policy-derived service allowlist
// with the request's ?service / ?integration / ?service_in
// parameters. Pass nil for serviceIn when the handler doesn't
// already have one (e.g. the integration param hasn't been parsed
// yet). The return shape lets the handler do:
//
//	res := h.resolveServiceFilter(r, service, currentServiceIn)
//	if res.Blocked     { 404 }
//	if res.EmptyAccess { return empty JSON }
//	// otherwise pass res.ServiceIn to the store query
func (h *Handlers) resolveServiceFilter(r *http.Request, service string, serviceIn []string) policyResolution {
	allowed, hasFilter := h.visibleServiceFilter(r)
	return applyAllowlist(service, serviceIn, allowed, hasFilter)
}

// resolveServiceFilterSignal is resolveServiceFilter narrowed to one
// telemetry signal (RBAC v2 §7): logs endpoints pass SignalLogs, etc.
// Union-visible services missing this signal read as empty data.
func (h *Handlers) resolveServiceFilterSignal(r *http.Request, service string, serviceIn []string, sig identity.Signal) policyResolution {
	allowed, hasFilter := h.signalServiceFilter(r, sig)
	return applyAllowlist(service, serviceIn, allowed, hasFilter)
}

// visibilityMember decides how READ visibility resolves for this
// request's principal (docs/service-account-scoping-design.md):
//
//   - admins (uncapped read role) and internal callers carrying no
//     principal at all: unrestricted (restricted=false);
//   - org-wide service accounts: unrestricted — unless the cell
//     forbids org-wide SAs, in which case they resolve as scoped;
//   - scoped service accounts: resolve via SA group memberships;
//   - users: resolve via user group memberships.
//
// This replaces the old "UserID == nil → allow" shortcut, which
// conflated internal callers with service accounts and gave every SA
// token org-wide reads (issue #2).
func (h *Handlers) visibilityMember(r *http.Request) (identity.MemberRef, bool) {
	p := middleware.Principal(r)
	if p.ReadRole().CanAdmin() {
		return identity.MemberRef{}, false
	}
	switch {
	case p.Kind == identity.PrincipalServiceAccount && p.ServiceAccountID != nil:
		if p.SAScope == identity.SAScopeOrgWide && !h.forbidOrgWideServiceAccounts(r) {
			return identity.MemberRef{}, false
		}
		return identity.ServiceAccountRef(*p.ServiceAccountID), true
	case p.UserID != nil:
		return identity.UserRef(*p.UserID), true
	default:
		// No principal at all — internal caller. Authenticated external
		// requests always carry a user or service-account principal.
		return identity.MemberRef{}, false
	}
}

// forbidOrgWideServiceAccounts reads the cell-wide prohibition knob.
// Only consulted on the (rare) org-wide-SA request path. Fails open to
// the SA's stored scope — the knob is a posture tightener, not the
// primary gate.
func (h *Handlers) forbidOrgWideServiceAccounts(r *http.Request) bool {
	if h.Settings == nil {
		return false
	}
	forbid, err := h.Settings.GetForbidOrgWideServiceAccounts(r.Context())
	if err != nil {
		h.Logger.Warn("forbid_org_wide_service_accounts read failed; honoring stored scope", "err", err)
		return false
	}
	return forbid
}

// signalServiceFilter mirrors visibleServiceFilter for one signal.
func (h *Handlers) signalServiceFilter(r *http.Request, sig identity.Signal) ([]string, bool) {
	ref, restricted := h.visibilityMember(r)
	if !restricted {
		return nil, false
	}
	sets, err := resolveOnce(r, memoAccessSets, func() (identity.AccessSets, error) {
		return h.Identity.ResolveAccessSetsMember(r.Context(), ref, middleware.Principal(r).OrgID, h.integrationExpander, h.systemExpander, h.serviceUniverse)
	})
	if err != nil {
		h.Logger.Warn("signal filter resolve failed; allowing", "err", err, "signal", sig)
		return nil, false
	}
	set, wildcard := sets.VisibleFor(sig)
	if wildcard {
		return nil, false
	}
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	return out, true
}

// serviceSignalVisible reports whether one (union-visible) service also
// carries this signal for the caller — per-service telemetry endpoints
// return empty data when it doesn't.
func (h *Handlers) serviceSignalVisible(r *http.Request, name string, sig identity.Signal) bool {
	allowed, hasFilter := h.signalServiceFilter(r, sig)
	if !hasFilter {
		return true
	}
	for _, n := range allowed {
		if n == name {
			return true
		}
	}
	return false
}

func applyAllowlist(service string, serviceIn []string, allowed []string, hasFilter bool) policyResolution {
	res := policyResolution{Service: service, ServiceIn: serviceIn}
	if !hasFilter {
		return res // admin / wildcard — no policy restriction
	}
	if len(allowed) == 0 {
		res.EmptyAccess = true
		return res
	}
	allowedSet := make(map[string]struct{}, len(allowed))
	for _, n := range allowed {
		allowedSet[n] = struct{}{}
	}
	// Block ?service=X if X isn't visible.
	if service != "" {
		if _, ok := allowedSet[service]; !ok {
			res.Blocked = true
			return res
		}
	}
	// Intersect with caller's serviceIn if any; otherwise impose the
	// policy allowlist as the filter.
	switch {
	case len(serviceIn) > 0:
		out := make([]string, 0, len(serviceIn))
		for _, n := range serviceIn {
			if _, ok := allowedSet[n]; ok {
				out = append(out, n)
			}
		}
		res.ServiceIn = out
		if len(out) == 0 {
			// The integration / explicit filter has no overlap with
			// what the user can see. Same as EmptyAccess from the
			// caller's perspective.
			res.EmptyAccess = true
		}
	default:
		res.ServiceIn = allowed
	}
	return res
}

// resolveOnce runs fn at most once per GET request for a given key.
//
// Access resolution is a handful of Postgres round trips and every list
// loop asks for it once per ROW: the alert-rule list gates each rule,
// the error feed each service, the digest each entry. The answer cannot
// change inside a read, so asking again per row is pure repetition, and
// it grows with the list.
//
// GET only, deliberately. A write that changes a policy or a share and
// then resolves visibility in the same request must see what it just
// wrote, and no cache can know that it did. Reads are where the
// amplification lives, so that is where the memo applies.
func resolveOnce[T any](r *http.Request, key string, fn func() (T, error)) (T, error) {
	cache := middleware.RequestCache(r.Context())
	if cache == nil || r.Method != http.MethodGet {
		return fn()
	}
	if v, ok := cache.Load(key); ok {
		e := v.(memoEntry[T])
		return e.val, e.err
	}
	val, err := fn()
	// A concurrent caller may have computed the same thing; either
	// answer is correct, so the last writer wins rather than paying for
	// a lock. Errors are cached too: a failing resolve fails open, and
	// re-asking per row would multiply the failure as well.
	cache.Store(key, memoEntry[T]{val: val, err: err})
	return val, err
}

type memoEntry[T any] struct {
	val T
	err error
}

// Keys for resolveOnce. One per resolver, not per caller.
const (
	memoServiceSet   = "identity.visibleServiceSet"
	memoIntegrations = "identity.visibleIntegrations"
	memoAccessSets   = "identity.accessSets"
)

// visibleServiceSet and visibleIntegrationSet are the two access
// resolvers every gate here goes through, memoized per request.
// Handlers must call these rather than the store directly, so a list
// loop cannot reintroduce the per-row resolve by accident.
func (h *Handlers) visibleServiceSet(r *http.Request, ref identity.MemberRef) (map[string]struct{}, bool, error) {
	type res struct {
		set      map[string]struct{}
		wildcard bool
	}
	out, err := resolveOnce(r, memoServiceSet, func() (res, error) {
		set, wild, rerr := h.Identity.ResolveVisibleServiceSetMember(
			r.Context(), ref, middleware.Principal(r).OrgID, h.integrationExpander, h.systemExpander, h.serviceUniverse)
		return res{set: set, wildcard: wild}, rerr
	})
	return out.set, out.wildcard, err
}

func (h *Handlers) visibleIntegrationSet(r *http.Request, ref identity.MemberRef) (map[uuid.UUID]struct{}, bool, error) {
	type res struct {
		set      map[uuid.UUID]struct{}
		wildcard bool
	}
	out, err := resolveOnce(r, memoIntegrations, func() (res, error) {
		set, wild, rerr := h.Identity.ResolveVisibleIntegrationsMember(
			r.Context(), ref, middleware.Principal(r).OrgID, h.integrationExpander, h.systemExpander)
		return res{set: set, wildcard: wild}, rerr
	})
	return out.set, out.wildcard, err
}

// visibleServiceFilter returns the allow-list of service names the
// caller can see, or nil to mean "no restriction" (org admin or
// wildcard policy). Used by handlers that aggregate across services
// to constrain their underlying ClickHouse query to the visible
// subset.
//
// An empty (non-nil) slice means the caller can see NOTHING — the
// caller should return an empty response without hitting ClickHouse.
func (h *Handlers) visibleServiceFilter(r *http.Request) ([]string, bool) {
	ref, restricted := h.visibilityMember(r)
	if !restricted {
		return nil, false
	}
	allowed, wildcard, err := h.visibleServiceSet(r, ref)
	if err != nil {
		h.Logger.Warn("visible service filter resolve failed; allowing", "err", err)
		return nil, false
	}
	if wildcard {
		return nil, false
	}
	out := make([]string, 0, len(allowed))
	for name := range allowed {
		out = append(out, name)
	}
	return out, true
}

// integrationExpander is the closure the identity policy resolver
// uses to turn a kind=integration policy into a concrete service
// list. We use the existing catalog snapshot + the integration
// resolver — both are dependencies the cell-api already holds.
func (h *Handlers) integrationExpander(ctx context.Context, orgID, integrationID uuid.UUID) ([]string, error) {
	catalogRows, err := h.Catalog.AllServices(ctx, orgID)
	if err != nil {
		return nil, err
	}
	candidates := make([]string, 0, len(catalogRows))
	for _, c := range catalogRows {
		candidates = append(candidates, c.ServiceName)
	}
	return h.Resolver.ServicesForIntegration(ctx, integrationID, candidates)
}

// systemExpander is the closure the policy resolver uses to turn a
// kind=system policy into concrete member services. Narrowing:
// systemID (one system entity — the CE attach-group grant) wins when
// non-nil; else systemKind ("" = all flagged systems).
func (h *Handlers) systemExpander(ctx context.Context, orgID uuid.UUID, systemKind string, systemID *uuid.UUID) ([]string, error) {
	if systemID != nil {
		return h.Catalog.SystemMemberNames(ctx, orgID, *systemID)
	}
	catalogRows, err := h.Catalog.AllServices(ctx, orgID)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0)
	for _, c := range catalogRows {
		if c.IsSystem && (systemKind == "" || c.SystemKind == systemKind) {
			out = append(out, c.ServiceName)
		}
	}
	return out, nil
}

// serviceUniverse is the closure the policy resolver uses to evaluate
// kind=expression policies: every service name in the org, for NOT
// complement and service-name leaves.
func (h *Handlers) serviceUniverse(ctx context.Context, orgID uuid.UUID) ([]string, error) {
	catalogRows, err := h.Catalog.AllServices(ctx, orgID)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(catalogRows))
	for _, c := range catalogRows {
		out = append(out, c.ServiceName)
	}
	return out, nil
}

// canSeeService is the per-service visibility check used by handlers
// that take a {name} path parameter. Org admins always pass; for
// everyone else we resolve the user's effective access via the
// policy engine and check the service name against the resolved set
// (or the wildcard).
func (h *Handlers) canSeeService(r *http.Request, serviceName string) bool {
	ref, restricted := h.visibilityMember(r)
	if !restricted {
		return true
	}
	allowed, wildcard, err := h.visibleServiceSet(r, ref)
	if err != nil {
		h.Logger.Warn("service visibility check failed; allowing", "err", err, "service", serviceName)
		return true
	}
	if wildcard {
		return true
	}
	_, ok := allowed[serviceName]
	return ok
}

// applyServiceVisibility filters a catalog slice to the services the
// caller can see according to their group policies. Returns
// (filtered, true) when filtering applied, (nil, false) when the
// caller should see everything (org admins, wildcard policy holders,
// or no auth context).
func (h *Handlers) applyServiceVisibility(r *http.Request, catalogRows []catalog.Service) ([]catalog.Service, bool) {
	ref, restricted := h.visibilityMember(r)
	if !restricted {
		return nil, false
	}
	allowed, wildcard, err := h.visibleServiceSet(r, ref)
	if err != nil {
		h.Logger.Warn("service visibility lookup failed; falling back to no filter", "err", err)
		return nil, false
	}
	if wildcard {
		return nil, false
	}
	out := make([]catalog.Service, 0, len(catalogRows))
	for _, s := range catalogRows {
		if _, ok := allowed[s.ServiceName]; ok {
			out = append(out, s)
		}
	}
	return out, true
}

// filterVisibleMembers narrows an integration's member-service names to the
// ones the caller is allowed to see, and reports whether ANY are visible.
// Admins / wildcard holders / no-auth see every member. The "anyVisible"
// flag is the access gate: a caller who can see none of an integration's
// services has no business viewing the integration.
func (h *Handlers) filterVisibleMembers(r *http.Request, members []string) (visible []string, anyVisible bool) {
	allowed, filtered := h.visibleServiceFilter(r)
	if !filtered {
		return members, true
	}
	allow := make(map[string]struct{}, len(allowed))
	for _, n := range allowed {
		allow[n] = struct{}{}
	}
	visible = make([]string, 0, len(members))
	for _, m := range members {
		if _, ok := allow[m]; ok {
			visible = append(visible, m)
		}
	}
	return visible, len(visible) > 0
}

// gateIntegrationMembers is the access check for an integration {id} read
// endpoint: it resolves the integration's members the caller may see and
// writes 404 (so the integration's existence isn't revealed) when they can
// see none. Returns the visible member set so the handler restricts every
// downstream count/summary to it. Fails open on a lookup error (logged),
// matching canSeeService's posture so a transient DB blip can't lock admins
// out.
func (h *Handlers) gateIntegrationMembers(w http.ResponseWriter, r *http.Request, integrationID uuid.UUID) ([]string, bool) {
	all, err := h.Catalog.IntegrationServices(r.Context(), integrationID)
	if err != nil {
		h.Logger.Warn("integration members lookup for access gate failed; allowing", "err", err, "integration", integrationID)
		return all, true
	}
	members, ok := h.visibleIntegrationMembers(r, integrationID, all)
	if !ok {
		httpserver.WriteError(w, http.StatusNotFound, "integration not found")
		return nil, false
	}
	return members, true
}

// visibleIntegrationMembers is the non-writing core of
// gateIntegrationMembers: which member services are in scope for this
// integration, and whether the caller may see the integration at all.
//
// Every integration-scoped read must go through this rather than
// filtering the member list directly, because filtering alone cannot
// see a DIRECT integration grant (issue #28). A caller granted the
// integration gets its whole member list — the integration IS a slice
// of their traffic, so reading it necessarily means reading some of
// their spans. That is not the same permission as reading the services
// themselves, and it must not extend to the sibling integrations those
// services also carry.
func (h *Handlers) visibleIntegrationMembers(r *http.Request, integrationID uuid.UUID, members []string) ([]string, bool) {
	granted, restricted := h.grantedIntegrations(r)
	if !restricted {
		return members, true
	}
	if _, ok := granted[integrationID]; ok {
		return members, true
	}
	return h.filterVisibleMembers(r, members)
}

// grantedIntegrations is the set of integrations the caller was granted
// DIRECTLY, and whether the caller is restricted at all (issue #28).
//
// restricted=false means an admin or a wildcard policy: no filtering
// applies and the set is meaningless. Fails open on error, matching the
// posture of the other visibility helpers, so a DB blip never hides data
// somebody is entitled to.
func (h *Handlers) grantedIntegrations(r *http.Request) (map[uuid.UUID]struct{}, bool) {
	ref, restricted := h.visibilityMember(r)
	if !restricted {
		return nil, false
	}
	set, wildcard, err := h.visibleIntegrationSet(r, ref)
	if err != nil {
		h.Logger.Warn("granted integrations resolve failed; allowing", "err", err)
		return nil, false
	}
	if wildcard {
		return nil, false
	}
	return set, true
}

// grantedIntegrationsForSignal is grantedIntegrations narrowed to the
// policies covering one signal, plus shared integrations (all-signal).
// restricted=false means the caller is unrestricted for the signal.
//
// grantedIntegrations ignores a policy's signals, which was harmless
// while an integration grant only ever reached messages. It now reaches
// metrics and logs too, so a grant narrowed to messages must not.
func (h *Handlers) grantedIntegrationsForSignal(r *http.Request, sig identity.Signal) (map[uuid.UUID]struct{}, bool) {
	ref, restricted := h.visibilityMember(r)
	if !restricted {
		return nil, false
	}
	sets, err := resolveOnce(r, memoAccessSets, func() (identity.AccessSets, error) {
		return h.Identity.ResolveAccessSetsMember(r.Context(), ref, middleware.Principal(r).OrgID, h.integrationExpander, h.systemExpander, h.serviceUniverse)
	})
	if err != nil {
		// Unlike the service filters this does not fail open: it only
		// ever ADDS reach, so failing to answer means adding none.
		h.Logger.Warn("signal integration grants resolve failed", "err", err, "signal", sig)
		return map[uuid.UUID]struct{}{}, true
	}
	if _, wildcard := sets.VisibleFor(sig); wildcard {
		return nil, false
	}
	return sets.IntegrationsFor(sig), true
}

// integrationSliceScope decides a metrics or logs read that names an
// integration (?integration=<name>) for a caller granted that
// integration directly, for this signal. ok=false means the grant does
// not apply and the caller's service grants decide as before.
//
// A grant of an integration used to reach its messages and nothing else:
// metrics and logs are emitted by a SERVICE, and a service can carry
// several integrations. But an integration's conditions apply to its
// metrics and logs exactly as they apply to its spans - one queue of a
// broker is `rabbitmq.queue.name` on every data point - so its slice of
// those signals is as much its own as its messages are. The read is
// scoped to that slice and nothing else: the member services, narrowed
// by the integration's conditions. On metrics and traceless logs a
// condition on a key the record lacks is skipped, so a service only this
// integration has reaches its own metrics; but on a service another
// integration shares, only records carrying one of the keys the conditions
// name reach the reader (SplitOnlyOnShared), so a flow told apart only by
// span attributes still reaches none of the shared service's metrics or
// logs, which is the case the old rule was right about.
//
// Fails CLOSED. If the members or the conditions cannot be loaded the
// read is empty: without the conditions the scope would be the member
// services' whole telemetry, the one thing this must never become.
func (h *Handlers) integrationSliceScope(r *http.Request, service string, sig identity.Signal) (policyResolution, [][]store.LogAttrFilter, bool) {
	name := strings.TrimSpace(r.URL.Query().Get("integration"))
	if name == "" || name == noIntegrationLabel {
		return policyResolution{}, nil, false
	}
	granted, restricted := h.grantedIntegrationsForSignal(r, sig)
	if !restricted || len(granted) == 0 {
		return policyResolution{}, nil, false
	}
	id, ok := h.integrationIDByName(r.Context(), name)
	if !ok {
		return policyResolution{}, nil, false
	}
	if _, ok := granted[id]; !ok {
		return policyResolution{}, nil, false
	}
	empty := policyResolution{EmptyAccess: true}
	members, err := h.Catalog.IntegrationServices(r.Context(), id)
	if err != nil {
		h.Logger.Warn("integration slice: members failed", "err", err, "integration", id)
		return empty, nil, true
	}
	if len(members) == 0 {
		return empty, nil, true
	}
	// The members' slice, plus the integration's sources of this signal
	// (#43): a grant on "Order sync" reaches the broker's orders queue,
	// never the broker's other queues.
	svcs, groups, err := h.integrationSignalScope(r.Context(), id, members, sig)
	if err != nil {
		h.Logger.Warn("integration slice: scope failed", "err", err, "integration", id)
		return empty, nil, true
	}
	shared, err := h.sharedMembers(r.Context(), id, members)
	if err != nil {
		h.Logger.Warn("integration slice: shared members failed", "err", err, "integration", id)
		return empty, nil, true
	}
	return applyAllowlist(service, svcs, svcs, true), SplitOnlyOnShared(groups, members, shared), true
}

// resolveSignalRead is the access decision for a metrics or logs read:
// through an integration the caller was granted, that integration's
// slice; otherwise the caller's services for the signal, as before.
// integGroups is what integrationFilter returned, used on the second
// path. The groups returned are the ones the query must apply.
func (h *Handlers) resolveSignalRead(r *http.Request, service string, serviceIn []string, integGroups [][]store.LogAttrFilter, sig identity.Signal) (policyResolution, [][]store.LogAttrFilter) {
	if pf, groups, ok := h.integrationSliceScope(r, service, sig); ok {
		return pf, groups
	}
	return h.resolveServiceFilterSignal(r, service, serviceIn, sig), integGroups
}

// canSeeIntegration reports whether the caller may see one integration.
//
// Two independent routes in (issue #28):
//
//   - the integration was granted directly, which is the case that used
//     to be impossible to express — the grant was lowered to member
//     service names on the way in, and from there it was
//     indistinguishable from a grant of every sibling integration on the
//     same runtime;
//   - a member service is visible in its own right, which still implies
//     its integrations: if you may read the service outright there is
//     nothing in them you could not already see.
//
// Fails open on lookup error, same as the gate.
func (h *Handlers) canSeeIntegration(r *http.Request, integrationID uuid.UUID) bool {
	granted, restricted := h.grantedIntegrations(r)
	if !restricted {
		return true
	}
	if _, ok := granted[integrationID]; ok {
		return true
	}
	all, err := h.Catalog.IntegrationServices(r.Context(), integrationID)
	if err != nil {
		h.Logger.Warn("integration visibility check failed; allowing", "err", err, "integration", integrationID)
		return true
	}
	_, anyVisible := h.filterVisibleMembers(r, all)
	return anyVisible
}

// canSeeSystemID is canSeeSystem for a caller holding only the id — the
// alert paths, which read a rule's system_id without loading the system.
//
// Semantics match canSeeSystem deliberately, including the memberless
// case: an unrestricted caller sees every system, and a restricted one
// sees only systems carrying a member they can see (issue #32).
//
// A memberless system used to be visible to EVERYONE, on the reasoning
// that there is no telemetry behind it to leak. Its name leaks, and
// names describe the estate — a reader scoped to one integration could
// enumerate every system in the cell and read what each is called.
func (h *Handlers) canSeeSystemID(r *http.Request, systemID uuid.UUID) bool {
	// The unrestricted check comes FIRST: an admin must keep seeing a
	// system with no members yet, which is every system for the moment
	// after it is created.
	if _, restricted := h.visibilityMember(r); !restricted {
		return true
	}
	members, err := h.Catalog.SystemMemberNames(r.Context(), middleware.OrgID(r), systemID)
	if err != nil {
		h.Logger.Warn("system visibility check failed; allowing", "err", err, "system", systemID)
		return true
	}
	if len(members) == 0 {
		return false
	}
	_, anyVisible := h.filterVisibleMembers(r, members)
	return anyVisible
}

// canSeeAlertTarget reports whether the caller may see an alert /
// failing health check bound to the given target. Service-, integration-
// and system-bound checks are gated by the *telemetry* visibility
// boundary (canSeeService / canSeeIntegration / canSeeSystem) — a
// service-scoped health check with no team must not leak to someone who
// can't see the service. Global (unbound) checks carry no service data,
// so they fall back to the team-ownership filter applied by the caller.
//
// Order matches the evaluators' resolution precedence (system →
// integration → service), so what a caller is allowed to see is decided
// by the same scope the check actually evaluates over.
func (h *Handlers) canSeeAlertTarget(r *http.Request, serviceName string, integrationID, systemID *uuid.UUID) bool {
	if systemID != nil {
		return h.canSeeSystemID(r, *systemID)
	}
	if integrationID != nil {
		return h.canSeeIntegration(r, *integrationID)
	}
	if serviceName != "" {
		return h.canSeeService(r, serviceName)
	}
	return true
}

// attrFilterFromMatcher converts an integration matcher (e.g. producer = ttf,
// or service.name = order-gateway) into a ClickHouse attribute predicate. A
// service.name matcher carries Key "service.name", which attrClauseIn compiles
// against the indexed ServiceName column — so it scopes a rule to its service.
// AttrGroupsFromMatchers turns an integration's matchers into the DNF
// predicate its telemetry queries carry: a list of groups (by
// match_group), each a list of filters ANDed together.
//
// Exported because the ALERT EVALUATORS need the identical predicate.
// An integration is not just its member services — service.name decides
// MEMBERSHIP, and every other matcher is a row-level predicate narrowing
// which of that service's traces belong to it. Two integrations can share
// one service and own disjoint slices of its traffic, which is exactly
// the shape a Node-RED cell has: one service, one integration per flow.
//
// A check that counts by member service alone therefore sees the OTHER
// flow's traffic and calls the silent one healthy. That is how a
// low-traffic check on an integration with zero traces of its own stayed
// quiet while a sibling integration on the same service was busy.
// mode decides how the groups COMBINE: the union they have always been,
// or every group within one trace (see integrations.RuleMatch). It rides
// on each filter because the predicate travels as a plain group list
// through every store call that carries it.
func AttrGroupsFromMatchers(matchers []integrations.Matcher, mode integrations.RuleMatch) [][]store.LogAttrFilter {
	byGroup := map[int][]store.LogAttrFilter{}
	order := make([]int, 0)
	for _, m := range matchers {
		if _, ok := byGroup[m.MatchGroup]; !ok {
			order = append(order, m.MatchGroup)
		}
		f := attrFilterFromMatcher(m)
		f.RequireAllGroups = mode.RequiresAll()
		// Which member the group belongs to (#39): "all" requires one
		// group per member, not every group.
		member := m.MemberID()
		f.Member = &member
		byGroup[m.MatchGroup] = append(byGroup[m.MatchGroup], f)
	}
	if len(order) == 0 {
		return nil
	}
	sort.Ints(order)
	out := make([][]store.LogAttrFilter, 0, len(order))
	for _, g := range order {
		out = append(out, byGroup[g])
	}
	return out
}

func attrFilterFromMatcher(m integrations.Matcher) store.LogAttrFilter {
	op := store.AttrOpEq
	switch m.Operator {
	case integrations.OperatorPrefix:
		op = store.AttrOpStartsWith
	case integrations.OperatorSuffix:
		op = store.AttrOpEndsWith
	case integrations.OperatorContains:
		op = store.AttrOpContains
	case integrations.OperatorRegex:
		op = store.AttrOpMatches
	case integrations.OperatorNotEquals:
		op = store.AttrOpNeq
	case integrations.OperatorNotContains:
		op = store.AttrOpNotContains
	case integrations.OperatorExists:
		op = store.AttrOpExists
	case integrations.OperatorNotExists:
		op = store.AttrOpNotExists
	}
	return store.LogAttrFilter{Key: m.Attribute, Op: op, Value: m.Value, Descendants: m.IncludeDescendants}
}

// integrationGroups returns an integration's matchers as a DNF predicate: a
// list of groups (by match_group), each a list of filters. Within a group the
// filters are AND-ed; the groups are OR-ed. ALL matchers participate —
// including service.name, which compiles against the ServiceName column (see
// attrClauseIn). That's what makes per-service rules work: a group like
// [service.name=A, producer=B] scopes the attribute condition to service A,
// and groups for other services are OR-ed alongside it. Threaded onto every
// query scoped to the integration (Messages / Logs / Metrics / Errors / Flow).
// Returns nil when the integration has no matchers.
//
// Note: a service.name=X matcher still independently drives membership via
// IsServiceMatcher (ServicesForIntegration), which gates visibility and the
// member/flow lists; the DNF refines per-service within that membership.
func (h *Handlers) integrationGroups(ctx context.Context, integrationID uuid.UUID) [][]store.LogAttrFilter {
	matchers, err := h.Integrations.MatchersForIntegration(ctx, integrationID)
	if err != nil {
		h.Logger.Warn("integration groups: load matchers failed", "err", err, "integration", integrationID)
		return nil
	}
	mode, err := h.Integrations.RuleMatchForIntegration(ctx, integrationID)
	if err != nil {
		// Fail to the union rather than to nothing: the wrong answer
		// here is a wider slice, not an empty page.
		h.Logger.Warn("integration groups: load rule match failed", "err", err, "integration", integrationID)
	}
	// A request reading one environment (#40) narrows every group to it.
	// Here, so every read that already honours the integration's slice
	// follows the environment without being taught about it.
	return withRequestEnvironment(ctx, AttrGroupsFromMatchers(matchers, mode))
}

// resolveFacets applies a service's manual overrides to its
// auto-detected facet set and returns the effective facets in registry
// declaration order:
//
//	effective = (auto ∪ includes) − excludes
//
// Each result is tagged "manual" when it's present only because of an
// include override, otherwise "auto". The always-on core facet is never
// removed, even if an exclude override names it.
func (h *Handlers) resolveFacets(allFacets, autoMatched []servicetypes.ServiceFacet, ov facetoverrides.Set) []resolvedFacet {
	auto := make(map[string]bool, len(autoMatched))
	for _, f := range autoMatched {
		auto[f.Slug] = true
	}
	out := make([]resolvedFacet, 0, len(autoMatched))
	for _, f := range allFacets {
		isAuto := auto[f.Slug]
		included := ov.Include[f.Slug]
		excluded := ov.Exclude[f.Slug] && f.Slug != servicetypes.CoreSlug
		if !((isAuto || included) && !excluded) {
			continue
		}
		source := FacetSourceAuto
		if !isAuto && included {
			source = FacetSourceManual
		}
		out = append(out, resolvedFacet{facet: f, source: source})
	}
	return out
}

// Mount registers the API routes on the given mux.
func (h *Handlers) Mount(mux *http.ServeMux) {
	h.mux = mux
	mux.HandleFunc("GET /api/v1/license", h.licenseStatus)
	mux.HandleFunc("GET /api/v1/services", h.listServices)
	mux.HandleFunc("GET /api/v1/systems", h.listSystems)
	mux.HandleFunc("GET /api/v1/systems/{id}", h.getSystem)
	mux.HandleFunc("POST /api/v1/systems", h.writeAnywhere(h.createSystem))
	mux.HandleFunc("PUT /api/v1/systems/{id}", h.writeAnywhere(h.requireManageSystem(h.updateSystem)))
	mux.HandleFunc("DELETE /api/v1/systems/{id}", h.writeAnywhere(h.requireManageSystem(h.deleteSystem)))
	// Gated like the delete it describes: only someone who may delete the
	// system needs to know what the delete takes with it.
	mux.HandleFunc("GET /api/v1/systems/{id}/delete-impact", h.writeAnywhere(h.requireManageSystem(h.systemDeleteImpact)))
	mux.HandleFunc("POST /api/v1/systems/{id}/services", h.writeAnywhere(h.requireManageSystem(h.attachSystemService)))
	mux.HandleFunc("DELETE /api/v1/systems/{id}/services/{name}", h.writeAnywhere(h.requireManageSystem(h.detachSystemService)))
	mux.HandleFunc("PUT /api/v1/systems/{id}/links", h.writeAnywhere(h.requireManageSystem(h.putSystemLinks)))
	// Resource sharing (RBAC v2 phase 3, EE): viewer-only grants of one
	// integration/system to a user or group. Sharer must manage the
	// resource (gated in-handler); entitlement-gated at the route.
	if h.AuthMW != nil {
		shareEE := func(next http.HandlerFunc) http.HandlerFunc {
			return h.AuthMW.Require(h.requireFeature(license.FeatureRBACAdvanced, next))
		}
		mux.HandleFunc("GET /api/v1/integrations/{id}/shares",
			shareEE(h.listShares(identity.ShareIntegration, h.integrationInOrg)))
		mux.HandleFunc("POST /api/v1/integrations/{id}/shares",
			shareEE(h.createShare(identity.ShareIntegration, h.integrationInOrg, h.integrationDisplayName)))
		mux.HandleFunc("DELETE /api/v1/integrations/{id}/shares/{shareId}",
			shareEE(h.deleteShare(identity.ShareIntegration, h.integrationInOrg)))
		mux.HandleFunc("GET /api/v1/systems/{id}/shares",
			shareEE(h.listShares(identity.ShareSystem, h.systemInOrg)))
		mux.HandleFunc("POST /api/v1/systems/{id}/shares",
			shareEE(h.createShare(identity.ShareSystem, h.systemInOrg, h.systemDisplayName)))
		mux.HandleFunc("DELETE /api/v1/systems/{id}/shares/{shareId}",
			shareEE(h.deleteShare(identity.ShareSystem, h.systemInOrg)))
	}

	// Resource ⇄ group attachment (RBAC v2 phase 1): the CE-facing "which
	// groups can view this" surface. Reads open to members; writes admin.
	// Not entitlement-gated — see handlers_resource_groups.go.
	if h.AuthMW != nil {
		mux.HandleFunc("GET /api/v1/systems/{id}/groups", h.listSystemGroups)
		mux.HandleFunc("PUT /api/v1/systems/{id}/groups",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.putSystemGroups))
		mux.HandleFunc("GET /api/v1/integrations/{id}/groups", h.listIntegrationGroups)
		mux.HandleFunc("PUT /api/v1/integrations/{id}/groups",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.putIntegrationGroups))
	}

	mux.HandleFunc("GET /api/v1/systems/{id}/metadata", h.getSystemMetadata)
	mux.HandleFunc("PUT /api/v1/systems/{id}/metadata", h.writeAnywhere(h.requireManageSystem(h.putSystemMetadata)))

	// Remote MCP transport (Streamable HTTP) — authed (Bearer); tools
	// re-dispatch over loopback so they reuse the REST + RBAC. Served on the
	// app URL behind the proxy. GET and DELETE are registered only so the
	// 405 they must return can explain itself; see handlers_mcp.go.
	mux.HandleFunc("POST /api/v1/mcp", h.mcpEndpoint)
	mux.HandleFunc("GET /api/v1/mcp", h.mcpStreamEndpoint)
	mux.HandleFunc("DELETE /api/v1/mcp", h.mcpDeleteEndpoint)

	// OAuth 2.1 authorization server for the MCP endpoint (public; skip-listed
	// in main). Lets OAuth-only MCP connectors (Claude remote / Cowork) connect.
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", h.oauthProtectedResource)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/api/v1/mcp", h.oauthProtectedResource)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", h.oauthASMetadata)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server/api/v1/mcp", h.oauthASMetadata)
	mux.HandleFunc("GET /.well-known/openid-configuration", h.oauthASMetadata)
	mux.HandleFunc("POST /api/v1/oauth/register", h.oauthRegister)
	mux.HandleFunc("GET /api/v1/oauth/authorize", h.oauthAuthorize)
	mux.HandleFunc("POST /api/v1/oauth/authorize", h.oauthAuthorizeDecision)
	mux.HandleFunc("POST /api/v1/oauth/token", h.oauthToken)

	mux.HandleFunc("POST /api/v1/systems/{id}/apply-template", h.writeAnywhere(h.requireManageSystem(h.applySystemTemplateAll)))
	// Public status badges: the SVG is PUBLIC (skip-listed in main.go) and
	// renders only for opted-in entities. Publishing one exposes an entity's
	// health with NO auth, so the toggles are gated like the entity's other
	// edits — writeService = org editor+ (RequireRole CanWrite), and for the
	// service route it also enforces per-service visibility (canSeeService),
	// so an editor can't publish a service outside their group scope. This is
	// stricter than the old RequireWriteAnywhere, which let a group-editor
	// (org-viewer) publish any service in the org.
	mux.HandleFunc("GET /api/v1/badges/{kind}/{id}", h.badgeSVG)
	mux.HandleFunc("PUT /api/v1/integrations/{id}/badge", h.writeService(h.putIntegrationBadge))
	mux.HandleFunc("PUT /api/v1/integrations/{id}/message-columns", h.writeService(h.putIntegrationMessageColumns))
	mux.HandleFunc("PUT /api/v1/integrations/{id}/message-filters", h.writeService(h.putIntegrationMessageFilters))
	// Environments (issue #40).
	mux.HandleFunc("GET /api/v1/integrations/{id}/environments", h.integrationEnvironments)
	mux.HandleFunc("PUT /api/v1/integrations/{id}/declared-environments", h.writeService(h.putDeclaredEnvironments))
	mux.HandleFunc("PUT /api/v1/integrations/{id}/error-notifications", h.writeService(h.putErrorNotifications))
	mux.HandleFunc("GET /api/v1/environments", h.listEnvironments)
	mux.HandleFunc("PUT /api/v1/systems/{id}/badge", h.writeService(h.putSystemBadge))
	mux.HandleFunc("PUT /api/v1/services/{name}/badge", h.writeService(h.putServiceBadge))
	mux.HandleFunc("GET /api/v1/errors", h.errorsFeed)
	mux.HandleFunc("GET /api/v1/unhealthy", h.unhealthyFeed)
	mux.HandleFunc("GET /api/v1/digest", h.getDigest)
	mux.HandleFunc("POST /api/v1/digest/seen", h.markDigestSeen)
	mux.HandleFunc("GET /api/v1/services/{name}", h.gateServiceRoute(h.serviceDetail))
	// The environments a service ran in (#40), for its page's picker.
	mux.HandleFunc("GET /api/v1/services/{name}/environments", h.gateServiceRoute(h.serviceEnvironments))
	mux.HandleFunc("GET /api/v1/services/{name}/widgets", h.gateServiceRoute(h.serviceWidgets))
	mux.HandleFunc("GET /api/v1/services/{name}/traces", h.gateServiceRoute(h.serviceTraces))
	mux.HandleFunc("GET /api/v1/services/{name}/neighbors", h.gateServiceRoute(h.serviceNeighbors))

	// Ingested OTLP logs + metrics for a service. These are the raw
	// telemetry browse endpoints; distinct from the custom-metrics
	// threshold endpoints under /metrics. See handlers_logs.go and
	// handlers_otlp_metrics.go.
	mux.HandleFunc("GET /api/v1/services/{name}/logs", h.gateServiceRoute(h.listServiceLogs))
	mux.HandleFunc("GET /api/v1/services/{name}/metric-names", h.gateServiceRoute(h.listServiceMetricNames))
	mux.HandleFunc("GET /api/v1/services/{name}/metric-series", h.gateServiceRoute(h.serviceMetricSeries))

	// Facet attribute mappings — user-defined rules that classify a
	// service into the built-in I/O facets when io.kind / io.role
	// aren't emitted on spans. See handlers_facet_mappings.go.
	mux.HandleFunc("GET /api/v1/services/{name}/facet-mappings", h.gateServiceRoute(h.listFacetMappings))
	mux.HandleFunc("POST /api/v1/services/{name}/facet-mappings", h.writeService(h.createFacetMapping))
	mux.HandleFunc("DELETE /api/v1/services/{name}/facet-mappings/{id}", h.writeService(h.deleteFacetMapping))

	// Manual facet overrides — direct human include/exclude decisions
	// layered on top of auto-detection, for facets the OTLP data can't
	// express. See handlers_facet_overrides.go.
	mux.HandleFunc("GET /api/v1/services/{name}/facet-overrides", h.gateServiceRoute(h.getFacetOverrides))
	mux.HandleFunc("PUT /api/v1/services/{name}/facet-overrides", h.writeService(h.putFacetOverrides))
	mux.HandleFunc("GET /api/v1/search", h.search)
	mux.HandleFunc("GET /api/v1/global-search", h.globalSearch)
	mux.HandleFunc("GET /api/v1/traces/{traceId}", h.traceDetail)
	mux.HandleFunc("GET /api/v1/traces/{traceId}/chain", h.traceChain)

	mux.HandleFunc("GET /api/v1/service-facets", h.listServiceFacets)
	mux.HandleFunc("GET /api/v1/service-facets/{slug}", h.getServiceFacet)
	// Custom facet management (create / rename / delete) — editor+.
	if h.AuthMW != nil {
		mux.HandleFunc("POST /api/v1/service-facets", h.AuthMW.RequireRole(identity.Role.CanWrite, h.createServiceFacet))
		mux.HandleFunc("PUT /api/v1/service-facets/{slug}", h.AuthMW.RequireRole(identity.Role.CanWrite, h.updateServiceFacet))
		mux.HandleFunc("DELETE /api/v1/service-facets/{slug}", h.AuthMW.RequireRole(identity.Role.CanWrite, h.deleteServiceFacet))
	}

	// "Show on service page" health-check value tiles, and the external
	// push endpoint for pushed-source health checks (custom metrics are
	// unified into health checks — see package alerting).
	mux.HandleFunc("GET /api/v1/services/{name}/readings", h.gateServiceRoute(h.serviceReadings))
	mux.HandleFunc("POST /api/v1/services/{name}/health-checks/{id}/value", h.gateServiceRoute(h.pushHealthCheckValue))
	// "Clear errors" acknowledgement: mark a service's current failures
	// reviewed (POST) or undo it (DELETE). Visibility-gated like the rest
	// of the per-service surface.
	mux.HandleFunc("POST /api/v1/services/{name}/clear-errors", h.writeService(h.clearServiceErrors))
	mux.HandleFunc("DELETE /api/v1/services/{name}/clear-errors", h.writeService(h.unclearServiceErrors))

	mux.HandleFunc("GET /api/v1/integrations", h.listIntegrations)
	// The deferred half of the list: the numbers, a batch of ids at a
	// time, so a cell with many integrations renders at once and fills.
	mux.HandleFunc("GET /api/v1/integrations/stats", h.integrationStats)
	mux.HandleFunc("GET /api/v1/integrations/{id}", h.getIntegration)
	mux.HandleFunc("GET /api/v1/integrations/{id}/span-names", h.integrationSpanNames)
	mux.HandleFunc("GET /api/v1/integrations/{id}/attribute-keys", h.integrationAttributeKeys)
	mux.HandleFunc("GET /api/v1/integrations/{id}/attribute-values", h.integrationAttributeValues)
	mux.HandleFunc("GET /api/v1/integrations/{id}/flow", h.integrationFlow)
	mux.HandleFunc("GET /api/v1/integrations/{id}/error-breakdown", h.integrationErrorBreakdown)
	// Org-wide service topology graph (visibility-filtered inside the handler).
	mux.HandleFunc("GET /api/v1/topology", h.topologyGraph)
	// Metadata relationship graph: integrations ↔ metadata values + tags.
	mux.HandleFunc("GET /api/v1/metadata-graph", h.metadataGraph)
	// Mutations (create / rename / delete / matcher edits) require editor+
	// — org-wide or in any group (RequireWriteAnywhere, same gate as
	// dashboards + alerts). Viewers are read-only.
	if h.AuthMW != nil {
		mux.HandleFunc("POST /api/v1/integrations", h.writeAnywhere(h.createIntegration))
		// What a draft rule would match, for the editor's live line.
		// Same write gate as creating one: it is a step in that flow,
		// and it reads telemetry within the caller's own reach.
		mux.HandleFunc("POST /api/v1/integrations/preview", h.writeAnywhere(h.previewIntegrationRules))
		// Cloning is a create whose content comes from an existing row, so
		// it needs BOTH gates: the right to create, and full manage rights
		// over the source (canSee passes on one visible member).
		mux.HandleFunc("POST /api/v1/integrations/{id}/clone",
			h.writeAnywhere(h.requireManageIntegration(h.cloneIntegration)))
		mux.HandleFunc("PUT /api/v1/integrations/{id}", h.writeAnywhere(h.requireManageIntegration(h.updateIntegration)))
		mux.HandleFunc("DELETE /api/v1/integrations/{id}", h.writeAnywhere(h.requireManageIntegration(h.deleteIntegration)))
		// Gated like the delete it describes.
		mux.HandleFunc("GET /api/v1/integrations/{id}/delete-impact", h.writeAnywhere(h.requireManageIntegration(h.integrationDeleteImpact)))
		mux.HandleFunc("POST /api/v1/integrations/{id}/matchers", h.writeAnywhere(h.requireManageIntegration(h.addMatcher)))
		mux.HandleFunc("PUT /api/v1/integrations/{id}/matchers", h.writeAnywhere(h.requireManageIntegration(h.replaceMatchers)))
		mux.HandleFunc("DELETE /api/v1/integrations/{id}/matchers/{matcherId}", h.writeAnywhere(h.requireManageIntegration(h.removeMatcher)))
		mux.HandleFunc("DELETE /api/v1/integrations/{id}/services/{name}", h.writeAnywhere(h.requireManageIntegration(h.removeServiceFromIntegration)))
	} else {
		mux.HandleFunc("POST /api/v1/integrations", h.createIntegration)
		mux.HandleFunc("POST /api/v1/integrations/preview", h.previewIntegrationRules)
		mux.HandleFunc("POST /api/v1/integrations/{id}/clone", h.cloneIntegration)
		mux.HandleFunc("PUT /api/v1/integrations/{id}", h.updateIntegration)
		mux.HandleFunc("DELETE /api/v1/integrations/{id}", h.deleteIntegration)
		mux.HandleFunc("GET /api/v1/integrations/{id}/delete-impact", h.integrationDeleteImpact)
		mux.HandleFunc("POST /api/v1/integrations/{id}/matchers", h.addMatcher)
		mux.HandleFunc("PUT /api/v1/integrations/{id}/matchers", h.replaceMatchers)
		mux.HandleFunc("DELETE /api/v1/integrations/{id}/matchers/{matcherId}", h.removeMatcher)
		mux.HandleFunc("DELETE /api/v1/integrations/{id}/services/{name}", h.removeServiceFromIntegration)
	}

	// Global OTLP logs + metrics browse pages (across all services).
	// See handlers_logs.go and handlers_otlp_metrics.go.
	mux.HandleFunc("GET /api/v1/logs", h.listLogs)
	mux.HandleFunc("GET /api/v1/log-services", h.logServices)
	mux.HandleFunc("GET /api/v1/log-fields", h.logFields)
	mux.HandleFunc("GET /api/v1/log-attributes/{key}/values", h.logAttrValues)
	mux.HandleFunc("GET /api/v1/logs/volume", h.logVolume)
	mux.HandleFunc("GET /api/v1/logs/groups", h.logGroups)
	mux.HandleFunc("GET /api/v1/logs/{id}", h.getLog)
	mux.HandleFunc("GET /api/v1/metric-names", h.listMetricCatalog)
	mux.HandleFunc("GET /api/v1/metric-series", h.listMetricSeries)
	// Metric explorer: rich catalog (sparkline table) + attribute picker.
	// See handlers_metrics_explorer.go.
	mux.HandleFunc("GET /api/v1/metric-catalog", h.metricCatalog)
	// Usage report (Settings → Reports): what share of each signal is
	// unwatched by any rule + what it costs — admin-only for now.
	mux.HandleFunc("GET /api/v1/reports/usage",
		h.AuthMW.RequireRole(identity.Role.CanAdmin, h.usageReport))
	mux.HandleFunc("GET /api/v1/metric-fields", h.metricFields)
	mux.HandleFunc("GET /api/v1/metric-attributes/{key}/values", h.metricAttributeValues)
	mux.HandleFunc("GET /api/v1/metric-groups", h.metricGroups)

	// Usage report: ingested telemetry volume per service (org-admin only).
	// See handlers_usage.go.
	mux.HandleFunc("GET /api/v1/usage/volume", h.AuthMW.RequireRole(identity.Role.CanAdmin, h.usageVolume))

	// Alert rules + notification channels. See handlers_alerts.go.
	// Reads stay open; ALL mutations (create/update/delete of rules and
	// channels) require editor+ ("contributor") via RequireWriteAnywhere
	// (G6): editor in the org OR in any group they belong to. This is the
	// floor for "who can set up notification channels and alert rules".
	// (Trace-completion rule mutations stay admin-gated; see below.)
	mux.HandleFunc("GET /api/v1/alert-rules", h.listAlertRules)
	mux.HandleFunc("POST /api/v1/alert-rules/preview", h.previewAlertRule)
	mux.HandleFunc("POST /api/v1/alert-rules/backtest", h.backtestAlertRule)
	mux.HandleFunc("GET /api/v1/alert-rules/{id}", h.getAlertRule)
	mux.HandleFunc("GET /api/v1/alert-instances", h.listAlertInstances)
	mux.HandleFunc("GET /api/v1/alert-deliveries", h.listAlertDeliveries)
	// Re-queue one the cell gave up on. A write, so it goes through the
	// same gate as changing a channel.
	mux.HandleFunc("POST /api/v1/alert-deliveries/{id}/retry", h.writeAnywhere(h.retryAlertDelivery))
	mux.HandleFunc("GET /api/v1/notification-channels", h.listChannels)
	// Alert template preview (renders a sample notification) + org-default
	// email template — preview is read-only; the default-template GET too.
	mux.HandleFunc("POST /api/v1/alert-templates/preview", h.previewAlertTemplate)
	// Notification profiles (per-team / org-wide behaviour + channels).
	mux.HandleFunc("GET /api/v1/notification-profiles", h.listNotificationProfiles)
	// Who checks reach, without the channels' credentials or addresses.
	mux.HandleFunc("GET /api/v1/notification-routing", h.notificationRouting)
	mux.HandleFunc("GET /api/v1/integrations/{id}/notification-profile", h.getIntegrationProfile)
	if h.AuthMW != nil {
		mux.HandleFunc("POST /api/v1/notification-profiles", h.AuthMW.RequireRole(identity.Role.CanWrite, h.createNotificationProfile))
		mux.HandleFunc("PUT /api/v1/notification-profiles/{id}", h.AuthMW.RequireRole(identity.Role.CanWrite, h.updateNotificationProfile))
		mux.HandleFunc("DELETE /api/v1/notification-profiles/{id}", h.AuthMW.RequireRole(identity.Role.CanWrite, h.deleteNotificationProfile))
		mux.HandleFunc("PUT /api/v1/notification-profiles/{id}/channels", h.AuthMW.RequireRole(identity.Role.CanWrite, h.setNotificationProfileChannels))
		mux.HandleFunc("PUT /api/v1/integrations/{id}/notification-profile", h.writeAnywhere(h.requireManageIntegration(h.assignIntegrationProfile)))
		mux.HandleFunc("POST /api/v1/alert-instances/{id}/acknowledge", h.writeAnywhere(h.acknowledgeAlertInstance))
		mux.HandleFunc("POST /api/v1/alert-instances/{id}/resolve", h.writeAnywhere(h.resolveAlertInstance))
		mux.HandleFunc("POST /api/v1/alert-rules", h.writeAnywhere(h.createAlertRule))
		mux.HandleFunc("PUT /api/v1/alert-rules/{id}", h.writeAnywhere(h.updateAlertRule))
		mux.HandleFunc("DELETE /api/v1/alert-rules/{id}", h.writeAnywhere(h.deleteAlertRule))
		mux.HandleFunc("POST /api/v1/notification-channels", h.AuthMW.RequireRole(identity.Role.CanWrite, h.createChannel))
		mux.HandleFunc("PUT /api/v1/notification-channels/{id}", h.AuthMW.RequireRole(identity.Role.CanWrite, h.updateChannel))
		mux.HandleFunc("DELETE /api/v1/notification-channels/{id}", h.AuthMW.RequireRole(identity.Role.CanWrite, h.deleteChannel))
		mux.HandleFunc("POST /api/v1/notification-channels/{id}/test", h.AuthMW.RequireRole(identity.Role.CanWrite, h.testChannel))
	} else {
		mux.HandleFunc("POST /api/v1/notification-profiles", h.createNotificationProfile)
		mux.HandleFunc("PUT /api/v1/notification-profiles/{id}", h.updateNotificationProfile)
		mux.HandleFunc("DELETE /api/v1/notification-profiles/{id}", h.deleteNotificationProfile)
		mux.HandleFunc("PUT /api/v1/notification-profiles/{id}/channels", h.setNotificationProfileChannels)
		mux.HandleFunc("PUT /api/v1/integrations/{id}/notification-profile", h.assignIntegrationProfile)
		mux.HandleFunc("POST /api/v1/alert-rules", h.createAlertRule)
		mux.HandleFunc("PUT /api/v1/alert-rules/{id}", h.updateAlertRule)
		mux.HandleFunc("DELETE /api/v1/alert-rules/{id}", h.deleteAlertRule)
		mux.HandleFunc("POST /api/v1/notification-channels", h.createChannel)
		mux.HandleFunc("PUT /api/v1/notification-channels/{id}", h.updateChannel)
		mux.HandleFunc("DELETE /api/v1/notification-channels/{id}", h.deleteChannel)
		mux.HandleFunc("POST /api/v1/notification-channels/{id}/test", h.testChannel)
	}

	// Per-org OTLP ingest keys. Listing is open to any authed org member;
	// minting/revoking is admin-only (a leaked key lets anyone write
	// telemetry as the org). See handlers_ingest_keys.go.
	// Which collector generated snippets target. Readable by anyone who
	// can see a snippet: the YAML is not interpretable without it.
	// Suggested integrations from the call graph. Deterministic, so a
	// cell with no agent attached still gets them.
	mux.HandleFunc("GET /api/v1/integration-candidates", h.integrationCandidates)
	// What the caller can reach, for the navigation (issue #30). A hint
	// for the UI; the gates elsewhere remain the boundary.
	mux.HandleFunc("GET /api/v1/me/navigation", h.getNavigation)
	mux.HandleFunc("GET /api/v1/collector-target", h.getCollectorTarget)
	mux.HandleFunc("GET /api/v1/services/{name}/collector-target",
		h.gateServiceRoute(h.getServiceCollectorTarget))
	mux.HandleFunc("GET /api/v1/ingest-keys", h.listIngestKeys)
	// Collector management over OpAMP (Beta), when the cell turns it on.
	// Reads are scoped to the caller's teams; tokens are managed by the
	// team's admins and org admins. See handlers_collectors.go.
	if h.Collectors != nil {
		mux.HandleFunc("GET /api/v1/collectors", h.listCollectors)
		mux.HandleFunc("GET /api/v1/collectors/{id}", h.getCollector)
		mux.HandleFunc("GET /api/v1/collectors/{id}/configs/{version}", h.getCollectorConfig)
		mux.HandleFunc("DELETE /api/v1/collectors/{id}", h.blockDemo(h.deleteCollector))
		// Stage 2: sending a configuration. Open core: the owner team's
		// editors and admins, and org admins, send directly; a CI pipeline
		// uses the same route with a service account token. Enterprise
		// (advisor): a team can require approval (the send becomes a
		// proposal), and an applied configuration can be restored.
		mux.HandleFunc("POST /api/v1/collectors/{id}/validate", h.validateCollectorConfig)
		mux.HandleFunc("GET /api/v1/collectors/{id}/deployments", h.listCollectorDeployments)
		mux.HandleFunc("POST /api/v1/collectors/{id}/deployments", h.blockDemo(h.createCollectorDeployment))
		mux.HandleFunc("GET /api/v1/collectors/{id}/deployments/{dep}/diff", h.collectorDeploymentDiff)
		// A trim from the Trim ingestion panels as a change to collectors
		// the caller may change. See handlers_collector_trim.go.
		mux.HandleFunc("POST /api/v1/collectors/trim", h.listTrimCollectors)
		mux.HandleFunc("POST /api/v1/collectors/{id}/trim", h.previewTrimCollectorChange)
		mux.HandleFunc("GET /api/v1/collectors/{id}/volume", h.requireFeature(license.FeatureAdvisor, h.collectorVolume))
		mux.HandleFunc("GET /api/v1/collectors/{id}/stamp", h.requireFeature(license.FeatureAdvisor, h.previewCollectorStamp))
		mux.HandleFunc("PUT /api/v1/collectors/{id}/owner", h.blockDemo(h.setCollectorOwner))
		mux.HandleFunc("POST /api/v1/collectors/{id}/drift/accept", h.blockDemo(h.acceptCollectorDrift))
		mux.HandleFunc("POST /api/v1/collectors/{id}/deployments/{dep}/end", h.requireFeature(license.FeatureAdvisor, h.blockDemo(h.endCollectorDeployment)))
		mux.HandleFunc("GET /api/v1/collectors/{id}/deployments/{dep}/effect", h.requireFeature(license.FeatureAdvisor, h.collectorDeploymentEffect))
		mux.HandleFunc("POST /api/v1/collectors/{id}/deployments/{dep}/rollback", h.requireFeature(license.FeatureAdvisor, h.blockDemo(h.rollbackCollectorDeployment)))
		mux.HandleFunc("GET /api/v1/settings/groups/{id}/collector-settings", h.getCollectorTeamSettings)
		mux.HandleFunc("PUT /api/v1/settings/groups/{id}/collector-settings", h.requireFeature(license.FeatureAdvisor, h.blockDemo(h.putCollectorTeamSettings)))
		mux.HandleFunc("GET /api/v1/collector-teams", h.listCollectorTeams)
		mux.HandleFunc("GET /api/v1/settings/groups/{id}/collector-tokens", h.listCollectorTokens)
		mux.HandleFunc("POST /api/v1/settings/groups/{id}/collector-tokens", h.blockDemo(h.createCollectorToken))
		mux.HandleFunc("POST /api/v1/settings/groups/{id}/collector-tokens/{token}/regenerate", h.blockDemo(h.regenerateCollectorToken))
		mux.HandleFunc("DELETE /api/v1/settings/groups/{id}/collector-tokens/{token}", h.blockDemo(h.revokeCollectorToken))
	}
	if h.AuthMW != nil {
		mux.HandleFunc("PATCH /api/v1/collector-target",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.patchCollectorTarget))
		mux.HandleFunc("PATCH /api/v1/services/{name}/collector-target",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.patchServiceCollectorTarget))
		mux.HandleFunc("POST /api/v1/ingest-keys", h.AuthMW.RequireRole(identity.Role.CanAdmin, h.blockDemo(h.createIngestKey)))
		mux.HandleFunc("DELETE /api/v1/ingest-keys/{id}", h.AuthMW.RequireRole(identity.Role.CanAdmin, h.blockDemo(h.revokeIngestKey)))
	} else {
		mux.HandleFunc("POST /api/v1/ingest-keys", h.createIngestKey)
		mux.HandleFunc("DELETE /api/v1/ingest-keys/{id}", h.revokeIngestKey)
	}

	// Messages: structured search + saved views. See handlers_messages.go.
	mux.HandleFunc("GET /api/v1/messages/fields", h.fieldsCatalog)
	mux.HandleFunc("POST /api/v1/messages/search", h.searchMessages)
	mux.HandleFunc("GET /api/v1/message-views", h.listMessageViews)
	// Saved views are private, a team's or org-wide; the handlers decide
	// per view who may write, so a viewer can keep views of their own.
	mux.HandleFunc("POST /api/v1/message-views", h.createMessageView)
	mux.HandleFunc("GET /api/v1/message-views/{id}", h.getMessageView)
	mux.HandleFunc("PUT /api/v1/message-views/{id}", h.updateMessageView)
	mux.HandleFunc("DELETE /api/v1/message-views/{id}", h.deleteMessageView)

	// Dashboards: per-user, named, customizable Home-page layouts.
	// See handlers_dashboards.go.
	mux.HandleFunc("GET /api/v1/dashboards", h.listDashboards)
	if h.AuthMW != nil {
		mux.HandleFunc("POST /api/v1/dashboards", h.writeAnywhere(h.createDashboard))
	} else {
		mux.HandleFunc("POST /api/v1/dashboards", h.createDashboard)
	}
	mux.HandleFunc("GET /api/v1/dashboards/{id}", h.getDashboard)
	mux.HandleFunc("PUT /api/v1/dashboards/{id}", h.writeAnywhere(h.updateDashboard))
	mux.HandleFunc("DELETE /api/v1/dashboards/{id}", h.writeAnywhere(h.deleteDashboard))

	// Tags: the org-wide tag vocabulary plus per-integration and
	// per-service attachments. See handlers_tags.go. Reads stay open to
	// any authed member; managing the vocabulary (create/rename/recolor/
	// delete) requires editor+ — viewers are read-only (RequireRole.CanWrite).
	mux.HandleFunc("GET /api/v1/tags", h.listTags)
	mux.HandleFunc("GET /api/v1/tags/{id}", h.getTag)
	if h.AuthMW != nil {
		mux.HandleFunc("POST /api/v1/tags", h.AuthMW.RequireRole(identity.Role.CanWrite, h.createTag))
		mux.HandleFunc("PATCH /api/v1/tags/{id}", h.AuthMW.RequireRole(identity.Role.CanWrite, h.updateTag))
		mux.HandleFunc("DELETE /api/v1/tags/{id}", h.AuthMW.RequireRole(identity.Role.CanWrite, h.deleteTag))
	} else {
		mux.HandleFunc("POST /api/v1/tags", h.createTag)
		mux.HandleFunc("PATCH /api/v1/tags/{id}", h.updateTag)
		mux.HandleFunc("DELETE /api/v1/tags/{id}", h.deleteTag)
	}

	mux.HandleFunc("GET /api/v1/integrations/{id}/tags", h.listIntegrationTags)
	mux.HandleFunc("POST /api/v1/integrations/{id}/tags/{tagId}", h.writeAnywhere(h.requireManageIntegration(h.attachIntegrationTag)))
	mux.HandleFunc("DELETE /api/v1/integrations/{id}/tags/{tagId}", h.writeAnywhere(h.requireManageIntegration(h.detachIntegrationTag)))
	mux.HandleFunc("PUT /api/v1/integrations/{id}/links", h.writeAnywhere(h.requireManageIntegration(h.putIntegrationLinks)))

	mux.HandleFunc("GET /api/v1/services/{name}/metadata", h.gateServiceRoute(h.getServiceMetadata))
	mux.HandleFunc("PUT /api/v1/services/{name}/metadata", h.writeService(h.putServiceMetadata))
	mux.HandleFunc("PUT /api/v1/services/{name}/metadata-extras", h.writeService(h.putServiceMetadataExtras))
	mux.HandleFunc("PUT /api/v1/services/{name}/system", h.writeService(h.putServiceSystem))
	mux.HandleFunc("POST /api/v1/services/{name}/system/apply-template", h.writeService(h.applySystemTemplate))
	mux.HandleFunc("POST /api/v1/services/{name}/apply-template", h.writeService(h.applyTemplate))
	mux.HandleFunc("POST /api/v1/services/{name}/remove-template", h.writeService(h.removeTemplate))
	mux.HandleFunc("GET /api/v1/services/{name}/template-suggestions", h.gateServiceRoute(h.templateSuggestions))
	// User-defined monitoring templates (custom + forks).
	mux.HandleFunc("GET /api/v1/monitoring-templates", h.listMonitoringTemplates)
	mux.HandleFunc("POST /api/v1/monitoring-templates", h.AuthMW.RequireRole(identity.Role.CanWrite, h.createMonitoringTemplate))
	mux.HandleFunc("PUT /api/v1/monitoring-templates/{id}", h.AuthMW.RequireRole(identity.Role.CanWrite, h.updateMonitoringTemplate))
	mux.HandleFunc("DELETE /api/v1/monitoring-templates/{id}", h.AuthMW.RequireRole(identity.Role.CanWrite, h.deleteMonitoringTemplate))

	// System-types catalog (managed list of system kinds: detection + checks).
	mux.HandleFunc("GET /api/v1/system-types", h.listSystemTypes)
	// Shareable system types (docs/system-types-sharing.md): export any
	// catalog entry (built-in or org) as a portable YAML/JSON doc;
	// import creates/replaces an org type.
	mux.HandleFunc("GET /api/v1/system-types/{key}/export", h.exportSystemType)
	mux.HandleFunc("POST /api/v1/system-types/import", h.AuthMW.RequireRole(identity.Role.CanWrite, h.importSystemType))
	mux.HandleFunc("POST /api/v1/system-types", h.AuthMW.RequireRole(identity.Role.CanWrite, h.createSystemType))
	mux.HandleFunc("PUT /api/v1/system-types/{id}", h.AuthMW.RequireRole(identity.Role.CanWrite, h.updateSystemType))
	mux.HandleFunc("DELETE /api/v1/system-types/{id}", h.AuthMW.RequireRole(identity.Role.CanWrite, h.deleteSystemType))
	mux.HandleFunc("PUT /api/v1/services/{name}/schemas", h.writeService(h.putServiceSchemas))

	// Data schemas (In-Schema / Out-Schema per service). Reads open to any
	// member; mutations require editor+ (viewers are read-only).
	mux.HandleFunc("GET /api/v1/schemas", h.listSchemas)
	mux.HandleFunc("GET /api/v1/schemas/{id}", h.getSchema)
	if h.AuthMW != nil {
		mux.HandleFunc("POST /api/v1/schemas", h.AuthMW.RequireRole(identity.Role.CanWrite, h.createSchema))
		mux.HandleFunc("PATCH /api/v1/schemas/{id}", h.AuthMW.RequireRole(identity.Role.CanWrite, h.updateSchema))
		mux.HandleFunc("DELETE /api/v1/schemas/{id}", h.AuthMW.RequireRole(identity.Role.CanWrite, h.deleteSchema))
	} else {
		mux.HandleFunc("POST /api/v1/schemas", h.createSchema)
		mux.HandleFunc("PATCH /api/v1/schemas/{id}", h.updateSchema)
		mux.HandleFunc("DELETE /api/v1/schemas/{id}", h.deleteSchema)
	}

	// Maps — data transformations (XSLT, jq, JSONata, Liquid, …)
	// optionally pinning input ("from") and output ("to") schemas. Reads +
	// the dry-run /execute stay open; create/edit/delete require editor+.
	mux.HandleFunc("GET /api/v1/maps", h.listMaps)
	mux.HandleFunc("GET /api/v1/maps/{id}", h.getMap)
	mux.HandleFunc("POST /api/v1/maps/{id}/execute", h.executeMap)
	if h.AuthMW != nil {
		mux.HandleFunc("POST /api/v1/maps", h.AuthMW.RequireRole(identity.Role.CanWrite, h.createMap))
		mux.HandleFunc("PATCH /api/v1/maps/{id}", h.AuthMW.RequireRole(identity.Role.CanWrite, h.updateMap))
		mux.HandleFunc("DELETE /api/v1/maps/{id}", h.AuthMW.RequireRole(identity.Role.CanWrite, h.deleteMap))
	} else {
		mux.HandleFunc("POST /api/v1/maps", h.createMap)
		mux.HandleFunc("PATCH /api/v1/maps/{id}", h.updateMap)
		mux.HandleFunc("DELETE /api/v1/maps/{id}", h.deleteMap)
	}

	// Auth surface. login + logout are listed in main.go's Wrap()
	// skip list so they bypass the auth gate; everything else
	// (including /me) inherits the gate from Wrap.
	mux.HandleFunc("POST /api/v1/auth/login", h.login)
	mux.HandleFunc("POST /api/v1/auth/logout", h.logout)
	mux.HandleFunc("GET /api/v1/auth/install-state", h.installState)
	mux.HandleFunc("POST /api/v1/auth/bootstrap-admin", h.bootstrapAdmin)
	mux.HandleFunc("POST /api/v1/auth/forgot-password", h.forgotPassword)
	mux.HandleFunc("POST /api/v1/auth/reset-password", h.resetPassword)
	mux.HandleFunc("POST /api/v1/auth/mfa-verify", h.mfaVerify)

	// SSO/OIDC login flow — public (pre-session), gated inside the handlers by
	// FeatureSSO. Skip-listed in main (prefix /api/v1/auth/sso/).
	mux.HandleFunc("GET /api/v1/auth/sso/providers", h.ssoProviders)
	mux.HandleFunc("GET /api/v1/auth/sso/{id}/start", h.ssoStart)
	mux.HandleFunc("GET /api/v1/auth/sso/callback", h.ssoCallback)
	mux.HandleFunc("POST /api/v1/auth/sso/discover", h.ssoDiscover)
	// Per-user MFA enrollment (the caller manages their own — session-gated
	// by the middleware Wrap, which requires auth for everything not listed
	// public).
	mux.HandleFunc("GET /api/v1/account/mfa", h.mfaStatus)
	mux.HandleFunc("POST /api/v1/account/mfa/setup", h.mfaSetup)
	mux.HandleFunc("POST /api/v1/account/mfa/enable", h.mfaEnable)
	mux.HandleFunc("POST /api/v1/account/mfa/disable", h.mfaDisable)
	mux.HandleFunc("GET /api/v1/me", h.me)
	// Self-service account edits — name/email + password. Both are
	// gated to the caller's own row by reading p.UserID, so no
	// per-route role check is needed beyond "you must be signed in".
	mux.HandleFunc("PATCH /api/v1/me", h.updateMe)
	mux.HandleFunc("POST /api/v1/me/password", h.changeMyPassword)

	// Organization profile: read for any member, mutate / delete are
	// admin-only. The handler also enforces "the path id == your
	// active org" — there's no cross-org admin path yet.
	mux.HandleFunc("GET /api/v1/orgs/{id}", h.getOrg)
	if h.AuthMW != nil {
		mux.HandleFunc("PATCH /api/v1/orgs/{id}",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.blockDemo(h.updateOrg)))
	}

	// Cell-operator surface (super-admin above the org roles): the org
	// lifecycle across the whole cell, cross-org member assignment, and
	// operator management. Every route is RequireOperator-gated — see
	// handlers_operator.go. In single-org self-hosted the bootstrap admin
	// is the operator, so nothing here is out of reach for that deploy.
	if h.AuthMW != nil {
		mux.HandleFunc("PUT /api/v1/cell-settings/branding", h.brandingEditor(h.putBranding))
		mux.HandleFunc("GET /api/v1/operator/orgs", h.AuthMW.RequireOperator(h.listOperatorOrgs))
		mux.HandleFunc("PUT /api/v1/operator/auth-providers/{id}/domains", h.AuthMW.RequireOperator(h.setAuthProviderDomains))
		mux.HandleFunc("POST /api/v1/operator/orgs", h.AuthMW.RequireOperator(h.createOperatorOrg))
		mux.HandleFunc("PATCH /api/v1/operator/orgs/{id}", h.AuthMW.RequireOperator(h.updateOperatorOrg))
		mux.HandleFunc("DELETE /api/v1/operator/orgs/{id}", h.AuthMW.RequireOperator(h.deleteOperatorOrg))
		mux.HandleFunc("GET /api/v1/operator/orgs/{id}/members", h.AuthMW.RequireOperator(h.listOperatorOrgMembers))
		mux.HandleFunc("POST /api/v1/operator/orgs/{id}/members", h.AuthMW.RequireOperator(h.addOperatorOrgMember))
		mux.HandleFunc("PATCH /api/v1/operator/orgs/{id}/members/{user_id}", h.AuthMW.RequireOperator(h.updateOperatorOrgMemberRole))
		mux.HandleFunc("DELETE /api/v1/operator/orgs/{id}/members/{user_id}", h.AuthMW.RequireOperator(h.removeOperatorOrgMember))
		mux.HandleFunc("GET /api/v1/operator/users", h.AuthMW.RequireOperator(h.listOperatorUsers))
		mux.HandleFunc("PUT /api/v1/operator/users/{user_id}/operator", h.AuthMW.RequireOperator(h.setOperatorFlag))
		mux.HandleFunc("PUT /api/v1/operator/users/{user_id}/demo", h.AuthMW.RequireOperator(h.setDemoFlag))
	}

	// Cell-wide settings — telemetry retention, SMTP, and cell security
	// policy. These are SHARED across every org on the cell, so mutating
	// them is the cell operator's job, not a per-org admin's (in single-
	// org self-hosted the bootstrap admin IS the operator, so this stays
	// reachable there). Reads of the non-secret knobs (retention, system)
	// stay open to any signed-in user for UI value; SMTP/security reads
	// are operator-gated because they surface configuration detail.
	mux.HandleFunc("GET /api/v1/cell-settings/retention", h.getRetention)
	mux.HandleFunc("GET /api/v1/cell-settings/system", h.getSystemSettings)
	// The cell's mark (issue #29). Readable by anyone who has to render
	// the shell; writable only by an operator, because a partner's brand
	// is a property of the deployment rather than of one org in it.
	mux.HandleFunc("GET /api/v1/cell-settings/branding", h.getBranding)
	// The same mark, without a session, for the login screen. Separate
	// route because the payload is narrower — see publicBranding.
	mux.HandleFunc("GET /api/v1/branding/login", h.publicBranding)
	if h.AuthMW != nil {
		mux.HandleFunc("PATCH /api/v1/cell-settings/retention",
			h.AuthMW.RequireOperator(h.patchRetention))
		mux.HandleFunc("PATCH /api/v1/cell-settings/system",
			h.operatorOrOrgAdmin(h.patchSystemSettings))
		// Where a row's environment is read from (issue #40).
		mux.HandleFunc("GET /api/v1/cell-settings/telemetry-environment", h.getTelemetryEnvironment)
		mux.HandleFunc("PUT /api/v1/cell-settings/telemetry-environment",
			h.operatorOrOrgAdmin(h.putTelemetryEnvironment))
		// Global SMTP — operator-only. Read masks the password.
		// Cell health is operator-scoped and cell-wide: it crosses orgs,
		// so it is not an org-scoped route, and it carries no per-org
		// figures for the same reason (see handlers_cellhealth.go).
		// Either an operator session (the page) or the cell's health
		// token (a machine). The token path cannot go through
		// RequireOperator: it refuses capped tokens by design, and an
		// endpoint only a logged-in human can reach cannot be polled,
		// which is the one thing this endpoint is for.
		// Usage against the deployment's limits, for the deployment to
		// poll with its own token (handlers_deployment_limits.go). Not a
		// session route; skipped by the auth wrap in main.go.
		mux.HandleFunc("GET /api/v1/deployment/usage", h.deploymentUsage)
		// Third-party components and their licences (issue #41). Public.
		mux.HandleFunc("GET /api/v1/third-party", h.getThirdParty)
		// The deployment's limits for the in-app banner: any member.
		mux.HandleFunc("GET /api/v1/limits", h.getLimitsStatus)
		mux.HandleFunc("GET /api/v1/cell-health", func(w http.ResponseWriter, r *http.Request) {
			if healthTokenOK(r) {
				h.cellHealth(w, r)
				return
			}
			h.AuthMW.RequireOperator(h.cellHealth)(w, r)
		})
		// Capacity (issue #21): reported, never judged. Same access as
		// cell-health.
		mux.HandleFunc("GET /api/v1/cell-capacity", func(w http.ResponseWriter, r *http.Request) {
			if healthTokenOK(r) {
				h.cellCapacity(w, r)
				return
			}
			h.AuthMW.RequireOperator(h.cellCapacity)(w, r)
		})
		// Reading is the org admin's on a managed instance, where the answer
		// is only whether sending works. Writing and testing stay refused.
		mux.HandleFunc("GET /api/v1/cell-settings/smtp",
			h.operatorOrOrgAdmin(h.getSMTP))
		mux.HandleFunc("PATCH /api/v1/cell-settings/smtp",
			h.AuthMW.RequireOperator(h.patchSMTP))
		mux.HandleFunc("POST /api/v1/cell-settings/smtp/test",
			h.AuthMW.RequireOperator(h.testSMTP))
		// Cell security policy: operator-only; toggling org-wide MFA
		// enforcement also needs the Enterprise mfa_policy entitlement.
		//
		// On a managed instance it is an ORG ADMIN's instead. There is no
		// operator there, so leaving this operator-only would mean nobody
		// could ever require two-factor for their own users - and whether
		// the people in an org must use 2FA is the org's decision, not the
		// platform's. The entitlement check is unchanged either way.
		mux.HandleFunc("GET /api/v1/cell-settings/security",
			h.operatorOrOrgAdmin(h.getSecuritySettings))
		mux.HandleFunc("PATCH /api/v1/cell-settings/security",
			h.operatorOrOrgAdmin(h.requireFeature(license.FeatureMFAPolicy, h.patchSecuritySettings)))
	}

	// Trace-completion rules per integration. Reads open to any
	// signed-in user (the counts feed the integration-detail chip);
	// mutations require admin since rules drive alerts.
	mux.HandleFunc("GET /api/v1/integrations/{id}/completion-rules", h.listTraceCompletionRules)
	mux.HandleFunc("GET /api/v1/integrations/{id}/completion-counts", h.completionCounts)
	mux.HandleFunc("POST /api/v1/integrations/{id}/completion-status", h.completionStatus)
	// The payload-link columns of a message list, fetched after the list.
	mux.HandleFunc("POST /api/v1/payload-links", h.resolvePayloadLinks)
	mux.HandleFunc("GET /api/v1/integrations/{id}/completion-firings", h.listCompletionFirings)
	// A read with a body: a draft rule tried against stored traces.
	mux.HandleFunc("POST /api/v1/integrations/{id}/completion-rules/dry-run", h.dryRunCompletionRule)
	// Per-trace firings — drives the trace-level StatusPip on
	// TraceDetail (sticky-delayed traces flip warn or err depending
	// on the rule's severity).
	mux.HandleFunc("GET /api/v1/traces/{id}/completion-firings", h.listCompletionFiringsForTrace)
	if h.AuthMW != nil {
		mux.HandleFunc("POST /api/v1/integrations/{id}/completion-rules",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.createTraceCompletionRule))
		mux.HandleFunc("PATCH /api/v1/integrations/{id}/completion-rules/{rid}",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.updateTraceCompletionRule))
		mux.HandleFunc("DELETE /api/v1/integrations/{id}/completion-rules/{rid}",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.deleteTraceCompletionRule))
		// Marking a delayed trace handled is an operational ack (not a
		// config change), so it only needs write, not admin.
		mux.HandleFunc("POST /api/v1/integrations/{id}/completion-firings/{iid}/handle",
			h.writeAnywhere(h.requireManageIntegration(h.handleCompletionFiring)))
	}

	// Settings: members + tokens. Member mutations require admin
	// (RequireRole with Role.CanAdmin); token mutations are
	// user-scoped (any authed user manages their own PATs, the
	// handler enforces ownership of the target row).
	// The member list is admin-only even for reads: it carries emails,
	// must_reset_password (i.e. which accounts still run initial
	// passwords), login stats, and SSO linkage — a reconnaissance
	// payload, not a directory. Its only UI consumer (Settings) is
	// admin-gated anyway.
	if h.AuthMW != nil {
		mux.HandleFunc("GET /api/v1/settings/members",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.listMembers))
	} else {
		mux.HandleFunc("GET /api/v1/settings/members", h.listMembers)
	}
	// Scoped-capability mirror for the frontend (RBAC v2 §5): what may
	// this session manage? Server gates stay authoritative.
	mux.HandleFunc("GET /api/v1/me/access", h.meAccess)
	// Per-user UI preferences (column layouts etc.) — any authed user,
	// own rows only (user id comes from the session, never the path).
	mux.HandleFunc("GET /api/v1/me/preferences/{key}", h.getPreference)
	mux.HandleFunc("PUT /api/v1/me/preferences/{key}", h.putPreference)
	mux.HandleFunc("GET /api/v1/settings/tokens", h.listTokens)
	mux.HandleFunc("POST /api/v1/settings/tokens", h.createToken)
	mux.HandleFunc("DELETE /api/v1/settings/tokens/{id}", h.revokeToken)
	if h.AuthMW != nil {
		mux.HandleFunc("POST /api/v1/settings/members",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.blockDemo(h.addMember)))
		mux.HandleFunc("PATCH /api/v1/settings/members/{user_id}",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.blockDemo(h.updateMemberRole)))
		mux.HandleFunc("DELETE /api/v1/settings/members/{user_id}",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.blockDemo(h.removeMember)))
		mux.HandleFunc("POST /api/v1/settings/members/{user_id}/password",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.blockDemo(h.adminResetMemberPassword)))

		// Settings → Service accounts (machine identities + their tokens).
		// Org-admin only; tokens are minted/listed/revoked per service account.
		admin := func(fn http.HandlerFunc) http.HandlerFunc { return h.AuthMW.RequireRole(identity.Role.CanAdmin, fn) }
		mux.HandleFunc("GET /api/v1/settings/service-accounts", admin(h.listServiceAccounts))
		mux.HandleFunc("POST /api/v1/settings/service-accounts", admin(h.createServiceAccount))
		mux.HandleFunc("PUT /api/v1/settings/service-accounts/{id}", admin(h.updateServiceAccount))
		mux.HandleFunc("DELETE /api/v1/settings/service-accounts/{id}", admin(h.deleteServiceAccount))
		mux.HandleFunc("GET /api/v1/settings/service-accounts/{id}/groups", admin(h.listServiceAccountGroups))
		mux.HandleFunc("GET /api/v1/settings/service-accounts/{id}/tokens", admin(h.listServiceAccountTokens))
		mux.HandleFunc("POST /api/v1/settings/service-accounts/{id}/tokens", admin(h.createServiceAccountToken))
		mux.HandleFunc("DELETE /api/v1/settings/service-accounts/{id}/tokens/{tid}", admin(h.revokeServiceAccountToken))

		// Announcements (persistent banners) + maintenance windows
		// (alert-delivery suppression). Reading + dismissing is any authed
		// user — announcements are broadcast by design. Org management is
		// admin (+ demo-blocked: it's org communication); cell-wide rows
		// are operator-only. Windows: editors for scoped, admin for
		// all_org (enforced in the handler).
		mux.HandleFunc("GET /api/v1/announcements", h.listMyAnnouncements)
		// Public (skip-listed in main's auth wrap): the login page's banner.
		mux.HandleFunc("GET /api/v1/announcements/login", h.loginAnnouncements)
		mux.HandleFunc("POST /api/v1/announcements/{id}/dismiss", h.dismissAnnouncement)
		// Outbound event subscriptions (issue #4): CRUD is scope-tiered
		// inside the handlers; the type catalog is read-only.
		mux.HandleFunc("GET /api/v1/event-types", h.listEventTypes)

		// One-call orientation for agents (issue #8, WS4). Read-only and
		// RBAC-scoped like everything else; see handlers_cell_brief.go.
		mux.HandleFunc("GET /api/v1/cell-brief", h.cellBrief)

		// Proposals — the agent write path (issue #8, WS2). Filing is
		// open to any authenticated caller who can see the target: a
		// proposal is inert until a human acts, so a scoped SA gains
		// nothing by creating one. DECIDING is gated exactly like making
		// the change by hand (writeAnywhere, same as PUT /alert-rules) —
		// approval must never be a cheaper path to a write than the UI.
		// A kind owned by a team (a collector configuration) is decided by
		// whoever could make that change: proposalDecisionGate asks the kind.
		mux.HandleFunc("POST /api/v1/proposals", h.createProposal)
		mux.HandleFunc("GET /api/v1/proposals", h.listProposals)
		mux.HandleFunc("GET /api/v1/proposals/{id}", h.getProposal)
		// What a proposal may contain, read by the agent writing one.
		mux.HandleFunc("GET /api/v1/proposals/options", h.proposalOptions)
		mux.HandleFunc("POST /api/v1/proposals/{id}/approve", h.proposalDecisionGate(h.approveProposal))
		mux.HandleFunc("POST /api/v1/proposals/{id}/reject", h.proposalDecisionGate(h.rejectProposal))
		// A batch: several proposals filed and decided together.
		mux.HandleFunc("POST /api/v1/proposals/batch", h.createProposalBatch)
		mux.HandleFunc("POST /api/v1/proposals/batches/{id}/approve", h.writeAnywhere(h.approveProposalBatch))
		mux.HandleFunc("POST /api/v1/proposals/batches/{id}/reject", h.writeAnywhere(h.rejectProposalBatch))
		mux.HandleFunc("GET /api/v1/event-subscriptions", h.listEventSubscriptions)
		mux.HandleFunc("POST /api/v1/event-subscriptions", h.blockDemo(h.createEventSubscription))
		mux.HandleFunc("PUT /api/v1/event-subscriptions/{id}", h.blockDemo(h.updateEventSubscription))
		mux.HandleFunc("DELETE /api/v1/event-subscriptions/{id}", h.blockDemo(h.deleteEventSubscription))
		mux.HandleFunc("GET /api/v1/event-subscriptions/{id}/deliveries", h.listEventDeliveries)

		// Notification message templates (issue #5): org default set +
		// per-team overrides + the reflected variable palette.
		mux.HandleFunc("GET /api/v1/settings/notification-templates", admin(h.getOrgNotificationTemplates))
		mux.HandleFunc("PUT /api/v1/settings/notification-templates", admin(h.blockDemo(h.putOrgNotificationTemplates)))
		mux.HandleFunc("GET /api/v1/settings/groups/{id}/notification-template", h.getGroupNotificationTemplates)
		mux.HandleFunc("PUT /api/v1/settings/groups/{id}/notification-template", h.blockDemo(h.putGroupNotificationTemplates))
		mux.HandleFunc("GET /api/v1/alerting/template-context-schema", h.templateContextSchema)

		// Payload links: which span attributes link to a message's payload.
		// Every reader needs the list to label the columns; admins change it.
		mux.HandleFunc("GET /api/v1/settings/payload-links", h.getPayloadLinks)
		mux.HandleFunc("PUT /api/v1/settings/payload-links", admin(h.blockDemo(h.putPayloadLinks)))

		// Org-scoped announcement management was removed 2026-07-24 — one
		// cell serves one org, so cell-wide (operator) is the single
		// surface. Maintenance windows still auto-announce via the store.
		mux.HandleFunc("GET /api/v1/operator/announcements", h.AuthMW.RequireOperator(h.listCellAnnouncements))
		mux.HandleFunc("POST /api/v1/operator/announcements", h.AuthMW.RequireOperator(h.createCellAnnouncement))
		mux.HandleFunc("DELETE /api/v1/operator/announcements/{id}", h.AuthMW.RequireOperator(h.deleteCellAnnouncement))
		// Config export & import — org-admin, demo-blocked, CE both ways
		// (docs/config-transfer-design.md).
		mux.HandleFunc("GET /api/v1/settings/config-export", admin(h.blockDemo(h.exportConfig)))
		mux.HandleFunc("POST /api/v1/settings/config-import", admin(h.blockDemo(h.importConfig)))

		editor := func(fn http.HandlerFunc) http.HandlerFunc { return h.AuthMW.RequireRole(identity.Role.CanWrite, fn) }
		mux.HandleFunc("GET /api/v1/maintenance-windows", h.listMaintenanceWindows)
		mux.HandleFunc("POST /api/v1/maintenance-windows", editor(h.createMaintenanceWindow))
		mux.HandleFunc("PATCH /api/v1/maintenance-windows/{id}", editor(h.updateMaintenanceWindow))
		mux.HandleFunc("DELETE /api/v1/maintenance-windows/{id}", editor(h.endMaintenanceWindow))
		// Recurring windows (issue #9): the series; occurrences are windows.
		mux.HandleFunc("GET /api/v1/maintenance-schedules", h.listMaintenanceSchedules)
		mux.HandleFunc("POST /api/v1/maintenance-schedules", editor(h.createMaintenanceSchedule))
		mux.HandleFunc("PATCH /api/v1/maintenance-schedules/{id}", editor(h.updateMaintenanceSchedule))
		mux.HandleFunc("DELETE /api/v1/maintenance-schedules/{id}", editor(h.deleteMaintenanceSchedule))
	}

	// Settings → Groups. Listing + getting + per-group membership is
	// authed-but-not-admin (any org member can see the group structure
	// so they know where to ask for access). All mutations require
	// org admin.
	mux.HandleFunc("GET /api/v1/settings/groups", h.listGroupsAdmin)
	mux.HandleFunc("GET /api/v1/settings/groups/{id}", h.getGroupAdmin)
	mux.HandleFunc("GET /api/v1/settings/groups/{id}/members", h.listGroupMembersAdmin)
	if h.AuthMW != nil {
		mux.HandleFunc("POST /api/v1/settings/groups",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.createGroupAdmin))
		mux.HandleFunc("PATCH /api/v1/settings/groups/{id}",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.updateGroupAdmin))
		mux.HandleFunc("DELETE /api/v1/settings/groups/{id}",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.deleteGroupAdmin))
		mux.HandleFunc("POST /api/v1/settings/groups/{id}/members",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.addGroupMemberAdmin))
		mux.HandleFunc("PATCH /api/v1/settings/groups/{id}/members/{user_id}",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.updateGroupMemberRoleAdmin))
		mux.HandleFunc("DELETE /api/v1/settings/groups/{id}/members/{user_id}",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.removeGroupMemberAdmin))
		// Service-account memberships — how scoped SAs gain visibility
		// (docs/service-account-scoping-design.md). Adding goes through
		// POST …/members with service_account_id in the body.
		mux.HandleFunc("PATCH /api/v1/settings/groups/{id}/service-accounts/{sa_id}",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.updateGroupServiceAccountRoleAdmin))
		mux.HandleFunc("DELETE /api/v1/settings/groups/{id}/service-accounts/{sa_id}",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.removeGroupServiceAccountAdmin))
	}

	// Access policies on a group — the second-axis ABAC layer that
	// generalises kind=service (the static service→group association)
	// into service / integration / attributes / compound / all_org.
	// Reading policies stays open (so the UI can show what exists + an
	// upgrade prompt). Creating/deleting fine-grained access policies is
	// the *advanced* RBAC surface — Enterprise-gated on top of the admin
	// role. Basic admin/editor/viewer + static service→group membership
	// stay in core.
	mux.HandleFunc("GET /api/v1/settings/groups/{id}/policies", h.listGroupPolicies)
	if h.AuthMW != nil {
		mux.HandleFunc("POST /api/v1/settings/groups/{id}/policies",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.requireFeature(license.FeatureRBACAdvanced, h.createGroupPolicy)))
		mux.HandleFunc("PUT /api/v1/settings/groups/{id}/policies/{policy_id}",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.requireFeature(license.FeatureRBACAdvanced, h.updateGroupPolicy)))
		mux.HandleFunc("DELETE /api/v1/settings/groups/{id}/policies/{policy_id}",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.requireFeature(license.FeatureRBACAdvanced, h.deleteGroupPolicy)))
	}

	// Enterprise audit log — admin-only and audit_log-entitlement gated.
	if h.AuthMW != nil {
		mux.HandleFunc("GET /api/v1/audit-log",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.requireFeature(license.FeatureAuditLog, h.listAuditLog)))
		mux.HandleFunc("GET /api/v1/audit-log/verify",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.requireFeature(license.FeatureAuditLog, h.verifyAuditChain)))
	}

	// Telemetry & Alert Fatigue advisors (issue #1) — admin-only and
	// advisor-entitlement gated.
	//
	// Admin-only is not a formality here: a suggestion states what the
	// whole org ingests and what it costs, which a group-scoped editor
	// has no business reading. The demand LEDGER that feeds it is
	// Community and always recording — see handlers_advisor.go.
	if h.AuthMW != nil {
		adminAdvisor := func(next http.HandlerFunc) http.HandlerFunc {
			return h.AuthMW.RequireRole(identity.Role.CanAdmin, h.requireFeature(license.FeatureAdvisor, next))
		}
		mux.HandleFunc("GET /api/v1/advisor/suggestions", adminAdvisor(h.listAdvisorSuggestions))
		mux.HandleFunc("POST /api/v1/advisor/suggestions/{id}/accept",
			adminAdvisor(h.decideAdvisorSuggestion("accepted")))
		mux.HandleFunc("POST /api/v1/advisor/suggestions/{id}/dismiss",
			adminAdvisor(h.decideAdvisorSuggestion("dismissed")))
		mux.HandleFunc("POST /api/v1/advisor/run", adminAdvisor(h.runAdvisor))
		// A suggestion as a change to a collector's configuration
		// (collector management, stage 3).
		if h.Collectors != nil {
			mux.HandleFunc("GET /api/v1/advisor/suggestions/{id}/collectors", adminAdvisor(h.listAdvisorSuggestionCollectors))
			mux.HandleFunc("GET /api/v1/advisor/suggestions/{id}/collectors/{cid}", adminAdvisor(h.previewAdvisorCollectorChange))
		}
	}

	// Deep-link engagement: recorded for ANY authenticated reader, not
	// just admins. It measures whether a notification reached somebody
	// who looked — gating it by role would make an on-call engineer's
	// click invisible and the rule look ignored.
	mux.HandleFunc("POST /api/v1/alert-instances/{id}/opened", h.alertInstanceOpened)

	// SSO/OIDC provider + claim-mapping config — admin-only and sso-entitlement
	// gated. The login flow itself is the public /api/v1/auth/sso/* block above.
	if h.AuthMW != nil {
		adminSSO := func(next http.HandlerFunc) http.HandlerFunc {
			return h.AuthMW.RequireRole(identity.Role.CanAdmin, h.requireFeature(license.FeatureSSO, next))
		}
		mux.HandleFunc("GET /api/v1/settings/auth-providers", adminSSO(h.listAuthProviders))
		mux.HandleFunc("POST /api/v1/settings/auth-providers", adminSSO(h.blockDemo(h.createAuthProvider)))
		mux.HandleFunc("PUT /api/v1/settings/auth-providers/{id}", adminSSO(h.blockDemo(h.updateAuthProvider)))
		mux.HandleFunc("DELETE /api/v1/settings/auth-providers/{id}", adminSSO(h.blockDemo(h.deleteAuthProvider)))
		mux.HandleFunc("GET /api/v1/settings/auth-providers/{id}/mappings", adminSSO(h.listClaimMappings))
		mux.HandleFunc("POST /api/v1/settings/auth-providers/{id}/mappings", adminSSO(h.blockDemo(h.createClaimMapping)))
		mux.HandleFunc("DELETE /api/v1/settings/auth-providers/{id}/mappings/{mid}", adminSSO(h.blockDemo(h.deleteClaimMapping)))
	}

	// Per-service group assignment. Listing the groups a service is
	// in is open to anyone with visibility on the service; mutating
	// the set is admin-only.
	mux.HandleFunc("GET /api/v1/services/{name}/groups", h.gateServiceRoute(h.listServiceGroupsHandler))
	if h.AuthMW != nil {
		mux.HandleFunc("PUT /api/v1/services/{name}/groups",
			h.AuthMW.RequireRole(identity.Role.CanAdmin, h.putServiceGroupsHandler))
	}

	// User-defined metadata fields (org-scoped schema + per-target values).
	// Defining the field schema (create/edit/delete) requires editor+;
	// listing + setting per-integration values stay open to any member.
	mux.HandleFunc("GET /api/v1/metadata-fields", h.listMetadataFields)
	mux.HandleFunc("PUT /api/v1/integrations/{id}/metadata", h.writeAnywhere(h.requireManageIntegration(h.putIntegrationMetadata)))
	// Metric and log sources (#43): evidence about an integration from
	// services that are not its members.
	mux.HandleFunc("GET /api/v1/integrations/{id}/sources", h.listIntegrationSources)
	mux.HandleFunc("PUT /api/v1/integrations/{id}/sources", h.writeAnywhere(h.requireManageIntegration(h.putIntegrationSources)))
	if h.AuthMW != nil {
		mux.HandleFunc("POST /api/v1/metadata-fields", h.AuthMW.RequireRole(identity.Role.CanWrite, h.createMetadataField))
		mux.HandleFunc("PATCH /api/v1/metadata-fields/{id}", h.AuthMW.RequireRole(identity.Role.CanWrite, h.updateMetadataField))
		mux.HandleFunc("DELETE /api/v1/metadata-fields/{id}", h.AuthMW.RequireRole(identity.Role.CanWrite, h.deleteMetadataField))
	} else {
		mux.HandleFunc("POST /api/v1/metadata-fields", h.createMetadataField)
		mux.HandleFunc("PATCH /api/v1/metadata-fields/{id}", h.updateMetadataField)
		mux.HandleFunc("DELETE /api/v1/metadata-fields/{id}", h.deleteMetadataField)
	}

	mux.HandleFunc("GET /api/v1/services/{name}/tags", h.gateServiceRoute(h.listServiceTags))
	mux.HandleFunc("POST /api/v1/services/{name}/tags/{tagId}", h.writeService(h.attachServiceTag))
	mux.HandleFunc("DELETE /api/v1/services/{name}/tags/{tagId}", h.writeService(h.detachServiceTag))
	mux.HandleFunc("PUT /api/v1/services/{name}/links", h.writeService(h.putServiceLinks))

	mux.HandleFunc("GET /healthz", h.healthz)
	// Readiness is separate from liveness: /healthz answers "is the
	// process up", which cannot fail while it is answering. /readyz
	// answers "can I actually serve", which can.
	mux.HandleFunc("GET /readyz", h.readyz)
	// API docs (public; see the auth skip-list in main.go).
	mux.HandleFunc("GET /api/v1/openapi.json", h.openapiSpec)
	mux.HandleFunc("GET /api/v1/llms.txt", h.llmsSpec)
	mux.HandleFunc("GET /api/docs", h.apiDocs)
	mux.HandleFunc("GET /api/docs/scalar.js", h.scalarAsset)
}

func (h *Handlers) healthz(w http.ResponseWriter, _ *http.Request) {
	httpserver.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// listServices: GET /api/v1/services?range=1h or ?range=ISO/ISO
//
// The persisted services catalog (Postgres) is the source of truth for
// "which services exist". Per-window stats (trace / error counts, last
// seen *in this window*) are layered on from ClickHouse — so services
// that produced no traffic in the picked window still appear, with zero
// counts. That matches the integration detail behaviour the user asked
// for: discovery is window-independent, activity is window-bounded.
func (h *Handlers) listServices(w http.ResponseWriter, r *http.Request) {
	tr := ParseRange(r, time.Hour)

	out, err := h.serviceSummaries(r, tr)
	if err != nil {
		h.Logger.Error("read services catalog failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}

	// List-only enrichment: metadata values + dependency degrees (for the
	// metadata + dependency filters). Kept off the shared serviceSummaries
	// path so the Errors feed doesn't pay for it.
	h.enrichServiceListExtras(r, tr, out)

	// Sort most-recently-active first (within-window if it had any, else
	// catalog last-seen) so the list reads usefully on first glance.
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].LastSeen.After(out[j].LastSeen)
	})

	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"window":   tr.Window(),
		"services": out,
	})
}

// enrichServiceListExtras decorates the services list with the data only the
// list view needs: custom metadata values (for the metadata filter) and,
// on request, the service dependency degrees — how many distinct services
// called each service (upstream callers) and how many it called
// (downstream callees), from the window's flow graph. Failures are
// non-fatal; the list still renders.
//
// The degrees are computed only when ?dependencies=1 asks for them,
// because they are expensive and almost never wanted. They are never
// DISPLAYED: the two fields are read in exactly one place in the
// frontend, inside the "Dependencies" filter, which defaults to "any" and
// therefore filters nothing. Producing them costs a self-join of the
// traces table across the whole window - three seconds and 833 MiB on a
// customer cell over two days, four times in half an hour, for two
// numbers nobody looked at.
func (h *Handlers) enrichServiceListExtras(r *http.Request, tr TimeRange, out []ServiceSummary) {
	if len(out) == 0 {
		return
	}
	orgID := middleware.OrgID(r)
	names := make([]string, len(out))
	for i := range out {
		names[i] = out[i].ServiceName
	}

	// Metadata values, translated from field-id to field-key.
	if fields, err := h.Metadata.ListFields(r.Context(), orgID); err != nil {
		h.Logger.Warn("service list: metadata fields failed", "err", err)
	} else if valuesByService, err := h.Metadata.ServiceValuesBulk(r.Context(), orgID, names); err != nil {
		h.Logger.Warn("service list: metadata values failed", "err", err)
	} else {
		keyByID := make(map[uuid.UUID]string, len(fields))
		for _, f := range fields {
			keyByID[f.ID] = f.Key
		}
		for i := range out {
			raw := valuesByService[out[i].ServiceName]
			if len(raw) == 0 {
				continue
			}
			mv := make(map[string]string, len(raw))
			for fid, v := range raw {
				if k, ok := keyByID[fid]; ok {
					mv[k] = v
				}
			}
			if len(mv) > 0 {
				out[i].MetadataValues = mv
			}
		}
	}

	// Dependency degrees from the window's service flow graph (distinct
	// callers in, distinct callees out).
	if r.URL.Query().Get("dependencies") != "1" {
		return
	}
	edges, err := h.Store.ServiceEdges(r.Context(), names, tr.From, tr.To, nil)
	if err != nil {
		h.Logger.Warn("service list: service edges failed", "err", err)
		return
	}
	// Hand-off edges count too (issue #25). This was the fourth reader of
	// ServiceEdges and the one the rest of that work missed, so a service
	// reached only by a span link went on reporting zero dependencies in
	// both directions while carrying traces that each point at its
	// upstream - a zero that is arithmetically correct and factually
	// wrong, which is the sentence the issue opens with.
	//
	// Unlike trace counts, degrees can be added across the two kinds
	// without inventing a quantity. A trace count of calls and a trace
	// count of hand-offs measure different events, so summing them gives
	// a figure that is neither; a degree counts DISTINCT NEIGHBOURS, and
	// a neighbour reached by a queue is a neighbour. The sets below
	// dedupe, so a pair connected both ways still counts once.
	if linkRows, e := h.Store.ServiceLinkEdges(r.Context(), names, tr.From, tr.To); e != nil {
		// Degraded, not fatal, as on the topology: call edges are worth
		// counting on their own.
		h.Logger.Warn("service list: service link edges failed", "err", e)
	} else {
		edges = append(edges, linkRows...)
	}
	upstream := make(map[string]map[string]struct{})   // target → distinct sources
	downstream := make(map[string]map[string]struct{}) // source → distinct targets
	add := func(m map[string]map[string]struct{}, k, v string) {
		set, ok := m[k]
		if !ok {
			set = make(map[string]struct{})
			m[k] = set
		}
		set[v] = struct{}{}
	}
	for _, e := range edges {
		add(upstream, e.Target, e.Source)
		add(downstream, e.Source, e.Target)
	}
	for i := range out {
		up, down := len(upstream[out[i].ServiceName]), len(downstream[out[i].ServiceName])
		out[i].UpstreamCount, out[i].DownstreamCount = &up, &down
	}
}

// serviceSummaries builds a ServiceSummary for every catalog service the
// caller is allowed to see, with status computed against the window's
// error count after applying each service's "clear errors" watermark.
// Shared by listServices and the Errors feed so the two never drift on
// visibility or ack semantics. Unsorted — callers order as they like.
func (h *Handlers) serviceSummaries(r *http.Request, tr TimeRange) ([]ServiceSummary, error) {
	catalogServices, err := h.Catalog.AllServices(r.Context(), middleware.OrgID(r))
	if err != nil {
		return nil, err
	}

	// Apply group-based visibility. Org admins see everything; for
	// everyone else, filter the catalog to services that live in at
	// least one of the user's groups. Users with no group memberships
	// see no services (strict-isolation default — group adds OR'd in).
	if filtered, ok := h.applyServiceVisibility(r, catalogServices); ok {
		catalogServices = filtered
	}

	// Per-window stats. Quiet services simply aren't in this map; we
	// look up with a zero default below. A read for some environments
	// (#40) counts their traffic alone.
	reqEnvs, narrowed := envctx.Set(r.Context())
	windowRows, err := h.Store.ListServicesIn(r.Context(), tr.From, tr.To, reqEnvs)
	if err != nil {
		h.Logger.Warn("list window services failed", "err", err)
		windowRows = nil
	}
	statsByName := make(map[string]store.ServiceRow, len(windowRows))
	for _, w := range windowRows {
		statsByName[w.ServiceName] = w
	}

	firingServices, err := h.Alerts.FiringHealthServices(r.Context(), middleware.OrgID(r))
	if err != nil {
		h.Logger.Warn("firing health services failed", "err", err)
		firingServices = map[string]bool{}
	}
	// "Clear errors" watermarks — applied to the error count below.
	errAcks := h.errorAcks(r.Context(), middleware.OrgID(r))

	// Bulk tag load for the full catalog list.
	serviceNames := make([]string, 0, len(catalogServices))
	for _, cs := range catalogServices {
		serviceNames = append(serviceNames, cs.ServiceName)
	}
	tagsByService, err := h.Tags.ListForServices(r.Context(), middleware.OrgID(r), serviceNames)
	if err != nil {
		h.Logger.Warn("list tags for services failed", "err", err)
		tagsByService = map[string][]tags.Tag{}
	}
	// Facets for the whole list in one go, from the stored
	// classification (issue #26). This used to be one ClickHouse
	// profile per service inside the loop below — 70+ round-trips on a
	// modest cell — and it also made a service's classification depend
	// on the window the reader picked.
	facetsByService := h.serviceFacetsFor(r.Context(), serviceNames, tr)
	// External links for the whole list in one read, so an agent
	// listing services (or an integration's members) finds the runbook
	// without a call per service.
	var linksByService map[string][]extlinks.Link
	if h.ExtLinks != nil {
		if linksByService, err = h.ExtLinks.ListAllForServices(r.Context(), middleware.OrgID(r)); err != nil {
			h.Logger.Warn("list links for services failed", "err", err)
		}
	}

	// Where each service ran (#40): its chips, and, when the read is
	// for some environments, whether it ran in them at all.
	var envVols map[string][]store.EnvironmentVolume
	withEnvironments := r.URL.Query().Get("environments") == "1"
	if narrowed || withEnvironments {
		if envVols, err = h.Store.ServiceEnvironments(r.Context(), tr.From, tr.To); err != nil {
			h.Logger.Warn("service environments failed", "err", err)
			envVols = nil
		}
	}

	out := make([]ServiceSummary, 0, len(catalogServices))
	for _, cs := range catalogServices {
		win := statsByName[cs.ServiceName] // zero-valued if no window traffic

		ints, err := h.Resolver.IntegrationsFor(r.Context(), middleware.OrgID(r), cs.ServiceName)
		if err != nil {
			h.Logger.Warn("resolve integrations failed", "err", err, "service", cs.ServiceName)
		}

		// Status is computed against the window's error count, after
		// applying any "clear errors" watermark (errors the team has
		// already reviewed don't count). A firing health check still
		// drives unhealthy since that reflects current state, not the
		// window — and pushed/telemetry health checks both fire through
		// the same instance path, so firingServices covers them.
		effErr := h.effectiveErrorCount(r.Context(), cs.ServiceName, win.ErrorTraceCount, tr.From, tr.To, errAcks)
		status := computeServiceStatus(effErr, firingServices[cs.ServiceName])
		// Read for some environments, a service that sent nothing in
		// them is quiet there, whatever it does elsewhere.
		if narrowed && envVols != nil && !ranIn(envVols[cs.ServiceName], reqEnvs) {
			status = "quiet"
		}

		// Discovery timestamps come from the catalog (window-independent).
		firstSeen := cs.FirstSeenAt
		lastSeen := cs.LastSeenAt
		if !win.LastSeen.IsZero() {
			// Within-window last-seen is more useful when the window has
			// data: it answers "was this service active *during this
			// window*?" rather than "ever?".
			lastSeen = win.LastSeen
		}

		// Namespace falls back to the catalog when the window's row is
		// missing (no traces -> blank string from the zero ServiceRow).
		namespace := win.ServiceNamespace
		if namespace == "" {
			namespace = cs.ServiceNamespace
		}

		svcTags := tagsByService[cs.ServiceName]
		if svcTags == nil {
			svcTags = []tags.Tag{}
		}
		out = append(out, ServiceSummary{
			ServiceName:      cs.ServiceName,
			ServiceNamespace: namespace,
			FirstSeen:        &firstSeen,
			LastSeen:         lastSeen,
			TraceCount:       win.TraceCount,
			ErrorTraceCount:  effErr,
			Integrations:     toIntegrationRefs(ints),
			ServiceFacets:    facetsByService[cs.ServiceName],
			Tags:             svcTags,
			Links:            linksByService[cs.ServiceName],
			Status:           status,
			IsSystem:         cs.IsSystem,
			SystemKind:       cs.SystemKind,
		})
		if withEnvironments {
			out[len(out)-1].Environments = serviceEnvironmentStatuses(envVols[cs.ServiceName], firingServices[cs.ServiceName])
		}
	}

	return out, nil
}

// ranIn reports whether a service sent any telemetry in one of envs.
func ranIn(vols []store.EnvironmentVolume, envs []string) bool {
	for _, v := range vols {
		for _, e := range envs {
			if v.Environment == e && v.Messages+v.LogRecords+v.MetricRows > 0 {
				return true
			}
		}
	}
	return false
}

// serviceEnvironmentStatuses is a service's status in each environment it
// ran in, worst first. A service's checks are not evaluated per
// environment, so one that fires speaks for every environment the
// service runs in; what differs per environment is the traffic.
func serviceEnvironmentStatuses(vols []store.EnvironmentVolume, firing bool) []EnvironmentStatus {
	out := make([]EnvironmentStatus, 0, len(vols))
	for _, v := range vols {
		status := computeServiceStatus(v.ErrorTraces, firing)
		if v.Messages+v.LogRecords+v.MetricRows == 0 {
			status = "quiet"
		}
		out = append(out, EnvironmentStatus{
			Environment: v.Environment, Status: status,
			TraceCount: v.Messages, ErrorTraceCount: v.ErrorTraces,
			Production: envrole.IsProduction(v.Environment),
		})
	}
	sort.SliceStable(out, func(a, b int) bool {
		if ra, rb := envStatusOrder[out[a].Status], envStatusOrder[out[b].Status]; ra != rb {
			return ra < rb
		}
		return out[a].Environment < out[b].Environment
	})
	return out
}

// errorAcks fetches every service's "clear errors" watermark for the
// org in one round trip. Nil-safe + fails open to an empty map so a
// missing store or a DB blip never hides errors.
func (h *Handlers) errorAcks(ctx context.Context, orgID uuid.UUID) map[string]erroracks.Ack {
	if h.ErrorAcks == nil {
		return map[string]erroracks.Ack{}
	}
	acks, err := h.ErrorAcks.GetAll(ctx, orgID)
	if err != nil {
		h.Logger.Warn("load error acks failed; ignoring", "err", err)
		return map[string]erroracks.Ack{}
	}
	return acks
}

// openErrorServices returns the set of services that currently have
// persisted, UNACKNOWLEDGED trace errors — the same signal the Errors feed
// surfaces as "open errors" (openServiceErrors). A service is open iff its
// most recent error trace over the retention lookback post-dates its
// clear-errors watermark. This is window-INDEPENDENT on purpose: an
// unacknowledged error keeps the service unhealthy even after it scrolls
// out of the active time window, until someone acknowledges it. Fails open
// to an empty set (status simply won't reflect persisted errors) so a
// ClickHouse blip never wedges the lists.
// openErrorsInScope counts the member services carrying an
// unacknowledged error INSIDE one integration's slice (issue #32).
//
// The service-wide map cannot answer this where several integrations
// share a runtime: an error in any flow marks every integration on that
// service, including ones the reader has no access to. Counting over the
// integration's own predicate is the same fix as #27 and #28, applied to
// the error path.
func (h *Handlers) openErrorsInScope(ctx context.Context, orgID uuid.UUID, slice store.IntegrationSlice) map[string]bool {
	out := map[string]bool{}
	if len(slice.Services) == 0 {
		return out
	}
	stats, err := h.Store.RecentErrorTraceStatsScoped(ctx, slice, openErrorLookback)
	if err != nil {
		h.Logger.Warn("scoped open-error scan failed; omitting persisted errors", "err", err)
		return out
	}
	acks := h.errorAcks(ctx, orgID)
	for _, st := range stats {
		if st.ErrorTraces == 0 {
			continue
		}
		// Same acknowledgement watermark as the service-wide path: an
		// error cleared by a human stays cleared.
		if w := acks[st.ServiceName].AcknowledgedUntil; !w.IsZero() && !st.LastErrorAt.After(w) {
			continue
		}
		out[st.ServiceName] = true
	}
	return out
}

func (h *Handlers) openErrorServices(ctx context.Context, orgID uuid.UUID) map[string]bool {
	stats, err := h.Store.RecentErrorTraceStats(ctx, openErrorLookback)
	if err != nil {
		h.Logger.Warn("open-error services scan failed; status omits persisted errors", "err", err)
		return map[string]bool{}
	}
	acks := h.errorAcks(ctx, orgID)
	out := make(map[string]bool, len(stats))
	for _, st := range stats {
		if st.ErrorTraces == 0 {
			continue
		}
		watermark := acks[st.ServiceName].AcknowledgedUntil
		// Unacknowledged iff never cleared, or the latest error is newer
		// than the watermark — mirrors openServiceErrors so the Errors page
		// and the health status always agree.
		if !watermark.IsZero() && !st.LastErrorAt.After(watermark) {
			continue
		}
		out[st.ServiceName] = true
	}
	return out
}

// openErrorCount returns the number of persisted, unacknowledged error
// traces for a single service over the open-error lookback — the count
// behind the built-in "error span → unhealthy" check. 0 when the service
// has no open errors (acknowledged, or none). Mirrors openErrorServices'
// acknowledgement logic for exactly one service so the health pill, the
// Errors page, and the service's health-check view all agree.
func (h *Handlers) openErrorCount(ctx context.Context, orgID uuid.UUID, service string) uint64 {
	stats, err := h.Store.RecentErrorTraceStats(ctx, openErrorLookback)
	if err != nil {
		h.Logger.Warn("open-error count scan failed; status omits persisted errors", "err", err, "service", service)
		return 0
	}
	acks := h.errorAcks(ctx, orgID)
	for _, st := range stats {
		if st.ServiceName != service || st.ErrorTraces == 0 {
			continue
		}
		watermark := acks[st.ServiceName].AcknowledgedUntil
		// Unacknowledged iff never cleared, or the latest error post-dates
		// the watermark.
		if !watermark.IsZero() && !st.LastErrorAt.After(watermark) {
			return 0
		}
		return st.ErrorTraces
	}
	return 0
}

// effectiveErrorCount applies a service's "clear errors" watermark to a
// window error count: if the team cleared errors at a point inside the
// window, the count becomes the number of NEW error traces since that
// point (so the service reads healthy again until fresh failures). No
// ack, or an ack older than the window start, leaves the count
// unchanged — and a zero count short-circuits without a ClickHouse hit,
// so the common (unacked) path costs nothing extra.
func (h *Handlers) effectiveErrorCount(ctx context.Context, service string, windowErr uint64, from, to time.Time, acks map[string]erroracks.Ack) uint64 {
	if windowErr == 0 {
		return 0
	}
	ack, ok := acks[service]
	if !ok || !ack.AcknowledgedUntil.After(from) {
		return windowErr
	}
	n, err := h.Store.ErrorTraceCountSince(ctx, service, ack.AcknowledgedUntil, to, nil, nil)
	if err != nil {
		h.Logger.Warn("effective error count failed; using raw", "err", err, "service", service)
		return windowErr
	}
	return n
}

// effectiveErrorCountScoped is effectiveErrorCount for a member service
// viewed through one integration: the acknowledgement watermark is
// applied, but the recount is restricted to the integration's slice.
//
// The watermark itself stays service-wide, and deliberately so. "Clear
// errors" is only offered on the service page, so every ack that exists
// was made by someone looking at service-wide errors — the record means
// "I have reviewed this service up to T", and that reading is honest on
// every page. What must not leak across integrations is the COUNT, and
// that is what the predicate fixes here.
//
// With no attribute predicate (a service-only integration) this is
// exactly effectiveErrorCount.
func (h *Handlers) effectiveErrorCountScoped(
	ctx context.Context,
	service string,
	members []string,
	windowErr uint64,
	from, to time.Time,
	acks map[string]erroracks.Ack,
	attrGroups [][]store.LogAttrFilter,
) uint64 {
	if len(attrGroups) == 0 {
		return h.effectiveErrorCount(ctx, service, windowErr, from, to, acks)
	}
	if windowErr == 0 {
		return 0
	}
	ack, ok := acks[service]
	if !ok || !ack.AcknowledgedUntil.After(from) {
		return windowErr
	}
	n, err := h.Store.ErrorTraceCountSinceFiltered(ctx, service, members, ack.AcknowledgedUntil, to, attrGroups)
	if err != nil {
		h.Logger.Warn("scoped effective error count failed; using raw",
			"err", err, "service", service)
		return windowErr
	}
	return n
}

// computeServiceStatus returns a service's status. Health is driven SOLELY
// by configured health checks: a service is "unhealthy" iff a check bound to
// it is firing, otherwise "ok".
//
// Two things deliberately do NOT affect it, and both used to. Raw trace
// errors in the window: the errorCount arg is retained because callers
// still pass the windowed count for the response body. And persisted,
// unacknowledged errors: those stay visible on the Errors page and are
// counted there, but they no longer colour a service red.
//
// That second decision used to live in a statusWithOpenErrors() that
// took the flag and ignored it. An identity function reads like a rule,
// and it cost a ClickHouse query per integration on every render of the
// list to compute an argument nothing looked at.
func computeServiceStatus(errorCount uint64, healthRuleFiring bool) string {
	_ = errorCount // intentionally ignored: status is health-check-driven only
	if healthRuleFiring {
		return "unhealthy"
	}
	return "ok"
}

// aggregateStatus folds many service statuses into one. Used for an
// integration whose health is the worst of its constituents. Empty
// input means the integration has no matching services yet — we
// surface that as "quiet" rather than "ok" so it reads honestly.
func aggregateStatus(statuses []string) string {
	if len(statuses) == 0 {
		return "quiet"
	}
	hasErrors := false
	for _, s := range statuses {
		switch s {
		case "unhealthy":
			return "unhealthy"
		case "errors":
			hasErrors = true
		}
	}
	if hasErrors {
		return "errors"
	}
	return "ok"
}

// integrationHealth is everything integrationRollupStatus folds. Callers
// fill it from the reads they already make; the fold decides.
type integrationHealth struct {
	// Slice: the matchers select a slice of the members' traffic rather
	// than all of it (integrations.SelectsSlice).
	Slice bool
	// Active: the integration carried traffic in the window - its slice
	// did, for a slice, and some member did otherwise.
	Active bool
	// OpenSliceErrors: unacknowledged error traces in the slice over the
	// window (store.SliceStat.OpenErrorTraces). Read only for a slice.
	OpenSliceErrors uint64
	// MemberFiring: the firing checks bound to the member services,
	// folded over the members (memberFiring).
	MemberFiring alerting.ServiceFiring
	// IntegrationFiring: a check bound to the integration itself fires.
	IntegrationFiring bool
	// Delayed: open SLA breaches among the window's traces.
	Delayed uint64
}

// integrationRollupStatus is the one place an integration's state is
// decided.
//
// It exists because the same fold is needed by the list, by the detail
// page and by the OTLP state export (issue #36), and three copies of an
// expression like this drift. An estate tool reading a state that
// disagrees with the page is worse than no export at all.
//
// What decides it, strongest first:
//
//   - "unhealthy": a check bound to the integration fires; or a check
//     bound to a member service fires and speaks for this integration.
//   - "errors": an open SLA breach among the window's traces; or, for a
//     slice, an unacknowledged error trace in the slice.
//   - "ok" when the integration carried traffic in the window - traces,
//     or failing those metrics (activeWithoutTraces) - else "quiet".
//
// Which member-service signals speak for an integration depends on
// whether it owns its members or a slice of them.
//
// A service-only integration IS its members' traffic, so everything the
// member says is about it, and a firing check of any kind bound to a
// member makes it unhealthy. That is the rule as it always was. Trace
// errors do not colour it: health is check-driven (computeServiceStatus),
// and the member's failed-trace check is what speaks for them.
//
// A slice shares its members with other slices: one Airflow scheduler
// runs every DAG, one Node-RED runtime every flow. There, a member's
// signals split in two.
//
//   - Service-level, and still read off the member: a check that
//     describes the process - heartbeat, pool, saturation, an unsplit
//     and unfiltered metric (alerting.DescribesWholeService). A dead
//     scheduler breaks every DAG, so each of them is unhealthy.
//   - Span-level, and no longer read off the member: failed-trace,
//     latency, volume, attribute and log checks, and metric checks split
//     or filtered by attribute. They count rows that carry a flow's
//     attributes, and fire because ONE flow failed. Propagated, the DAG
//     that failed took every sibling down with it.
//
// What replaces the span-level half is the slice's own traffic: the
// traces its matchers select - the Messages tab's selection, honouring
// rule_match and include_descendants - read in one batched query for
// every integration on the page (Store.SliceTraceStats). Those can only
// say "errors", not "unhealthy": no check has judged the slice, so there
// is no verdict to borrow, only failures to count. An operator who wants
// the stronger state binds the check to the integration, where it is
// evaluated over the slice and lands in IntegrationFiring.
//
// So the two kinds of integration read trace errors differently, and on
// purpose: a service-only integration has a check on its own traffic to
// read, and a slice has none unless one is bound to it.
func integrationRollupStatus(in integrationHealth) string {
	base := "quiet"
	if in.Active {
		base = "ok"
	}
	if in.Slice && in.OpenSliceErrors > 0 {
		base = "errors"
	}
	memberSpeaks := in.MemberFiring.Any
	if in.Slice {
		memberSpeaks = in.MemberFiring.Process
	}
	return statusWithIntegrationCheck(statusWithDelays(base, in.Delayed), in.IntegrationFiring || memberSpeaks)
}

// activeWithoutTraces says whether an integration that carried no traces
// in the window carried metrics instead.
//
// "Active" used to mean traces, in all three places that decide an
// integration's state - the list, the detail page and the state export.
// An integration whose telemetry is metrics alone - one queue of a broker
// read by a collector - therefore read "quiet" whatever its queue was
// doing, as if nothing were watching it. For a slice, the question is
// asked of the slice's own metric rows: the broker sending metrics says
// nothing about whether this queue did.
//
// Asked only after the traces said no, so an integration with traffic
// costs nothing extra. Logs are not read: an integration fed by logs
// alone still reads quiet.
func (h *Handlers) activeWithoutTraces(ctx context.Context, slice store.IntegrationSlice, isSlice bool, from, to time.Time) bool {
	if len(slice.Services) == 0 {
		return false
	}
	p := store.MetricCatalogParams{ServiceIn: slice.Services, From: from, To: to}
	if isSlice {
		p.AttrGroups = slice.Groups
	}
	_, points, err := h.Store.MetricMatchCounts(ctx, p)
	if err != nil {
		h.Logger.Warn("integration activity from metrics failed", "integration", slice.Key, "err", err)
		return false
	}
	return points > 0
}

// memberFiring folds the firing checks of an integration's members into
// the one reading integrationRollupStatus takes. A member counts whether
// or not it emitted in the window: a firing check is current state.
func memberFiring(members []string, scopes map[string]alerting.ServiceFiring) alerting.ServiceFiring {
	var out alerting.ServiceFiring
	for _, m := range members {
		f := scopes[m]
		out.Any = out.Any || f.Any
		out.Process = out.Process || f.Process
	}
	return out
}

// unhealthyMembers counts the members whose firing check speaks for the
// integration, by the rule integrationRollupStatus applies: any check for
// a service-only integration, a process-level one for a slice.
//
// It counted only the members that emitted in the window, while the
// status read every member. A stopped Airflow scheduler is both silent
// and firing, so an integration on it read "unhealthy" beside "0
// unhealthy services".
func unhealthyMembers(members []string, scopes map[string]alerting.ServiceFiring, slice bool) int {
	n := 0
	for _, m := range members {
		f := scopes[m]
		if (slice && f.Process) || (!slice && f.Any) {
			n++
		}
	}
	return n
}

// integrationSlice builds the store's view of one integration's
// selection. Groups come from the same AttrGroupsFromMatchers every
// other integration-scoped query uses.
func integrationSlice(id uuid.UUID, members []string, matchers []integrations.Matcher, mode integrations.RuleMatch) store.IntegrationSlice {
	return store.IntegrationSlice{Key: id.String(), Services: members, Groups: AttrGroupsFromMatchers(matchers, mode)}
}

// sliceStats reads many integrations' slices in one batched query,
// applying each service's clear-errors watermark. nil on failure, which
// callers read as "no slice data": a ClickHouse blip then leaves a slice
// reading ok/quiet from its members rather than failing the page.
func (h *Handlers) sliceStats(ctx context.Context, slices []store.IntegrationSlice, from, to time.Time, acks map[string]erroracks.Ack, errorsOnly bool) map[string]store.SliceStat {
	if len(slices) == 0 {
		return map[string]store.SliceStat{}
	}
	acked := make(map[string]time.Time, len(acks))
	for name, a := range acks {
		acked[name] = a.AcknowledgedUntil
	}
	stats, err := h.Store.SliceTraceStats(ctx, slices, store.SliceQuery{From: from, To: to, AckedUntil: acked, ErrorsOnly: errorsOnly})
	if err != nil {
		h.Logger.Warn("integration slice stats failed; slice status reads from members", "err", err, "slices", len(slices))
		return nil
	}
	return stats
}

// sliceStatsShared is sliceStats answered from the read another viewer of
// the list or the dashboard made, when there is one (see
// store.SliceTraceStatsShared). Only for showing numbers: readers that act
// on them use sliceStats.
//
// errorsOnly reads only the error side (open errors, the newest one), as
// for sliceStats.
func (h *Handlers) sliceStatsShared(ctx context.Context, slices []store.IntegrationSlice, from, to time.Time, acks map[string]erroracks.Ack, errorsOnly bool) map[string]store.SliceStat {
	if len(slices) == 0 {
		return map[string]store.SliceStat{}
	}
	acked := make(map[string]time.Time, len(acks))
	for name, a := range acks {
		acked[name] = a.AcknowledgedUntil
	}
	stats, err := h.Store.SliceTraceStatsShared(ctx, slices, store.SliceQuery{From: from, To: to, AckedUntil: acked, ErrorsOnly: errorsOnly})
	if err != nil {
		h.Logger.Warn("integration slice stats failed; slice status reads from members", "err", err, "slices", len(slices))
		return nil
	}
	return stats
}

// statusWithDelays folds trace-completion delays into an integration's
// aggregate status. A missed SLA is a failure, so any open delay pulls
// an otherwise-healthy integration to "errors". It never downgrades
// "unhealthy" (the worse state wins).
func statusWithDelays(base string, delayed uint64) string {
	if delayed == 0 || base == "unhealthy" || base == "errors" {
		return base
	}
	return "errors"
}

// statusWithIntegrationCheck pulls an integration to "unhealthy" when it
// has a firing health check bound directly to it (FiringHealthIntegrations).
// A failing check the operator defined for the integration is the strongest
// "this is broken" signal, so it wins over service-derived status — the
// same way a service-scoped firing check makes its service unhealthy.
func statusWithIntegrationCheck(base string, failing bool) string {
	if failing {
		return "unhealthy"
	}
	return base
}

// mergedFacets is the built-in code-defined facets plus the org's custom
// facets (servicefacets store), the latter marked Custom + never auto-matched
// (applied only via overrides). The single source of truth for the facet
// universe an org sees. The custom table is tiny + indexed.
func (h *Handlers) mergedFacets(ctx context.Context, orgID uuid.UUID) []servicetypes.ServiceFacet {
	all := h.ServiceFacets.All()
	if h.ServiceFacetsCustom == nil {
		return all
	}
	custom, err := h.ServiceFacetsCustom.List(ctx, orgID)
	if err != nil {
		h.Logger.Warn("merged facets: list custom failed", "err", err)
		return all
	}
	out := make([]servicetypes.ServiceFacet, 0, len(all)+len(custom))
	out = append(out, all...)
	for _, c := range custom {
		out = append(out, servicetypes.ServiceFacet{Slug: c.Slug, Name: c.Name, Description: c.Description, Custom: true})
	}
	return out
}

// classifyServiceFacets runs the service profile + registry match,
// applies the service's manual overrides, and returns the compact list
// of every effective facet the service carries (each tagged auto /
// manual). Profiling failures are logged; the always-on `core` facet
// still matches the empty profile, so the response always has at least
// one entry.
func (h *Handlers) classifyServiceFacets(ctx context.Context, serviceName string, tr TimeRange) []ServiceFacetRef {
	resolver := h.ioResolverFor(ctx, serviceName)
	prof, err := h.Store.ServiceProfile(ctx, resolver, serviceName, tr.From, tr.To)
	if err != nil {
		h.Logger.Warn("service profile failed during classify", "err", err, "service", serviceName)
	}
	profile := toProfile(serviceName, prof)
	auto := h.ServiceFacets.MatchAll(profile)
	resolved := h.resolveFacets(h.mergedFacets(ctx, middleware.OrgIDFromContext(ctx)), auto, h.facetOverridesFor(ctx, serviceName))
	out := make([]ServiceFacetRef, 0, len(resolved))
	for _, rf := range resolved {
		out = append(out, ServiceFacetRef{Slug: rf.facet.Slug, Name: rf.facet.Name, Source: rf.source})
	}
	return out
}

// classifyServiceFacetsBulk classifies many services with as few
// ClickHouse round-trips as the org's configuration allows.
//
// The resolver is per-service — facet mappings are rules a user can pin
// to one service — so services are grouped by the SQL their resolver
// produces and one profile query runs per distinct group. Most orgs
// have no mappings at all, in which case every service shares the
// identity resolver and this is a single query for the whole list.
//
// The naive version (one query per service) is what the services list
// still does. It is fine for one page of services and not fine for a
// list of integrations, where the same service appears under several
// integrations and the count multiplies.
func (h *Handlers) classifyServiceFacetsBulk(ctx context.Context, services []string, tr TimeRange) map[string][]ServiceFacetRef {
	out := make(map[string][]ServiceFacetRef, len(services))
	if len(services) == 0 {
		return out
	}
	// Group by resolver signature. Two services with identical rules
	// can share a query; two with different rules cannot, because the
	// io_facet expression is baked into the SQL.
	type group struct {
		resolver facetmappings.Resolver
		names    []string
	}
	groups := map[string]*group{}
	for _, name := range services {
		r := h.ioResolverFor(ctx, name)
		key := r.KindExpr + "\x00" + r.RoleExpr + "\x00" + fmt.Sprint(r.KindArgs, r.RoleArgs)
		g := groups[key]
		if g == nil {
			g = &group{resolver: r}
			groups[key] = g
		}
		g.names = append(g.names, name)
	}

	merged := h.mergedFacets(ctx, middleware.OrgIDFromContext(ctx))
	for _, g := range groups {
		profiles, err := h.Store.ServiceProfiles(ctx, g.resolver, g.names, tr.From, tr.To)
		if err != nil {
			h.Logger.Warn("bulk service profiles failed", "err", err, "services", len(g.names))
			continue
		}
		for _, name := range g.names {
			profile := toProfile(name, profiles[name])
			auto := h.ServiceFacets.MatchAll(profile)
			resolved := h.resolveFacets(merged, auto, h.facetOverridesFor(ctx, name))
			refs := make([]ServiceFacetRef, 0, len(resolved))
			for _, rf := range resolved {
				refs = append(refs, ServiceFacetRef{Slug: rf.facet.Slug, Name: rf.facet.Name, Source: rf.source})
			}
			out[name] = refs
		}
	}
	return out
}

// DetectServiceFacets is the reconciler's classification hook (issue
// #26): profile these services over the given window and return the
// AUTO-detected facet slugs per service.
//
// Auto only. Manual overrides live in their own table and are layered
// on at read time — persisting them here would duplicate a decision a
// human already made and let the two copies drift.
//
// partial says the window is only what arrived since the previous pass,
// not the whole evidence window; facets that fire on absence
// (servicetypes.ServiceFacet.WholeWindow) are then left out, because a
// short window cannot show that something never happens.
func (h *Handlers) DetectServiceFacets(ctx context.Context, orgID uuid.UUID, services []string, from, to time.Time, partial bool) map[string][]string {
	refs := h.classifyServiceFacetsBulk(withOrg(ctx, orgID), services, TimeRange{From: from, To: to})
	skip := h.wholeWindowFacets(ctx, orgID, partial)
	out := make(map[string][]string, len(refs))
	for svc, list := range refs {
		slugs := make([]string, 0, len(list))
		for _, f := range list {
			if f.Source == FacetSourceManual || skip[f.Slug] {
				continue
			}
			slugs = append(slugs, f.Slug)
		}
		out[svc] = slugs
	}
	return out
}

// wholeWindowFacets is the set of facet slugs a partial pass must not
// decide, empty for a pass over the whole evidence window.
func (h *Handlers) wholeWindowFacets(ctx context.Context, orgID uuid.UUID, partial bool) map[string]bool {
	out := map[string]bool{}
	if !partial {
		return out
	}
	for _, f := range h.mergedFacets(withOrg(ctx, orgID), orgID) {
		if f.WholeWindow {
			out[f.Slug] = true
		}
	}
	return out
}

// storedServiceFacets returns the persisted classification for a set of
// services, with manual overrides layered on top — the read-side twin
// of DetectServiceFacets.
//
// Returns ok=false when no detection pass has stored anything yet, so
// callers fall back to computing live. Between deploying this and the
// first pass the table is empty, and reading it regardless would blank
// every facet in the product for up to a cadence.
func (h *Handlers) storedServiceFacets(ctx context.Context, services []string) (map[string][]ServiceFacetRef, bool) {
	if h.Catalog == nil {
		return nil, false
	}
	orgID := middleware.OrgIDFromContext(ctx)
	any, err := h.Catalog.AnyDetectedFacets(ctx, orgID)
	if err != nil || !any {
		return nil, false
	}
	stored, err := h.Catalog.DetectedFacetsFor(ctx, orgID, services)
	if err != nil {
		h.Logger.Warn("read detected facets failed", "err", err)
		return nil, false
	}
	merged := h.mergedFacets(ctx, orgID)
	bySlug := make(map[string]servicetypes.ServiceFacet, len(merged))
	for _, f := range merged {
		bySlug[f.Slug] = f
	}
	out := make(map[string][]ServiceFacetRef, len(services))
	for _, svc := range services {
		// resolveFacets takes the matched facets, not their slugs — the
		// stored rows are slugs, so they are looked back up against the
		// current registry. A facet that no longer exists (a custom one
		// the user deleted) simply drops out, which is correct: the
		// registry is the vocabulary, the store is only the evidence.
		auto := make([]servicetypes.ServiceFacet, 0, len(stored[svc]))
		// The evidence dates come back with the stored rows and are the
		// only place they exist: the live fallback knows nothing before
		// the window it just read.
		since := make(map[string]time.Time, len(stored[svc]))
		for _, f := range stored[svc] {
			if def, ok := bySlug[f.FacetSlug]; ok {
				auto = append(auto, def)
				since[f.FacetSlug] = f.FirstDetectedAt
			}
		}
		resolved := h.resolveFacets(merged, auto, h.facetOverridesFor(ctx, svc))
		refs := make([]ServiceFacetRef, 0, len(resolved))
		for _, rf := range resolved {
			ref := ServiceFacetRef{Slug: rf.facet.Slug, Name: rf.facet.Name, Source: rf.source}
			// Only for an observation. A manual override is a claim, and
			// dating it with when the automatic pass happened to agree
			// would misattribute it.
			if rf.source == FacetSourceAuto {
				if t, ok := since[rf.facet.Slug]; ok && !t.IsZero() {
					at := t
					ref.DetectedSince = &at
				}
			}
			refs = append(refs, ref)
		}
		out[svc] = refs
	}
	return out, true
}

// serviceFacetsFor is what every read path should call: the stored
// classification, falling back to a live profile until the first
// detection pass has run.
func (h *Handlers) serviceFacetsFor(ctx context.Context, services []string, tr TimeRange) map[string][]ServiceFacetRef {
	if out, ok := h.storedServiceFacets(ctx, services); ok {
		return out
	}
	return h.classifyServiceFacetsBulk(ctx, services, tr)
}

// serviceDetail: GET /api/v1/services/{name}?range=1h
func (h *Handlers) serviceDetail(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "service name is required")
		return
	}
	// Visibility is enforced by gateServiceRoute at the mux layer.
	tr := ParseRange(r, time.Hour)

	stats, err := h.Store.ServiceStats(r.Context(), name, tr.From, tr.To)
	if err != nil {
		h.Logger.Error("service stats failed", "err", err, "service", name)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}

	recent, err := h.Store.RecentSpans(r.Context(), name, tr.From, tr.To, 50)
	if err != nil {
		h.Logger.Error("recent spans failed", "err", err, "service", name)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}

	ints, err := h.Resolver.IntegrationsFor(r.Context(), middleware.OrgID(r), name)
	if err != nil {
		h.Logger.Warn("resolve integrations failed", "err", err, "service", name)
	}

	svcTags, err := h.Tags.ListForService(r.Context(), middleware.OrgID(r), name)
	if err != nil {
		h.Logger.Warn("list service tags failed", "err", err, "service", name)
		svcTags = []tags.Tag{}
	}

	errRate := 0.0
	if stats.TraceCount > 0 {
		errRate = float64(stats.ErrorTraceCount) / float64(stats.TraceCount)
	}

	// Bucketed golden-signal series for the sparklines. Non-fatal: a
	// failure just omits the series and the sparklines render flat.
	var statsSeries *ServiceStatsSeries
	if ser, sErr := h.Store.ServiceStatsSeries(r.Context(), name, tr.From, tr.To, 24); sErr != nil {
		h.Logger.Warn("service stats series failed", "err", sErr, "service", name)
	} else {
		statsSeries = &ServiceStatsSeries{
			Traces:    ser.Traces,
			ErrorRate: ser.ErrorRate,
			P50Ms:     ser.P50Ms,
			P95Ms:     ser.P95Ms,
		}
	}

	// Health: a firing service-bound health check makes the service
	// unhealthy (same logic as the services list). Pushed + telemetry
	// checks both fire through the same instance path.
	firingServices, err := h.Alerts.FiringHealthServices(r.Context(), middleware.OrgID(r))
	if err != nil {
		h.Logger.Warn("firing health services failed", "err", err, "service", name)
		firingServices = map[string]bool{}
	}

	// Apply the "clear errors" watermark: status + the headline error
	// count/rate reflect only errors since the team last cleared.
	errAcks := h.errorAcks(r.Context(), middleware.OrgID(r))
	effErr := h.effectiveErrorCount(r.Context(), name, stats.ErrorTraceCount, tr.From, tr.To, errAcks)
	if stats.TraceCount > 0 {
		errRate = float64(effErr) / float64(stats.TraceCount)
	}
	// Persisted, unacknowledged errors keep the service unhealthy regardless
	// of the active window — until they're acknowledged on the Errors page.
	// The count is also surfaced so the health-check view can show the
	// built-in "error span detected" check as the firing reason.
	openErrCount := h.openErrorCount(r.Context(), middleware.OrgID(r), name)
	status := computeServiceStatus(effErr, firingServices[name])

	resp := ServiceDetail{
		ServiceName:      name,
		ServiceNamespace: stats.ServiceNamespace,
		Status:           status,
		Window:           tr.Window(),
		Stats: ServiceStats{
			TraceCount:      stats.TraceCount,
			ErrorTraceCount: effErr,
			ErrorRate:       errRate,
			P50DurationMs:   stats.P50DurationNs / 1_000_000,
			P95DurationMs:   stats.P95DurationNs / 1_000_000,
		},
		StatsSeries:    statsSeries,
		Integrations:   toIntegrationRefs(ints),
		ServiceFacets:  h.serviceFacetsFor(r.Context(), []string{name}, tr)[name],
		Tags:           svcTags,
		Links:          h.serviceLinks(r.Context(), middleware.OrgID(r), name),
		RecentSpans:    toSpanSummaries(recent),
		ErrorAck:       h.errorAckView(r.Context(), name, errAcks),
		OpenErrorCount: openErrCount,
	}
	// System flag (from the catalog) — drives the "Mark as system" control.
	if cat, ok, err := h.Catalog.GetService(r.Context(), middleware.OrgID(r), name); err == nil && ok {
		resp.IsSystem = cat.IsSystem
		resp.SystemKind = cat.SystemKind
		resp.BadgePublic = cat.BadgePublic
	}
	// Per-signal visibility for the caller (RBAC v2 §7) — drives tab display.
	for _, sig := range identity.AllSignals {
		if h.serviceSignalVisible(r, name, sig) {
			resp.VisibleSignals = append(resp.VisibleSignals, string(sig))
		}
	}
	httpserver.WriteJSON(w, http.StatusOK, resp)
}

// errorAckView returns the display model for a service's current
// "clear errors" acknowledgement (with the clearer's name resolved), or
// nil if the service hasn't been cleared.
func (h *Handlers) errorAckView(ctx context.Context, service string, acks map[string]erroracks.Ack) *erroracks.Ack {
	ack, ok := acks[service]
	if !ok {
		return nil
	}
	if ack.AcknowledgedBy != nil && h.Identity != nil {
		if u, err := h.Identity.GetUserByID(ctx, *ack.AcknowledgedBy); err == nil {
			ack.AcknowledgedByName = u.Name
		}
	}
	return &ack
}

// search: GET /api/v1/search?q=foo&window=1h&integration=<uuid>&service=<name>
//
// The optional filters narrow the spans considered:
//   - `service` restricts to spans from exactly that service name.
//   - `integration` resolves the integration's matchers to a list of
//     service names and restricts to those.
//
// If both are set, `service` takes precedence (more specific). The
// matcher resolution path uses the same logic as the integration
// detail page so the two views stay consistent.
func (h *Handlers) search(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "query parameter q is required")
		return
	}
	if len(q) > 256 {
		httpserver.WriteError(w, http.StatusBadRequest, "q is too long")
		return
	}
	tr := ParseRange(r, time.Hour)
	limit := 200
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 1000 {
			limit = n
		}
	}
	onlyFailed := strings.EqualFold(r.URL.Query().Get("only_failed"), "true") ||
		r.URL.Query().Get("only_failed") == "1"

	var serviceFilter []string
	// `service` (single-name) takes precedence over `integration` —
	// it's more specific and avoids a round trip to resolve matchers.
	if v := strings.TrimSpace(r.URL.Query().Get("service")); v != "" {
		serviceFilter = []string{v}
	} else if v := strings.TrimSpace(r.URL.Query().Get("integration")); v != "" {
		intID, err := uuid.Parse(v)
		if err != nil {
			httpserver.WriteError(w, http.StatusBadRequest, "invalid integration id")
			return
		}
		candidates, err := h.Store.DistinctServiceNames(r.Context(), tr.From, tr.To)
		if err != nil {
			h.Logger.Error("distinct services failed", "err", err)
			httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
			return
		}
		matched, err := h.Resolver.ServicesForIntegration(r.Context(), intID, candidates)
		if err != nil {
			h.Logger.Error("services for integration failed", "err", err)
			httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
			return
		}
		if len(matched) == 0 {
			httpserver.WriteJSON(w, http.StatusOK, SearchResponse{
				Query:   q,
				Window:  tr.Window(),
				Total:   0,
				Results: []TraceSearchResult{},
			})
			return
		}
		serviceFilter = matched
	}

	// G5: enforce policy-based service visibility — intersect with
	// the policy allowlist after the explicit ?service= / ?integration
	// filters have been applied.
	// Reach is a predicate, not just an allowlist: an integration-only
	// grant is a slice of its members' traffic (issue #28).
	scope := h.visibleSpanScope(r, identity.SignalMessages, uuid.Nil, tr.From, tr.To)
	emptyResult := func() {
		httpserver.WriteJSON(w, http.StatusOK, SearchResponse{
			Query:   q,
			Window:  tr.Window(),
			Total:   0,
			Results: []TraceSearchResult{},
		})
	}
	if scope.Empty {
		emptyResult()
		return
	}
	var accessClause string
	var accessArgs []any
	if !scope.Unrestricted {
		narrowed, ok := intersectServiceIn(serviceFilter, scope)
		if !ok {
			emptyResult()
			return
		}
		serviceFilter = narrowed
		accessClause, accessArgs = scope.Clause, scope.Args
	}

	rows, err := h.Store.SearchTraces(r.Context(), q, tr.From, tr.To, limit, serviceFilter, onlyFailed, accessClause, accessArgs)
	if err != nil {
		h.Logger.Error("search failed", "err", err, "q", q)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}

	results := make([]TraceSearchResult, 0, len(rows))
	for _, t := range rows {
		results = append(results, TraceSearchResult{
			TraceID:         t.TraceID,
			TraceStart:      t.TraceStart,
			DurationMs:      t.DurationMs,
			HasError:        t.HasError,
			TotalSpans:      t.TotalSpans,
			ServiceCount:    t.ServiceCount,
			MatchedService:  t.MatchedService,
			MatchedSpanName: t.MatchedSpanName,
			MatchedSpanIDs:  t.MatchedSpanIDs,
			Attributes:      mergeAttributes(t.MatchedResourceAttrs, t.MatchedSpanAttrs),
		})
	}
	httpserver.WriteJSON(w, http.StatusOK, SearchResponse{
		Query:   q,
		Window:  tr.Window(),
		Total:   len(results),
		Results: results,
	})
}

// serviceTraces: GET /api/v1/services/{name}/traces?window=1h&limit=50
//
// Returns the recent traces that involved this service, summarized
// (duration, span/service counts, error flag) plus a representative
// attribute snapshot from the service's first span in each trace.
func (h *Handlers) serviceTraces(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if name == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "service name is required")
		return
	}
	if !h.serviceSignalVisible(r, name, identity.SignalTraces) {
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"service_name": name, "window": ParseRange(r, time.Hour).Window(), "traces": []any{}})
		return
	}
	tr := ParseRange(r, time.Hour)
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}

	onlyFailed := strings.EqualFold(r.URL.Query().Get("only_failed"), "true") ||
		r.URL.Query().Get("only_failed") == "1"
	rows, err := h.Store.RecentTracesForService(r.Context(), name, tr.From, tr.To, limit, onlyFailed)
	if err != nil {
		h.Logger.Error("recent traces for service failed", "err", err, "service", name)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}

	out := make([]TraceSummary, 0, len(rows))
	for _, t := range rows {
		out = append(out, TraceSummary{
			TraceID:       t.TraceID,
			TraceStart:    t.TraceStart,
			DurationMs:    t.DurationMs,
			HasError:      t.HasError,
			TotalSpans:    t.TotalSpans,
			ServiceCount:  t.ServiceCount,
			FirstSpanName: t.ServiceFirstSpanName,
			Attributes:    mergeAttributes(t.ServiceResourceAttrs, t.ServiceSpanAttrs),
		})
	}
	httpserver.WriteJSON(w, http.StatusOK, ServiceTracesResponse{
		ServiceName: name,
		Window:      tr.Window(),
		Traces:      out,
	})
}

// writeTraceNotFound answers a trace id with no spans the reader may
// see. A log or a link can name a trace that was never sent here or has
// expired, so the answer carries how long traces are kept, for the page
// to explain which is likely. It costs one settings read, on this path
// only. It never says more than that: a trace hidden by access must
// read the same as one that does not exist.
func (h *Handlers) writeTraceNotFound(w http.ResponseWriter, r *http.Request) {
	// missing tells this apart from the other 404 of this route, a trace
	// that exists but has no spans of the integration it was opened in.
	body := map[string]any{
		"error":   map[string]any{"message": "no spans found for this trace", "status": http.StatusNotFound},
		"missing": true,
	}
	if days := h.traceRetentionDays(r.Context()); days > 0 {
		body["trace_retention_days"] = days
	}
	httpserver.WriteJSON(w, http.StatusNotFound, body)
}

// traceRetentionDays is how long traces are kept now: the setting,
// capped by the licence. 0 when it cannot be read.
func (h *Handlers) traceRetentionDays(ctx context.Context) int {
	if h.Settings == nil {
		return 0
	}
	policy, err := h.Settings.GetRetention(ctx)
	if err != nil {
		return 0
	}
	days := policy.Traces.Days
	if maxDays, _ := h.effectiveRetentionMaxDays(); maxDays > 0 && days > maxDays {
		days = maxDays
	}
	return days
}

// traceDetail: GET /api/v1/traces/{traceId}
func (h *Handlers) traceDetail(w http.ResponseWriter, r *http.Request) {
	traceID := strings.ToLower(strings.TrimSpace(r.PathValue("traceId")))
	if traceID == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "trace id is required")
		return
	}
	// Fetch one over the default cap so we can detect truncation
	// cheaply (no separate count query). If we get back > cap rows we
	// drop the surplus and flag the response. The +1 row is the
	// signal; nothing else.
	const cap = 5000
	rows, err := h.Store.SpansForTrace(r.Context(), traceID, cap+1)
	if err != nil {
		h.Logger.Error("trace detail failed", "err", err, "trace_id", traceID)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	if len(rows) == 0 {
		h.writeTraceNotFound(w, r)
		return
	}
	truncated := false
	if len(rows) > cap {
		rows = rows[:cap]
		truncated = true
	}
	// Group-scoped visibility: the deep link must honour the caller's
	// policy allowlist like the trace *list* endpoints already do —
	// otherwise a trace id leaked via logs reads any payload in the org.
	// Spans from invisible services are dropped; a trace with no visible
	// spans is indistinguishable from a nonexistent one.
	if allowed, hasFilter := h.signalServiceFilter(r, identity.SignalTraces); hasFilter {
		allowedSet := make(map[string]struct{}, len(allowed))
		for _, n := range allowed {
			allowedSet[n] = struct{}{}
		}
		// A grant of an INTEGRATION reaches this trace too, and used to
		// reach nothing here (issue #32): the filter is a list of service
		// names, and an integration-only grant contributes none, so every
		// span was dropped and a message the reader could see in the list
		// 404ed when they opened it. The same shape of miss as #28's
		// second phase, on a surface that phase did not cover.
		if members, ok := h.traceReachedByIntegration(r, traceID); ok {
			for name := range members {
				allowedSet[name] = struct{}{}
			}
		}
		kept := rows[:0]
		for _, row := range rows {
			if _, ok := allowedSet[row.ServiceName]; ok {
				kept = append(kept, row)
			}
		}
		rows = kept
		if len(rows) == 0 {
			h.writeTraceNotFound(w, r)
			return
		}
	}
	// Opened from inside an integration (?integration=<id or name>), the
	// trace is that integration's slice of it: its members' spans that
	// meet its conditions. Member A calling service C does not put C's
	// spans on the integration's page. Opened anywhere else, the whole
	// trace (as far as the reader may see it) is shown.
	if ref := strings.TrimSpace(r.URL.Query().Get("integration")); ref != "" {
		kept, ok := h.integrationSliceOfTrace(r, traceID, ref, rows)
		if !ok {
			httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
			return
		}
		rows = kept
		if len(rows) == 0 {
			httpserver.WriteError(w, http.StatusNotFound, "no spans of this integration in this trace")
			return
		}
	}
	// Opening one trace is the most deliberate consumption there is —
	// someone chose this exact flow out of everything the cell holds. It
	// is recorded against the trace's visible services (post-policy
	// filtering above, so a caller never credits demand to a service they
	// cannot see) with no attribute keys: reading a trace is demand on
	// the whole span, not on any one field of it.
	h.recordDemandServices(r, demand.SignalTrace, spanServices(rows))

	spans := toSpanSummaries(rows)
	if attrs := h.payloadLinkAttributes(r); len(attrs) > 0 {
		for i := range spans {
			spans[i].PayloadLinks = payloadlinks.ForSpan(attrs, spans[i].SpanAttributes)
		}
	}
	out := TraceDetail{
		TraceID:   traceID,
		Spans:     spans,
		Truncated: truncated,
	}
	if since, err := h.Store.LinksRecordedSince(r.Context()); err == nil && !since.IsZero() {
		out.LinksRecordedSince = &since
	}
	out.ContinuedFrom, out.ContinuedInto, out.LinkedTracesHidden = h.linkedTraces(r, traceID, rows)
	httpserver.WriteJSON(w, http.StatusOK, out)
}

// integrationSliceOfTrace keeps the rows that belong to the integration
// named by ref (its id, or its name as other reads pass it). An unknown
// integration keeps nothing; ok is false only when the slice could not
// be read, so the caller fails rather than showing the whole trace.
func (h *Handlers) integrationSliceOfTrace(r *http.Request, traceID, ref string, rows []store.SpanRow) ([]store.SpanRow, bool) {
	id, err := uuid.Parse(ref)
	if err != nil {
		var found bool
		if id, found = h.integrationIDByName(r.Context(), ref); !found {
			return nil, true
		}
	}
	// Membership from the matchers, applied to the trace's own services,
	// as the message search decides it. The persisted member list is
	// reconciled in the background, so a message found by the search of
	// a new or just-changed integration opened as "not found" until the
	// reconciler caught up.
	members, err := h.Resolver.ServicesForIntegration(r.Context(), id, spanServices(rows))
	if err != nil {
		h.Logger.Warn("trace slice: members failed", "err", err, "integration", id)
		return nil, false
	}
	if len(members) == 0 {
		return nil, true
	}
	// The window bounds descendant groups; the trace's own span times,
	// with a minute either side, cover every span it holds.
	from, to := rows[0].Timestamp, rows[0].Timestamp
	for _, row := range rows {
		if row.Timestamp.Before(from) {
			from = row.Timestamp
		}
		if row.Timestamp.After(to) {
			to = row.Timestamp
		}
	}
	clause, args := store.SpanAttrGroupsClause(h.integrationGroups(r.Context(), id), from.Add(-time.Minute), to.Add(time.Minute))
	ids, err := h.Store.SliceSpanIDs(r.Context(), traceID, members, clause, args)
	if err != nil {
		h.Logger.Warn("trace slice: spans failed", "err", err, "integration", id)
		return nil, false
	}
	kept := make([]store.SpanRow, 0, len(ids))
	for _, row := range rows {
		if _, ok := ids[row.SpanID]; ok {
			kept = append(kept, row)
		}
	}
	return kept, true
}

// linkedTraces resolves BOTH directions of a trace's hand-offs (issue
// #24), returning what it continued from, what it continued into, and
// how many of either were withheld.
//
// The two directions come from different places, and that asymmetry is
// the reason this is not one lookup. An OpenTelemetry link is written on
// the span that was caused, pointing back at its cause — so a trace's
// predecessors are on its own spans, and its successors exist only in
// somebody else's. Reading the first is free; the second needs a search.
//
// The hidden count matters as much as the lists: a chain that is
// silently short looks complete, and "3 more you cannot see" is the
// difference between a permission boundary and a bug in the eyes of
// whoever is reading it.
func (h *Handlers) linkedTraces(r *http.Request, traceID string, spans []store.SpanRow) (from, into []LinkedTrace, hidden int) {
	allowed, hasFilter := h.signalServiceFilter(r, identity.SignalTraces)
	allowedSet := make(map[string]struct{}, len(allowed))
	for _, n := range allowed {
		allowedSet[n] = struct{}{}
	}
	visible := func(services []string) bool {
		return !hasFilter || anyVisible(services, allowedSet)
	}

	// ── Predecessors: straight off this trace's own links.
	seen := map[string]bool{}
	var ids []string
	for _, s := range spans {
		for _, id := range s.LinkTraceIDs {
			if id == "" || id == traceID || seen[id] {
				continue
			}
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) > 0 {
		heads, err := h.Store.TraceHeads(r.Context(), ids)
		if err != nil {
			// A hand-off we cannot summarise is still a hand-off: the
			// span's own link list is already in the response, so the
			// view degrades rather than losing the fact.
			h.Logger.Warn("linked trace heads failed", "err", err)
		}
		for _, hd := range heads {
			if !visible(hd.Services) {
				// Not even the head's existence: naming the service
				// would leak what the policy exists to withhold.
				hidden++
				continue
			}
			from = append(from, LinkedTrace{
				TraceID: hd.TraceID, ServiceName: hd.ServiceName, SpanName: hd.SpanName,
				StartedAt: hd.StartedAt, SpanCount: hd.SpanCount, HasError: hd.HasError,
			})
		}
		// A trace id with no head is one that aged out of retention.
		// Not a permission problem, and not reported as one.
	}

	// ── Successors: search for traces pointing at this one.
	//
	// Bounded below by this trace's own start: an effect cannot precede
	// its cause, so nothing that links here began before we did.
	var earliest time.Time
	for _, s := range spans {
		if earliest.IsZero() || s.Timestamp.Before(earliest) {
			earliest = s.Timestamp
		}
	}
	incoming, err := h.Store.TracesLinkingTo(r.Context(), []string{traceID}, earliest)
	if err != nil {
		h.Logger.Warn("traces linking to failed", "err", err)
		return from, into, hidden
	}
	for _, in := range incoming {
		if in.TraceID == traceID {
			continue // a self-link is not a continuation
		}
		if !visible(in.Services) {
			hidden++
			continue
		}
		into = append(into, LinkedTrace{
			TraceID: in.TraceID, ServiceName: in.ServiceName, SpanName: in.SpanName,
			StartedAt: in.StartedAt, SpanCount: in.SpanCount, HasError: in.HasError,
			FromSpanID: in.LinksToSpan,
		})
	}
	return from, into, hidden
}

func anyVisible(services []string, allowed map[string]struct{}) bool {
	for _, s := range services {
		if _, ok := allowed[s]; ok {
			return true
		}
	}
	return false
}

// helpers

func toSpanSummaries(rows []store.SpanRow) []SpanSummary {
	out := make([]SpanSummary, 0, len(rows))
	for _, r := range rows {
		links := make([]SpanLink, 0, len(r.LinkTraceIDs))
		for k := range r.LinkTraceIDs {
			spanID := ""
			if k < len(r.LinkSpanIDs) {
				spanID = r.LinkSpanIDs[k]
			}
			links = append(links, SpanLink{TraceID: r.LinkTraceIDs[k], SpanID: spanID})
		}
		out = append(out, SpanSummary{
			Timestamp:          r.Timestamp,
			TraceID:            r.TraceID,
			SpanID:             r.SpanID,
			ParentSpanID:       r.ParentSpanID,
			ServiceName:        r.ServiceName,
			SpanName:           r.SpanName,
			SpanKind:           r.SpanKind,
			StatusCode:         r.StatusCode,
			StatusMessage:      r.StatusMessage,
			DurationMs:         float64(r.DurationNs) / 1_000_000,
			Attributes:         mergeAttributes(r.ResourceAttributes, r.SpanAttributes),
			ResourceAttributes: r.ResourceAttributes,
			SpanAttributes:     r.SpanAttributes,
			Links:              links,
			LinksTotal:         r.LinksTotal,
			Events:             spanEvents(r),
			EventsTotal:        r.EventsTotal,
		})
	}
	return out
}

// spanEvents pairs a stored span's parallel event arrays into events.
func spanEvents(r store.SpanRow) []SpanEvent {
	if len(r.EventsName) == 0 {
		return nil
	}
	out := make([]SpanEvent, 0, len(r.EventsName))
	for i, name := range r.EventsName {
		ev := SpanEvent{Name: name}
		if i < len(r.EventsTimestamp) {
			ev.Timestamp = r.EventsTimestamp[i]
		}
		if i < len(r.EventsAttributes) {
			ev.Attributes = r.EventsAttributes[i]
		}
		out = append(out, ev)
	}
	return out
}

// promotedByKey pairs a store row's positional promoted values with the
// column definitions they were queried for (issue #23).
//
// Positional in the query, keyed in the response: the query needs an
// order (one column per key) and the client needs to look values up by
// key, and converting once here is cheaper than making every consumer
// track the index. Empty values are dropped rather than sent as ""; the
// UI renders a missing key and an empty string identically, and omitting
// keeps a page of mostly-blank cells out of the payload.
//
// It walks ATTRIBUTE columns only, and must: the values come from
// MessageColumnKeys, which skips built-ins. Zipping the full column
// list against that slice shifts every value one place to the left for
// each built-in ahead of it — a bug that produces plausible-looking
// data (the right values, under the wrong headings) rather than an
// error, so it survives everything except reading the table.
func promotedByKey(cols []integrations.MessageColumn, values []string) map[string]string {
	if len(cols) == 0 || len(values) == 0 {
		return nil
	}
	out := make(map[string]string, len(values))
	i := 0
	for _, c := range cols {
		if !c.IsAttribute() {
			continue
		}
		if i >= len(values) {
			break
		}
		if values[i] != "" {
			out[c.Key] = values[i]
		}
		i++
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// mergeAttributes flattens resource and span attributes into a single
// map for UI display. Span attributes win on conflict because they're
// more specific to the operation.
func mergeAttributes(resource, span map[string]string) map[string]string {
	if len(resource) == 0 && len(span) == 0 {
		return nil
	}
	out := make(map[string]string, len(resource)+len(span))
	for k, v := range resource {
		out[k] = v
	}
	for k, v := range span {
		out[k] = v
	}
	return out
}

func toIntegrationRefs(ints []integrations.Integration) []IntegrationRef {
	out := make([]IntegrationRef, 0, len(ints))
	for _, i := range ints {
		out = append(out, IntegrationRef{
			ID:   i.ID.String(),
			Slug: i.Slug,
			Name: i.Name,
		})
	}
	return out
}
