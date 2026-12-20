// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Reconciler keeps the Postgres `services` catalog and the
// `integration_services` membership table in sync with what's currently
// in ClickHouse. Runs on a fixed cadence in cell-api.
//
// One tick does three things:
//   1. Discover services: SELECT DISTINCT ServiceName ... FROM traces
//      over a wide window (90d), with their first / last span times.
//   2. Upsert into services (updating last_seen_at).
//   3. For every integration in the org, run its matchers over the
//      now-canonical services list and rewrite its row set in
//      integration_services.

package catalog

import (
	"context"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/cellhealth"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/integrations"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// IntegrationSource is the minimum interface the reconciler needs from
// the integrations.Store. Returns every matcher in the org joined with
// its integration; the reconciler groups them.
type IntegrationSource interface {
	AllMatchersWithIntegration(ctx context.Context, orgID uuid.UUID) ([]integrations.MatcherWithIntegration, error)
}

// DiscoverySource is the minimum interface the reconciler needs from
// the ClickHouse store.
type DiscoverySource interface {
	DiscoverServices(ctx context.Context, from, to time.Time) ([]store.ServiceDiscovery, error)
	DiscoverServiceResourceAttributes(ctx context.Context, from, to time.Time) ([]store.ServiceAttribute, error)
	// DistinctAttributeKeys returns distinct span + resource attribute
	// keys seen in the window — the source for the attribute-key catalog.
	DistinctAttributeKeys(ctx context.Context, from, to time.Time, sampleLimit int) ([]store.AttributeKeysRow, error)
}

// AttributeSink is what the reconciler needs from the identity store
// to persist per-service resource-attribute samples (consumed later
// by attribute-based access policies) and the org-wide attribute-key
// catalog (the matcher / filter pickers). Kept as an interface so the
// catalog package doesn't directly import identity.
type AttributeSink interface {
	UpsertServiceResourceAttributes(ctx context.Context, orgID uuid.UUID, serviceName string, attrs map[string]string) error
	PruneStaleServiceResourceAttributes(ctx context.Context, olderThan time.Time) (int64, error)
	UpsertAttributeKeys(ctx context.Context, orgID uuid.UUID, keys map[string]string) error
	PruneStaleAttributeKeys(ctx context.Context, olderThan time.Time) (int64, error)
}

// Reconciler is the background loop that drives the sync.
type Reconciler struct {
	catalog      *Store
	integrations IntegrationSource
	clickhouse   DiscoverySource
	attrs        AttributeSink
	orgID        uuid.UUID
	logger       *slog.Logger
	interval     time.Duration
	window       time.Duration
	// OnServiceDiscovered, when set, is called once per NEWLY discovered
	// service (first time it enters the catalog) — the hook behind
	// com.sluicio.service.discovered event subscriptions. Optional;
	// fire-and-forget.
	OnServiceDiscovered func(ctx context.Context, serviceName string)

	// DetectFacets, when set, classifies services for the persisted
	// facet store (issue #26). Returns service name → facet slugs.
	//
	// A hook rather than a direct call because classification lives in
	// the API layer (the registry, the facet mappings, the profile
	// query) and catalog must not depend on it — the same shape as
	// OnServiceDiscovered.
	DetectFacets func(ctx context.Context, orgID uuid.UUID, services []string, from, to time.Time) map[string][]string
	// DetectIntegrationFacets, when set, classifies each INTEGRATION over
	// its own slice of its members' traffic and returns integration id →
	// facet slugs.
	//
	// Separate from DetectFacets because it answers a different question.
	// A service's facets describe everything that service does; an
	// integration's describe the part of it the integration selects. For
	// a runtime hosting several flows those are not the same set, and
	// unioning the members' facets — what the integrations list used to
	// do — gave every integration on that runtime the same answer.
	//
	// The hook resolves its own scopes (members + attribute predicate)
	// because that is integration matcher logic the API layer already
	// owns; catalog only supplies the window and stores the answer.
	DetectIntegrationFacets func(ctx context.Context, orgID uuid.UUID, from, to time.Time) map[uuid.UUID][]string
	// FacetEvidenceWindow caps how far back a detection pass PROFILES.
	// It is not the expiry rule, and the two must not be the same
	// number (issue #26).
	//
	// A pass is a ClickHouse profile of every service, every
	// FacetInterval, so its window has to stay bounded; the expiry has
	// to stretch to the telemetry retention, which is a per-cell
	// setting and goes up to five years. One constant serving both
	// meant a facet was dropped after fourteen days however long the
	// spans behind it were kept, so on a cell retaining thirty days a
	// MONTHLY flow lost its classification for half of every month -
	// the exact case this issue exists to fix.
	FacetEvidenceWindow time.Duration
	// FacetRetention answers "how long could evidence for a facet still
	// exist", which is the telemetry retention. A facet is dropped only
	// once the spans that would re-detect it are gone.
	//
	// A function rather than a value because retention is a setting an
	// operator changes while the cell runs, and the answer is wanted at
	// pass time. Nil or non-positive falls back to the profile window,
	// which is the old behaviour.
	FacetRetention func(ctx context.Context) time.Duration
	// FacetInterval is how often detection runs. Much slower than the
	// reconcile tick — profiling every service is real work and a
	// classification does not change by the second.
	FacetInterval time.Duration

	// lastFacetPass gates the cadence above, and is where the next pass
	// starts reading. Guarded by slowMu.
	//
	// Only the first pass (no stored mark) profiles the whole evidence
	// window; every pass after it profiles what arrived since the
	// previous one. Stored facets accumulate (a pass bumps the ones it
	// sees and never removes the ones it does not), so presence found in
	// a short window is as good as presence found in fourteen days, and
	// absence is checked against the stored evidence when read
	// (servicetypes.WithoutContradicted). The pass used to profile the
	// fourteen days every 15 minutes (about 177 GiB an hour on a 6M-span
	// cell), then every six hours (65 GiB in two minutes on one cell,
	// over the per-query memory ceiling for a busy integration).
	lastFacetPass time.Time

	// AttrInterval is how often the resource-attribute snapshot runs,
	// and AttrWindow how far back it looks.
	//
	// It used to run on every reconcile tick over the reconcile window,
	// which meant an ARRAY JOIN across ninety days of the traces table
	// every thirty seconds, for ever. On a customer cell that was two
	// seconds and 94 MiB, twice a minute, permanently - not slow enough
	// to fail, just enough to make every page share a small box with it.
	// The facet pass right below already had the answer: wide window,
	// slow cadence. This one had the window without the cadence.
	//
	// A resource attribute is host.name, k8s.pod.name,
	// deployment.environment. It changes on deploy, not by the second,
	// and it feeds attribute-based access policies that degrade to "no
	// match" on stale data rather than doing anything dangerous.
	AttrInterval time.Duration
	AttrWindow   time.Duration

	// lastAttrPass gates AttrInterval, like lastFacetPass above.
	lastAttrPass time.Time

	// FullDiscoveryEvery is how often discovery reads the whole window
	// rather than only what arrived since the last pass.
	//
	// The catalog keeps first and last seen itself (the upsert takes the
	// LEAST and GREATEST), so re-reading ninety days of traces, logs and
	// metrics every thirty seconds only recomputed what Postgres already
	// held. Measured on a 2-CPU cell at 40M spans that was 1.5-2 GiB per
	// tick and the largest single read beside the pages. A pass now reads
	// from the previous one, minus discoveryOverlap; the occasional full
	// pass catches spans that arrive with timestamps older than that,
	// such as a collector flushing a buffer after an outage.
	FullDiscoveryEvery time.Duration

	// lastDiscovery and lastFullDiscovery are the watermarks for the
	// incremental and full discovery passes.
	lastDiscovery     time.Time
	lastFullDiscovery time.Time
	// environmentKey is the configured environment attribute the stored
	// service environments were read with; nil before the first read. A
	// changed one makes them wrong, so the next pass replaces them.
	environmentKey *string

	// lateDays are the days found to have received telemetry late for its
	// timestamp and not yet read by a pass (see reconcileMembership).
	// Guarded by mu.
	lateDays map[time.Time]bool
	// lateDaysRead is when each was last read, so a day that goes on
	// taking telemetry does not keep the others waiting.
	lateDaysRead map[time.Time]time.Time

	// Watermarks keeps the marks above across restarts (nil: memory only).
	Watermarks WatermarkStore
	marks      marks

	// RunOnce is called from the Run goroutine and from request handlers
	// (right after a matcher edit), so the pass state needs guarding. mu
	// serialises discovery and the membership rewrite, which are quick;
	// slowMu covers the attribute snapshot and the facet pass, and a
	// caller that finds them already running skips them rather than
	// waiting minutes behind a profile it does not need.
	mu     sync.Mutex
	slowMu sync.Mutex
}

// discoveryOverlap is how far an incremental pass reads back past the
// previous one, for spans that land a little after their timestamp.
const discoveryOverlap = 10 * time.Minute

// environmentRebuildWindow is how far back the pass reads that fills the
// service environments for the first time, or again after the environment
// attribute changed. The next full pass adds what is older.
const environmentRebuildWindow = 14 * 24 * time.Hour

// lateDaysSource finds the days that received telemetry late for its
// timestamp since a time (store.Store.LateDays).
type lateDaysSource interface {
	LateDays(ctx context.Context, since, before time.Time) ([]time.Time, error)
}

// maxLateDaysPerPass bounds how many late days one incremental pass reads;
// the rest wait in lateDays for the next passes.
const maxLateDaysPerPass = 2

// discoveryFrom returns where this tick's discovery starts reading and
// whether it is a full pass over the reconcile window.
func (r *Reconciler) discoveryFrom(now time.Time) (time.Time, bool) {
	every := r.FullDiscoveryEvery
	if every <= 0 {
		every = 6 * time.Hour
	}
	if r.lastDiscovery.IsZero() || r.lastFullDiscovery.IsZero() || now.Sub(r.lastFullDiscovery) >= every {
		return now.Add(-r.window), true
	}
	from := r.lastDiscovery.Add(-discoveryOverlap)
	if wide := now.Add(-r.window); from.Before(wide) {
		from = wide
	}
	return from, false
}

// attrWindow is how far back the resource-attribute snapshot looks.
//
// A day, not the reconcile window's ninety. The snapshot answers "what
// resource attributes does this service carry NOW", and a service that
// has emitted nothing for a day has nothing current to say. Ninety days
// also drags in every value a churning pod name ever had.
func (r *Reconciler) attrWindow() time.Duration {
	if r.AttrWindow > 0 {
		return r.AttrWindow
	}
	return 24 * time.Hour
}

// attrDue reports whether the resource-attribute snapshot should run on
// this tick, and gates the expensive half of the reconcile.
func (r *Reconciler) attrDue(now time.Time) bool {
	interval := r.AttrInterval
	if interval <= 0 {
		interval = 15 * time.Minute
	}
	return r.lastAttrPass.IsZero() || now.Sub(r.lastAttrPass) >= interval
}

// NewReconciler builds a reconciler. interval is the tick cadence;
// window is how far back to scan ClickHouse for service-name discovery
// each tick. attrs may be nil — in that case attribute discovery is
// skipped (useful in tests + during the bring-up of policy features).
func NewReconciler(
	catalog *Store,
	integrationsSource IntegrationSource,
	clickhouseSource DiscoverySource,
	attrs AttributeSink,
	orgID uuid.UUID,
	logger *slog.Logger,
	interval, window time.Duration,
) *Reconciler {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	if window <= 0 {
		window = 90 * 24 * time.Hour
	}
	return &Reconciler{
		catalog:      catalog,
		integrations: integrationsSource,
		clickhouse:   clickhouseSource,
		attrs:        attrs,
		orgID:        orgID,
		logger:       logger,
		interval:     interval,
		window:       window,
	}
}

// Run blocks until ctx is cancelled, ticking every `interval`. A warm
// tick fires immediately so first-request reads see fresh data.
func (r *Reconciler) Run(ctx context.Context) {
	if err := r.RunOnce(ctx); err != nil {
		r.logger.Warn("catalog reconcile (warm) failed", "err", err)
	}
	t := time.NewTicker(r.interval)
	cellhealth.Register("service-reconciler", r.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := r.RunOnce(ctx); err != nil {
				r.logger.Warn("catalog reconcile failed", "err", err)
			}
			// End of cycle, not start: a loop wedged inside its
			// own body is exactly what this catches.
			cellhealth.Beat("service-reconciler")
		}
	}
}

