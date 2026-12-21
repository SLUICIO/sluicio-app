// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Command cell-api is the cell's HTTP API. It exposes read endpoints
// backed by the cell's ClickHouse telemetry store and the cell's
// Postgres metadata (integration definitions, alert rules, etc.).
//
// v0.2 endpoints:
//
//	GET    /api/v1/services                              list of services
//	GET    /api/v1/services/{name}                       per-service stats
//	GET    /api/v1/search?q=...                          keyword search
//	GET    /api/v1/traces/{traceId}                      spans in a trace
//	GET    /api/v1/integrations                          list integrations
//	POST   /api/v1/integrations                          create
//	GET    /api/v1/integrations/{id}                     detail + services
//	PUT    /api/v1/integrations/{id}                     update
//	DELETE /api/v1/integrations/{id}                     delete
//	POST   /api/v1/integrations/{id}/matchers            add matcher
//	DELETE /api/v1/integrations/{id}/matchers/{mId}      remove matcher
//	GET    /api/v1/tags                                  list tags
//	POST   /api/v1/tags                                  create tag
//	GET    /api/v1/tags/{id}                             get tag
//	PATCH  /api/v1/tags/{id}                             update tag
//	DELETE /api/v1/tags/{id}                             delete tag
//	GET    /api/v1/integrations/{id}/tags                tags on integration
//	POST   /api/v1/integrations/{id}/tags/{tagId}        attach tag
//	DELETE /api/v1/integrations/{id}/tags/{tagId}        detach tag
//	GET    /api/v1/services/{name}/tags                  tags on service
//	POST   /api/v1/services/{name}/tags/{tagId}          attach tag
//	DELETE /api/v1/services/{name}/tags/{tagId}          detach tag
//	GET    /healthz                                      liveness
package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/ee/audit"
	pkgaudit "github.com/sluicio/sluicio-app/pkg/audit"
	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
	"github.com/sluicio/sluicio-app/pkg/env"
	"github.com/sluicio/sluicio-app/pkg/httpserver"
	"github.com/sluicio/sluicio-app/pkg/license"
	"github.com/sluicio/sluicio-app/pkg/log"
	"github.com/sluicio/sluicio-app/pkg/mail"
	impostgres "github.com/sluicio/sluicio-app/pkg/postgres"
	"github.com/sluicio/sluicio-app/pkg/version"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/advisor"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/alerting"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/attrkeys"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/catalog"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/collectorversion"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/dashboards"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/demand"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/deploymentlimits"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/envctx"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/envrole"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/erroracks"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/errordays"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/errornotify"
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
	"github.com/sluicio/sluicio-app/services/cell-api/internal/migrations"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/monitoringtemplates"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/notifyprofiles"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/notifytemplates"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/oauth"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/payloadlinks"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/proposals"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/retention"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/rollup"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/schemas"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/servicefacets"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/servicemeta"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/servicetypes"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/settings"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/stateexport"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/systemtypes"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/tags"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/tracecompletion"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/xregistry"
)

const serviceName = "cell-api"

