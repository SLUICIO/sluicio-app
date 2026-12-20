// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/sluicio/sluicio-app/pkg/httpserver"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/alerting"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/attrkeys"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/demand"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/envctx"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/erroracks"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/identity"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/integrations"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/metadata"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/servicetypes"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/tags"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/tracecompletion"
)

// Request / response shapes

type matcherInput struct {
	Attribute  string                `json:"attribute"`
	Operator   integrations.Operator `json:"operator"`
	Value      string                `json:"value"`
	MatchGroup int                   `json:"match_group"`
	// IncludeDescendants: see integrations.Matcher.
	IncludeDescendants bool `json:"include_descendants"`
	// Member: see integrations.Matcher. Optional; absent means the group
	// is its own member, so clients that predate it keep their meaning.
	Member *int `json:"member,omitempty"`
}

type createIntegrationRequest struct {
	Slug        string         `json:"slug"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Matchers    []matcherInput `json:"matchers"`
	// RuleMatch defaults to "any", the union this has always been.
	RuleMatch integrations.RuleMatch `json:"rule_match,omitempty"`
}

type updateIntegrationRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// RuleMatch is optional: absent leaves the mode as it is. The matcher
	// editor sends it and the details form does not, and neither should
	// revert the other.
	RuleMatch *integrations.RuleMatch `json:"rule_match,omitempty"`
}

// listIntegrations: GET /api/v1/integrations?window=1h
//
// The response enriches each integration with an aggregate health
// status derived from the services that currently match its matchers.
// Priority: unhealthy > errors > ok, with "quiet" for integrations
// whose matchers don't match any active service.
func (h *Handlers) listIntegrations(w http.ResponseWriter, r *http.Request) {
	tr := ParseRange(r, time.Hour)
	// Opt-in: per-integration traffic sparkline series. Only the dashboard
	// asks for it (?series=1); the plain Integrations list skips the extra
	// per-row ClickHouse query.
	wantSeries := r.URL.Query().Get("series") == "1"
	// ?stats=defer answers from Postgres alone: the integrations, their
	// members, tags and metadata, and nothing that needs a telemetry
	// read. The caller then asks /integrations/stats for the numbers, a
	// few rows at a time. On a cell with many integrations the list is
	// on screen in milliseconds and fills in, instead of the reader
	// waiting seconds for a page that is mostly names.
	withStats := r.URL.Query().Get("stats") != "defer"

	summaries, integrationFields, ok := h.buildIntegrationSummaries(w, r, tr, integrationSummaryOpts{
		WithStats:        withStats,
		WithSeries:       wantSeries,
		WithMeta:         true,
		WithEnvironments: withStats && r.URL.Query().Get("environments") == "1",
	})
	if !ok {
		return
	}
	var payload any = summaries
	if !withStats {
		// The stats fields are omitted rather than sent as zeroes. A
		// trace_count of 0 on a row whose count has not been read yet
		// reads as "nothing came through here", which is a different
		// statement and a wrong one.
		payload = deferredRows(summaries)
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"integrations":    payload,
		"window":          tr.Window(),
		"metadata_fields": integrationFields,
		"stats_pending":   !withStats,
	})
}

// deferredIntegrationRow is an integration before its numbers are in:
// what Postgres knows, and nothing that needed a telemetry read.
type deferredIntegrationRow struct {
	integrations.Integration
	// Services is the persisted catalog membership, which is a fact
	// about the integration rather than about the window, so it travels
	// with the fast half.
	Services       []string          `json:"services"`
	ServiceCount   int               `json:"service_count"`
	Tags           []tags.Tag        `json:"tags"`
	MetadataValues map[string]string `json:"metadata_values,omitempty"`
	ServiceFacets  []ServiceFacetRef `json:"service_facets,omitempty"`
}

func deferredRows(summaries []IntegrationSummary) []deferredIntegrationRow {
	out := make([]deferredIntegrationRow, 0, len(summaries))
	for _, s := range summaries {
		out = append(out, deferredIntegrationRow{
			Integration:    s.Integration,
			Services:       s.Services,
			ServiceCount:   s.ServiceCount,
			Tags:           s.Tags,
			MetadataValues: s.MetadataValues,
			ServiceFacets:  s.ServiceFacets,
		})
	}
	return out
}

// integrationSummaryOpts says how much of a summary the caller needs.
// The list wants everything; the stats endpoint wants the numbers for a
// handful of ids and none of the Postgres decoration; the deferred list
// wants everything except the numbers.
type integrationSummaryOpts struct {
	// IDs narrows the work to these integrations. Nil means all of them.
	IDs map[uuid.UUID]bool
	// WithStats does the telemetry reads: statuses, counts, delays.
	WithStats bool
	// WithSeries adds the per-integration sparkline, one more read each.
	WithSeries bool
	// WithMeta adds tags, metadata values and facets, which the stats
	// endpoint does not return and should not pay for.
	WithMeta bool
	// WithEnvironments adds each row's status per environment (#40).
	WithEnvironments bool
}

// buildIntegrationSummaries is the one place an integration row is
// assembled, so the deferred numbers cannot disagree with the ones the
// full list returns. It writes the error response itself and reports
// false when it did.
func (h *Handlers) buildIntegrationSummaries(
	w http.ResponseWriter, r *http.Request, tr TimeRange, opts integrationSummaryOpts,
) ([]IntegrationSummary, []metadata.Field, bool) {
	wantSeries := opts.WithSeries

	rows, err := h.Integrations.List(r.Context(), middleware.OrgID(r))
	if err != nil {
		h.Logger.Error("list integrations failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return nil, nil, false
	}
	if opts.IDs != nil {
		kept := rows[:0]
		for _, row := range rows {
			if opts.IDs[row.ID] {
				kept = append(kept, row)
			}
		}
		rows = kept
	}

	// Fetch the matchers, services, and metric snapshots once and
	// reuse them across every integration row.
	all, err := h.Integrations.AllMatchersWithIntegration(r.Context(), middleware.OrgID(r))
	if err != nil {
		h.Logger.Warn("all matchers failed", "err", err)
	}
	matchersByIntegration := map[uuid.UUID][]integrations.Matcher{}
	modeByIntegration := map[uuid.UUID]integrations.RuleMatch{}
	for _, mi := range all {
		matchersByIntegration[mi.Integration.ID] = append(matchersByIntegration[mi.Integration.ID], mi.Matcher)
		modeByIntegration[mi.Integration.ID] = mi.Integration.RuleMatch
	}

	// Window traffic. Only for the numbers: the deferred list takes its
	// membership from the catalog, which is the persisted answer anyway.
	var services []store.ServiceRow
	if opts.WithStats {
		services, err = h.Store.ListServices(r.Context(), tr.From, tr.To)
		if err != nil {
			h.Logger.Warn("list services for integration list failed", "err", err)
			services = nil
		}
	}

	// Persisted integration → service membership (catalog). This is the source
	// of truth for which services belong to an integration, independent of
	// whether they had traffic in the window — so a "quiet" integration still
	// reports its members. Window traffic/health is layered on top per service.
	membersByIntegration, mErr := h.Catalog.IntegrationServicesBulk(r.Context(), middleware.OrgID(r))
	if mErr != nil {
		h.Logger.Warn("integration services (membership) bulk failed", "err", mErr)
		membersByIntegration = map[uuid.UUID][]string{}
	}

	// Group-policy visibility (G5): a non-admin only sees integrations that
	// contain at least one service their team policies grant. We filter the
	// service set up-front so every per-integration aggregate below is
	// computed over visible services only, and skip integrations that end up
	// with no visible service. A user in zero teams sees an empty list.
	// Admins and wildcard-policy holders are unfiltered (vFiltered=false).
	visibleNames, vFiltered := h.visibleServiceFilter(r)
	var allowed map[string]struct{}
	if vFiltered {
		allowed = make(map[string]struct{}, len(visibleNames))
		for _, n := range visibleNames {
			allowed[n] = struct{}{}
		}
		visible := make([]store.ServiceRow, 0, len(services))
		for _, s := range services {
			if _, ok := allowed[s.ServiceName]; ok {
				visible = append(visible, s)
			}
		}
		services = visible
	}
	// Integrations granted directly (issue #28). Held alongside the
	// service filter because they answer different questions: this one
	// says which integrations are in scope, the other which services
	// are. Collapsing the first into the second is what let a grant of
	// one integration expose every sibling on the same runtime.
	grantedIntegs, gFiltered := h.grantedIntegrations(r)

	// Window traffic by service name, for layering counts/health onto the
	// persisted membership below.
	svcByName := make(map[string]store.ServiceRow, len(services))
	for _, s := range services {
		svcByName[s.ServiceName] = s
	}
	errAcks := h.errorAcks(r.Context(), middleware.OrgID(r)) // "clear errors" watermarks, applied per service below
	// Firing checks bound to services, classified by what they describe
	// (see integrationRollupStatus): a service-only integration reads every
	// one of its members' checks, a slice only the process-level ones.
	firingScopes, err := h.Alerts.FiringHealthServiceScopes(r.Context(), middleware.OrgID(r))
	if err != nil {
		h.Logger.Warn("firing health services failed", "err", err)
		firingScopes = map[string]alerting.ServiceFiring{}
	}
	firingServices := alerting.AnyFiring(firingScopes)
	// Integration-scoped firing health checks (e.g. a log/metric/failed-trace
	// rule bound to the integration itself). These make the integration
	// unhealthy on their own — a member service isn't necessarily involved.
	firingIntegrations, err := h.Alerts.FiringHealthIntegrations(r.Context(), middleware.OrgID(r))
	if err != nil {
		h.Logger.Warn("firing health integrations failed", "err", err)
		firingIntegrations = map[uuid.UUID]bool{}
	}
	// Environments (#40): a list read for one environment takes each
	// integration's status from that environment alone, and the
	// per-environment chips need the same split of the firing checks.
	_, hasEnv := envctx.Set(r.Context())
	firingByEnv := map[uuid.UUID]map[string]bool{}
	if hasEnv || opts.WithEnvironments {
		if fe, feErr := h.Alerts.FiringHealthIntegrationEnvironments(r.Context(), middleware.OrgID(r)); feErr != nil {
			h.Logger.Warn("firing health integration environments failed", "err", feErr)
		} else {
			firingByEnv = fe
		}
	}
	envSlices := []store.IntegrationSlice{}
	memberFiringByIntegration := map[uuid.UUID]alerting.ServiceFiring{}
	sliceByIntegration := map[uuid.UUID]bool{}
	// Open errors do not colour an integration: a service's health is its
	// configured checks alone (see computeServiceStatus). The lookups
	// that used to feed that decision are gone rather than left
	// computing an answer nobody reads.

	// One round trip to grab every (integration, tag) pair for the
	// org; we fan it out into the per-row Tags field below.
	integIDs := make([]uuid.UUID, 0, len(rows))
	for _, integ := range rows {
		integIDs = append(integIDs, integ.ID)
	}
	tagsByIntegration := map[uuid.UUID][]tags.Tag{}
	if opts.WithMeta {
		tagsByIntegration, err = h.Tags.ListForIntegrations(r.Context(), middleware.OrgID(r), integIDs)
		if err != nil {
			h.Logger.Warn("list tags for integrations failed", "err", err)
			tagsByIntegration = map[uuid.UUID][]tags.Tag{}
		}
	}

	// User-defined metadata: pull the org schema and every integration's
	// saved values in two round-trips, then index by key for the per-row
	// payload below.
	var integrationFields []metadata.Field
	keyByFieldID := map[uuid.UUID]string{}
	bulkValues := map[uuid.UUID]map[uuid.UUID]string{}
	if opts.WithMeta {
		allMetadataFields, mfErr := h.Metadata.ListFields(r.Context(), middleware.OrgID(r))
		if mfErr != nil {
			h.Logger.Warn("list metadata fields failed", "err", mfErr)
		}
		integrationFields = scopedFields(allMetadataFields, true)
		for _, f := range allMetadataFields {
			keyByFieldID[f.ID] = f.Key
		}
		vals, mvErr := h.Metadata.IntegrationValuesBulk(r.Context(), integIDs)
		if mvErr != nil {
			h.Logger.Warn("bulk integration metadata values failed", "err", mvErr)
		} else {
			bulkValues = vals
		}
	}

	// Enabled trace-completion rules for the org, grouped by integration.
	// They gate the message scope (a rule with a start span counts only
	// traces beginning with it) and drive the delayed-trace failure count.
	enabledTraceRules, trErr := h.TraceCompletion.EnabledForEval(r.Context(), middleware.OrgID(r))
	if trErr != nil {
		h.Logger.Warn("list enabled trace rules failed", "err", trErr)
	}
	rulesByIntegration := map[uuid.UUID][]tracecompletion.Rule{}
	for _, rule := range enabledTraceRules {
		rulesByIntegration[rule.IntegrationID] = append(rulesByIntegration[rule.IntegrationID], rule)
	}
	// Open (unhandled) delayed trace ids per integration. Intersected with
	// each integration's window traffic below so the per-card "delayed"
	// count is window-consistent (can't exceed messages → success rate
	// never underflows).
	openDelayedIDs, odErr := h.TraceCompletion.OpenDelayedTraceIDsByIntegration(r.Context(), middleware.OrgID(r))
	if odErr != nil {
		h.Logger.Warn("open delayed trace ids failed", "err", odErr)
		openDelayedIDs = map[uuid.UUID][]string{}
	}

	summaries := make([]IntegrationSummary, 0, len(rows))
	// Each row's sparkline and p95, read for every row at once after the
	// loop; idx is the row's place in summaries.
	type seriesRow struct {
		idx   int
		slice store.IntegrationSlice
	}
	var seriesRows []seriesRow
	// Status is settled after the loop, once every row's slice has been
	// read in one batched query (see integrationRollupStatus). Each entry
	// is a row waiting for it.
	type pendingRow struct {
		index  int
		health integrationHealth
		slice  store.IntegrationSlice
		// ownCounts: the row's card numbers come from its slice read
		// too. False for a start-span gated row, which counts its own.
		ownCounts bool
	}
	pending := make([]pendingRow, 0, len(rows))
	slices := make([]store.IntegrationSlice, 0, len(rows))
	for _, integ := range rows {
		matchers := matchersByIntegration[integ.ID]
		matchedNames := make([]string, 0)
		unhealthy := 0
		memberActive := false
		var traces, errors uint64
		// Window traffic from the member services that emitted in the
		// window. For a service-only integration this is its activity and
		// its counts; a slice replaces both with its own below.
		for _, svc := range services {
			if !anyMatcherMatches(matchers, svc.ServiceName) {
				continue
			}
			memberActive = true
			effErr := h.effectiveErrorCount(r.Context(), svc.ServiceName, svc.ErrorTraceCount, tr.From, tr.To, errAcks)
			if computeServiceStatus(effErr, firingServices[svc.ServiceName]) == "unhealthy" {
				unhealthy++
			}
			traces += svc.TraceCount
			errors += effErr
		}
		// matchedNames = the integration's MEMBER services from the persisted
		// catalog (so quiet members are still listed), unioned with any service
		// matched only this window (freshly discovered, not yet reconciled).
		// Visibility-filtered. Drives ServiceCount/Services + the per-integration
		// traffic queries below (quiet members contribute zero).
		// A directly granted integration carries its whole member list,
		// because the integration IS its slice of their traffic. Without
		// this the row would come back with no members and no counts:
		// visible, and empty, which reads as "nothing happened here".
		_, integGranted := grantedIntegs[integ.ID]
		if !gFiltered {
			integGranted = true
		}
		memberSeen := make(map[string]bool)
		addMember := func(name string) {
			if memberSeen[name] {
				return
			}
			if vFiltered && !integGranted {
				if _, ok := allowed[name]; !ok {
					return
				}
			}
			memberSeen[name] = true
			matchedNames = append(matchedNames, name)
		}
		for _, name := range membersByIntegration[integ.ID] {
			addMember(name)
		}
		for _, svc := range services {
			if anyMatcherMatches(matchers, svc.ServiceName) {
				addMember(svc.ServiceName)
			}
		}
		sort.Strings(matchedNames)

		// Visibility skip: a filtered (non-admin) caller with no visible
		// service in this integration doesn't see it at all. Done before the
		// per-integration ClickHouse queries below so we also skip that work.
		if vFiltered && !integGranted && len(matchedNames) == 0 {
			continue
		}

		// When the integration has a start-span gate, the message count
		// is the distinct traces that begin with a start span — not the
		// per-service sum. Delayed traces are a window-scoped failure.
		// Attribute-defined integrations also narrow the count to their
		// matching slice (and switch to a distinct-trace count so the list
		// card matches the detail header).
		// Built from the matchers already in hand. Asking the store per
		// row cost two Postgres queries an integration for rows that
		// were loaded in one.
		integAttrs := withRequestEnvironment(r.Context(), AttrGroupsFromMatchers(matchers, modeByIntegration[integ.ID]))
		intRules := rulesByIntegration[integ.ID]
		if !opts.WithStats {
			// Everything from here down reads telemetry. A deferred row
			// carries its identity and its members, and the numbers
			// arrive in their own request.
			summaries = append(summaries, IntegrationSummary{
				Integration:    integ,
				ServiceCount:   len(matchedNames),
				Services:       matchedNames,
				Tags:           integTagsFor(tagsByIntegration, integ.ID),
				MetadataValues: metadataValuesFor(bulkValues, keyByFieldID, integ.ID),
			})
			continue
		}
		// Otherwise the distinct-trace counts come from the batched slice
		// read after the loop, which is the same query DistinctTraceCounts
		// runs, asked for every row at once rather than once a row.
		gated := false
		if startSpans := StartSpansOf(intRules); len(startSpans) > 0 {
			gated = true
			gt, ge, gErr := h.Store.DistinctTraceCountsGatedShared(r.Context(), store.IntegrationSlice{Key: integ.ID.String(), Services: matchedNames, Groups: integAttrs}, startSpans, tr.From, tr.To)
			if gErr != nil {
				h.Logger.Warn("gated distinct trace counts failed", "integration", integ.ID, "err", gErr)
			} else {
				traces, errors = gt, ge
			}
		}
		// Delayed-in-window: how many of this integration's window traces
		// are currently delayed (intersect sticky open-delayed ids with the
		// window's traffic). Bounded — one CH query only when there are
		// open delays for this integration.
		var delayed uint64
		if dIDs := openDelayedIDs[integ.ID]; len(dIDs) > 0 {
			n, cErr := h.Store.CountDistinctTracesIn(r.Context(), matchedNames, dIDs, tr.From, tr.To, integAttrs)
			if cErr != nil {
				h.Logger.Warn("delayed-in-window count failed", "integration", integ.ID, "err", cErr)
			} else {
				delayed = n
			}
		}
		// Per-integration traffic sparkline (opt-in): distinct traces
		// bucketed across the window over the integration's services.
		if wantSeries {
			// The integration's own slice (and environment, when the read
			// is narrowed to one), not its members' whole traffic.
			seriesRows = append(seriesRows, seriesRow{idx: len(summaries), slice: store.IntegrationSlice{
				Key: integ.ID.String(), Services: matchedNames, Groups: integAttrs,
			}})
		}
		integTags := integTagsFor(tagsByIntegration, integ.ID)
		valuesByKey := metadataValuesFor(bulkValues, keyByFieldID, integ.ID)
		// A member's firing check counts whether or not it emitted this
		// window, and whether or not the caller can see it: the persisted
		// members plus anything the matchers select among the firing
		// services, so a freshly discovered member is not missed.
		firingMembers := append([]string(nil), membersByIntegration[integ.ID]...)
		for svcName := range firingScopes {
			if anyMatcherMatches(matchers, svcName) {
				firingMembers = append(firingMembers, svcName)
			}
		}
		health := integrationHealth{
			Slice:             integrations.SelectsSlice(matchers, modeByIntegration[integ.ID]),
			Active:            memberActive,
			MemberFiring:      memberFiring(firingMembers, firingScopes),
			IntegrationFiring: firingIntegrations[integ.ID],
			Delayed:           delayed,
		}
		if hasEnv {
			health.IntegrationFiring = firingInRequest(r.Context(), firingByEnv, integ.ID)
		}
		memberFiringByIntegration[integ.ID] = health.MemberFiring
		sliceByIntegration[integ.ID] = health.Slice
		if len(matchedNames) > 0 {
			sl := integrationSlice(integ.ID, matchedNames, matchers, modeByIntegration[integ.ID])
			if opts.WithEnvironments {
				envSlices = append(envSlices, sl)
			}
			sl.Groups = withRequestEnvironment(r.Context(), sl.Groups)
			if !health.Slice && !health.Active && !hasEnv {
				health.Active = h.activeWithoutTraces(r.Context(), sl, false, tr.From, tr.To)
			}
			slices = append(slices, sl)
			pending = append(pending, pendingRow{index: len(summaries), health: health, slice: sl, ownCounts: !gated})
		}
		summaries = append(summaries, IntegrationSummary{
			Integration:       integ,
			Status:            integrationRollupStatus(health),
			ServiceCount:      len(matchedNames),
			Services:          matchedNames,
			UnhealthyCount:    unhealthy,
			TraceCount:        traces,
			ErrorTraceCount:   errors,
			DelayedTraceCount: delayed,
			Tags:              integTags,
			MetadataValues:    valuesByKey,
		})
	}

	// Every row's sparkline and p95 in one read, shared between readers,
	// beside the batched reads below: one query and one pass per row where
	// this used to be two queries a row.
	var seriesByKey map[string]store.SeriesStat
	var seriesDone chan struct{}
	if len(seriesRows) > 0 {
		seriesDone = make(chan struct{})
		go func() {
			defer close(seriesDone)
			sl := make([]store.IntegrationSlice, len(seriesRows))
			for i, sr := range seriesRows {
				sl[i] = sr.slice
			}
			m, err := h.Store.IntegrationSeries(r.Context(), sl, tr.From, tr.To)
			if err != nil {
				h.Logger.Warn("integration sparklines failed", "integrations", len(sl), "err", err)
			}
			seriesByKey = m
		}()
	}

	// Per-environment status, one chip per environment on the list (#40):
	// every row's slice split by environment in one batched read, plus
	// the environments a row declares and has no traffic in.
	if opts.WithEnvironments {
		h.fillEnvironmentStatuses(r.Context(), summaries, envSlices, firingByEnv, memberFiringByIntegration, sliceByIntegration, tr, errAcks, true)
	}

	// Every row's slice in one read, then the statuses it was waiting for.
	// Shared between readers of the list and the dashboard, for longer the
	// longer the window (store.SliceTraceStatsShared).
	if stats := h.sliceStatsShared(r.Context(), slices, tr.From, tr.To, errAcks, false); stats != nil {
		for _, p := range pending {
			sum := &summaries[p.index]
			st := stats[sum.Integration.ID.String()]
			if p.ownCounts {
				sum.TraceCount, sum.ErrorTraceCount = st.Traces, st.ErrorTraces
			}
			// Read for one environment (#40), activity is that
			// environment's, for every integration. What colours the
			// status stays the integration's own rule: open error traces
			// only for a slice (see integrationRollupStatus).
			if p.health.Slice || hasEnv {
				p.health.Active = st.Traces > 0 || h.activeWithoutTraces(r.Context(), p.slice, true, tr.From, tr.To)
				if p.health.Slice {
					p.health.OpenSliceErrors = st.OpenErrorTraces
				}
				sum.Status = integrationRollupStatus(p.health)
			}
		}
	}

	if seriesDone != nil {
		<-seriesDone
		for _, sr := range seriesRows {
			st, ok := seriesByKey[sr.slice.Key]
			if !ok {
				// A failed read draws a flat line rather than no card.
				st = store.SparklineGrid(tr.From, tr.To).Zero()
			}
			sum := &summaries[sr.idx]
			sum.TrafficSeries = st.Series
			start := st.Grid.Start
			sum.TrafficSeriesStart = &start
			sum.TrafficSeriesStepSeconds = int(st.Grid.Step / time.Second)
			// The dashboard's p95 card. Absent when no span was timed,
			// rather than a zero that reads as "instant".
			if st.Samples > 0 {
				p95 := st.P95Ms
				sum.P95DurationMs = &p95
			}
		}
	}

	// Facets per integration, from the integration's OWN slice of its
	// members' traffic rather than the union of its members' facets.
	//
	// The rollup this replaces was wrong wherever a service belongs to
	// several integrations: three flows on one Node-RED runtime are three
	// integrations distinguished only by an attribute matcher, and each
	// of them inherited everything the runtime does. The stored answer is
	// computed against the attribute predicate, so they now differ.
	//
	// Stored, not window-scoped (issue #26): which facets an integration
	// has must not change with the time picker.
	scopes := make([]IntegrationFacetScope, 0, len(summaries))
	for _, s := range summaries {
		if !opts.WithMeta {
			break
		}
		if len(s.Services) == 0 {
			continue
		}
		scopes = append(scopes, IntegrationFacetScope{
			ID:       s.ID,
			Services: s.Services,
			Groups:   AttrGroupsFromMatchers(matchersByIntegration[s.ID], modeByIntegration[s.ID]),
		})
	}
	if len(scopes) > 0 {
		byIntegration, ok := h.storedIntegrationFacets(r.Context(), scopes)
		if ok {
			for i := range summaries {
				summaries[i].ServiceFacets = withoutCore(byIntegration[summaries[i].ID])
			}
		} else {
			// No detection pass has stored anything yet. Fall back to the
			// member rollup so the column is populated (if bluntly) rather
			// than empty for up to one cadence after an upgrade.
			distinct := map[string]struct{}{}
			for _, s := range summaries {
				for _, n := range s.Services {
					distinct[n] = struct{}{}
				}
			}
			names := make([]string, 0, len(distinct))
			for n := range distinct {
				names = append(names, n)
			}
			byService := h.serviceFacetsFor(r.Context(), names, tr)
			for i := range summaries {
				summaries[i].ServiceFacets = rollUpFacets(summaries[i].Services, byService)
			}
		}
	}

	return summaries, integrationFields, true
}

// withoutCore drops the always-on "core" facet and sorts for a stable
// list. core matches every service by definition, so a chip for it would
// appear on every row and distinguish nothing; offering it in the filter
// would be worse still, since it selects everything.
func withoutCore(refs []ServiceFacetRef) []ServiceFacetRef {
	out := make([]ServiceFacetRef, 0, len(refs))
	for _, f := range refs {
		if f.Slug == servicetypes.CoreSlug {
			continue
		}
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// rollUpFacets is the union of a set of services' facets, sorted for a
// stable list, with the always-on "core" facet dropped.
//
// Superseded as the primary path by the per-integration classification
// in handlers_integration_facets.go, which slices by the integration's
// attribute predicate instead of unioning whole services. Kept as the
// fallback for the window between an upgrade and the first detection
// pass, where the alternative is an empty column.
//
// core matches every service by definition, so a chip for it would
// appear on every row and distinguish nothing — it is a baseline, not a
// classification. Excluding it here rather than in the UI keeps the
// filter honest too: offering a facet that selects everything is worse
// than not offering it.
func rollUpFacets(services []string, byService map[string][]ServiceFacetRef) []ServiceFacetRef {
	seen := map[string]ServiceFacetRef{}
	for _, svc := range services {
		for _, f := range byService[svc] {
			if f.Slug == servicetypes.CoreSlug {
				continue
			}
			// A facet manually assigned on ANY member is reported as
			// manual: it is the stronger claim, and hiding it behind an
			// auto-detection on a sibling would misreport why the
			// integration carries it.
			if prev, ok := seen[f.Slug]; ok && prev.Source == FacetSourceManual {
				continue
			}
			seen[f.Slug] = f
		}
	}
	out := make([]ServiceFacetRef, 0, len(seen))
	for _, f := range seen {
		out = append(out, f)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// integrationFlow: GET /api/v1/integrations/{id}/flow?range=...
//
// Returns the service flow graph for an integration: nodes are the
// services currently matching the integration in the window; edges
// are cross-service span hops (parent→child) observed in their
// traces. Both endpoints of an edge must be within the integration
// — external services are not surfaced on the graph.
func (h *Handlers) integrationFlow(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid integration id")
		return
	}
	tr := ParseRange(r, time.Hour)

	// The integration must still be there. Membership lives in the catalog;
	// its rules are read for whether it selects part of its members' traffic.
	full, err := h.Integrations.Get(r.Context(), middleware.OrgID(r), id)
	if err != nil {
		if errors.Is(err, integrations.ErrNotFound) {
			httpserver.WriteError(w, http.StatusNotFound, "integration not found")
			return
		}
		h.Logger.Error("get integration for flow failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}

	allServices, err := h.Store.ListServices(r.Context(), tr.From, tr.To)
	if err != nil {
		h.Logger.Error("list services for flow failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}

	// Nodes come from the persisted membership (catalog), per-window
	// counts from CH. A node with no traffic in the window renders with
	// zero counts but still appears.
	memberNames, mErr := h.Catalog.IntegrationServices(r.Context(), id)
	if mErr != nil {
		h.Logger.Warn("read integration_services for flow failed", "err", mErr)
	}
	// Access + visibility: 404 if the caller can see none of the members,
	// and draw only the member services they're allowed to see (so a
	// restricted caller can't read the graph of an integration outside their
	// policy, nor see member nodes/errors they have no access to).
	visibleMembers, anyVisible := h.visibleIntegrationMembers(r, id, memberNames)
	if !anyVisible {
		httpserver.WriteError(w, http.StatusNotFound, "integration not found")
		return
	}
	memberNames = visibleMembers
	byName := make(map[string]store.ServiceRow, len(allServices))
	for _, s := range allServices {
		byName[s.ServiceName] = s
	}
	// Node colour reflects health (configured health checks), not raw errors.
	firingServices, fErr := h.Alerts.FiringHealthServices(r.Context(), middleware.OrgID(r))
	if fErr != nil {
		h.Logger.Warn("firing health services for flow failed", "err", fErr)
		firingServices = map[string]bool{}
	}
	// Attribute-defined integration: per-node counts reflect only the
	// integration's matching slice of each member's traffic (empty map for
	// service-only integrations, where the catalog's per-service counts
	// stand).
	flowAttrs := h.integrationGroups(r.Context(), id)
	filteredCounts, fcErr := h.Store.MemberTraceCounts(r.Context(), store.IntegrationSlice{Key: id.String(), Services: memberNames, Groups: flowAttrs}, tr.From, tr.To)
	if fcErr != nil {
		h.Logger.Warn("filtered flow node counts failed", "err", fcErr)
		filteredCounts = nil
	}
	nodes := make([]FlowNode, 0, len(memberNames))
	serviceNames := make([]string, 0, len(memberNames))
	for _, name := range memberNames {
		row := byName[name]
		traceCount, errorCount := row.TraceCount, row.ErrorTraceCount
		if len(flowAttrs) > 0 {
			c := filteredCounts[name] // zero-valued if this member has no matching traffic
			traceCount, errorCount = c[0], c[1]
		}
		nodes = append(nodes, FlowNode{
			ServiceName:     name,
			TraceCount:      traceCount,
			ErrorTraceCount: errorCount,
			Status:          computeServiceStatus(0, firingServices[name]),
		})
		serviceNames = append(serviceNames, name)
	}

	// Edges over the user's window. When it holds no hops a structural
	// shape can be drawn from a wide historical window instead - offered
	// rather than taken, see below.
	edgesFrom, edgesTo := tr.From, tr.To
	historical := false

	flowSlice := store.IntegrationSlice{Key: id.String(), Services: serviceNames, Groups: flowAttrs}
	edgeRows, err := h.Store.IntegrationEdges(r.Context(), flowSlice, edgesFrom, edgesTo)
	if err != nil {
		h.Logger.Error("service edges failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	// Hand-off hops belong in an integration's own flow graph too
	// (issue #25): a member reached only by a link would otherwise sit
	// in the picture with nothing joining it to the rest.
	if linkRows, e := h.Store.ServiceLinkEdges(r.Context(), serviceNames, edgesFrom, edgesTo); e != nil {
		h.Logger.Warn("service link edges failed", "err", e)
	} else {
		edgeRows = append(edgeRows, linkRows...)
	}
	// The calls and hand-offs this integration's rules have selected in
	// every hour its rollups hold, so a quiet window still draws how the
	// members connect.
	// Read from the hourly rows, not spans: cheap enough to take on every
	// visit, where the ninety-day self-join below is not.
	known, _, kErr := h.Store.KnownEdges(r.Context(), flowSlice)
	if kErr != nil {
		h.Logger.Warn("known flow edges failed", "err", kErr)
		known = nil
	}
	// Whether a historical shape COULD be shown, without paying to find
	// out. Reported to the client so the panel can offer it. Remembered
	// edges are that shape already; the offer stays for an integration the
	// rollups do not cover yet.
	historicalAvailable := len(edgeRows) == 0 && len(known) == 0 && len(serviceNames) > 1

	// The historical fallback is opt-in, and used to be automatic.
	//
	// It is a self-join across ninety days of the traces table, and the
	// condition that triggered it - no hops in the selected window - is
	// ordinary: an hour on an integration that runs every four hours, a
	// night, a weekend. Measured on an integration whose window held 288
	// traces: 3.16 million rows read, twice, plus 2.11 million more for
	// the link edges. Seven seconds on a customer cell, to draw a graph
	// nobody had asked for, on every visit.
	//
	// The structural shape is worth having. It is not worth having
	// without being asked.
	if historicalAvailable && r.URL.Query().Get("historical") == "1" {
		histFrom := time.Now().UTC().Add(-90 * 24 * time.Hour)
		histTo := time.Now().UTC()
		if histEdges, errH := h.Store.IntegrationEdges(r.Context(), flowSlice, histFrom, histTo); errH == nil && len(histEdges) > 0 {
			edgeRows = histEdges
			edgesFrom, edgesTo = histFrom, histTo
			historical = true
		}
		if histLinks, errH := h.Store.ServiceLinkEdges(r.Context(), serviceNames, histFrom, histTo); errH == nil && len(histLinks) > 0 {
			edgeRows = append(edgeRows, histLinks...)
			edgesFrom, edgesTo = histFrom, histTo
			historical = true
		}
	}
	_ = edgesFrom
	_ = edgesTo
	edges := make([]FlowEdge, 0, len(edgeRows))
	for _, e := range edgeRows {
		// In historical fallback, zero counts on edges too — the hop
		// exists structurally but had no calls / errors in the picked
		// window. The structural edge is still informative.
		callCount := e.TraceCount
		errorCount := e.ErrorCount
		if historical {
			callCount = 0
			errorCount = 0
		}
		edges = append(edges, FlowEdge{
			Source:     e.Source,
			Target:     e.Target,
			CallCount:  callCount,
			ErrorCount: errorCount,
			Kind:       e.Kind,
		})
	}
	// Calls and hand-offs remembered from earlier hours that the window
	// does not hold are drawn as such, with when they were last made, and
	// no counts.
	if !historical {
		inWindow := make(map[[3]string]bool, len(edges))
		for _, e := range edges {
			inWindow[[3]string{e.Source, e.Target, e.Kind}] = true
		}
		visible := make(map[string]bool, len(serviceNames))
		for _, n := range serviceNames {
			visible[n] = true
		}
		now := time.Now().UTC()
		for _, k := range known {
			if inWindow[[3]string{k.Source, k.Target, k.Kind}] || !visible[k.Source] || !visible[k.Target] {
				continue
			}
			// The rollups know the hour, not the minute. Its end, capped at
			// now, can only make the hop look more recent than it was by
			// under an hour; its start said "1 h ago" of traffic ten
			// minutes old.
			seen := k.LastSeen.Add(time.Hour)
			if seen.After(now) {
				seen = now
			}
			edges = append(edges, FlowEdge{Source: k.Source, Target: k.Target, Kind: k.Kind, Remembered: true, LastSeenAt: &seen})
		}
	}

	// Data-shape overlay: the schemas of the member services (with the
	// direction) and the maps that transform between them. This is
	// structural knowledge, not per-trace data: "schema 1 in → map x →
	// schema 2 out". Failures here are non-fatal: the graph still renders
	// without the overlay.
	serviceSchemas := h.memberSchemas(r, full, memberNames)
	relevantSchemaIDs := map[string]struct{}{}
	for _, list := range serviceSchemas {
		for _, l := range list {
			relevantSchemaIDs[l.SchemaID] = struct{}{}
		}
	}
	var flowMaps []FlowMap
	if len(relevantSchemaIDs) > 0 {
		if mapRows, mErr := h.Maps.List(r.Context(), middleware.OrgID(r)); mErr != nil {
			h.Logger.Warn("list maps for flow failed", "err", mErr)
		} else {
			for _, m := range mapRows {
				fromID, toID := "", ""
				if m.FromSchemaID != nil {
					fromID = m.FromSchemaID.String()
				}
				if m.ToSchemaID != nil {
					toID = m.ToSchemaID.String()
				}
				_, fromRel := relevantSchemaIDs[fromID]
				_, toRel := relevantSchemaIDs[toID]
				if !fromRel && !toRel {
					continue
				}
				fm := FlowMap{ID: m.ID.String(), Name: m.Name, Format: m.Format}
				if m.FromSchema != nil {
					fm.FromSchema = m.FromSchema.Name
				}
				if m.ToSchema != nil {
					fm.ToSchema = m.ToSchema.Name
				}
				flowMaps = append(flowMaps, fm)
			}
		}
	}
	if len(serviceSchemas) == 0 {
		serviceSchemas = nil // omit the key entirely when empty
	}

	// ?trace=<id> projects ONE message onto this graph (issue #15).
	//
	// The projection does not depend on the window: members come from the
	// catalog and edges fall back to a historical shape, so a trace older
	// than the picked range still lays over the right graph. Rather than
	// silently widening the range — which would change every aggregate
	// number on screen — a trace outside it is reported as such, and the
	// UI says so.
	var projection *TraceProjection
	traceOutsideWindow := false
	if traceID := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("trace"))); traceID != "" {
		const spanCap = 5000
		spanRows, sErr := h.Store.SpansForTrace(r.Context(), traceID, spanCap)
		if sErr != nil {
			h.Logger.Error("spans for trace projection failed", "err", sErr, "trace_id", traceID)
			httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
			return
		}
		// Same visibility rule as the trace detail endpoint: a trace id
		// is guessable and must not become a way to read spans from
		// services the caller has no policy for. Dropping them here also
		// keeps the projection honest — an invisible service reads as
		// "not reached" rather than leaking that it was involved.
		if allowed, hasFilter := h.signalServiceFilter(r, identity.SignalTraces); hasFilter {
			allowedSet := make(map[string]struct{}, len(allowed))
			for _, n := range allowed {
				allowedSet[n] = struct{}{}
			}
			kept := spanRows[:0]
			for _, row := range spanRows {
				if _, ok := allowedSet[row.ServiceName]; ok {
					kept = append(kept, row)
				}
			}
			spanRows = kept
		}
		p := ProjectTraceOntoFlow(traceID, memberNames, edges, spanRows)
		if p.Ended != nil && (p.Ended.Before(tr.From) || p.Started.After(tr.To)) {
			traceOutsideWindow = true
		}
		projection = &p
		// Opening a message on the flow graph is consumption of that
		// trace, on every member it crossed (see handlers_demand.go).
		h.recordDemandServices(r, demand.SignalTrace, spanServices(spanRows))
	}

	httpserver.WriteJSON(w, http.StatusOK, FlowResponse{
		Window:              tr.Window(),
		Nodes:               nodes,
		Edges:               edges,
		Historical:          historical,
		HistoricalAvailable: historicalAvailable,
		ServiceSchemas:      serviceSchemas,
		Maps:                flowMaps,
		Trace:               projection,
		TraceOutsideWindow:  traceOutsideWindow,
	})
}

// anyMatcherMatches reports whether any of the matchers matches the
// service name. Convenience over a double-loop.
func anyMatcherMatches(matchers []integrations.Matcher, serviceName string) bool {
	for _, m := range matchers {
		// Only service matchers decide membership; attribute matchers
		// (producer, consumer, …) refine telemetry at query time.
		if m.IsServiceMatcher() && m.Match(serviceName) {
			return true
		}
	}
	return false
}

// StartSpansOf returns the distinct start-span names across an
// integration's enabled trace-completion rules. These gate what counts
// as one of the integration's messages, on the pages and for a low-traffic
// check alike. Empty when no enabled rule has
// a start span (legacy / ungated → fall back to counting every trace).
func StartSpansOf(rules []tracecompletion.Rule) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(rules))
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		s := strings.TrimSpace(r.Spec.StartSpanName)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}

// createIntegration: POST /api/v1/integrations
func (h *Handlers) createIntegration(w http.ResponseWriter, r *http.Request) {
	var req createIntegrationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	req.Slug = strings.TrimSpace(req.Slug)
	req.Name = strings.TrimSpace(req.Name)
	if req.Slug == "" || req.Name == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "slug and name are required")
		return
	}

	in := integrations.IntegrationWithMatchers{
		Integration: integrations.Integration{
			OrganizationID: middleware.OrgID(r),
			Slug:           req.Slug,
			Name:           req.Name,
			Description:    req.Description,
			RuleMatch:      req.RuleMatch,
		},
		Matchers: make([]integrations.Matcher, 0, len(req.Matchers)),
	}
	for _, m := range req.Matchers {
		attr := m.Attribute
		if attr == "" {
			attr = "service.name"
		}
		in.Matchers = append(in.Matchers, integrations.Matcher{
			Attribute:          attr,
			Operator:           m.Operator,
			Value:              m.Value,
			MatchGroup:         m.MatchGroup,
			IncludeDescendants: m.IncludeDescendants,
			Member:             m.Member,
		})
	}

	if !req.RuleMatch.Valid() {
		httpserver.WriteError(w, http.StatusBadRequest, `rule_match must be "any" or "all"`)
		return
	}
	if ok, why := h.matcherContainmentOK(r, in.Matchers); !ok {
		httpserver.WriteError(w, http.StatusForbidden, why)
		return
	}
	created, err := h.Integrations.Create(r.Context(), in)
	if err != nil {
		if h.refusedByEntityLimit(w, err) {
			return
		}
		if integrations.IsValidationError(err) {
			httpserver.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		if isUniqueViolation(err) {
			httpserver.WriteError(w, http.StatusConflict, "an integration with that slug already exists")
			return
		}
		h.Logger.Error("create integration failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "create failed")
		return
	}
	h.Resolver.Invalidate()
	h.reconcileCatalog(r.Context())
	h.recordAudit(r, "integration.created", "integration", created.Integration.ID.String(), map[string]any{"name": created.Integration.Name})
	// Match the GET shape so the frontend can use one type for both
	// endpoints. Services and window are omitted on create — the
	// frontend redirects to GET /integrations/{id} which fills them in.
	httpserver.WriteJSON(w, http.StatusCreated, map[string]any{
		"integration": created.Integration,
		"matchers":    created.Matchers,
	})
}

// getIntegration: GET /api/v1/integrations/{id}
//
// Returns the integration, its matchers, and the services currently
// matching it (with health stats over the configured window).
func (h *Handlers) getIntegration(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid integration id")
		return
	}
	tr := ParseRange(r, time.Hour)

	full, err := h.Integrations.Get(r.Context(), middleware.OrgID(r), id)
	if err != nil {
		if errors.Is(err, integrations.ErrNotFound) {
			httpserver.WriteError(w, http.StatusNotFound, "integration not found")
			return
		}
		h.Logger.Error("get integration failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}

	firingScopes, err := h.Alerts.FiringHealthServiceScopes(r.Context(), middleware.OrgID(r))
	if err != nil {
		h.Logger.Warn("firing health services failed", "err", err)
		firingScopes = map[string]alerting.ServiceFiring{}
	}
	firingServices := alerting.AnyFiring(firingScopes)
	firingIntegrations, err := h.Alerts.FiringHealthIntegrations(r.Context(), middleware.OrgID(r))
	if err != nil {
		h.Logger.Warn("firing health integrations failed", "err", err)
		firingIntegrations = map[uuid.UUID]bool{}
	}
	// Persisted membership: the (integration → services) relationship
	// is materialised in Postgres by the catalog reconciler. We use it
	// instead of running matchers per request so the list is stable
	// across empty windows and queryable from SQL.
	memberNames, err := h.Catalog.IntegrationServices(r.Context(), id)
	if err != nil {
		h.Logger.Warn("read integration_services failed", "err", err, "integration", id)
		memberNames = nil
	}
	// Access + per-service visibility: a caller who can see none of this
	// integration's services has no business viewing it — 404 so a direct
	// URL can't enumerate or leak it. Otherwise restrict every downstream
	// count/summary to the members they're allowed to see.
	visibleMembers, anyVisible := h.visibleIntegrationMembers(r, id, memberNames)
	if !anyVisible {
		httpserver.WriteError(w, http.StatusNotFound, "integration not found")
		return
	}
	memberNames = visibleMembers
	// The integration's attribute predicate. Empty for a service-only
	// integration, in which case the catalog's service-wide counts are
	// already the right answer.
	detailAttrs := h.integrationGroups(r.Context(), id)
	// Attribute-defined integrations narrow these aggregate counts to the
	// matching slice of their member services' traffic.
	integAttrs := detailAttrs
	errAcks := h.errorAcks(r.Context(), middleware.OrgID(r))

	// Trace-completion rules gate the message scope and drive the
	// delayed-trace failure count. With a start-span gate, a "message"
	// is a distinct trace that begins with one of the start spans;
	// without any gate we fall back to counting every distinct trace
	// across the matched services (the historical behaviour).
	traceRules, trErr := h.TraceCompletion.ListForIntegration(r.Context(), middleware.OrgID(r), id)
	if trErr != nil {
		h.Logger.Warn("list completion rules for integration failed", "err", trErr)
	}
	delayedIDs, derr := h.TraceCompletion.OpenDelayedTraceIDs(r.Context(), middleware.OrgID(r), id)
	if derr != nil {
		h.Logger.Warn("open delayed trace ids failed", "err", derr)
	}

	_, hasEnv := envctx.Set(r.Context())
	health := integrationHealth{
		Slice:             integrations.SelectsSlice(full.Matchers, full.Integration.RuleMatch),
		MemberFiring:      memberFiring(memberNames, firingScopes),
		IntegrationFiring: firingIntegrations[id],
	}
	slice := integrationSlice(id, memberNames, full.Matchers, full.Integration.RuleMatch)
	slice.Groups = withRequestEnvironment(r.Context(), slice.Groups)

	// The ClickHouse reads below do not depend on each other, and each
	// costs a few hundred milliseconds on a busy cell: read one after the
	// other they made this page wait seconds for their sum.
	var (
		wg                              sync.WaitGroup
		allServices                     []store.ServiceRow
		servicesErr                     error
		openErrors                      map[string]bool
		messageCount, errorMessageCount uint64
		delayedMessageCount             uint64
		sliceSt                         map[string]store.SliceStat
	)
	read := func(f func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f()
		}()
	}
	// Find which services currently match the integration's matchers.
	read(func() { allServices, servicesErr = h.Store.ListServices(r.Context(), tr.From, tr.To) })
	// Open errors counted over THIS integration's slice (issue #32).
	// The service-wide map marked every integration on a shared runtime
	// with any one flow's error, which both overstated the count and
	// told a reader about a failure in a flow they cannot open.
	read(func() { openErrors = h.openErrorsInScope(r.Context(), middleware.OrgID(r), slice) })
	// A gated integration counts the traces that begin with a start span;
	// any other counts its slice's traces, which the slice read below
	// already has (as on the list), so the page does not read the slice's
	// spans twice.
	startSpans := StartSpansOf(traceRules)
	gated := len(startSpans) > 0
	if gated {
		read(func() {
			var cErr error
			messageCount, errorMessageCount, cErr = h.Store.DistinctTraceCountsGatedShared(r.Context(), store.IntegrationSlice{Key: id.String(), Services: memberNames, Groups: integAttrs}, startSpans, tr.From, tr.To)
			if cErr != nil {
				h.Logger.Warn("distinct trace counts failed", "err", cErr)
			}
		})
	}
	// Delayed traces, window-consistent: of the messages in THIS window,
	// how many are currently delayed (an open, unhandled firing). We
	// intersect the sticky open-delayed trace ids with the window's
	// traffic so "delayed" can never exceed "messages" (which would make
	// the success rate underflow to 0%). Handled firings are excluded.
	if len(delayedIDs) > 0 {
		read(func() {
			n, cerr := h.Store.CountDistinctTracesIn(r.Context(), memberNames, delayedIDs, tr.From, tr.To, integAttrs)
			if cerr != nil {
				h.Logger.Warn("delayed-in-window count failed", "err", cerr)
			} else {
				delayedMessageCount = n
			}
		})
	}
	// Read for one environment (#40), activity comes from that
	// environment's slice for any integration; open error traces still
	// colour only a slice, as they do across all environments.
	read(func() {
		// Shared with the list and the dashboard, and read from the
		// rollups where they cover the window: the page only shows these
		// numbers, and its live read of the slice was the integration
		// page's largest cost at volume.
		sliceSt = h.sliceStatsShared(r.Context(), []store.IntegrationSlice{slice}, tr.From, tr.To, errAcks, false)
	})
	wg.Wait()
	if !gated {
		if sliceSt != nil {
			st := sliceSt[id.String()]
			messageCount, errorMessageCount = st.Traces, st.ErrorTraces
		} else {
			var cErr error
			messageCount, errorMessageCount, cErr = h.Store.DistinctTraceCounts(r.Context(), memberNames, tr.From, tr.To, integAttrs)
			if cErr != nil {
				h.Logger.Warn("distinct trace counts failed", "err", cErr)
			}
		}
	}
	if servicesErr != nil {
		h.Logger.Error("list services for integration failed", "err", servicesErr)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	matched := h.servicesFromMembers(r.Context(), id.String(), memberNames, allServices, firingServices, errAcks, tr, detailAttrs)

	// The integration's state, by the fold the list and the export use.
	// The member rows above keep their own statuses: a row is a statement
	// about the service, and a check firing on it is true of it even when
	// it does not speak for this integration.
	health.Delayed = delayedMessageCount
	if hasEnv {
		if fe, feErr := h.Alerts.FiringHealthIntegrationEnvironments(r.Context(), middleware.OrgID(r)); feErr != nil {
			h.Logger.Warn("firing health integration environments failed", "err", feErr)
		} else {
			health.IntegrationFiring = firingInRequest(r.Context(), fe, id)
		}
	}
	for _, s := range matched {
		health.Active = health.Active || s.TraceCount > 0
	}
	if sliceSt != nil && (health.Slice || hasEnv) {
		st := sliceSt[id.String()]
		health.Active = st.Traces > 0
		if health.Slice {
			health.OpenSliceErrors = st.OpenErrorTraces
		}
	}
	if !health.Active {
		health.Active = h.activeWithoutTraces(r.Context(), slice, health.Slice || hasEnv, tr.From, tr.To)
	}
	status := integrationRollupStatus(health)

	integTags, err := h.Tags.ListForIntegration(r.Context(), middleware.OrgID(r), id)
	if err != nil {
		h.Logger.Warn("list integration tags failed", "err", err)
		integTags = []tags.Tag{}
	}

	// User-defined metadata: applicable field defs + the integration's
	// saved values. Both are returned so the detail page can render
	// without a second round-trip.
	allMetadataFields, mfErr := h.Metadata.ListFields(r.Context(), middleware.OrgID(r))
	if mfErr != nil {
		h.Logger.Warn("list metadata fields failed", "err", mfErr)
	}
	integrationMetadataFields := scopedFields(allMetadataFields, true)
	integrationMetadataValues, mvErr := h.integrationMetadataValues(r.Context(), id)
	if mvErr != nil {
		h.Logger.Warn("integration metadata values failed", "err", mvErr)
		integrationMetadataValues = map[string]string{}
	}

	// Scoped problem counts so the Errors-tab badge reflects every failure
	// mode the tab surfaces — not just failed traces. Failing health checks
	// (firing alert instances) and unacknowledged errors are matched to this
	// integration's members (or the integration itself), mirroring the Errors
	// feed's scoping. Members are already visibility-filtered above.
	failingCheckCount, openErrorCount := 0, 0
	memberSet := make(map[string]bool, len(memberNames))
	for _, m := range memberNames {
		memberSet[m] = true
		if openErrors[m] {
			openErrorCount++
		}
	}
	if firing, ferr := h.Alerts.FiringInstances(r.Context(), middleware.OrgID(r)); ferr != nil {
		h.Logger.Warn("integration detail: firing instances failed", "err", ferr)
	} else {
		for _, fi := range firing {
			// Read for one environment (#40), another environment's
			// alert is not this page's problem.
			if !fi.InEnvironmentOf(r.Context()) {
				continue
			}
			if fi.IntegrationID != nil && *fi.IntegrationID == id {
				failingCheckCount++
			} else if fi.ServiceName != "" && memberSet[fi.ServiceName] {
				failingCheckCount++
			}
		}
	}

	// Metric and log sources (#43): evidence, listed apart from members.
	sources, srcErr := h.Integrations.SourcesForIntegration(r.Context(), id)
	if srcErr != nil {
		h.Logger.Warn("integration detail: sources failed", "err", srcErr)
	}

	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"integration":           full.Integration,
		"can_manage":            h.canManageIntegration(r, id),
		"matchers":              full.Matchers,
		"sources":               h.sourceViews(r.Context(), sources),
		"service_schemas":       h.memberSchemas(r, full, memberNames),
		"services":              matched,
		"status":                status,
		"tags":                  integTags,
		"links":                 h.integrationLinks(r.Context(), middleware.OrgID(r), id),
		"window":                tr.Window(),
		"message_count":         messageCount,
		"error_message_count":   errorMessageCount,
		"delayed_message_count": delayedMessageCount,
		"failing_check_count":   failingCheckCount,
		"open_error_count":      openErrorCount,
		"metadata_fields":       integrationMetadataFields,
		"metadata_values":       integrationMetadataValues,
	})
}

// updateIntegration: PUT /api/v1/integrations/{id}
func (h *Handlers) updateIntegration(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid integration id")
		return
	}
	var req updateIntegrationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "name is required")
		return
	}
	if req.RuleMatch != nil && !req.RuleMatch.Valid() {
		httpserver.WriteError(w, http.StatusBadRequest, `rule_match must be "any" or "all"`)
		return
	}
	updated, err := h.Integrations.Update(r.Context(), middleware.OrgID(r), id, req.Name, req.Description, req.RuleMatch)
	if err != nil {
		if errors.Is(err, integrations.ErrNotFound) {
			httpserver.WriteError(w, http.StatusNotFound, "integration not found")
			return
		}
		h.Logger.Error("update integration failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "update failed")
		return
	}
	h.Resolver.Invalidate()
	h.reconcileCatalog(r.Context())
	h.recordAudit(r, "integration.updated", "integration", id.String(), map[string]any{"name": updated.Name})
	httpserver.WriteJSON(w, http.StatusOK, updated)
}

// deleteIntegration: DELETE /api/v1/integrations/{id}
func (h *Handlers) deleteIntegration(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid integration id")
		return
	}
	// The health checks bound to it go in the same transaction: left
	// behind unbound they would evaluate over every service in the org.
	checks, err := h.Integrations.Delete(r.Context(), middleware.OrgID(r), id)
	if err != nil {
		if errors.Is(err, integrations.ErrNotFound) {
			httpserver.WriteError(w, http.StatusNotFound, "integration not found")
			return
		}
		h.Logger.Error("delete integration failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "delete failed")
		return
	}
	h.Resolver.Invalidate()
	h.reconcileCatalog(r.Context())
	// Shares point at this integration without an FK — clear them.
	if err := h.Identity.DeleteSharesForResource(r.Context(), middleware.OrgID(r), identity.ShareIntegration, id); err != nil {
		h.Logger.Warn("delete integration: clear shares failed", "err", err)
	}
	for _, c := range checks {
		h.recordAudit(r, "alert_rule.deleted", "alert_rule", c.ID.String(), map[string]any{
			"name": c.Name, "deleted_with": "integration", "integration_id": id.String(),
		})
	}
	h.recordAudit(r, "integration.deleted", "integration", id.String(), map[string]any{"health_checks_deleted": len(checks)})
	w.WriteHeader(http.StatusNoContent)
}

// integrationDeleteImpact: GET /api/v1/integrations/{id}/delete-impact
//
// What deleting the integration would take with it, so the confirmation
// can say so before the click rather than after. Counted server side and
// unfiltered: a caller who may delete the integration deletes every check
// bound to it, including team checks they cannot see, and the number has
// to match what the delete does.
func (h *Handlers) integrationDeleteImpact(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid integration id")
		return
	}
	n, err := h.Integrations.CountBoundChecks(r.Context(), middleware.OrgID(r), id)
	if err != nil {
		h.Logger.Error("integration delete impact failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"health_checks": n})
}

// addMatcher: POST /api/v1/integrations/{id}/matchers
func (h *Handlers) addMatcher(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid integration id")
		return
	}
	var in matcherInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	attr := in.Attribute
	if attr == "" {
		attr = "service.name"
	}
	prospective := integrations.Matcher{
		Attribute:          attr,
		Operator:           in.Operator,
		Value:              in.Value,
		MatchGroup:         in.MatchGroup,
		IncludeDescendants: in.IncludeDescendants,
		Member:             in.Member,
	}
	if ok, why := h.matcherContainmentOK(r, []integrations.Matcher{prospective}); !ok {
		httpserver.WriteError(w, http.StatusForbidden, why)
		return
	}
	created, err := h.Integrations.AddMatcher(r.Context(), middleware.OrgID(r), id, integrations.Matcher{
		Attribute:          attr,
		Operator:           in.Operator,
		Value:              in.Value,
		MatchGroup:         in.MatchGroup,
		IncludeDescendants: in.IncludeDescendants,
		Member:             in.Member,
	})
	if err != nil {
		if integrations.IsValidationError(err) {
			httpserver.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		if errors.Is(err, integrations.ErrNotFound) {
			httpserver.WriteError(w, http.StatusNotFound, "integration not found")
			return
		}
		h.Logger.Error("add matcher failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "create failed")
		return
	}
	h.Resolver.Invalidate()
	h.reconcileCatalog(r.Context())
	h.recordAudit(r, "integration_matcher.added", "integration", id.String(), map[string]any{"operator": string(in.Operator), "value": in.Value})
	httpserver.WriteJSON(w, http.StatusCreated, created)
}

// replaceMatchers: PUT /api/v1/integrations/{id}/matchers
//
// Swaps the whole matcher set, and optionally rule_match, in one
// transaction. This is how the editor saves: it used to add the new rows
// and then delete the old ones, one request each, so a failure part-way
// left the integration matching both sets or half of one. Now the set is
// validated whole before anything is written, and it lands whole or not
// at all.
//
// The guards are the ones adding a single matcher has - the write role,
// manage rights over the integration, and for a group-scoped editor the
// new set may reach only services they manage - and the integration must
// belong to the caller's org.
func (h *Handlers) replaceMatchers(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid integration id")
		return
	}
	var req struct {
		Matchers  []matcherInput          `json:"matchers"`
		RuleMatch *integrations.RuleMatch `json:"rule_match"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.RuleMatch != nil && !req.RuleMatch.Valid() {
		httpserver.WriteError(w, http.StatusBadRequest, `rule_match must be "any" or "all"`)
		return
	}
	ms := make([]integrations.Matcher, 0, len(req.Matchers))
	for _, in := range req.Matchers {
		attr := in.Attribute
		if attr == "" {
			attr = "service.name"
		}
		ms = append(ms, integrations.Matcher{
			Attribute:          attr,
			Operator:           in.Operator,
			Value:              in.Value,
			MatchGroup:         in.MatchGroup,
			IncludeDescendants: in.IncludeDescendants,
			Member:             in.Member,
		})
	}
	if ok, why := h.matcherContainmentOK(r, ms); !ok {
		httpserver.WriteError(w, http.StatusForbidden, why)
		return
	}
	stored, previous, err := h.Integrations.ReplaceMatchers(r.Context(), middleware.OrgID(r), id, ms, req.RuleMatch)
	if err != nil {
		if integrations.IsValidationError(err) {
			httpserver.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		if errors.Is(err, integrations.ErrNotFound) {
			httpserver.WriteError(w, http.StatusNotFound, "integration not found")
			return
		}
		h.Logger.Error("replace matchers failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "save failed")
		return
	}
	h.Resolver.Invalidate()
	h.reconcileCatalog(r.Context())
	// Plain values only: the audit hash is taken over a canonical encoding
	// of this map, and a struct in it does not canonicalise.
	meta := map[string]any{"count": len(stored), "previous_count": previous}
	if req.RuleMatch != nil {
		meta["rule_match"] = string(*req.RuleMatch)
	}
	h.recordAudit(r, "integration_matcher.replaced", "integration", id.String(), meta)
	mode := integrations.RuleMatchAny
	if req.RuleMatch != nil {
		mode = *req.RuleMatch
	} else if m, err := h.Integrations.RuleMatchForIntegration(r.Context(), id); err == nil {
		mode = m
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"matchers": stored, "rule_match": mode})
}

// removeMatcher: DELETE /api/v1/integrations/{id}/matchers/{matcherId}
func (h *Handlers) removeMatcher(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid integration id")
		return
	}
	matcherID, err := uuid.Parse(r.PathValue("matcherId"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid matcher id")
		return
	}
	if err := h.Integrations.RemoveMatcher(r.Context(), middleware.OrgID(r), id, matcherID); err != nil {
		if errors.Is(err, integrations.ErrNotFound) {
			httpserver.WriteError(w, http.StatusNotFound, "matcher not found")
			return
		}
		h.Logger.Error("remove matcher failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "delete failed")
		return
	}
	h.Resolver.Invalidate()
	h.reconcileCatalog(r.Context())
	h.recordAudit(r, "integration_matcher.removed", "integration", r.PathValue("id"), map[string]any{"matcher_id": matcherID.String()})
	w.WriteHeader(http.StatusNoContent)
}

// removeServiceFromIntegration: DELETE /api/v1/integrations/{id}/services/{name}
//
// Convenience inverse of "add service to integration": removes the exact
// service.name=equals matcher(s) for the service. Returns {removed: n};
// removed=0 means the service is matched by a broader rule, which we don't
// touch here (the user must edit the integration's matchers directly).
func (h *Handlers) removeServiceFromIntegration(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid integration id")
		return
	}
	name := r.PathValue("name")
	if name == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "missing service name")
		return
	}
	// Org-scope check: the integration must belong to the caller's org.
	if _, err := h.Integrations.Get(r.Context(), middleware.OrgID(r), id); err != nil {
		httpserver.WriteError(w, http.StatusNotFound, "integration not found")
		return
	}
	removed, err := h.Integrations.RemoveServiceMatchers(r.Context(), id, name)
	if err != nil {
		h.Logger.Error("remove service from integration failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "delete failed")
		return
	}
	if removed > 0 {
		h.Resolver.Invalidate()
		h.reconcileCatalog(r.Context())
		h.recordAudit(r, "integration_service.removed", "integration", id.String(), map[string]any{"service": name})
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"removed": removed})
}