// RunOnce performs one full reconcile pass: discover, upsert, rewrite
// memberships. Safe to call out-of-band (e.g. right after a matcher
// edit so the UI sees the new membership immediately).
func (r *Reconciler) RunOnce(ctx context.Context) error {
	r.loadMarks(ctx)
	now := time.Now().UTC()
	serviceNames, nIntegrations, err := r.reconcileMembership(ctx, now)
	if err != nil {
		return err
	}
	if r.slowMu.TryLock() {
		r.slowPasses(ctx, serviceNames, now)
		r.slowMu.Unlock()
	}
	r.logger.Debug("catalog reconciled",
		"services", len(serviceNames),
		"integrations", nIntegrations)
	return nil
}

// reconcileMembership discovers services and rewrites every
// integration's membership, returning the catalog's service names.
func (r *Reconciler) reconcileMembership(ctx context.Context, now time.Time) ([]string, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	from, full := r.discoveryFrom(now)
	envKey := store.CurrentEnvironmentConfig().Key
	rebuildEnvs := r.environmentKey == nil || *r.environmentKey != envKey
	if back := now.Add(-min(environmentRebuildWindow, r.window)); rebuildEnvs && from.After(back) {
		from = back
	}

	// 1) Discover services seen since the last pass (or in the whole
	//    window, on a full pass).
	rows, err := r.clickhouse.DiscoverServices(ctx, from, now)
	if err != nil {
		return nil, 0, err
	}
	// An incremental pass reads by timestamp, so a service whose first
	// spans arrive with older ones (a long job's root span exported when it
	// ends, a collector's replayed buffer) would wait for the next full
	// pass, up to FullDiscoveryEvery. The days whose partitions took parts
	// since the previous pass are read whole instead, a couple a pass.
	if !full {
		late, err := r.readLateDays(ctx, from)
		if err != nil {
			r.logger.Warn("late telemetry discovery failed; the next full pass covers it", "err", err)
		}
		rows = append(rows, late...)
	}

	discoveries, environments := splitDiscoveries(rows)
	created, err := r.catalog.UpsertServices(ctx, r.orgID, discoveries)
	if err != nil {
		return nil, 0, err
	}
	// The marks only move past what both tables took, so a failure here is
	// read again by the next pass.
	if err := r.catalog.UpsertServiceEnvironments(ctx, r.orgID, environments, rebuildEnvs); err != nil {
		return nil, 0, err
	}
	if rebuildEnvs {
		r.environmentKey = &envKey
		r.saveEnvironmentKey(ctx, envKey, now)
	}
	if full {
		if err := r.catalog.PruneServiceEnvironments(ctx, r.orgID, now.Add(-r.window)); err != nil {
			r.logger.Warn("prune service environments failed", "err", err)
		}
	}
	r.lastDiscovery = now
	r.saveMark(ctx, markDiscovery, now)
	if full {
		r.lastFullDiscovery = now
		r.saveMark(ctx, markFullDiscovery, now)
	}
	if r.OnServiceDiscovered != nil {
		for _, name := range created {
			r.OnServiceDiscovered(ctx, name)
		}
	}

	// 2) Project matchers across the canonical services list and rewrite
	// the integration_services rows for each integration.
	services, err := r.catalog.AllServices(ctx, r.orgID)
	if err != nil {
		return nil, 0, err
	}
	serviceNames := make([]string, len(services))
	for i, s := range services {
		serviceNames[i] = s.ServiceName
	}

	flat, err := r.integrations.AllMatchersWithIntegration(ctx, r.orgID)
	if err != nil {
		return nil, 0, err
	}

	// Group flat (integration, matcher) rows back into per-integration
	// matcher lists. We also remember integrations that exist but have
	// no matchers (no rows in `flat`) — those should have empty
	// integration_services rather than be skipped.
	byInteg := make(map[uuid.UUID][]integrations.Matcher)
	for _, row := range flat {
		byInteg[row.Integration.ID] = append(byInteg[row.Integration.ID], row.Matcher)
	}

	for integID, matchers := range byInteg {
		matched := projectMatchers(matchers, serviceNames)
		if err := r.catalog.ReplaceIntegrationServices(ctx, integID, r.orgID, matched); err != nil {
			r.logger.Warn("rewrite integration_services failed",
				"integration_id", integID, "err", err)
			continue
		}
	}
	return serviceNames, len(byInteg), nil
}