func main() {
	logger := log.New(serviceName, log.FormatJSON)
	logger.Info("starting",
		"version", version.Version,
		"commit", version.Commit,
		"build_date", version.BuildDate,
	)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// ClickHouse — read-only consumer.
	chCfg := imclickhouse.ConfigFromEnv()
	chConn, err := imclickhouse.Open(ctx, chCfg)
	if err != nil {
		logger.Error("open clickhouse failed", "err", err)
		os.Exit(1)
	}
	defer chConn.Close()
	logger.Info("clickhouse ready", "endpoint", chCfg.Endpoint, "database", chCfg.Database)

	// Postgres — owns integrations and (later) alert rules.
	pg, err := impostgres.PoolFromEnv(ctx)
	if err != nil {
		logger.Error("open postgres failed", "err", err)
		os.Exit(1)
	}
	defer pg.Close()
	if err := impostgres.Migrate(ctx, pg, migrations.FS, migrations.Dir); err != nil {
		logger.Error("postgres migrate failed", "err", err)
		os.Exit(1)
	}
	logger.Info("postgres ready")

	integrationStore := integrations.NewStore(pg)
	resolver := integrations.NewResolver(integrationStore, 5*time.Second)
	facetRegistry := servicetypes.NewRegistry()
	facetMappingsStore := facetmappings.NewStore(pg)
	facetOverridesStore := facetoverrides.NewStore(pg)
	messageViews := messageviews.NewStore(pg)
	dashboardStore := dashboards.NewStore(pg)
	tagStore := tags.NewStore(pg)
	alertStore := alerting.NewStore(pg)
	serviceMetaStore := servicemeta.NewStore(pg)
	metadataStore := metadata.NewStore(pg)
	catalogStore := catalog.NewStore(pg)
	schemasStore := schemas.NewStore(pg)
	mapsStore := maps.NewStore(pg)
	identityStore := identity.NewStore(pg)
	erroracksStore := erroracks.NewStore(pg)
	profilesStore := notifyprofiles.NewStore(pg)
	monitoringTemplateStore := monitoringtemplates.NewStore(pg)
	eventSubsStore := eventsubs.NewStore(pg)
	proposalStore := proposals.NewStore(pg)
	systemTypeStore := systemtypes.NewStore(pg)
	// Ensure an org-wide default notification profile exists so resolution
	// always has a final fallback.
	if err := profilesStore.EnsureOrgDefault(ctx, integrations.DefaultOrgID); err != nil {
		logger.Warn("ensure default notification profile failed", "err", err)
	}

	// Managed mode: this instance is run by a platform on behalf of
	// someone else, rather than by the people using it. Read once, here,
	// and injected - so nothing downstream re-reads the environment and
	// reaches a different conclusion about which kind of instance this is.
	managed := env.Bool("SLUICIO_MANAGED", false)
	// Email off for the whole instance, whoever runs it: no mail server
	// can be set, no email channel kept or created, no mail sent. Read
	// once, like managed, and injected.
	emailDisabled := env.Bool("SLUICIO_EMAIL_DISABLED", false)
	// Organization names fixed by whoever runs the instance: no rename or
	// re-slug from inside it, by an org admin or an operator.
	orgManagementDisabled := env.Bool("SLUICIO_ORG_MANAGEMENT_DISABLED", false)
	// Limits the deployment sets on the instance. A malformed value stops
	// startup rather than meaning "no limit": a limit someone set and
	// mistyped must not vanish without a word.
	storageLimit, err := imclickhouse.StorageLimitFromEnv()
	if err != nil {
		logger.Error("invalid storage limit; refusing to start", "err", err)
		os.Exit(1)
	}
	entityLimit, err := deploymentlimits.MonitoredEntityLimitFromEnv()
	if err != nil {
		logger.Error("invalid monitored entity limit; refusing to start", "err", err)
		os.Exit(1)
	}
	planURL, err := deploymentlimits.PlanURLFromEnv()
	if err != nil {
		logger.Error("invalid plan URL; refusing to start", "err", err)
		os.Exit(1)
	}
	limitsStore := deploymentlimits.New(pg)
	// Written at every start, so removing the setting removes the limit.
	if err := limitsStore.SetMonitoredEntityLimit(ctx, entityLimit); err != nil {
		logger.Error("could not record the monitored entity limit; refusing to start", "err", err)
		os.Exit(1)
	}
	if entityLimit > 0 {
		logger.Info("monitored entity limit set", "integrations_and_systems", entityLimit)
	}
	if storageLimit.Bytes > 0 {
		logger.Info("storage limit set", "limit_bytes", storageLimit.Bytes, "action", storageLimit.Action)
	}
	bootstrapToken := strings.TrimSpace(os.Getenv("SLUICIO_BOOTSTRAP_TOKEN"))
	identityStore.SetManaged(managed)

	// Bootstrap a usable password for the migration-0017-seeded admin
	// user the first time the cell-api boots against a fresh DB. The
	// migration leaves password_hash NULL; we fill it with argon2id(
	// "admin") and set must_reset_password=true so the first login
	// flow can force a rotation. Idempotent — does nothing once the
	// hash is populated.
	//
	// NOT on a managed instance. A documented password on an instance that
	// is reachable before its owner has opened it is an open door, and the
	// whole point of the claim token is that there is no other way in. The
	// seeded row keeps its NULL hash and cannot be signed in to at all.
	if managed {
		logger.Info("managed mode: skipping the seeded admin password; the instance is claimed with a setup token")
	} else if err := identityStore.BootstrapSeedAdminPassword(ctx, "admin@sluicio.local", "admin"); err != nil {
		logger.Warn("seed admin password bootstrap failed", "err", err)
	}

	// Promote the seeded admin to cell operator on a fresh cell — but only
	// if no operator exists yet, so a later demotion (or a hand-picked
	// operator) sticks across restarts. In single-org self-hosted this
	// keeps the admin in full control of orgs + cell-wide settings.
	//
	// A managed instance has no operator: EnsureBootstrapOperator does
	// nothing there, and the claiming user becomes an org admin instead.
	if promoted, err := identityStore.EnsureBootstrapOperator(ctx, "admin@sluicio.local"); err != nil {
		logger.Warn("bootstrap operator failed", "err", err)
	} else if promoted != "" {
		// Who, not "the seeded admin": after an instance has been claimed
		// the seed row carries the claimant's address, and on the way back
		// from managed mode the promotion finds them by org role instead.
		logger.Info("promoted to cell operator", "email", promoted)
	}

	// A managed instance with no claim token cannot be claimed by anybody.
	// Loud, because it is a deployment mistake that looks like a working
	// instance right up until the owner tries to sign in - and the
	// alternative, leaving the claim open, hands the instance to whoever
	// finds the address first.
	if managed && bootstrapToken == "" {
		logger.Error("managed mode is on but SLUICIO_BOOTSTRAP_TOKEN is not set: " +
			"nobody can claim this instance, and first-user setup will be refused")
	}

	// Optional expiry on the claim token (RFC 3339). Whoever issues the
	// token owns its lifetime; this bounds a link that was sent and never
	// used, so it does not stay good for ever on its own.
	var bootstrapExpiry time.Time
	if raw := strings.TrimSpace(os.Getenv("SLUICIO_BOOTSTRAP_TOKEN_EXPIRES_AT")); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		switch {
		case err != nil && managed:
			// Refuse to start. A value nobody can read is a deployment
			// mistake, and the two ways to be wrong about it are not
			// equal: treating it as "no expiry" leaves a token live for
			// ever because of a typo. Starting anyway with the claim
			// silently disarmed is barely better - the instance then looks
			// healthy while the one thing it exists to do is broken, and
			// the person waiting for the setup link has no way to tell.
			// Not starting says it where a deployment is already looking.
			logger.Error("SLUICIO_BOOTSTRAP_TOKEN_EXPIRES_AT is not a valid RFC 3339 time; "+
				"refusing to start rather than treating it as no expiry",
				"value", raw, "err", err)
			os.Exit(1)
		case err != nil:
			// Self-hosted: the token is ignored anyway, so this is noise
			// rather than a risk. Say it once and carry on.
			logger.Warn("ignoring SLUICIO_BOOTSTRAP_TOKEN_EXPIRES_AT: not a valid RFC 3339 time",
				"value", raw, "err", err)
		default:
			bootstrapExpiry = t
			if managed && time.Now().After(t) {
				logger.Error("the claim token for this instance expired; it can no longer be claimed",
					"expired_at", t.Format(time.RFC3339))
			} else if managed {
				logger.Info("claim token expires", "at", t.Format(time.RFC3339))
			}
		}
	}

	// Enterprise license manager (ee/license). Verified offline against the
	// embedded public key. A missing/invalid key is not fatal — the core
	// runs fully and Enterprise features stay gated off.
	licenseMgr, err := license.NewManager()
	if err != nil {
		logger.Error("license manager init failed", "err", err)
		os.Exit(1)
	}
	if err := licenseMgr.LoadFromEnv(); err != nil {
		logger.Warn("license key present but invalid; continuing unlicensed", "err", err)
	}
	if st := licenseMgr.Status(); st.Licensed {
		logger.Info("enterprise license loaded", "customer", st.Customer, "plan", st.Plan, "entitlements", st.Entitlements, "warning", st.Warning)
	} else {
		logger.Info("running without an enterprise license; EE features disabled")
	}
	// Watch the license file, when that is where the license came from.
	// A term-length license is renewed as often as the contract runs -
	// quarterly means four new keys a year - and without this each one
	// costs a restart of the cell, taking the UI and alert evaluation
	// down with it on the customer's own box.
	if path := licenseMgr.FilePath(); path != "" {
		every := env.Duration("LICENSE_RELOAD_INTERVAL", time.Minute)
		logger.Info("watching the license file for renewals", "path", path, "interval", every)
		go licenseMgr.WatchFile(ctx, every, func(changed bool, err error) {
			if err != nil {
				// Keeps the license already in force: a half-written or
				// briefly missing file is the delivery in progress, not a
				// customer who stopped being entitled.
				logger.Warn("license reload failed; keeping the license in force", "path", path, "err", err)
				return
			}
			if !changed {
				return
			}
			st := licenseMgr.Status()
			logger.Info("license reloaded", "customer", st.Customer, "plan", st.Plan,
				"entitlements", st.Entitlements, "expires_at", st.ExpiresAt, "warning", st.Warning)
		})
	} else if os.Getenv("SLUICIO_LICENSE_KEY") != "" {
		// Worth saying out loud: someone who sets both and then edits the
		// file will watch nothing happen and have no way to tell why.
		logger.Info("license came from SLUICIO_LICENSE_KEY; renewals need a restart (use SLUICIO_LICENSE_FILE to reload in place)")
	}

	chStore := store.New(chConn)
	// The open-error history's finished days outlive a restart.
	chStore.SetErrorDays(errordays.PG{Pool: pg})
	// cell-api's own loopback base, for the HTTP MCP endpoint's self-dispatch.
	selfAddr := env.String("CELL_API_ADDR", ":8081")
	selfPort := selfAddr[strings.LastIndex(selfAddr, ":")+1:]
	if selfPort == "" {
		selfPort = "8081"
	}
	selfBaseURL := "http://127.0.0.1:" + selfPort

	// Audit recorder: the Enterprise Postgres store, optionally wrapped
	// with an off-box sink. The sink is deployment-config only (env, not
	// API) so a compromised admin session can't redirect the security log.
	var auditRecorder pkgaudit.Recorder = audit.NewStore(pg)
	if sinkURL := strings.TrimSpace(os.Getenv("SLUICIO_AUDIT_SINK_URL")); sinkURL != "" {
		auditRecorder = pkgaudit.NewForwarding(auditRecorder, sinkURL, os.Getenv("SLUICIO_AUDIT_SINK_SECRET"), logger)
		logger.Info("audit sink enabled", "url", sinkURL,
			"signed", os.Getenv("SLUICIO_AUDIT_SINK_SECRET") != "")
	}

	handlers := &api.Handlers{
		License:     licenseMgr,
		SelfBaseURL: selfBaseURL,
		// See the managed-mode block above: read from the environment once,
		// passed everywhere it is needed.
		Managed:                 managed,
		ManagedWhiteLabel:       managed && env.Bool("SLUICIO_MANAGED_WHITE_LABEL", false),
		EmailDisabled:           emailDisabled,
		OrgManagementDisabled:   orgManagementDisabled,
		MonitoredEntityLimit:    entityLimit,
		PlanURL:                 planURL,
		StorageLimit:            storageLimit,
		DeploymentToken:         strings.TrimSpace(os.Getenv("SLUICIO_DEPLOYMENT_TOKEN")),
		Limits:                  limitsStore,
		BootstrapToken:          bootstrapToken,
		BootstrapTokenExpiresAt: bootstrapExpiry,
		ViaToken:                api.NewViaToken(),
		// Safety valve against a looping caller flooding ClickHouse.
		// Generous by design — see ratelimit.go.
		Limiter:             api.NewRateLimiter(0, 0),
		Audit:               auditRecorder,
		Store:               chStore,
		ClickHouseConn:      chConn,
		Integrations:        integrationStore,
		Resolver:            resolver,
		ServiceFacets:       facetRegistry,
		ServiceFacetsCustom: servicefacets.NewStore(pg),
		FacetMappings:       facetMappingsStore,
		FacetOverrides:      facetOverridesStore,
		MessageViews:        messageViews,
		Dashboards:          dashboardStore,
		Tags:                tagStore,
		ExtLinks:            extlinks.NewStore(pg),
		Alerts:              alertStore,
		Maintenance:         maintenance.NewStore(pg),
		NotifyTemplates:     notifytemplates.NewStore(pg),
		PayloadLinks:        payloadlinks.NewStore(pg),
		EventSubs:           eventSubsStore,
		Proposals:           proposalStore,
		PGPool:              pg,
		ServiceMeta:         serviceMetaStore,
		Metadata:            metadataStore,
		Catalog:             catalogStore,
		Schemas:             schemasStore,
		Maps:                mapsStore,
		Identity:            identityStore,
		IngestKeys:          ingestkeys.New(pg),
		ErrorAcks:           erroracksStore,
		Profiles:            profilesStore,
		Templates:           monitoringTemplateStore,
		SystemTypes:         systemTypeStore,
		OAuth:               oauth.NewStore(pg),
		AuthMW:              &middleware.Resolver{Identity: identityStore},
		Logger:              logger,
	}

	// Background catalog reconciler: keeps the Postgres services + the
	// integration_services membership in sync with what ClickHouse is
	// seeing. A 30-second cadence is generous; the warm tick on start
	// means first requests already see the latest membership. Handlers
	// also call RunOnce explicitly after integration / matcher edits so
	// users don't have to wait for the tick.
	// bgCtx scopes every background ClickHouse read to the default org
	// (Phase-2 tenant isolation). These loops run single-org today; their
	// reads must still be org-filtered like request reads. Request-path
	// reconciles (handlers call RunOnce) use the request org via the
	// middleware-stamped context instead.
	//
	// They also run as background work, one thread each: measured on a
	// small cell, page reads that overlapped one of these loops were about
	// nine times slower than those that did not, with the server under one
	// busy core on average.
	bgCtx := imclickhouse.WithBackground(imclickhouse.WithOrgFilter(ctx, integrations.DefaultOrgID.String()))

	catalogReconciler := catalog.NewReconciler(
		catalogStore, integrationStore, chStore, identityStore, integrations.DefaultOrgID,
		logger, 30*time.Second, 90*24*time.Hour,
	)
	handlers.CatalogReconciler = catalogReconciler
	catalogReconciler.Watermarks = catalogStore
	// Announce first-time service discoveries to event subscriptions.
	// handlers.Events is assigned a few lines below, well before the
	// reconciler's first 30s tick; the closure reads it per call.
	catalogReconciler.OnServiceDiscovered = func(ctx context.Context, serviceName string) {
		handlers.Events.Emit(ctx, integrations.DefaultOrgID, "com.sluicio.service.discovered", serviceName,
			eventsubs.Audience{ServiceNames: []string{serviceName}},
			map[string]any{"service": serviceName})
	}
	// Persisted facet detection (issue #26). Classification is a
	// property of the SERVICE, so it is computed here on a slow cadence
	// over a wide window and stored, rather than derived from whichever
	// window a reader happens to have selected.
	catalogReconciler.DetectFacets = handlers.DetectServiceFacets
	// Integrations are classified separately, from their own slice of
	// their members' traffic. Unioning the members' facets gave every
	// integration on a shared runtime the same answer, which is the
	// common case for a host running several flows.
	catalogReconciler.DetectIntegrationFacets = handlers.DetectIntegrationFacetsForOrg
	catalogReconciler.FacetInterval = 15 * time.Minute
	// The resource-attribute snapshot gets the same treatment as facet
	// detection, and for the same reason: it is an ARRAY JOIN over the
	// traces table, and it used to run on every 30s tick over the
	// reconcile window's ninety days. Measured on a customer cell at two
	// seconds and 94 MiB a pass, twice a minute, for ever.
	catalogReconciler.AttrInterval = 15 * time.Minute
	catalogReconciler.AttrWindow = 24 * time.Hour
	// Constructed here rather than beside the retention enforcer below,
	// because the facet pass needs to read the retention policy.
	settingsStore := settings.NewStore(pg)
	// Where a row's environment is read from (#40), applied at read time.
	if te, err := settingsStore.GetTelemetryEnvironment(ctx); err != nil {
		logger.Warn("telemetry environment setting not loaded; using the defaults", "err", err)
	} else {
		store.SetEnvironmentConfig(store.EnvironmentConfig{Key: te.Key, Aliases: te.Aliases})
		envrole.Set(envrole.Config{Roles: te.Roles})
	}
	// A configured environment key is materialized so reads need not open
	// the attribute maps (#47). The pass recomputes stored data when the key
	// changes and switches reads over once that is done; until then they
	// read the maps. Cheap when nothing changed, so it simply runs often.
	go func() {
		ready := false
		for {
			ok, err := chStore.SyncEnvironmentColumns(ctx)
			switch {
			case err != nil:
				logger.Warn("environment columns not synced; reads use the attribute maps", "err", err)
			case ok && !ready:
				logger.Info("environment key read from its materialized columns")
			}
			ready = ok
			select {
			case <-ctx.Done():
				return
			case <-time.After(30 * time.Second):
			}
		}
	}()

	// Two windows, not one (issue #26). The pass PROFILES fourteen days,
	// which bounds a ClickHouse read that runs every FacetInterval; a
	// facet EXPIRES on the telemetry retention, so it lasts exactly as
	// long as the spans that could re-detect it. Collapsing them into a
	// single constant dropped a monthly flow's classification halfway
	// through every month on any cell retaining more than a fortnight.
	catalogReconciler.FacetEvidenceWindow = 14 * 24 * time.Hour
	catalogReconciler.FacetRetention = func(ctx context.Context) time.Duration {
		policy, err := settingsStore.GetRetention(ctx)
		if err != nil {
			logger.Warn("facet expiry: retention lookup failed; using the profile window", "err", err)
			return 0
		}
		return time.Duration(policy.Traces.Days) * 24 * time.Hour
	}
	go catalogReconciler.Run(bgCtx)
	logger.Info("catalog reconciler started")

	traceCompletionStore := tracecompletion.NewStore(pg)
	// Every integration's traffic per hour, so a day or a week on the list
	// and the dashboard reads hours instead of spans (internal/rollup).
	rollupWorker := &rollup.Worker{
		CH: chStore, State: rollup.PGState{Pool: pg}, Org: integrations.DefaultOrgID, Log: logger,
		Retention: catalogReconciler.FacetRetention,
		Scopes: func(ctx context.Context) ([]rollup.Scope, error) {
			scopes, err := handlers.IntegrationScopes(ctx, integrations.DefaultOrgID)
			if err != nil {
				return nil, err
			}
			// The start spans of each integration's rules, whose messages
			// its rows count too. A failed read fails the tick rather than
			// passing for "no gate", which would rebuild them all.
			rules, err := traceCompletionStore.EnabledForEval(ctx, integrations.DefaultOrgID)
			if err != nil {
				return nil, fmt.Errorf("trace-completion rules: %w", err)
			}
			byIntegration := map[uuid.UUID][]tracecompletion.Rule{}
			for _, r := range rules {
				byIntegration[r.IntegrationID] = append(byIntegration[r.IntegrationID], r)
			}
			out := make([]rollup.Scope, 0, len(scopes))
			for _, sc := range scopes {
				out = append(out, rollup.Scope{ID: sc.ID, Services: sc.Services, Groups: sc.Groups, StartSpans: api.StartSpansOf(byIntegration[sc.ID])})
			}
			return out, nil
		},
		Busy: imclickhouse.PagesBusy,
		Late: chStore.LateMinutes, Marks: catalogStore,
	}
	// ROLLUP_INTERVAL shortens the tick for the nightly performance gate
	// (deploy/loadtest): a fresh cell rebuilds its history a few
	// integration-days a tick, and at a minute a tick a week of 32
	// integrations takes the better part of an hour, while the open errors
	// read the part not yet rolled from spans. Logged when set.
	if d := envDuration("ROLLUP_INTERVAL", 0); d > 0 {
		rollupWorker.Interval = d
		logger.Warn("rollup tick shortened from the shipped default", "interval", d, "default", time.Minute)
	}
	go rollupWorker.Run(bgCtx)

	// The attribute keys the spans carried, per day, so the pages that
	// offer an integration's keys read days of keys instead of a week of
	// spans per open (internal/attrkeys).
	attrKeysStore := attrkeys.NewStore(pg)
	handlers.AttributeKeys = attrKeysStore
	attrKeysWorker := &attrkeys.Worker{
		CH: chStore, Store: attrKeysStore, Org: integrations.DefaultOrgID, Log: logger,
		Busy: imclickhouse.PagesBusy,
		Slices: func(ctx context.Context) ([]attrkeys.Slice, error) {
			selects, err := handlers.SlicedIntegrations(ctx, integrations.DefaultOrgID)
			if err != nil {
				return nil, err
			}
			out := make([]attrkeys.Slice, 0, len(selects))
			for _, sc := range selects {
				out = append(out, attrkeys.Slice{ID: sc.ID, Services: sc.Services, Groups: sc.Groups})
			}
			return out, nil
		},
	}
	go attrKeysWorker.Run(bgCtx)

	// Message types in the spans become schemas, for the attributes the
	// organization chose (#52). Does nothing until it has.
	schemaDiscovery := &schemas.Discoverer{
		CH: chStore, Store: schemasStore, Org: integrations.DefaultOrgID, Log: logger,
		Busy: imclickhouse.PagesBusy,
		Slices: func(ctx context.Context) ([]schemas.Slice, error) {
			selects, err := handlers.SlicedIntegrations(ctx, integrations.DefaultOrgID)
			if err != nil {
				return nil, err
			}
			out := make([]schemas.Slice, 0, len(selects))
			for _, sc := range selects {
				out = append(out, schemas.Slice{ID: sc.ID, Services: sc.Services, Groups: sc.Groups})
			}
			return out, nil
		},
	}
	handlers.SchemaDiscovery = schemaDiscovery
	go schemaDiscovery.Run(bgCtx)

	// Where a registry's message definitions and the telemetry name the
	// same message, a proposal asks whether its schema belongs there.
	schemaSuggester := &schemas.Suggester{
		CH: chStore, Store: schemasStore, Inbox: api.SchemaSuggestions{H: handlers}, Org: integrations.DefaultOrgID,
		Busy: imclickhouse.PagesBusy, Log: logger,
	}
	handlers.SchemaSuggester = schemaSuggester
	go schemaSuggester.Run(bgCtx)

	// The organization's schema registries, read into the catalogue (#44).
	// On a managed instance whoever connects one is not who runs the
	// machine, so the reader stays off the private network around it.
	schemaRegistries := &schemas.RegistrySyncer{
		Store: schemasStore, Client: xregistry.NewClient(managed), Org: integrations.DefaultOrgID, Log: logger,
		Changed: func(ctx context.Context, reg schemas.Registry, res schemas.SyncResult) {
			handlers.RecordRegistrySync(ctx, integrations.DefaultOrgID, reg, res)
		},
		Synced: schemaSuggester.Kick,
	}
	handlers.SchemaRegistries = schemaRegistries
	go schemaRegistries.Run(bgCtx)

	// Background alerting: evaluate metric rules and deliver firings to
	// channels. Shares the ClickHouse + Postgres stores; stops with ctx.
	alertEngine := alerting.NewEngine(alertStore, metricEvaluatorAdapter{chStore, catalogStore, integrationStore, integrations.DefaultOrgID}, logCounterAdapter{chStore, catalogStore, integrationStore, integrations.DefaultOrgID}, traceErrorCounterAdapter{chStore, catalogStore, integrationStore, erroracksStore, integrations.DefaultOrgID}, integrations.DefaultOrgID, logger)
	// Route deliveries through global/integration/team channels when a rule
	// has none of its own.
	// Name-pattern access policies resolve "integrations called abc*" to
	// concrete ids at grant time, so identity needs a way to enumerate
	// them. Injected rather than imported, keeping identity at the bottom
	// of the dependency graph like the expanders above it.
	identityStore.SetEntityListers(
		func(ctx context.Context, orgID uuid.UUID) ([]identity.NamedEntity, error) {
			rows, err := integrationStore.List(ctx, orgID)
			if err != nil {
				return nil, err
			}
			out := make([]identity.NamedEntity, 0, len(rows))
			for _, r := range rows {
				out = append(out, identity.NamedEntity{ID: r.ID, Name: r.Name})
			}
			return out, nil
		},
		func(ctx context.Context, orgID uuid.UUID) ([]identity.NamedEntity, error) {
			rows, err := catalogStore.ListSystems(ctx, orgID)
			if err != nil {
				return nil, err
			}
			out := make([]identity.NamedEntity, 0, len(rows))
			for _, r := range rows {
				out = append(out, identity.NamedEntity{ID: r.ID, Name: r.Name})
			}
			return out, nil
		},
	)

	alertEngine.SetChannelResolver(profilesStore)
	// Checks bound to an integration are evaluated per environment (#40).
	alertEngine.SetEnvironmentLister(&environmentListerAdapter{s: chStore, catalog: catalogStore, integs: integrationStore})
	// Trace-latency rules ("response time over X") read the same service set
	// as trace_error, then ask ClickHouse for the windowed quantile latency.
	alertEngine.SetLatencyEvaluator(traceLatencyEvaluatorAdapter{chStore, catalogStore, integrationStore, integrations.DefaultOrgID})
	// Trace-volume rules ("fewer than X traces") read the same service set,
	// then count distinct traces — zero counts as below (dead-man's-switch).
	alertEngine.SetVolumeEvaluator(traceVolumeEvaluatorAdapter{chStore, catalogStore, integrationStore, traceCompletionStore, integrations.DefaultOrgID})
	// Span-attribute rules ("documents.failed > 0") resolve the same service
	// set, then count traces carrying a matching span whatever its status.
	alertEngine.SetTraceAttributeCounter(traceAttributeCounterAdapter{chStore, catalogStore, integrationStore, integrations.DefaultOrgID})
	go alertEngine.Run(bgCtx)

	// Error notifier: sends one notification when a service's unacknowledged
	// errors open, routed via the same global/integration channels.
	// ERROR_NOTIFY_INTERVAL (a Go duration) overrides the default cadence.
	notifyInterval := time.Duration(0)
	if v := os.Getenv("ERROR_NOTIFY_INTERVAL"); v != "" {
		if d, derr := time.ParseDuration(v); derr == nil {
			notifyInterval = d
		}
	}
	errorNotifier := errornotify.New(chStore, erroracksStore, profilesStore, alertStore, catalogStore, integrations.DefaultOrgID, logger, notifyInterval)
	// Route by the integrations' service rules at once, not by the
	// catalog's reconciled membership, which trails a new service.
	errorNotifier.IntegrationsFor = func(ctx context.Context, service string) ([]uuid.UUID, error) {
		ints, err := resolver.IntegrationsFor(ctx, integrations.DefaultOrgID, service)
		ids := make([]uuid.UUID, 0, len(ints))
		for _, i := range ints {
			ids = append(ids, i.ID)
		}
		return ids, err
	}
	errorNotifier.NotifyingIntegrations = integrationStore.NotifyingUnacknowledgedErrors
	go errorNotifier.Run(bgCtx)
	logger.Info("alert engine started")

	// Outbound event subscriptions (issue #4): the emitter fans domain
	// events (audit-derived config events + alert.fired/resolved) out to
	// matching subscriptions; the worker drains the queue to webhook
	// destinations with the same signing/CE contract as alert webhooks.
	handlers.Events = &eventsubs.Emitter{
		Store:       eventSubsStore,
		CanGroupSee: handlers.CanGroupSeeAudience,
		Log:         logger,
	}
	eventWorker := &eventsubs.Worker{
		Store: eventSubsStore,
		ResolveChannel: func(ctx context.Context, subID uuid.UUID) (string, string, string, error) {
			orgID, chID, err := eventSubsStore.ChannelRef(ctx, subID)
			if err != nil {
				return "", "", "", err
			}
			ch, err := alertStore.GetChannel(ctx, orgID, chID)
			if err != nil {
				return "", "", "", err
			}
			return ch.Config["url"], strings.TrimSpace(ch.Config["secret"]), ch.Config["format"], nil
		},
		Log: logger,
	}
	go eventWorker.Run(bgCtx)
	logger.Info("event subscriptions worker started")
	errorNotifier.EmitEvent = func(ctx context.Context, serviceName string, errorTraces uint64, integrationID *uuid.UUID) {
		handlers.Events.Emit(ctx, integrations.DefaultOrgID, "com.sluicio.errors.opened", serviceName,
			eventsubs.Audience{ServiceNames: []string{serviceName}, IntegrationID: integrationID},
			map[string]any{"service": serviceName, "error_traces": errorTraces})
	}

	// Cell-wide settings + retention enforcer. The settings store is the
	// canonical source for telemetry.retention.*; the enforcer pushes
	// those values into ClickHouse TTL on a periodic loop and
	// synchronously on PATCH (the API handler calls ApplyOnce). 1h tick
	// is the safety-net cadence — ALTER TABLE … MODIFY TTL is metadata-
	// only so the steady-state cost is microseconds.
	handlers.Settings = settingsStore

	// Cell secret-encryption key. Encrypts MFA TOTP secrets and the replayable
	// credentials stored at rest — the SMTP relay password and OIDC client
	// secrets. SLUICIO_MFA_KEY (base64 32 bytes) takes precedence; otherwise a
	// key is generated + persisted so it works out-of-box. A bad/missing key
	// disables MFA enrollment and leaves those credentials as plaintext (the
	// pre-encryption behavior) rather than blocking startup.
	var secretKey []byte
	if b64 := env.String("SLUICIO_MFA_KEY", ""); b64 != "" {
		if key, err := base64.StdEncoding.DecodeString(b64); err == nil && len(key) == 32 {
			secretKey = key
		} else {
			logger.Warn("SLUICIO_MFA_KEY is not valid base64-encoded 32 bytes; MFA and secret-at-rest encryption disabled")
		}
	} else if key, err := settingsStore.GetOrCreateMFAKey(ctx); err != nil {
		logger.Warn("could not obtain secret-encryption key; MFA and secret-at-rest encryption disabled", "err", err)
	} else {
		secretKey = key
	}
	if secretKey != nil {
		identityStore.SetMFAKey(secretKey)
		settingsStore.SetSecretKey(secretKey)
		// One-time migrations: encrypt any secret written as plaintext before
		// encryption-at-rest existed. Idempotent — safe to run every boot.
		if migrated, err := settingsStore.EncryptSMTPSecretAtRest(ctx); err != nil {
			logger.Warn("smtp secret at-rest migration failed", "err", err)
		} else if migrated {
			logger.Info("encrypted stored SMTP password at rest")
		}
		if n, err := identityStore.EncryptProviderSecretsAtRest(ctx); err != nil {
			logger.Warn("sso client-secret at-rest migration failed", "err", err)
		} else if n > 0 {
			logger.Info("encrypted stored SSO client secrets at rest", "count", n)
		}
	}

	// Global transactional-email transport. Config resolves at send time:
	// SLUICIO_SMTP_* env as defaults, overlaid by anything an admin set in
	// Settings → System (so UI edits take effect without a restart).
	resolveSMTP := func(ctx context.Context) (mail.Config, error) {
		// Email off: there is no transport, whatever the environment or
		// the stored settings say. Every sender reads "not configured" and
		// takes the path it already has for that (a password reset logs
		// rather than mails; a share hands back its link).
		if emailDisabled {
			return mail.Config{}, nil
		}
		cfg := mail.Config{
			Host:     env.String("SLUICIO_SMTP_HOST", ""),
			Port:     env.String("SLUICIO_SMTP_PORT", ""),
			Username: env.String("SLUICIO_SMTP_USERNAME", ""),
			Password: env.String("SLUICIO_SMTP_PASSWORD", ""),
			From:     env.String("SLUICIO_SMTP_FROM", ""),
			FromName: env.String("SLUICIO_SMTP_FROM_NAME", "Sluicio"),
		}
		// On a managed instance the transport belongs to the platform, so
		// the environment is the whole answer and the stored settings are
		// ignored - not deleted. Switching managed mode off brings back
		// whatever an admin had configured before.
		if managed {
			return cfg, nil
		}
		s, err := settingsStore.GetSMTP(ctx)
		if err != nil {
			return cfg, nil // fall back to env on a settings read error
		}
		if s.Host != "" {
			cfg.Host = s.Host
		}
		if s.Port != "" {
			cfg.Port = s.Port
		}
		if s.Username != "" {
			cfg.Username = s.Username
		}
		if s.Password != "" {
			cfg.Password = s.Password
		}
		if s.From != "" {
			cfg.From = s.From
		}
		if s.FromName != "" {
			cfg.FromName = s.FromName
		}
		return cfg, nil
	}
	handlers.Mail = mail.NewSender(resolveSMTP)
	// Email alert channels reuse this system SMTP transport unless they set
	// their own server: expose it to the alerting delivery worker as the
	// channel-config keys its email notifier reads.
	alerting.SetManaged(managed)
	alerting.SetEmailDisabled(emailDisabled)
	if emailDisabled {
		removeEmailChannels(ctx, alertStore, auditRecorder, licenseMgr.Entitled(license.FeatureAuditLog), logger)
	}
	alerting.SetSystemMailResolver(func(ctx context.Context) map[string]string {
		c, err := resolveSMTP(ctx)
		if err != nil {
			return nil
		}
		m := map[string]string{}
		if c.Host != "" {
			m["smtp_host"] = c.Host
		}
		if c.Port != "" {
			m["smtp_port"] = c.Port
		}
		if c.From != "" {
			m["from"] = c.From
		}
		if c.Username != "" {
			m["username"] = c.Username
		}
		if c.Password != "" {
			m["password"] = c.Password
		}
		return m
	})

	// Every alert/error notification's title + body lead with the cell's
	// environment label and the org/company name ("Sluicio {env} - … -
	// {company}"), so a recipient instantly sees which deployment + company
	// it's from. Resolved live; failures degrade to omitting the segment.
	alerting.SetDeploymentContextResolver(func(ctx context.Context) (string, string) {
		env, err := settingsStore.GetEnvironment(ctx)
		if err != nil {
			env = ""
		}
		company := ""
		if org, oErr := identityStore.GetOrgByID(ctx, integrations.DefaultOrgID); oErr == nil {
			company = org.Name
		}
		return env, company
	})

	// What this deployment calls itself, for the notifications that leave
	// the building. The white-label work stopped at the app shell, so a
	// partner's own users still got alert mail headed "Sluicio" under a
	// logo that was theirs (issue #29). Resolved live and gated on the
	// white_label entitlement inside the handler; anything empty or failing
	// falls back to "Sluicio".
	alerting.SetProductNameResolver(handlers.ProductName)

	// Enrich alert notifications with live service / integration details +
	// their metadata (read fresh at delivery), and resolve the org-default
	// email template — both implemented in the api layer where the stores live.
	alerting.SetAlertContextResolver(handlers.ResolveAlertContext)
	alerting.SetDefaultEmailTemplateResolver(handlers.DefaultEmailTemplate)
	// One-time consolidation (2026-07-25): the cell-wide alert email
	// template's editing surface moved into the org Notification
	// templates card. Seed the org set from the cell setting the first
	// time a cell boots without an org row, so existing values become
	// visible where they're now edited. The cell setting itself stays
	// honored as a silent fallback rung (DefaultEmailTemplate above).
	if sub, body, err := settingsStore.GetAlertEmailTemplate(ctx); err == nil && (sub != "" || body != "") {
		if cur, gerr := handlers.NotifyTemplates.Get(ctx, integrations.DefaultOrgID, nil); gerr == nil && cur.ID == uuid.Nil {
			if _, uerr := handlers.NotifyTemplates.Upsert(ctx, integrations.DefaultOrgID, nil, notifytemplates.TemplateSet{
				EmailSubject: sub, EmailBody: body,
			}); uerr != nil {
				logger.Warn("email template consolidation seed failed", "err", uerr)
			} else {
				logger.Info("seeded org notification templates from the cell email setting")
			}
		}
	}
	alerting.SetMessageTemplateResolver(handlers.MessageTemplateLadder)
	alerting.SetDomainEventEmitter(handlers.EmitAlertDomainEvent)

	retentionEnforcer := retention.New(settingsStore, chConn, logger, time.Hour)
	retentionEnforcer.Audit = auditRecorder
	retentionEnforcer.MaxDays = handlers.LicenceRetentionCap
	handlers.RetentionEnforcer = retentionEnforcer
	go retentionEnforcer.Run(ctx)
	logger.Info("retention enforcer started")

	// Expire unreviewed agent proposals. Without this the TTL is
	// decorative: an overdue proposal would keep sitting in the inbox
	// looking actionable, and approving one filed weeks ago applies
	// reasoning nobody can still check.
	go proposalStore.RunExpirySweep(ctx, logger)
	logger.Info("proposal expiry sweep started")

	// Trace-completion rule evaluator. Rules live in alert_rules with
	// signal='trace' (reusing the existing schema); this evaluator
	// runs every 30s, classifies recent traces per integration rule,
	// and pushes sticky-delayed firings through the existing
	// alerting machinery (alert_instances + notification_jobs). The
	// metric alert engine and this one don't collide — the metric
	// one filters to signal='metric' (see EnabledMetricRules).
	handlers.TraceCompletion = traceCompletionStore
	traceEvaluator := tracecompletion.New(
		traceCompletionStore,
		traceCompletionAlertAdapter{alertStore},
		catalogStore,
		chConn,
		integrations.DefaultOrgID,
		logger,
		30*time.Second,
	)
	// Delayed traces route like every other check: the rule's own
	// channels, else its integration's notification profile.
	traceEvaluator.SetChannelResolver(profilesStore)
	handlers.TraceCompletionEvaluator = traceEvaluator
	go traceEvaluator.Run(bgCtx)

	// Recurring maintenance windows (issue #9): creates each series'
	// next occurrence as an ordinary window.
	go handlers.RunMaintenanceSchedules(bgCtx)
	logger.Info("trace-completion evaluator started")

	// Demand ledger (docs/telemetry-advisor-design.md §2): records which
	// telemetry is actually consumed, so the Telemetry Advisor can later
	// contrast demand against ingest volume. Aggregate-only — daily
	// counters per org, never per user. Invisible in this phase: it just
	// accumulates the history the advisor will need.
	//
	// The table lives in pkg/clickhouse/migrations and is applied by
	// cell-ingest, which owns the ClickHouse schema. cell-api opens
	// ClickHouse read-only, so on a very first boot the writer may find
	// the table missing for a few seconds; it logs once and drops those
	// counters rather than blocking startup.
	demandWriter := demand.NewWriter(chConn, logger, 0)
	handlers.Demand = demandWriter
	go demandWriter.Run(bgCtx)
	demandSweeper := &demand.Sweeper{
		Writer:      demandWriter,
		OrgID:       integrations.DefaultOrgID,
		Rules:       alertStore,
		Matchers:    integrationStore,
		Completions: traceCompletionStore,
		Templates:   monitoringTemplateStore,
		Views:       messageViews,
		Facets:      facetMappingsStore,
		Dashboards:  dashboardStore,
		Catalog:     catalogStore,
		Log:         logger,
	}
	go demandSweeper.Run(bgCtx)
	logger.Info("demand ledger started")

	// The advisors (issue #1) sit on top of that ledger. The store is
	// wired unconditionally so an entitled cell can read previously
	// computed findings even while ClickHouse is briefly unavailable;
	// the ENGINE checks the entitlement before spending the cell's
	// most expensive query on a report nobody may read.
	advisorStore := advisor.NewStore(pg)
	handlers.Advisor = advisorStore
	advisorEngine := &advisor.Engine{
		Store:    advisorStore,
		Pool:     pg,
		CH:       chConn,
		Log:      logger,
		Entitled: func() bool { return licenseMgr.Entitled(license.FeatureAdvisor) },
		Orgs: func(context.Context) ([]uuid.UUID, error) {
			// Single-org per cell today (integrations.DefaultOrgID); the
			// signature takes a list so multi-tenant cells need no change
			// here when they arrive.
			return []uuid.UUID{integrations.DefaultOrgID}, nil
		},
		IntegrationServices: func(ctx context.Context, orgID uuid.UUID) (map[string]bool, error) {
			byIntegration, err := catalogStore.IntegrationServicesBulk(ctx, orgID)
			if err != nil {
				return nil, err
			}
			out := map[string]bool{}
			for _, names := range byIntegration {
				for _, n := range names {
					out[n] = true
				}
			}
			return out, nil
		},
		// Which collector each service runs, so a suggestion's YAML is
		// written in that version's syntax rather than one fixed dialect
		// (issue #16).
		CollectorTarget: func(ctx context.Context, orgID uuid.UUID, service string) collectorversion.Target {
			return handlers.CollectorTargetFor(ctx, orgID, service)
		},
	}
	// ADVISOR_WINDOW_DAYS shortens the observation window for testing and
	// demos, where waiting a month to see the feature is not an option.
	// Logged loudly when set: a short window makes the advisor readier to
	// call something unused, and nobody should discover that from a
	// surprising suggestion.
	if d := env.Int("ADVISOR_WINDOW_DAYS", 0); d > 0 {
		advisorEngine.Window = time.Duration(d) * 24 * time.Hour
		logger.Warn("advisor observation window shortened — findings are less conservative than the shipped default",
			"days", d, "default_days", int(advisor.ObservationWindow.Hours()/24))
	}
	handlers.AdvisorEngine = advisorEngine
	handlers.AlertEngine = alertEngine
	go advisorEngine.Run(bgCtx)
	logger.Info("advisor started")

	// State export (issue #36): push this cell's own judgement out as
	// OTLP metrics, for an estate that runs another tool alongside.
	// Configured entirely by environment, because the endpoint and its
	// token belong with the rest of the deployment rather than in a form.
	stateExporter := stateexport.New(
		stateexport.Config{
			Endpoint:     strings.TrimSpace(os.Getenv("SLUICIO_METRICS_EXPORT_ENDPOINT")),
			Headers:      parseHeaderList(os.Getenv("SLUICIO_METRICS_EXPORT_HEADERS")),
			Interval:     envDuration("SLUICIO_METRICS_EXPORT_INTERVAL", 0),
			Lag:          envDuration("SLUICIO_METRICS_EXPORT_LAG", 0),
			HealthWindow: envDuration("SLUICIO_METRICS_EXPORT_HEALTH_WINDOW", 0),
			CellName:     strings.TrimSpace(os.Getenv("SLUICIO_CELL_NAME")),
			Environment: func(ctx context.Context) string {
				// The cell's own setting, so the exported environment is
				// the one the header shows rather than a second answer
				// configured beside it.
				env, err := settingsStore.GetEnvironment(ctx)
				if err != nil {
					return ""
				}
				return env
			},
			SelfIngestURL: strings.TrimSpace(os.Getenv("SLUICIO_INGEST_URL")),
		},
		stateExportSource{h: handlers},
		integrations.DefaultOrgID,
		logger,
		func() bool { return licenseMgr.Entitled(license.FeatureStateExport) },
	)
	if stateExporter.Enabled() {
		go stateExporter.Run(bgCtx)
	}

	mux := http.NewServeMux()
	handlers.Mount(mux)

	// Wrap the whole mux in the auth middleware. Every endpoint
	// requires authentication except the skip list:
	//   /api/v1/auth/login          — the credential-input endpoint
	//   /api/v1/auth/logout         — clears the cookie even if invalid/missing
	//   /api/v1/auth/install-state  — public so the login page can decide
	//                                  whether to surface the default-admin
	//                                  hint; returns only {fresh:bool}
	// Everything else gets a Principal injected into the request
	// context via middleware.PrincipalFromContext / middleware.OrgID(r).
	// MFA-policy enforcement runs inside the auth wrap (it needs the
	// Principal) and in front of every handler; see api/mfa_enforce.go.
	// Two ordered pre-handler gates (both need the Principal from the auth
	// wrap below): password-reset first, then MFA enrollment.
	// Order matters: the limiter reads the Principal, so it must sit
	// inside the auth wrap. It also sits in FRONT of the password-reset
	// and MFA gates — a caller in a loop should be shed before doing any
	// per-request work, not after.
	inner := handlers.RateLimit(handlers.EnforcePasswordReset(handlers.EnforceMFAEnrollment(handlers.WithEnvironmentParam(api.TagClickHouseQueries(mux)))))
	authed := handlers.AuthMW.Wrap([]string{
		// Liveness/readiness for orchestrators (Kubernetes probes can't
		// authenticate). Returns only {"status":"ok"}.
		"/healthz",
		// Readiness: reachable by anyone who can reach the port, so it
		// says only WHICH dependency is unhappy and nothing about the
		// data behind it. The full report is operator-scoped at
		// /api/v1/cell-health.
		"/readyz",
		// Machine access to the health report is a shared secret checked
		// inside the handler, not a session; the auth middleware would
		// reject the request before it got there.
		"/api/v1/cell-health",
		// Capacity, same shared secret as cell-health (issue #21).
		"/api/v1/cell-capacity",
		// The deployment's read of usage against its limits: a token
		// checked inside the handler (SLUICIO_DEPLOYMENT_TOKEN), never a
		// session. 404 when no token is set.
		"/api/v1/deployment/usage",
		// Third-party components and their licences: owed to whoever has
		// the software, signed in or not. Describes the software, not data.
		"/api/v1/third-party",
		"/api/v1/auth/login",
		"/api/v1/auth/logout",
		"/api/v1/auth/install-state",
		// Login-page banners: cell-wide announcements explicitly flagged
		// show_on_login; the handler returns a minimal public payload.
		"/api/v1/announcements/login",
		// The cell's mark, so a white-labelled deployment's SIGN-IN page
		// carries the partner's brand and not ours. Minimal public
		// payload: logo, wordmark, favicon — no licence state.
		"/api/v1/branding/login",
		// First-run setup is necessarily pre-auth; the handler self-seals
		// after the first-ever login (409 from then on).
		"/api/v1/auth/bootstrap-admin",
		// Password reset is necessarily pre-auth (the user can't log in).
		"/api/v1/auth/forgot-password",
		"/api/v1/auth/reset-password",
		// MFA second step: the user has passed password auth but doesn't
		// have a session yet, so it can't sit behind the session gate.
		"/api/v1/auth/mfa-verify",
		// SSO/OIDC login flow is pre-session (providers list, authorize
		// redirect, callback). Gated inside the handlers by FeatureSSO.
		"/api/v1/auth/sso/",
		// Public API docs — the spec + Redoc UI are readable without a session.
		"/api/v1/openapi.json",
		"/api/v1/llms.txt",
		"/api/docs",
		"/api/docs/scalar.js",
		// Public status badges (opt-in per entity) — the SVG must be embeddable
		// in a README with no session. Only opted-in entities render; the
		// toggles that set that live under the authed entity paths.
		"/api/v1/badges/",
		// OAuth 2.1 server for the MCP endpoint: discovery metadata, dynamic
		// client registration, the authorize/consent screen (session-cookie
		// gated inside the handler) and the token endpoint are all pre-auth.
		"/.well-known/",
		"/api/v1/oauth/",
	}, inner)
	root := httpserver.AllowCORSForDev(authed)

	addr := env.String("CELL_API_ADDR", ":8081")
	if err := httpserver.Run(ctx, httpserver.Config{
		Addr:    addr,
		Handler: root,
		Logger:  logger,
	}); err != nil {
		logger.Error("http server stopped with error", "err", err)
		os.Exit(1)
	}
	logger.Info("shutting down")
}