// integrationSpanNames: GET /api/v1/integrations/{id}/span-names?range=7d[&service=]
//
// Distinct span names observed across the integration's matched services in
// the window, most-frequent first, and the integration's member services.
// Powers the start and stage span pickers in the trace-completion rule
// editor; an empty list (new/quiet integration) just means the UI falls
// back to free text. service narrows the names to what one member emits,
// for a stage span that names its service; a service that is not a member
// has none.
//
// The services are the persisted membership, like the service flow, not
// the members that happened to send in the window: a member that runs
// once a day or less was missing from the stage service picker.
func (h *Handlers) integrationSpanNames(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid integration id")
		return
	}
	if _, err := h.Integrations.Get(r.Context(), middleware.OrgID(r), id); err != nil {
		httpserver.WriteError(w, http.StatusNotFound, "integration not found")
		return
	}
	members, ok := h.gateIntegrationMembers(w, r, id)
	if !ok {
		return
	}
	// A week, so a member that runs once a day or less still offers its
	// span names. Cheap: the traces table is keyed on (ServiceName,
	// SpanName), and only those two columns are read.
	tr := ParseRange(r, 7*24*time.Hour)
	matched := slices.Clone(members)
	slices.Sort(matched)
	from := matched
	if svc := strings.TrimSpace(r.URL.Query().Get("service")); svc != "" {
		from = nil
		if slices.Contains(matched, svc) {
			from = []string{svc}
		}
	}
	names, err := h.Store.DistinctSpanNames(r.Context(), from, tr.From, tr.To, 200, h.integrationGroups(r.Context(), id))
	if err != nil {
		h.Logger.Error("span-names: distinct span names failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	if matched == nil {
		matched = []string{}
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"span_names": names, "services": matched})
}