// splitDiscoveries turns one row per service and environment into the
// services, each once, and the environments they ran in.
func splitDiscoveries(rows []store.ServiceDiscovery) ([]Discovery, []EnvironmentSeen) {
	services := make([]Discovery, 0, len(rows))
	at := map[string]int{}
	envs := make([]EnvironmentSeen, 0, len(rows))
	for _, row := range rows {
		envs = append(envs, EnvironmentSeen{ServiceName: row.ServiceName, Environment: row.Environment, FirstSeen: row.FirstSeen, LastSeen: row.LastSeen})
		i, ok := at[row.ServiceName]
		if !ok {
			at[row.ServiceName] = len(services)
			services = append(services, Discovery{ServiceName: row.ServiceName, ServiceNamespace: row.ServiceNamespace, FirstSeen: row.FirstSeen, LastSeen: row.LastSeen})
			continue
		}
		d := &services[i]
		if d.ServiceNamespace == "" {
			d.ServiceNamespace = row.ServiceNamespace
		}
		if row.FirstSeen.Before(d.FirstSeen) {
			d.FirstSeen = row.FirstSeen
		}
		if row.LastSeen.After(d.LastSeen) {
			d.LastSeen = row.LastSeen
		}
	}
	return services, envs
}

// readLateDays reads the services of the days that took telemetry late
// since the previous pass, at most maxLateDaysPerPass of them, those not
// read yet first and the oldest of them; the rest wait for the next passes.
// LateDays names a day again for as long as the overlap reaches its last
// telemetry, so by age alone two old days would be read pass after pass and
// a newer one not at all. Caller holds mu.
func (r *Reconciler) readLateDays(ctx context.Context, from time.Time) ([]store.ServiceDiscovery, error) {
	src, ok := r.clickhouse.(lateDaysSource)
	if !ok {
		return nil, nil
	}
	days, err := src.LateDays(ctx, r.lastDiscovery.Add(-discoveryOverlap), from)
	if err != nil {
		return nil, err
	}
	if r.lateDays == nil {
		r.lateDays = map[time.Time]bool{}
		r.lateDaysRead = map[time.Time]time.Time{}
	}
	for _, d := range days {
		r.lateDays[d] = true
	}
	pending := make([]time.Time, 0, len(r.lateDays))
	for d := range r.lateDays {
		pending = append(pending, d)
	}
	sort.Slice(pending, func(i, j int) bool {
		a, b := r.lateDaysRead[pending[i]], r.lateDaysRead[pending[j]]
		if !a.Equal(b) {
			return a.Before(b)
		}
		return pending[i].Before(pending[j])
	})
	now := time.Now()
	for d, at := range r.lateDaysRead {
		if now.Sub(at) > time.Hour {
			delete(r.lateDaysRead, d)
		}
	}
	var out []store.ServiceDiscovery
	for i, d := range pending {
		if i == maxLateDaysPerPass {
			break
		}
		rows, err := r.clickhouse.DiscoverServices(ctx, d, d.Add(24*time.Hour))
		if err != nil {
			return out, err
		}
		out = append(out, rows...)
		delete(r.lateDays, d)
		r.lateDaysRead[d] = now
	}
	return out, nil
}