// integrationCheckScope resolves a check bound to an integration to what
// the check reads: the integration's member services and its conditions.
//
// service.name decides membership; every other condition narrows which of
// a member's telemetry belongs to this integration. Two integrations can
// share a service and own disjoint slices of it - one Node-RED runtime
// with an integration per flow, one broker with an integration per queue
// - so a check that read its members alone read its siblings too: a
// failed-traces check fired on another flow's failures, and a backlog
// check on one queue read whichever queue it happened to pick. The
// integration's status and pages have always read the slice; the checks
// now read the same one.
//
// No members yet returns no services, which every caller reads as "no
// data" (membership reconciles asynchronously, so empty means not ready).
func integrationCheckScope(ctx context.Context, cat *catalog.Store, integs *integrations.Store, id uuid.UUID) ([]string, [][]store.LogAttrFilter, error) {
	svcs, err := cat.IntegrationServices(ctx, id)
	if err != nil || len(svcs) == 0 {
		return nil, nil, err
	}
	ms, err := integs.MatchersForIntegration(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	mode, err := integs.RuleMatchForIntegration(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	return svcs, contextEnvironmentGroups(ctx, api.AttrGroupsFromMatchers(ms, mode)), nil
}

// integrationSignalCheckScope is integrationCheckScope for a metric or
// log check: the members' slice plus the integration's sources of that
// signal (#43), so "Order sync" is unhealthy when its queue backs up on
// a broker that is not one of its members. Like the members' scope, no
// members yet is no data.
func integrationSignalCheckScope(ctx context.Context, cat *catalog.Store, integs *integrations.Store, orgID, id uuid.UUID, signal string) ([]string, [][]store.LogAttrFilter, error) {
	svcs, err := cat.IntegrationServices(ctx, id)
	if err != nil || len(svcs) == 0 {
		return nil, nil, err
	}
	ms, err := integs.MatchersForIntegration(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	mode, err := integs.RuleMatchForIntegration(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	sources, err := integs.SourcesForIntegration(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	resolved, err := api.ResolveSources(ctx, sources, signal, func(ctx context.Context, sys uuid.UUID) ([]string, error) {
		return cat.SystemMemberNames(ctx, orgID, sys)
	})
	if err != nil {
		return nil, nil, err
	}
	all, groups := api.WithSources(svcs, api.AttrGroupsFromMatchers(ms, mode), resolved, signal)
	return all, contextEnvironmentGroups(ctx, groups), nil
}

// contextEnvironmentGroups narrows an integration's groups to the
// environment the evaluation is about (#40), when it is about one.
func contextEnvironmentGroups(ctx context.Context, groups [][]store.LogAttrFilter) [][]store.LogAttrFilter {
	if envs, ok := envctx.Set(ctx); ok {
		return store.WithEnvironments(groups, envs)
	}
	return groups
}

// environmentListerAdapter tells the alert engine which environments an
// integration has (#40): the ones its own slice sent telemetry from in
// the last day, plus the ones it declares. Cached per integration for a
// few minutes, because every check bound to it asks on every tick and
// the answer changes when a deployment appears, not every 30 seconds.
type environmentListerAdapter struct {
	s       *store.Store
	catalog *catalog.Store
	integs  *integrations.Store

	mu    sync.Mutex
	cache map[uuid.UUID]environmentListing
}

type environmentListing struct {
	envs []string
	at   time.Time
	// signals are the environments of the integration's logs and metrics,
	// kept for longer than the rest (environmentSignalsTTL).
	signals   []string
	signalsAt time.Time
}

const environmentListingTTL = 5 * time.Minute

// emptyListingTTL is how long "no environments at all" is kept: within
// one tick of the engine. An integration says so before its service is
// known, and a check that fires in the minutes after that would be about
// no environment, which every environment choice shows (#49).
const emptyListingTTL = 20 * time.Second

// fresh is whether the listing still answers at now.
func (l environmentListing) fresh(now time.Time) bool {
	ttl := environmentListingTTL
	if len(l.envs) == 0 {
		ttl = emptyListingTTL
	}
	return now.Sub(l.at) < ttl
}

// environmentSignalsTTL is how long the environments of an integration's
// logs and metrics are kept. Spans name nearly every environment an
// integration runs in and come from the minute rollups at a few rows a
// minute; logs and metrics are read from the tables themselves, a day of
// them, and an environment that sends only logs or metrics is rare.
const environmentSignalsTTL = 30 * time.Minute

func (a *environmentListerAdapter) IntegrationEnvironments(ctx context.Context, id uuid.UUID) ([]string, error) {
	a.mu.Lock()
	c, cached := a.cache[id]
	a.mu.Unlock()
	if cached && c.fresh(time.Now()) {
		return c.envs, nil
	}

	set := map[string]bool{}
	declared, err := a.integs.DeclaredEnvironmentsFor(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, e := range declared {
		set[e] = true
	}
	svcs, groups, err := integrationCheckScope(ctx, a.catalog, a.integs, id)
	if err != nil {
		return nil, err
	}
	next := environmentListing{signals: c.signals, signalsAt: c.signalsAt}
	if len(svcs) > 0 {
		now := time.Now()
		from := now.Add(-24 * time.Hour)
		spans, ok, err := a.s.RolledEnvironments(ctx, store.IntegrationSlice{Key: id.String(), Services: svcs, Groups: groups}, from, now)
		if err != nil {
			return nil, err
		}
		if ok {
			for _, e := range spans {
				set[e] = true
			}
			if !cached || time.Since(c.signalsAt) >= environmentSignalsTTL {
				if next.signals, err = a.signalEnvironments(ctx, svcs, groups, from, now, set); err != nil {
					return nil, err
				}
				next.signalsAt = now
			}
			for _, e := range next.signals {
				set[e] = true
			}
		} else {
			// Not rolled up yet (a new integration, a changed definition):
			// every signal from the tables.
			vols, err := a.s.EnvironmentsIn(ctx, svcs, groups, from, now)
			if err != nil {
				return nil, err
			}
			for _, v := range vols {
				set[v.Environment] = true
			}
		}
	}
	envs := make([]string, 0, len(set))
	for e := range set {
		envs = append(envs, e)
	}
	sort.Strings(envs)
	next.envs, next.at = envs, time.Now()
	a.mu.Lock()
	if a.cache == nil {
		a.cache = map[uuid.UUID]environmentListing{}
	}
	a.cache[id] = next
	a.mu.Unlock()
	return envs, nil
}

// signalEnvironments returns the environments the slice's logs and
// metrics came from in [from, to] that known does not hold yet. Only the
// environments its members ran in otherwise, as the catalog keeps them,
// are read, and none when there are none: the logs and metrics of an
// integration nearly always come from where its spans do, and reading
// them in every environment opened every log record's attributes of the
// day for each integration every half hour. One that stops sending spans
// to an environment it still logs in is read again with the next refresh.
func (a *environmentListerAdapter) signalEnvironments(ctx context.Context, svcs []string, groups [][]store.LogAttrFilter, from, to time.Time, known map[string]bool) ([]string, error) {
	byService, err := a.catalog.ServiceEnvironments(ctx, integrations.DefaultOrgID, from, to)
	if err != nil {
		return nil, err
	}
	var envs []string
	for _, svc := range svcs {
		for _, e := range byService[svc] {
			if !known[e] && !slices.Contains(envs, e) {
				envs = append(envs, e)
			}
		}
	}
	vols, err := a.s.SignalVolumesIn(ctx, svcs, groups, from, to, envs)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(vols))
	for _, v := range vols {
		out = append(out, v.Environment)
	}
	return out, nil
}

// metricEvaluatorAdapter lets the alerting engine evaluate metric rules
// against the ClickHouse store without the alerting package depending on
// it: it converts alerting's attribute filters to the store's type.
type metricEvaluatorAdapter struct {
	s       *store.Store
	catalog *catalog.Store
	integs  *integrations.Store
	// orgID scopes system membership lookups — SystemMemberNames is
	// org-qualified, and a scope resolver must not be the one place that
	// forgets which tenant it is answering for.
	orgID uuid.UUID
}

// metricScope resolves a rule's binding to the store's serviceIn allowlist,
// mirroring the log/trace adapters: a service-bound rule scopes to that one
// service; an integration-bound rule scopes to the integration's slice (its
// member services and its conditions, see integrationCheckScope); a global
// rule (neither) returns nil = all services. ok=false
// means "integration with no resolved members" — evaluate as no-data rather
// than falling through to nil (which would pool the metric across the whole
// org — the bug this fixes).
func (a metricEvaluatorAdapter) metricScope(ctx context.Context, serviceName string, integrationID, systemID *uuid.UUID) (serviceIn []string, groups [][]store.LogAttrFilter, ok bool, err error) {
	// Precedence when a rule carries more than one scope: system, then
	// integration, then service. The schema has permitted multiple since
	// 0009 and 0077 did not change that (a CHECK added retroactively
	// could fail on live rows), so the order is fixed here and the API
	// rejects ambiguous NEW rules. Narrowest-intent-first: a rule that
	// names a system was created on a system page.
	if systemID != nil {
		svcs, err := a.catalog.SystemMemberNames(ctx, a.orgID, *systemID)
		if err != nil {
			return nil, nil, false, err
		}
		if len(svcs) == 0 {
			// A system with NO members evaluates on the rule's own
			// predicate instead of reporting no data.
			//
			// System membership is attached by hand, so "no members" is a
			// deliberate configuration rather than a pending one — and it
			// is the correct configuration for a common shape: one service
			// emits the telemetry of several systems, distinguished by
			// attribute, so no service can honestly be a member of any one
			// of them. Treating that as no-data meant the checks never
			// evaluated, never fired, and the system sat on "quiet"
			// forever while looking configured.
			//
			// Integrations keep the strict reading (see below): their
			// membership is reconciled asynchronously, so an empty set
			// there usually means "not ready yet", and widening would
			// produce a number before the answer exists.
			//
			// Safe here because a METRIC rule always names a metric —
			// that is its predicate, with or without attribute filters.
			// The trace evaluators, which carry no intrinsic narrowing,
			// deliberately do NOT do this.
			return nil, nil, true, nil
		}
		return svcs, nil, true, nil
	}
	if integrationID != nil {
		svcs, groups, err := integrationSignalCheckScope(ctx, a.catalog, a.integs, a.orgID, *integrationID, integrations.SourceMetrics)
		if err != nil {
			return nil, nil, false, err
		}
		if len(svcs) == 0 {
			return nil, nil, false, nil // no members yet → no data
		}
		return svcs, groups, true, nil
	}
	if serviceName != "" {
		return []string{serviceName}, nil, true, nil
	}
	return nil, nil, true, nil // global — all services
}

func (a metricEvaluatorAdapter) MetricAggregate(ctx context.Context, metricName string, attrs []alerting.AttrFilter, aggregation, serviceName string, integrationID, systemID *uuid.UUID, from, to time.Time) (float64, uint64, error) {
	serviceIn, groups, ok, err := a.metricScope(ctx, serviceName, integrationID, systemID)
	if err != nil {
		return 0, 0, err
	}
	if !ok {
		return 0, 0, nil
	}
	return a.s.MetricAggregate(ctx, metricName, alertAttrsToStore(attrs), aggregation, from, to, serviceIn, groups)
}

func (a metricEvaluatorAdapter) MetricAggregateGrouped(ctx context.Context, metricName string, attrs []alerting.AttrFilter, aggregation, splitKey, serviceName string, integrationID, systemID *uuid.UUID, from, to time.Time) ([]alerting.MetricGroup, error) {
	serviceIn, groups, ok, err := a.metricScope(ctx, serviceName, integrationID, systemID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	rows, err := a.s.MetricAggregateGrouped(ctx, metricName, alertAttrsToStore(attrs), aggregation, splitKey, from, to, serviceIn, groups)
	if err != nil {
		return nil, err
	}
	out := make([]alerting.MetricGroup, len(rows))
	for i, r := range rows {
		out[i] = alerting.MetricGroup{Label: r.Label, Value: r.Value, Samples: r.Samples}
	}
	return out, nil
}

// alertAttrsToStore converts alerting attribute filters to the store's
// type (shared by the scalar + grouped metric adapters).
func alertAttrsToStore(attrs []alerting.AttrFilter) []store.LogAttrFilter {
	sf := make([]store.LogAttrFilter, len(attrs))
	for i, f := range attrs {
		sf[i] = store.LogAttrFilter{Key: f.Key, Op: f.Op, Value: f.Value}
	}
	return sf
}

// logCounterAdapter lets the alerting engine count log matches for log
// rules against ClickHouse, resolving an integration binding to its
// service set via the catalog (the same membership tracecompletion
// uses). Keeps the alerting package independent of the store + catalog.
type logCounterAdapter struct {
	s       *store.Store
	catalog *catalog.Store
	integs  *integrations.Store
	// orgID scopes system membership lookups — SystemMemberNames is
	// org-qualified, and a scope resolver must not be the one place that
	// forgets which tenant it is answering for.
	orgID uuid.UUID
}

func (a logCounterAdapter) CountLogs(ctx context.Context, q alerting.LogCountQuery) (uint64, error) {
	p := store.LogQueryParams{
		From:         q.From,
		To:           q.To,
		MinSeverity:  q.MinSeverity,
		BodyContains: q.BodyContains,
		Service:      q.ServiceName,
	}
	for _, f := range q.Attrs {
		p.Attrs = append(p.Attrs, store.LogAttrFilter{Key: f.Key, Op: f.Op, Value: f.Value})
	}
	// System takes precedence over integration, matching metricScope.
	if q.SystemID != nil {
		svcs, err := a.catalog.SystemMemberNames(ctx, a.orgID, *q.SystemID)
		if err != nil {
			return 0, err
		}
		// No members → evaluate on the rule's own predicate, as
		// metricScope does. A log rule always carries a severity floor
		// (plus any body/attribute filters), so it narrows on its own.
		// Leaving p.ServiceIn unset is that global scope.
		if len(svcs) > 0 {
			p.ServiceIn = svcs
		}
	} else if q.IntegrationID != nil {
		svcs, groups, err := integrationSignalCheckScope(ctx, a.catalog, a.integs, a.orgID, *q.IntegrationID, integrations.SourceLogs)
		if err != nil {
			return 0, err
		}
		if len(svcs) == 0 {
			// Integration has no resolved services yet → nothing to match.
			return 0, nil
		}
		p.ServiceIn = svcs
		// The same predicate the integration's Logs tab applies, its
		// log sources included.
		p.AttrGroups = groups
	}
	return a.s.CountLogs(ctx, p)
}

// traceErrorCounterAdapter lets the alerting engine count an integration's
// failed traces for trace_error rules: resolve the integration's service
// set via the catalog (same membership the log adapter uses), then count
// distinct error traces over the window in ClickHouse — excluding any errors
// a maintainer has already cleared (the per-service "Clear errors"
// watermark), so a cleared service reads healthy just like the built-in
// open-error signal and the window error count.
// traceAttributeCounterAdapter resolves a span-attribute rule's scope to
// service names and counts the traces carrying a matching span.
//
// Deliberately does NOT consult the "Clear errors" watermarks that
// traceErrorCounterAdapter honours. Clearing errors is a statement about
// FAILURES — "I have dealt with these" — and the traces this rule counts
// have usually not failed. Letting an error clear silence a rule about
// `documents.failed` would hide the number somebody set the rule up to
// watch, and they would have no reason to suspect why.
type traceAttributeCounterAdapter struct {
	s       *store.Store
	catalog *catalog.Store
	integs  *integrations.Store
	orgID   uuid.UUID
}

func (a traceAttributeCounterAdapter) CountMatchingTraces(ctx context.Context, q alerting.TraceAttributeQuery) (uint64, error) {
	var (
		svcs   []string
		groups [][]store.LogAttrFilter
	)
	switch {
	case q.SystemID != nil:
		s, err := a.catalog.SystemMemberNames(ctx, a.orgID, *q.SystemID)
		if err != nil {
			return 0, err
		}
		svcs = s
	case q.IntegrationID != nil:
		s, g, err := integrationCheckScope(ctx, a.catalog, a.integs, *q.IntegrationID)
		if err != nil {
			return 0, err
		}
		svcs, groups = s, g
	case q.ServiceName != "":
		svcs = []string{q.ServiceName}
	}
	if len(svcs) == 0 {
		// No resolved services yet → nothing in scope to match.
		return 0, nil
	}
	attrs := make([]store.LogAttrFilter, 0, len(q.Attrs))
	for _, f := range q.Attrs {
		attrs = append(attrs, store.LogAttrFilter{Key: f.Key, Op: f.Op, Value: f.Value})
	}
	return a.s.CountTracesMatchingAttrs(ctx, svcs, q.From, q.To, attrs, groups)
}

type traceErrorCounterAdapter struct {
	s       *store.Store
	catalog *catalog.Store
	integs  *integrations.Store
	acks    *erroracks.Store
	orgID   uuid.UUID
}

func (a traceErrorCounterAdapter) CountErrorTraces(ctx context.Context, q alerting.TraceErrorQuery) (uint64, error) {
	var (
		svcs   []string
		groups [][]store.LogAttrFilter
	)
	switch {
	case q.SystemID != nil:
		s, err := a.catalog.SystemMemberNames(ctx, a.orgID, *q.SystemID)
		if err != nil {
			return 0, err
		}
		svcs = s
	case q.IntegrationID != nil:
		s, g, err := integrationCheckScope(ctx, a.catalog, a.integs, *q.IntegrationID)
		if err != nil {
			return 0, err
		}
		svcs, groups = s, g
	case q.ServiceName != "":
		svcs = []string{q.ServiceName}
	}
	if len(svcs) == 0 {
		// No resolved services yet → no traces to fail.
		return 0, nil
	}
	attrs := make([]store.LogAttrFilter, 0, len(q.Attrs))
	for _, f := range q.Attrs {
		attrs = append(attrs, store.LogAttrFilter{Key: f.Key, Op: f.Op, Value: f.Value})
	}
	return a.countRespectingClears(ctx, svcs, q.From, q.To, attrs, groups)
}

// countRespectingClears counts failed traces over [from,to] for the service
// set, skipping errors at or before each service's "Clear errors" watermark.
// When no service in the set has been cleared within the window the watermark
// can't change the answer, so it falls back to the cheap single distinct-set
// query — the common path is byte-for-byte unchanged. Only once a clear lands
// in the window does it switch to a per-service sum since each watermark
// (which counts a trace failing on two of the set's services twice — a
// negligible over-count confined to the post-clear path).
func (a traceErrorCounterAdapter) countRespectingClears(ctx context.Context, svcs []string, from, to time.Time, attrs []store.LogAttrFilter, groups [][]store.LogAttrFilter) (uint64, error) {
	acks := map[string]erroracks.Ack{}
	if a.acks != nil {
		if m, err := a.acks.GetAll(ctx, a.orgID); err == nil {
			acks = m
		}
	}
	cleared := false
	for _, svc := range svcs {
		if acks[svc].AcknowledgedUntil.After(from) {
			cleared = true
			break
		}
	}
	if !cleared {
		return a.s.CountErrorTracesForServices(ctx, svcs, from, to, attrs, groups)
	}
	var total uint64
	for _, svc := range svcs {
		since := from
		if wm := acks[svc].AcknowledgedUntil; wm.After(since) {
			since = wm
		}
		n, err := a.s.ErrorTraceCountSince(ctx, svc, since, to, attrs, groups)
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// traceLatencyEvaluatorAdapter lets the alerting engine read an integration's
// windowed quantile latency for trace_latency rules ("response time over X").
// Same service-set resolution as traceErrorCounterAdapter, then a quantile
// aggregation over span durations in ClickHouse.
type traceLatencyEvaluatorAdapter struct {
	s       *store.Store
	catalog *catalog.Store
	integs  *integrations.Store
	// orgID scopes system membership lookups — SystemMemberNames is
	// org-qualified, and a scope resolver must not be the one place that
	// forgets which tenant it is answering for.
	orgID uuid.UUID
}

func (a traceLatencyEvaluatorAdapter) TraceLatencyMs(ctx context.Context, q alerting.TraceLatencyQuery) (float64, uint64, error) {
	// System / integration scope: resolve to a service set, then measure.
	// System first, matching metricScope's precedence.
	if q.SystemID != nil {
		svcs, err := a.catalog.SystemMemberNames(ctx, a.orgID, *q.SystemID)
		if err != nil {
			return 0, 0, err
		}
		if len(svcs) == 0 {
			// No member services yet → no samples to measure.
			return 0, 0, nil
		}
		return a.s.LatencyMsForServices(ctx, svcs, q.Quantile, q.From, q.To, nil)
	}
	if q.IntegrationID != nil {
		svcs, groups, err := integrationCheckScope(ctx, a.catalog, a.integs, *q.IntegrationID)
		if err != nil {
			return 0, 0, err
		}
		if len(svcs) == 0 {
			// No resolved services yet → no samples to measure.
			return 0, 0, nil
		}
		return a.s.LatencyMsForServices(ctx, svcs, q.Quantile, q.From, q.To, groups)
	}
	// Service scope: measure latency for the single bound service.
	if q.ServiceName != "" {
		return a.s.LatencyMsForServices(ctx, []string{q.ServiceName}, q.Quantile, q.From, q.To, nil)
	}
	return 0, 0, nil
}

// traceVolumeEvaluatorAdapter lets the alerting engine read the distinct
// trace count for a low-traffic ("fewer than X") rule. Same service-set
// resolution as the latency/error adapters, then DistinctTraceCounts —
// dropping the errored half, since a volume floor cares only about total
// throughput.
//
// The second return distinguishes "this scope produced no traffic" from
// "this scope contains nothing". The first is the breach the rule exists
// to catch; the second is a system or integration with no member
// services, where firing would page someone about an empty set. Before
// this existed, both read as zero and both fired.
type traceVolumeEvaluatorAdapter struct {
	s       *store.Store
	catalog *catalog.Store
	// integs resolves an integration's MATCHERS, which is a different
	// question from its members: matchers are what the user declared
	// should be watched, members are what has actually reported. A
	// low-traffic check on an integration whose services have all gone
	// silent — or never spoke at all — must still fire, and members
	// alone cannot tell that apart from "nothing was ever declared".
	integs *integrations.Store
	// rules names the start spans that decide what counts as one of the
	// integration's messages.
	rules *tracecompletion.Store
	// orgID scopes system membership lookups — SystemMemberNames is
	// org-qualified, and a scope resolver must not be the one place that
	// forgets which tenant it is answering for.
	orgID uuid.UUID
}

func (a traceVolumeEvaluatorAdapter) TotalTraces(ctx context.Context, q alerting.TraceVolumeQuery) (uint64, bool, error) {
	// System first, matching metricScope's precedence.
	if q.SystemID != nil {
		svcs, err := a.catalog.SystemMemberNames(ctx, a.orgID, *q.SystemID)
		if err != nil {
			return 0, false, err
		}
		if len(svcs) == 0 {
			return 0, false, nil
		}
		total, _, err := a.s.DistinctTraceCounts(ctx, svcs, q.From, q.To, nil)
		return total, true, err
	}
	if q.IntegrationID != nil {
		svcs, err := a.catalog.IntegrationServices(ctx, *q.IntegrationID)
		if err != nil {
			return 0, false, err
		}
		ms, err := a.integs.MatchersForIntegration(ctx, *q.IntegrationID)
		if err != nil {
			return 0, false, err
		}
		if len(svcs) == 0 {
			// No members. That is only "nothing to watch" if nothing was
			// ever asked for — an integration WITH matchers has declared
			// what it expects, and zero traffic against that declaration
			// is exactly the breach a low-traffic check exists to report.
			// Skipping here made the dead-man's-switch silent precisely
			// when the thing it guards had gone completely quiet.
			return 0, len(ms) > 0, nil
		}
		// Count the integration's OWN slice, not the whole service's
		// traffic. service.name decides membership; every other matcher
		// narrows which of that service's traces belong here. Counting by
		// member service alone let a busy sibling integration on the same
		// service keep a silent one looking healthy — a Node-RED cell is
		// one service with an integration per flow, so this is the normal
		// shape, not an edge case.
		// The mode matters here too: an integration whose rules must all
		// hold within one trace counts the traces that satisfy them, not
		// the traces that satisfied any one of them.
		mode, err := a.integs.RuleMatchForIntegration(ctx, *q.IntegrationID)
		if err != nil {
			return 0, false, err
		}
		// And what counts as a message: with a completion rule that names
		// a start span, only the traces containing it, as the card says.
		// Counting every trace let polls that found nothing keep a flow
		// that had stopped above its floor.
		rules, err := a.rules.ListForIntegration(ctx, a.orgID, *q.IntegrationID)
		if err != nil {
			return 0, false, err
		}
		// From the integration's rollups, as its card reads them: each
		// tick counted the window's spans, a gated integration grouping
		// them by trace, seconds of ClickHouse a check on a busy cell. But
		// over exactly the window, its edges from spans, where the card
		// may start at the hour and leave the newest minutes out: for
		// "fewer than X" those would have erred toward not firing.
		if envs, ok := envctx.Set(ctx); ok {
			ctx = api.WithEnvironmentFilter(ctx, a.orgID.String(), envs)
		}
		total, _, err := a.s.MessageCountsExact(ctx, store.IntegrationSlice{
			Key: q.IntegrationID.String(), Services: svcs, Groups: contextEnvironmentGroups(ctx, api.AttrGroupsFromMatchers(ms, mode)),
		}, api.StartSpansOf(rules), q.From, q.To)
		return total, true, err
	}
	// A named service is always in scope, even with no traffic — that is
	// precisely the dead-man's-switch case.
	if q.ServiceName != "" {
		total, _, err := a.s.DistinctTraceCounts(ctx, []string{q.ServiceName}, q.From, q.To, nil)
		return total, true, err
	}
	return 0, false, nil
}

// traceCompletionAlertAdapter lets the trace-completion evaluator
// reuse the existing alerting.Store machinery (alert_instances +
// notification_jobs + delivery loop) without the tracecompletion
// package importing alerting. The interface methods convert between
// alerting.AlertInstance and tracecompletion.AlertInstance (which
// only carries the ID — that's all the evaluator needs).
type traceCompletionAlertAdapter struct{ s *alerting.Store }

func (a traceCompletionAlertAdapter) OpenInstance(ctx context.Context, ruleID uuid.UUID, fingerprint string, labels map[string]string, summary string) (tracecompletion.AlertInstance, error) {
	inst, err := a.s.OpenInstance(ctx, ruleID, fingerprint, labels, summary)
	if err != nil {
		return tracecompletion.AlertInstance{}, err
	}
	return tracecompletion.AlertInstance{ID: inst.ID}, nil
}

func (a traceCompletionAlertAdapter) TouchInstance(ctx context.Context, id uuid.UUID) error {
	return a.s.TouchInstance(ctx, id)
}

func (a traceCompletionAlertAdapter) EnqueueJobs(ctx context.Context, instanceID uuid.UUID, channelIDs []uuid.UUID) error {
	// The store's own default window; this adapter has no engine to ask.
	return a.s.EnqueueJobs(ctx, instanceID, channelIDs, 0)
}

func (a traceCompletionAlertAdapter) ActiveInstanceByFingerprint(ctx context.Context, ruleID uuid.UUID, fingerprint string) (*tracecompletion.AlertInstance, error) {
	inst, err := a.s.ActiveInstanceByFingerprint(ctx, ruleID, fingerprint)
	if err != nil || inst == nil {
		return nil, err
	}
	return &tracecompletion.AlertInstance{
		ID:          inst.ID,
		Environment: inst.Labels[alerting.EnvironmentLabel],
		Handled:     inst.HandledAt != nil,
		Suppressed:  inst.SuppressedBy != nil,
	}, nil
}

func (a traceCompletionAlertAdapter) ResolveInstance(ctx context.Context, id uuid.UUID, summary string) error {
	return a.s.ResolveInstance(ctx, id, summary)
}

func (a traceCompletionAlertAdapter) SuppressingWindowForIntegration(ctx context.Context, orgID, integrationID uuid.UUID) (*uuid.UUID, error) {
	return a.s.SuppressingWindowForIntegration(ctx, orgID, integrationID)
}

func (a traceCompletionAlertAdapter) MarkInstanceSuppressed(ctx context.Context, instanceID, windowID uuid.UUID) error {
	return a.s.MarkInstanceSuppressed(ctx, instanceID, windowID)
}

// stateExportSource adapts the API handlers, where the product decides
// what healthy means, to the exporter's own row type. The conversion is
// here rather than in either package so neither has to know the other.
type stateExportSource struct{ h *api.Handlers }

func (s stateExportSource) IntegrationStates(ctx context.Context, orgID uuid.UUID, healthFrom, healthTo, countFrom, countTo time.Time) ([]stateexport.Entity, error) {
	rows, err := s.h.IntegrationStates(ctx, orgID, healthFrom, healthTo, countFrom, countTo)
	return toExportEntities(rows), err
}

func (s stateExportSource) SystemStates(ctx context.Context, orgID uuid.UUID, healthFrom, healthTo time.Time) ([]stateexport.Entity, error) {
	rows, err := s.h.SystemStates(ctx, orgID, healthFrom, healthTo)
	return toExportEntities(rows), err
}

func toExportEntities(rows []api.EntityState) []stateexport.Entity {
	out := make([]stateexport.Entity, 0, len(rows))
	for _, r := range rows {
		out = append(out, stateexport.Entity{
			ID: r.ID, Name: r.Name, Slug: r.Slug, Kind: r.Kind, Status: r.Status, Messages: r.Messages,
			Environments: r.Environments,
		})
	}
	return out
}

// parseHeaderList reads "Authorization=Bearer xyz,X-Scope=team" into a
// header map. A value may contain "=", so only the first one splits.
func parseHeaderList(raw string) map[string]string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	out := map[string]string{}
	for _, pair := range strings.Split(raw, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if !ok {
			continue
		}
		if k = strings.TrimSpace(k); k != "" {
			out[k] = strings.TrimSpace(v)
		}
	}
	return out
}

// envDuration reads a Go duration from the environment, falling back on
// an unset or unparseable value rather than refusing to start: a typo in
// a cadence must not keep a cell down.
func envDuration(key string, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return fallback
	}
	return d
}

// removeEmailChannels deletes every email channel, in every org, on an
// instance started with email turned off (SLUICIO_EMAIL_DISABLED).
//
// Deleted rather than left in place: a channel that can never deliver
// still looks like somewhere an alert goes, and an alert routed only to it
// would reach nobody while the rule reads as wired up. Everything that
// referenced a channel - rule routes, profiles, subscriptions, delivery
// history - goes with it, as for any channel delete.
//
// Each deletion is logged and, where the audit log is entitled, recorded
// in the org it belonged to with no user as the actor, so an admin who
// finds a channel gone can see when and why. A failure is logged and
// startup goes on: email stays off either way, because every send is
// refused regardless.
func removeEmailChannels(ctx context.Context, alerts *alerting.Store, rec pkgaudit.Recorder, auditEntitled bool, logger *slog.Logger) {
	gone, err := alerts.DeleteChannelsOfKind(ctx, alerting.ChannelEmail)
	if err != nil {
		logger.Error("email is turned off, but removing email channels failed", "err", err)
		return
	}
	for _, c := range gone {
		logger.Info("email is turned off: removed email channel",
			"org", c.OrganizationID, "channel", c.ID, "name", c.Name)
		if !auditEntitled || rec == nil {
			continue
		}
		if err := rec.Record(ctx, pkgaudit.Entry{
			OrgID:      c.OrganizationID,
			ActorName:  "system",
			Action:     "notification_channel.deleted",
			TargetType: "notification_channel",
			TargetID:   c.ID.String(),
			Metadata:   map[string]any{"name": c.Name, "kind": c.Kind, "reason": "email is turned off on this instance"},
		}); err != nil {
			logger.Warn("audit record failed", "err", err, "action", "notification_channel.deleted")
		}
	}
	if len(gone) > 0 {
		logger.Info("email is turned off: email channels removed", "count", len(gone))
	}
}