// integrationAttributeKeys: GET /api/v1/integrations/{id}/attribute-keys?range=24h
//
// Distinct payload attribute keys (span + resource) observed on the
// integration's matched traffic in the window, most-used first. Powers the
// payload-field typeahead on the integration's Messages tab so the user
// picks from attributes that actually flow through *this* integration
// instead of typing blind. An empty list (new/quiet integration, or an
// attribute-only integration that matches no services yet) just means the
// picker falls back to free text.
//
// Read from the days the attribute-key job keeps (internal/attrkeys), not
// from the spans: a week of a busy integration was ten million rows and
// over ten seconds on every open of the tab, for a list that changes when
// somebody deploys. The spans are read only while the job has not caught
// up with this integration (just created, conditions just changed, or the
// job not running).
//
// The keys are those of the member services the caller may see: a caller
// granted the integration sees all of them, one granted some of its
// services those (visibleIntegrationMembers).
func (h *Handlers) integrationAttributeKeys(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid integration id")
		return
	}
	full, err := h.Integrations.Get(r.Context(), middleware.OrgID(r), id)
	if err != nil {
		httpserver.WriteError(w, http.StatusNotFound, "integration not found")
		return
	}
	members, ok := h.gateIntegrationMembers(w, r, id)
	if !ok {
		return
	}
	// Default to a wide window so even low-traffic integrations surface
	// their attribute vocabulary.
	tr := ParseRange(r, 24*time.Hour)
	out, stored := h.storedAttributeKeys(r, id, members, tr)
	if !stored {
		keys, err := h.Store.DistinctAttributeKeysScoped(r.Context(), members, tr.From, tr.To, 2000, h.integrationGroups(r.Context(), id))
		if err != nil {
			h.Logger.Error("attribute-keys: distinct attribute keys failed", "err", err)
			httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
			return
		}
		out = make([]AttributeKeyInfo, 0, len(keys))
		for _, k := range keys {
			out = append(out, AttributeKeyInfo{Key: k.Key, Source: k.Source, UseCount: k.UseCount})
		}
	}
	// Narrow and label by the integration's configured filter fields
	// (issue #31). This is the endpoint the integration's Messages tab
	// actually reads, so it is where the restriction has to bite; the
	// same narrowing on /messages/fields serves the global search.
	out = narrowToConfiguredFilters(out, integrations.AttributeFilters(full.MessageFilters))
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"attribute_keys": out})
}