// slowPasses runs the attribute snapshot and the facet pass, each on its
// own cadence. Caller holds slowMu.
func (r *Reconciler) slowPasses(ctx context.Context, serviceNames []string, now time.Time) {
	// 3) Per-service resource-attribute snapshot — feeds attribute-
	//    based access policies. Best-effort: a failure logs a warning
	//    but doesn't block the main reconcile path (catalog + matcher
	//    rewrite are the critical-path; attribute snapshot is only a
	//    convenience for the policy resolver, which degrades to "no
	//    match" on stale data).
	if r.attrs != nil && r.attrDue(now) {
		// The key catalog accumulates (upsert plus prune on last seen),
		// so after the first pass it only needs what arrived since the
		// previous one, like discovery above.
		keysFrom := now.Add(-r.window)
		if !r.lastAttrPass.IsZero() {
			keysFrom = r.lastAttrPass.Add(-discoveryOverlap)
		}
		attrFrom := now.Add(-r.attrWindow())
		attrRows, err := r.clickhouse.DiscoverServiceResourceAttributes(ctx, attrFrom, now)
		if err != nil {
			r.logger.Warn("discover service resource attributes failed", "err", err)
		} else {
			// Group by service to minimise per-service round-trips.
			perService := make(map[string]map[string]string, len(attrRows))
			for _, sa := range attrRows {
				m, ok := perService[sa.ServiceName]
				if !ok {
					m = map[string]string{}
					perService[sa.ServiceName] = m
				}
				m[sa.Key] = sa.Value
			}
			r.lastAttrPass = now
			r.saveMark(ctx, markAttrs, now)
			for svc, kv := range perService {
				if err := r.attrs.UpsertServiceResourceAttributes(ctx, r.orgID, svc, kv); err != nil {
					r.logger.Warn("upsert service resource attributes failed", "err", err, "service", svc)
				}
			}
			// Drop tuples that haven't been seen in twice the discovery
			// window — attributes a service no longer emits should
			// stop granting access. Twice the window so a brief
			// outage doesn't drop policy fits we'd otherwise want.
			cutoff := now.Add(-2 * r.window)
			if removed, err := r.attrs.PruneStaleServiceResourceAttributes(ctx, cutoff); err != nil {
				r.logger.Warn("prune stale resource attributes failed", "err", err)
			} else if removed > 0 {
				r.logger.Debug("pruned stale resource attributes", "removed", removed)
			}
		}

		// 4) Attribute-KEY catalog — distinct span + resource attribute
		//    keys for the matcher / filter pickers. Same eventual-consistency
		//    + prune model as the resource-attribute snapshot above.
		if keyRows, err := r.clickhouse.DistinctAttributeKeys(ctx, keysFrom, now, 5000); err != nil {
			r.logger.Warn("discover attribute keys failed", "err", err)
		} else {
			keys := make(map[string]string, len(keyRows))
			for _, k := range keyRows {
				// Prefer "span" when a key shows up in both maps — a span
				// attribute is the more specific, per-operation source.
				if existing, ok := keys[k.Key]; !ok || (existing != "span" && k.Source == "span") {
					keys[k.Key] = k.Source
				}
			}
			if err := r.attrs.UpsertAttributeKeys(ctx, r.orgID, keys); err != nil {
				r.logger.Warn("upsert attribute keys failed", "err", err)
			}
			cutoff := now.Add(-2 * r.window)
			if removed, err := r.attrs.PruneStaleAttributeKeys(ctx, cutoff); err != nil {
				r.logger.Warn("prune stale attribute keys failed", "err", err)
			} else if removed > 0 {
				r.logger.Debug("pruned stale attribute keys", "removed", removed)
			}
		}
	}

	// 4) Facet detection, on its own much slower cadence (issue #26).
	//    Profiling every service is real work and a classification does
	//    not change by the second; the reconcile tick is 30s.
	r.detectFacets(ctx, serviceNames, now)
}