// maxAttributeKeys is how many keys the pickers are offered, most used
// first, as the read from the spans has always returned.
const maxAttributeKeys = 200

// storedAttributeKeys answers integrationAttributeKeys from the days the
// attribute-key job keeps. ok=false when it cannot: no job, or its mark for
// this integration is missing or old, and then the caller reads the spans.
//
// An integration without conditions is all of its members' traffic and
// reads their rows; one with conditions reads the rows the job read from
// its own spans, because two integrations can share a service (one Node-RED
// runtime, a flow each) and the service's keys would be the other flows'
// too.
//
// A period longer than the job keeps (attrkeys.Horizon) is answered from
// what it keeps: a key nobody has sent for a month is not one to offer.
func (h *Handlers) storedAttributeKeys(r *http.Request, id uuid.UUID, members []string, tr TimeRange) ([]AttributeKeyInfo, bool) {
	if h.AttributeKeys == nil || h.Catalog == nil {
		return nil, false
	}
	ctx := r.Context()
	orgID := middleware.OrgID(r)
	matchers, err := h.Integrations.MatchersForIntegration(ctx, id)
	if err != nil {
		return nil, false
	}
	mode, err := h.Integrations.RuleMatchForIntegration(ctx, id)
	if err != nil {
		return nil, false
	}
	q := attrkeys.Query{Org: orgID, Services: members, From: tr.From, To: tr.To, InEnvironment: environmentFilter(r)}
	mark := attrkeys.ServicesMark()
	if integrations.SelectsSlice(matchers, mode) {
		// The job names the slice after its whole membership, whatever
		// part of it this caller may see.
		all, err := h.Catalog.IntegrationServices(ctx, id)
		if err != nil {
			return nil, false
		}
		mark = attrkeys.SliceMark(id, all, AttrGroupsFromMatchers(matchers, mode))
		q.Integration = id
	}
	at, err := h.AttributeKeys.Mark(ctx, orgID, mark)
	if err != nil {
		h.Logger.Warn("attribute-keys: read mark failed; reading the spans", "err", err)
		return nil, false
	}
	if at.IsZero() || time.Since(at) > attrkeys.StaleAfter {
		return nil, false
	}
	if oldest := time.Now().Add(-attrkeys.Horizon); q.From.Before(oldest) {
		q.From = oldest
	}
	keys, err := h.AttributeKeys.Keys(ctx, q)
	if err != nil {
		h.Logger.Warn("attribute-keys: read stored keys failed; reading the spans", "err", err)
		return nil, false
	}
	if len(keys) > maxAttributeKeys {
		keys = keys[:maxAttributeKeys]
	}
	out := make([]AttributeKeyInfo, 0, len(keys))
	for _, k := range keys {
		out = append(out, AttributeKeyInfo{Key: k.Key, Source: k.Source, UseCount: k.Spans})
	}
	return out, true
}

// narrowToConfiguredFilters restricts an attribute-key list to what the
// integration exposes as filter fields, and applies each one's label.
//
// An empty configuration returns the list untouched, which is what an
// integration nobody has configured means.
//
// A configured key with no traffic in the window is still offered. The
// editor put it there deliberately, and a monthly flow's attribute is
// absent from a 24-hour window most of the time — dropping it would make
// the field the editor chose vanish for reasons the reader cannot see.
func narrowToConfiguredFilters(keys []AttributeKeyInfo, filters []integrations.MessageFilter) []AttributeKeyInfo {
	if len(filters) == 0 {
		return keys
	}
	labels := make(map[string]string, len(filters))
	for _, f := range filters {
		labels[f.Key] = f.Label
	}
	out := make([]AttributeKeyInfo, 0, len(filters))
	seen := make(map[string]bool, len(filters))
	for _, k := range keys {
		if label, ok := labels[k.Key]; ok {
			k.Label = label
			out = append(out, k)
			seen[k.Key] = true
		}
	}
	for _, f := range filters {
		if !seen[f.Key] {
			out = append(out, AttributeKeyInfo{Key: f.Key, Source: "span", Label: f.Label})
		}
	}
	return out
}

// integrationAttributeValues: GET /api/v1/integrations/{id}/attribute-values?key=order.id&range=24h
//
// Top-N values (max 50) for one payload attribute key within the
// integration's matched traffic, ranked by span count. Backs the value
// typeahead on the integration's Messages tab. High-cardinality keys are
// bounded by the LIMIT; the UI keeps a free-text fallback for an exact value
// outside the top-N.
func (h *Handlers) integrationAttributeValues(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid integration id")
		return
	}
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	if !attrKeyRe.MatchString(key) {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid attribute key")
		return
	}
	if _, err := h.Integrations.Get(r.Context(), middleware.OrgID(r), id); err != nil {
		httpserver.WriteError(w, http.StatusNotFound, "integration not found")
		return
	}
	if _, ok := h.gateIntegrationMembers(w, r, id); !ok {
		return
	}
	tr := ParseRange(r, 24*time.Hour)
	windowRows, err := h.Store.ListServices(r.Context(), tr.From, tr.To)
	if err != nil {
		h.Logger.Warn("attribute-values: list services failed", "err", err)
	}
	candidates := make([]string, 0, len(windowRows))
	for _, wrow := range windowRows {
		candidates = append(candidates, wrow.ServiceName)
	}
	matched, err := h.Resolver.ServicesForIntegration(r.Context(), id, candidates)
	if err != nil {
		h.Logger.Warn("attribute-values: resolve services failed", "err", err)
	}
	rows, err := h.Store.TraceAttrValuesScoped(r.Context(), matched, key, tr.From, tr.To, 50, h.integrationGroups(r.Context(), id))
	if err != nil {
		h.Logger.Error("attribute-values: query failed", "err", err, "key", key)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	values := make([]LogAttrValue, 0, len(rows))
	for _, v := range rows {
		values = append(values, LogAttrValue{Value: v.Value, Events: v.Events})
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"key": key, "values": values})
}