// facetWindows splits the one number this used to have into the two it
// always meant (issue #26).
//
//   - profile: how far back a pass READS. Bounded, because it is a
//     ClickHouse profile of every service on a 15-minute cadence.
//   - expiry: how long a facet survives unseen. The telemetry
//     retention, because a facet exists as long as evidence for it
//     could exist.
//
// Collapsing them dropped a facet after the profile window however long
// the spans behind it were kept: on a cell retaining thirty days, a
// monthly flow went unclassified for half of every month, which is the
// case the issue was raised for.
//
// Reading past the retention is waste - there is nothing there - so the
// profile never exceeds it. A retention of zero means "not configured",
// and then the old single-window behaviour is exactly right.
func facetWindows(profile, retention time.Duration) (scan, expiry time.Duration) {
	if profile <= 0 {
		profile = 14 * 24 * time.Hour
	}
	if retention <= 0 {
		return profile, profile
	}
	if profile > retention {
		profile = retention
	}
	return profile, retention
}

// facetFrom returns where this facet pass starts reading: the whole
// evidence window for the first pass, what arrived since the previous
// one after that.
func (r *Reconciler) facetFrom(now time.Time, evidence time.Duration) time.Time {
	wide := now.Add(-evidence)
	if r.lastFacetPass.IsZero() {
		return wide
	}
	if from := r.lastFacetPass.Add(-discoveryOverlap); from.After(wide) {
		return from
	}
	return wide
}