// matchServices returns the subset of services whose names match any
// of the supplied matchers, decorated with classified service type
// and current health status (including custom-metric breaches via the
// supplied snapshot map).
// reconcileCatalog kicks the catalog reconciler so any matcher /
// integration edit shows up in integration_services immediately,
// without waiting for the next periodic tick. Failures are logged
// but never block the API response — the tick will catch up.
func (h *Handlers) reconcileCatalog(ctx context.Context) {
	if h.CatalogReconciler == nil {
		return
	}
	if err := h.CatalogReconciler.RunOnce(ctx); err != nil {
		h.Logger.Warn("on-demand catalog reconcile failed", "err", err)
	}
}

// servicesFromMembers projects the persisted (integration → services)
// list into ServiceSummary rows. Window stats (TraceCount, ErrorTraceCount,
// LastSeen, ServiceNamespace) are looked up from the in-window store rows
// keyed by service name; members with no row in the current window get
// zero counts. Status is recomputed against those zeroed counts —
// custom-metric breaches + firing health rules still drive unhealthy
// since those reflect current state, not the window.
//
// attrGroups is the integration's attribute predicate (empty for a
// service-only integration). When present, the per-member counts are
// the integration's SLICE of that service rather than the service's
// whole traffic.
//
// That distinction is the entire point of this parameter. The rows
// returned here feed the member list and the error breakdown, both of
// which sit on an integration page and are read as statements about the
// integration. Copying the catalog's service-wide counts made an
// integration with two clean traces report its service's five failures
// from other flows, and the breakdown then divided by them and said
// "100% of failures come from <service>" — on an integration that had
// none. The header, the flow nodes and the message list all applied the
// predicate; only this projection did not.
func (h *Handlers) servicesFromMembers(
	ctx context.Context,
	integrationKey string,
	members []string,
	all []store.ServiceRow,
	firingServices map[string]bool,
	errAcks map[string]erroracks.Ack,
	tr TimeRange,
	attrGroups [][]store.LogAttrFilter,
) []ServiceSummary {
	byName := make(map[string]store.ServiceRow, len(all))
	for _, s := range all {
		byName[s.ServiceName] = s
	}
	// Same call the flow-graph nodes make, so the member rows and the
	// graph cannot drift apart.
	var scoped map[string][2]uint64
	if len(attrGroups) > 0 {
		var err error
		scoped, err = h.Store.MemberTraceCounts(ctx, store.IntegrationSlice{Key: integrationKey, Services: members, Groups: attrGroups}, tr.From, tr.To)
		if err != nil {
			h.Logger.Warn("scoped member counts failed; falling back to service-wide", "err", err)
			scoped = nil
		}
	}
	out := make([]ServiceSummary, 0, len(members))
	for _, name := range members {
		row, ok := byName[name]
		if !ok {
			row = store.ServiceRow{ServiceName: name}
		}
		traceCount, rawErr := row.TraceCount, row.ErrorTraceCount
		if scoped != nil {
			// Absent = this member had no traffic matching the predicate
			// in the window, which is a real zero rather than missing data.
			c := scoped[name]
			traceCount, rawErr = c[0], c[1]
		}
		effErr := h.effectiveErrorCountScoped(ctx, name, members, rawErr, tr.From, tr.To, errAcks, attrGroups)
		out = append(out, ServiceSummary{
			ServiceName:      row.ServiceName,
			ServiceNamespace: row.ServiceNamespace,
			LastSeen:         row.LastSeen,
			TraceCount:       traceCount,
			ErrorTraceCount:  effErr,
			ServiceFacets:    h.classifyServiceFacets(ctx, name, tr),
			Tags:             []tags.Tag{},
			Status:           computeServiceStatus(effErr, firingServices[name]),
		})
	}
	return out
}