// detectFacets refreshes the persisted classification for every service.
//
// Best-effort in the same sense as the attribute snapshot: a failure
// leaves the previous answer in place, which is the right degradation
// for a store whose whole purpose is to stop the answer flickering.
func (r *Reconciler) detectFacets(ctx context.Context, serviceNames []string, now time.Time) {
	if r.DetectFacets == nil || len(serviceNames) == 0 {
		return
	}
	// One cadence gate covers both passes below, so integration facets
	// are refreshed on exactly the same schedule as service ones and the
	// two can never disagree about how recent the evidence is.
	interval := r.FacetInterval
	if interval <= 0 {
		interval = 15 * time.Minute
	}
	if !r.lastFacetPass.IsZero() && now.Sub(r.lastFacetPass) < interval {
		return
	}
	var retention time.Duration
	if r.FacetRetention != nil {
		retention = r.FacetRetention(ctx)
	}
	evidence, retain := facetWindows(r.FacetEvidenceWindow, retention)

	// The first pass looks back over the whole evidence window, not over
	// the reconcile window: a monthly flow has to be classified before it
	// next runs. The passes after it read only what arrived since the
	// previous one.
	from := r.facetFrom(now, evidence)
	detected := r.DetectFacets(ctx, r.orgID, serviceNames, from, now)
	r.lastFacetPass = now
	r.saveMark(ctx, markFacets, now)

	for svc, slugs := range detected {
		if len(slugs) == 0 {
			continue
		}
		if err := r.catalog.ReplaceDetectedFacets(ctx, r.orgID, svc, slugs, now); err != nil {
			r.logger.Warn("store detected facets failed", "err", err, "service", svc)
		}
	}
	// Integrations are classified from their own slice, not by unioning
	// the services above: a service in several integrations does
	// different work in each, and the attribute matchers are what say
	// which part is which.
	if r.DetectIntegrationFacets != nil {
		for id, slugs := range r.DetectIntegrationFacets(ctx, r.orgID, from, now) {
			if len(slugs) == 0 {
				continue
			}
			if err := r.catalog.ReplaceDetectedIntegrationFacets(ctx, r.orgID, id, slugs, now); err != nil {
				r.logger.Warn("store detected integration facets failed", "err", err, "integration", id)
			}
		}
	}

	// Expire on evidence, not on absence: a facet survives exactly as
	// long as the spans that could re-detect it. Note this is `retain`,
	// not the profile window - absence from one bounded profile is not
	// evidence against a facet, which is the whole point.
	if removed, err := r.catalog.PruneDetectedFacets(ctx, r.orgID, now.Add(-retain)); err != nil {
		r.logger.Warn("prune detected facets failed", "err", err)
	} else if removed > 0 {
		r.logger.Debug("expired detected facets", "removed", removed)
	}
	if removed, err := r.catalog.PruneDetectedIntegrationFacets(ctx, r.orgID, now.Add(-retain)); err != nil {
		r.logger.Warn("prune detected integration facets failed", "err", err)
	} else if removed > 0 {
		r.logger.Debug("expired detected integration facets", "removed", removed)
	}
}

// projectMatchers returns the subset of services that any of the
// integration's SERVICE matchers selects, preserving service-name order.
// Attribute matchers (producer, consumer, …) don't affect membership —
// they're row-level predicates applied when querying the integration's
// telemetry — so they're skipped here.
func projectMatchers(matchers []integrations.Matcher, services []string) []string {
	var serviceMatchers []integrations.Matcher
	for _, m := range matchers {
		if m.IsServiceMatcher() {
			serviceMatchers = append(serviceMatchers, m)
		}
	}
	if len(serviceMatchers) == 0 {
		return nil
	}
	out := make([]string, 0)
	for _, name := range services {
		for _, m := range serviceMatchers {
			if m.Match(name) {
				out = append(out, name)
				break
			}
		}
	}
	return out
}