// matchServices is the older matcher-driven projection. It's still used
// by code paths that haven't (yet) been switched to the persisted
// membership; new callers should prefer servicesFromMembers.
func (h *Handlers) matchServices(
	ctx context.Context,
	matchers []integrations.Matcher,
	all []store.ServiceRow,
	firingServices map[string]bool,
	tr TimeRange,
) []ServiceSummary {
	out := make([]ServiceSummary, 0)
	for _, s := range all {
		for _, m := range matchers {
			if m.Match(s.ServiceName) {
				out = append(out, ServiceSummary{
					ServiceName:      s.ServiceName,
					ServiceNamespace: s.ServiceNamespace,
					LastSeen:         s.LastSeen,
					TraceCount:       s.TraceCount,
					ErrorTraceCount:  s.ErrorTraceCount,
					ServiceFacets:    h.classifyServiceFacets(ctx, s.ServiceName, tr),
					Tags:             []tags.Tag{},
					Status:           computeServiceStatus(s.ErrorTraceCount, firingServices[s.ServiceName]),
				})
				break
			}
		}
	}
	return out
}

// cloneIntegrationRequest is the body of POST /integrations/{id}/clone.
// Only the new identity is accepted: WHAT gets copied is decided by the
// caller's authority, never by the request (see integrations.PlanClone).
type cloneIntegrationRequest struct {
	Name string `json:"name"`
	Slug string `json:"slug"`
}

// cloneIntegration duplicates an integration under a new name.
//
// The route is already gated on writeAnywhere (creating an integration)
// and requireManageIntegration (the SOURCE must be fully within the
// caller's managed scope — canSeeIntegration is not enough, since that
// passes on a single visible member of an otherwise out-of-scope set).
//
// Two more checks happen here:
//
//   - matcher containment, exactly as on create. The clone carries the
//     source's matchers, and a scoped editor must not end up owning an
//     integration whose matchers reach services they cannot manage.
//     requireManageIntegration vets the source's CURRENT members; this
//     vets what the matchers would claim, which is not the same set.
//   - admin, before group access policies are reproduced.
func (h *Handlers) cloneIntegration(w http.ResponseWriter, r *http.Request) {
	srcID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid integration id")
		return
	}
	var req cloneIntegrationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	req.Slug = strings.TrimSpace(req.Slug)
	if req.Name == "" || req.Slug == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "name and slug are required")
		return
	}

	orgID := middleware.OrgID(r)
	src, err := h.Integrations.Get(r.Context(), orgID, srcID)
	if err != nil {
		if errors.Is(err, integrations.ErrNotFound) {
			httpserver.WriteError(w, http.StatusNotFound, "integration not found")
			return
		}
		h.Logger.Error("clone: load source failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	if ok, why := h.matcherContainmentOK(r, src.Matchers); !ok {
		httpserver.WriteError(w, http.StatusForbidden, why)
		return
	}

	scope := integrations.PlanClone(middleware.Principal(r).ReadRole().CanAdmin())
	out, err := h.Integrations.Clone(r.Context(), orgID, srcID, integrations.CloneOptions{
		Name: req.Name, Slug: req.Slug, Scope: scope,
	})
	if err != nil {
		if h.refusedByEntityLimit(w, err) {
			return
		}
		if integrations.IsValidationError(err) {
			httpserver.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		if errors.Is(err, integrations.ErrSourceNotFound) {
			httpserver.WriteError(w, http.StatusNotFound, "integration not found")
			return
		}
		h.Logger.Error("clone integration failed", "err", err, "source", srcID)
		httpserver.WriteError(w, http.StatusInternalServerError, "clone failed")
		return
	}

	// Records what the clone CARRIED, not just that it happened: whether
	// an access grant was reproduced is the part an auditor needs.
	h.recordAudit(r, "integration.cloned", "integration", out.ID.String(), map[string]any{
		"source_id": srcID.String(), "name": out.Name, "slug": out.Slug,
		"copied_group_access": scope.GroupAccess, "copied_health_checks": scope.HealthChecks,
	})
	httpserver.WriteJSON(w, http.StatusCreated, map[string]any{
		"integration": out,
		// Told plainly rather than left for the user to discover: an
		// editor's clone is not access-scoped the way the source was.
		"copied_group_access": scope.GroupAccess,
	})
}

// ErrorBreakdownBucket is one row of an integration's error attribution.
type ErrorBreakdownBucket struct {
	Value  string `json:"value"`
	Errors uint64 `json:"errors"`
}

// ErrorBreakdownResponse attributes an integration's failures to
// something more specific than the service they ran on (issue #12).
type ErrorBreakdownResponse struct {
	Window WindowSummary `json:"window"`
	// Dimension is "service", "attribute" or "span". It is not fixed:
	// see ChooseErrorDimension for why, and Reason for what to tell the
	// reader on this particular integration.
	Dimension string `json:"dimension"`
	// AttributeKey is set only when Dimension is "attribute".
	AttributeKey string                 `json:"attribute_key,omitempty"`
	Reason       string                 `json:"reason"`
	Buckets      []ErrorBreakdownBucket `json:"buckets"`
	// ErrorTraces is the number of DISTINCT failing traces. The buckets
	// can sum to more than this: a trace that failed in two flows is
	// counted in both, because the question is where it failed rather
	// than what it was. Reported separately so nothing has to derive a
	// total by adding rows up, which would overcount.
	ErrorTraces uint64 `json:"error_traces"`
	// Exceptions splits the same failing traces by WHAT failed: the
	// exception type the erroring span recorded (#42). Independent of
	// Dimension, which answers where. Empty when no failing span recorded
	// an exception, and like Buckets it can sum to more than ErrorTraces.
	Exceptions []ErrorBreakdownBucket `json:"exceptions"`
}

// integrationErrorBreakdown: GET /api/v1/integrations/{id}/error-breakdown
func (h *Handlers) integrationErrorBreakdown(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid integration id")
		return
	}
	tr := ParseRange(r, time.Hour)
	orgID := middleware.OrgID(r)

	if _, err := h.Integrations.Get(r.Context(), orgID, id); err != nil {
		if errors.Is(err, integrations.ErrNotFound) {
			httpserver.WriteError(w, http.StatusNotFound, "integration not found")
			return
		}
		h.Logger.Error("get integration for error breakdown failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}

	memberNames, mErr := h.Catalog.IntegrationServices(r.Context(), id)
	if mErr != nil {
		h.Logger.Warn("read integration_services for error breakdown failed", "err", mErr)
	}
	visible, anyVisible := h.visibleIntegrationMembers(r, id, memberNames)
	if !anyVisible {
		httpserver.WriteError(w, http.StatusNotFound, "integration not found")
		return
	}
	memberNames = visible

	attrGroups := h.integrationGroups(r.Context(), id)

	var definingAttrs []string
	if ms, err := h.Integrations.MatchersForIntegration(r.Context(), id); err == nil {
		definingAttrs = DefiningAttributes(ms)
	} else {
		h.Logger.Warn("matchers for error breakdown failed", "err", err)
	}

	// Whether the defining attribute actually discriminates is a
	// question about the DATA, not about the matchers: an `equals`
	// matcher pins one value while a regex or an `in` list can match
	// many. Asked only when it could change the answer.
	discriminates := false
	var attrBuckets []store.ErrorBucket
	if len(memberNames) == 1 && len(definingAttrs) > 0 {
		attrBuckets, err = h.Store.ErrorTracesByDimension(
			r.Context(), memberNames, tr.From, tr.To, attrGroups,
			store.ErrorDimension{AttributeKey: definingAttrs[0]}, 50)
		if err != nil {
			h.Logger.Warn("attribute error breakdown failed", "err", err)
		}
		discriminates = len(attrBuckets) > 1
	}

	choice := ChooseErrorDimension(len(memberNames), definingAttrs, discriminates)

	var buckets []store.ErrorBucket
	switch choice.Kind {
	case ErrorDimAttribute:
		buckets = attrBuckets // already fetched to answer `discriminates`
	case ErrorDimSpan:
		buckets, err = h.Store.ErrorTracesByDimension(
			r.Context(), memberNames, tr.From, tr.To, attrGroups,
			store.ErrorDimension{}, 50)
		if err != nil {
			h.Logger.Error("span error breakdown failed", "err", err)
			httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
			return
		}
	}
	// ErrorDimService is left to the per-service summaries the page
	// already has: re-deriving them here would be a second source of
	// truth for a number that is already on screen.

	out := make([]ErrorBreakdownBucket, 0, len(buckets))
	for _, b := range buckets {
		out = append(out, ErrorBreakdownBucket{Value: b.Value, Errors: b.Errors})
	}

	exceptions := []ErrorBreakdownBucket{}
	if exb, err := h.Store.ErrorTracesByDimension(
		r.Context(), memberNames, tr.From, tr.To, attrGroups,
		store.ErrorDimension{Exception: true}, 20); err != nil {
		h.Logger.Warn("exception error breakdown failed", "err", err)
	} else {
		for _, b := range exb {
			exceptions = append(exceptions, ErrorBreakdownBucket{Value: b.Value, Errors: b.Errors})
		}
	}

	total, tErr := h.Store.ErrorTraceTotalFiltered(r.Context(), memberNames, tr.From, tr.To, attrGroups)
	if tErr != nil {
		h.Logger.Warn("error trace total failed", "err", tErr)
	}

	httpserver.WriteJSON(w, http.StatusOK, ErrorBreakdownResponse{
		Window:       tr.Window(),
		Dimension:    choice.Kind,
		AttributeKey: choice.AttributeKey,
		Reason:       choice.Reason,
		Buckets:      out,
		ErrorTraces:  total,
		Exceptions:   exceptions,
	})
}

// integTagsFor returns an integration's tags, never nil: the column
// renders a list, and a null reads as an error in the client rather than
// as "no tags".
func integTagsFor(byIntegration map[uuid.UUID][]tags.Tag, id uuid.UUID) []tags.Tag {
	if t := byIntegration[id]; t != nil {
		return t
	}
	return []tags.Tag{}
}

// metadataValuesFor translates field-id keyed values to field-key keyed,
// for a frontend that does not carry the uuid to key mapping.
func metadataValuesFor(bulk map[uuid.UUID]map[uuid.UUID]string, keyByFieldID map[uuid.UUID]string, id uuid.UUID) map[string]string {
	out := map[string]string{}
	for fid, v := range bulk[id] {
		if k, ok := keyByFieldID[fid]; ok {
			out[k] = v
		}
	}
	return out
}

// maxStatsIDs bounds one stats request. The caller asks in batches so
// the rows fill in as the answers arrive; an unbounded list would put
// the whole slow query back in one request and undo the point.
const maxStatsIDs = 25

// integrationStats: GET /api/v1/integrations/stats?ids=a,b,c
//
// The numbers for a handful of integrations: status, members, traces,
// errors, delays, and the sparkline when asked. The list endpoint
// answers with ?stats=defer from Postgres alone, and the reader's page
// fills in from here a batch at a time, which is the difference between
// a page that is on screen at once and a page that arrives in four
// seconds.
//
// Same assembly as the list, so a number here cannot disagree with the
// same number there.
func (h *Handlers) integrationStats(w http.ResponseWriter, r *http.Request) {
	tr := ParseRange(r, time.Hour)
	raw := strings.TrimSpace(r.URL.Query().Get("ids"))
	if raw == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "ids is required")
		return
	}
	ids := map[uuid.UUID]bool{}
	for _, part := range strings.Split(raw, ",") {
		id, err := uuid.Parse(strings.TrimSpace(part))
		if err != nil {
			httpserver.WriteError(w, http.StatusBadRequest, "invalid integration id "+part)
			return
		}
		ids[id] = true
		if len(ids) > maxStatsIDs {
			httpserver.WriteError(w, http.StatusBadRequest,
				fmt.Sprintf("at most %d ids per request", maxStatsIDs))
			return
		}
	}

	summaries, _, ok := h.buildIntegrationSummaries(w, r, tr, integrationSummaryOpts{
		IDs:              ids,
		WithStats:        true,
		WithSeries:       r.URL.Query().Get("series") == "1",
		WithEnvironments: r.URL.Query().Get("environments") == "1",
	})
	if !ok {
		return
	}
	out := make([]map[string]any, 0, len(summaries))
	for _, s := range summaries {
		out = append(out, map[string]any{
			"id":                          s.ID,
			"status":                      s.Status,
			"service_count":               s.ServiceCount,
			"services":                    s.Services,
			"unhealthy_count":             s.UnhealthyCount,
			"trace_count":                 s.TraceCount,
			"error_trace_count":           s.ErrorTraceCount,
			"delayed_trace_count":         s.DelayedTraceCount,
			"traffic_series":              s.TrafficSeries,
			"traffic_series_start":        s.TrafficSeriesStart,
			"traffic_series_step_seconds": s.TrafficSeriesStepSeconds,
			"p95_duration_ms":             s.P95DurationMs,
			"environments":                s.Environments,
		})
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"stats":  out,
		"window": tr.Window(),
	})
}

// maxPreviewServices bounds what a draft rule can pull in. A rule that
// matches every service in the cell is a rule somebody is still typing,
// and the count it produces is not worth the read.
const maxPreviewServices = 200

// previewIntegrationRules: POST /api/v1/integrations/preview
//
// What a draft rule would match, right now. The editor asks as the rule
// is typed, so somebody building an integration finds out that their
// attribute is spelled wrong while they are looking at it, rather than
// after saving and finding an empty page.
//
// It answers with the same predicate the saved integration will use:
// the matchers compile through AttrGroupsFromMatchers exactly as they
// would from the database. A preview that rehearsed a different query
// would be worse than none, because it would look like a rehearsal.
func (h *Handlers) previewIntegrationRules(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Matchers  []matcherInput         `json:"matchers"`
		RuleMatch integrations.RuleMatch `json:"rule_match"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if !req.RuleMatch.Valid() {
		httpserver.WriteError(w, http.StatusBadRequest, `rule_match must be "any" or "all"`)
		return
	}
	matchers := make([]integrations.Matcher, 0, len(req.Matchers))
	for _, m := range req.Matchers {
		attr := m.Attribute
		if attr == "" {
			attr = "service.name"
		}
		candidate := integrations.Matcher{
			Attribute:          attr,
			Operator:           m.Operator,
			Value:              m.Value,
			MatchGroup:         m.MatchGroup,
			IncludeDescendants: m.IncludeDescendants,
			Member:             m.Member,
		}
		// An incomplete rule is the normal state of a rule being typed,
		// so it answers "nothing yet" rather than 400. The editor asks
		// on every keystroke; refusing half a rule would paint an error
		// under somebody who is simply not finished.
		if err := candidate.Validate(); err != nil {
			httpserver.WriteJSON(w, http.StatusOK, map[string]any{
				"incomplete": true,
				"services":   []string{},
			})
			return
		}
		matchers = append(matchers, candidate)
	}
	if len(matchers) == 0 {
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{
			"incomplete": true,
			"services":   []string{},
		})
		return
	}

	tr := ParseRange(r, time.Hour)
	candidates, err := h.previewCandidates(r.Context(), tr.From, tr.To)
	if err != nil {
		h.Logger.Warn("rule preview: list services failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	// The caller's own reach, so a preview cannot report traffic from a
	// service they are not allowed to see.
	allowed, restricted := h.visibleServiceFilter(r)
	visible := map[string]struct{}{}
	for _, n := range allowed {
		visible[n] = struct{}{}
	}

	names := make([]string, 0, 8)
	for _, name := range candidates {
		if !anyMatcherMatches(matchers, name) {
			continue
		}
		if restricted {
			if _, ok := visible[name]; !ok {
				continue
			}
		}
		names = append(names, name)
		if len(names) >= maxPreviewServices {
			break
		}
	}
	sort.Strings(names)

	resp := map[string]any{
		"services":      names,
		"service_count": len(names),
		"window":        tr.Window(),
	}
	if len(names) > 0 {
		groups := AttrGroupsFromMatchers(matchers, req.RuleMatch)
		total, errored, cErr := h.Store.DistinctTraceCounts(r.Context(), names, tr.From, tr.To, groups)
		if cErr != nil {
			h.Logger.Warn("rule preview: trace counts failed", "err", cErr)
		} else {
			resp["trace_count"] = total
			resp["error_trace_count"] = errored
		}
		// A member can be all metrics - a broker read by a collector, one
		// queue per integration - and then it has no messages to count.
		// What it does have is series, and without them the editor could
		// not tell a queue that exists from a misspelled one.
		series, points, mErr := h.Store.MetricMatchCounts(r.Context(), store.MetricCatalogParams{
			ServiceIn:  names,
			AttrGroups: groups,
			From:       tr.From,
			To:         tr.To,
		})
		if mErr != nil {
			h.Logger.Warn("rule preview: metric counts failed", "err", mErr)
		} else {
			resp["metric_series"] = series
			resp["metric_points"] = points
		}
	}
	httpserver.WriteJSON(w, http.StatusOK, resp)
}

// previewCandidates is every service that sent anything in the window:
// traces, metrics or logs. It used to be traces alone, so a service that
// only exports metrics - a broker watched through a collector - matched
// no rule at all in the preview, and the editor called it unseen while
// its integration was working. Metrics and logs are best-effort: if
// either list fails, the preview still answers from what it has.
func (h *Handlers) previewCandidates(ctx context.Context, from, to time.Time) ([]string, error) {
	traced, err := h.Store.ListServices(ctx, from, to)
	if err != nil {
		return nil, err
	}
	fromTraces := make([]string, 0, len(traced))
	for _, s := range traced {
		fromTraces = append(fromTraces, s.ServiceName)
	}
	fromMetrics, mErr := h.Store.DistinctMetricServices(ctx, from, to)
	if mErr != nil {
		h.Logger.Warn("rule preview: metric services failed", "err", mErr)
	}
	fromLogs, lErr := h.Store.DistinctLogServices(ctx, from, to)
	if lErr != nil {
		h.Logger.Warn("rule preview: log services failed", "err", lErr)
	}
	return unionServiceNames(fromTraces, fromMetrics, fromLogs), nil
}

// unionServiceNames merges service lists into one, sorted and without
// duplicates or blanks.
func unionServiceNames(lists ...[]string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0)
	for _, l := range lists {
		for _, n := range l {
			if n == "" {
				continue
			}
			if _, ok := seen[n]; ok {
				continue
			}
			seen[n] = struct{}{}
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// memberSchemas lists what each member service receives and sends. What was
// seen in telemetry follows the integration's own slice and the chosen
// environments, so two integrations on one runtime each show the messages
// they carry. A failure leaves them out rather than failing the page.
func (h *Handlers) memberSchemas(r *http.Request, full integrations.IntegrationWithMatchers, members []string) map[string][]FlowSchemaRef {
	links, err := h.Schemas.LinksFor(r.Context(), middleware.OrgID(r), members, schemaSlice(full),
		func(env string) bool { return envctx.In(r.Context(), env) })
	if err != nil {
		h.Logger.Warn("list schemas of integration failed", "err", err)
	}
	out := map[string][]FlowSchemaRef{}
	for service, list := range links {
		for _, l := range list {
			out[service] = append(out[service], FlowSchemaRef{
				SchemaID:  l.SchemaID.String(),
				Name:      l.Name,
				Version:   l.Version,
				Format:    l.Format,
				Direction: string(l.Direction),
				Observed:  l.Observed,
				Manual:    l.Manual,
				Registry:  l.Registry,
				Removed:   l.Removed,
			})
		}
	}
	return out
}
