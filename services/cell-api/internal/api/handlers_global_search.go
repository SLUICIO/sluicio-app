// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Global search — the top-navbar "search everything" finder (#28).
//
// Two halves, because they cost different things. "names" is what has a
// name in Postgres (integrations, services, systems, the catalog) and
// answers in milliseconds. "telemetry" is free text over a wide window of
// messages, logs and metrics, and takes what ClickHouse takes. The search
// box asks for both at once and shows each as it arrives: a person
// looking for an integration should not wait for a scan of every span.
//
// Matching names is forgiving: the query and each candidate are
// normalised (lower-cased, non-alphanumerics stripped) before a substring
// test, so "kalk" matches "PreKalk", "pre-kalk" and "kalkylator".
//
// Scoping: org isolation is automatic on every ClickHouse read (the
// request context carries the org filter) and explicit for the Postgres
// sources. On top of that a hit may never name something its own page
// would hide: integrations and services follow the rule of their lists,
// and messages, logs and metrics each follow the caller's grants for that
// signal, because a grant can cover one and not another.

package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/pkg/httpserver"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/identity"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

const (
	// globalSearchPerGroup is how many hits each source returns before
	// the UI shows a "see all" link.
	globalSearchPerGroup = 10
	// globalSearchFetch is how many a telemetry source is asked for: one
	// more than is shown, which is what says there are more.
	globalSearchFetch = globalSearchPerGroup + 1
	// globalSearchTimeout bounds each telemetry source. A finder that
	// answers after this has been given up on; the box says which source
	// did not answer rather than showing its silence as "no matches".
	globalSearchTimeout = 10 * time.Second
)

// GlobalSearchHit is a single result row.
type GlobalSearchHit struct {
	Type     string `json:"type"`               // integration|service|system|message|log|metric|…
	Label    string `json:"label"`              // primary name / matched text
	Sublabel string `json:"sublabel,omitempty"` // secondary context (service, etc.)
	Href     string `json:"href"`               // frontend route to open
	// Time is when a message or log happened; hits of one name are told
	// apart by it. Absent on a source that has no moment.
	Time *time.Time `json:"time,omitempty"`
}

// GlobalSearchGroup is the set of hits for one source.
type GlobalSearchGroup struct {
	Type    string            `json:"type"`
	Label   string            `json:"label"` // human group title
	Hits    []GlobalSearchHit `json:"hits"`
	HasMore bool              `json:"has_more"`
	// InOtherEnvironments counts the names that match and do not run in the
	// environments the search is read in (#49).
	InOtherEnvironments int    `json:"in_other_environments,omitempty"`
	SeeAllHref          string `json:"see_all_href,omitempty"`
}

// GlobalSearchResponse is the /api/v1/global-search payload.
type GlobalSearchResponse struct {
	Query  string              `json:"query"`
	Groups []GlobalSearchGroup `json:"groups"`
	// Unavailable names the sources that failed or ran out of time, by
	// type. Their absence from groups is not "no matches".
	Unavailable []string `json:"unavailable,omitempty"`
}

// normalizeSearch lower-cases and strips non-alphanumerics so that
// separators (spaces, hyphens, dots, underscores) don't block a match.
func normalizeSearch(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// matchRank scores a candidate name against the normalised query.
// rank 0 = normalised prefix, 1 = normalised substring; ok=false means
// the name doesn't match at all (used to drop non-matches from the
// Postgres sources, which we filter in Go).
func matchRank(name, nq string) (rank int, ok bool) {
	if nq == "" {
		return 1, true
	}
	nn := normalizeSearch(name)
	if strings.HasPrefix(nn, nq) {
		return 0, true
	}
	if strings.Contains(nn, nq) {
		return 1, true
	}
	return 0, false
}

// nameGroup keeps the candidates whose label matches, those that begin
// with the query first and then by name, and trims to the per-group cap.
func nameGroup(typ, label, seeAll, nq string, cands []GlobalSearchHit) GlobalSearchGroup {
	type scored struct {
		hit  GlobalSearchHit
		rank int
	}
	ranked := make([]scored, 0, len(cands))
	for _, c := range cands {
		if rank, ok := matchRank(c.Label, nq); ok {
			ranked = append(ranked, scored{c, rank})
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].rank != ranked[j].rank {
			return ranked[i].rank < ranked[j].rank
		}
		return strings.ToLower(ranked[i].hit.Label) < strings.ToLower(ranked[j].hit.Label)
	})
	hits := make([]GlobalSearchHit, len(ranked))
	for i, s := range ranked {
		hits[i] = s.hit
	}
	return foundGroup(typ, label, seeAll, hits)
}

// foundGroup is a group in the order it came: a telemetry source has
// already decided what matches and returns the latest first.
func foundGroup(typ, label, seeAll string, hits []GlobalSearchHit) GlobalSearchGroup {
	g := GlobalSearchGroup{Type: typ, Label: label, Hits: hits, SeeAllHref: seeAll}
	if len(hits) > globalSearchPerGroup {
		g.Hits, g.HasMore = hits[:globalSearchPerGroup], true
	}
	return g
}

// globalSearch: GET /api/v1/global-search?q=foo
//
// Returns up to globalSearchPerGroup hits per source, grouped. `part`
// picks a half: `names` (Postgres) or `telemetry` (messages, logs,
// metrics over `range`). Without it, both, names first.
func (h *Handlers) globalSearch(w http.ResponseWriter, r *http.Request) {
	part := r.URL.Query().Get("part")
	if part != "" && part != "names" && part != "telemetry" {
		httpserver.WriteError(w, http.StatusBadRequest, "part must be names or telemetry")
		return
	}
	q := truncateSearch(strings.TrimSpace(r.URL.Query().Get("q")))
	resp := GlobalSearchResponse{Query: q, Groups: []GlobalSearchGroup{}}
	if q == "" {
		httpserver.WriteJSON(w, http.StatusOK, resp)
		return
	}
	var groups []GlobalSearchGroup
	if part != "telemetry" {
		groups, resp.Unavailable = h.searchNames(r, q)
	}
	if part != "names" {
		found, failed := h.searchTelemetry(r, q)
		groups = append(groups, found...)
		resp.Unavailable = append(resp.Unavailable, failed...)
	}
	for _, g := range groups {
		if len(g.Hits) > 0 || g.InOtherEnvironments > 0 {
			resp.Groups = append(resp.Groups, g)
		}
	}
	httpserver.WriteJSON(w, http.StatusOK, resp)
}

// truncateSearch bounds the needle without cutting a character in half.
func truncateSearch(q string) string {
	const max = 128
	if len(q) <= max {
		return q
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(q[cut]) {
		cut--
	}
	return q[:cut]
}

// searchNames finds what has a name in Postgres. The catalog sources
// (facets, tags, metadata fields, maps, schemas) are org-level config and
// not telemetry, so they are scoped by organization alone, as their pages
// are. Those without a page of their own open their list.
func (h *Handlers) searchNames(r *http.Request, q string) (groups []GlobalSearchGroup, unavailable []string) {
	ctx, orgID, nq := r.Context(), middleware.OrgID(r), normalizeSearch(q)
	if nq == "" {
		// Only punctuation: normalised it is empty, and an empty needle is
		// in every name.
		return nil, nil
	}
	failed := func(source string, err error) {
		h.Logger.Warn("global search: source failed", "source", source, "err", err)
		unavailable = append(unavailable, source)
	}

	// Read in some environments, a name found is one that runs there; those
	// that only run elsewhere are counted, not named.
	envs := h.environmentScope(r, time.Time{})
	members := h.membersWhenNarrowed(r, envs)
	var cands, elsewhere []GlobalSearchHit
	found := func(here bool, hit GlobalSearchHit) {
		if here {
			cands = append(cands, hit)
		} else {
			elsewhere = append(elsewhere, hit)
		}
	}
	group := func(typ, label, seeAll string) {
		g := nameGroup(typ, label, seeAll, nq, cands)
		for _, hit := range elsewhere {
			if _, ok := matchRank(hit.Label, nq); ok {
				g.InOtherEnvironments++
			}
		}
		groups = append(groups, g)
		cands, elsewhere = nil, nil
	}

	if rows, err := h.Integrations.List(ctx, orgID); err == nil {
		canSee := h.integrationVisibility(r)
		for _, in := range rows {
			if canSee(in.ID) {
				found(envs.Integration(in.DeclaredEnvironments, members[in.ID]), GlobalSearchHit{Type: "integration", Label: in.Name, Sublabel: in.Slug, Href: "/integrations/" + url.PathEscape(in.ID.String())})
			}
		}
		group("integration", "Integrations", "/integrations")
	} else {
		failed("integration", err)
	}

	canSeeService := h.serviceVisibility(r)
	if rows, err := h.Catalog.AllServices(ctx, orgID); err == nil {
		for _, s := range rows {
			if canSeeService(s.ServiceName) {
				found(envs.Service(s.ServiceName), GlobalSearchHit{Type: "service", Label: s.ServiceName, Href: "/services/" + url.PathEscape(s.ServiceName)})
			}
		}
		group("service", "Services", "/services")
	} else {
		failed("service", err)
	}

	if rows, err := h.Catalog.ListSystems(ctx, orgID); err == nil {
		// The Systems list's rule: a member the caller may see, and for a
		// restricted caller a system without members is no exception.
		canSeeMember, all, verr := h.visibleServiceChecker(r)
		if verr != nil {
			failed("system", verr)
			rows = nil
		}
		for _, sy := range rows {
			if all || slices.ContainsFunc(sy.Members, canSeeMember) {
				found(envs.AnyOf(sy.Members), GlobalSearchHit{Type: "system", Label: sy.Name, Sublabel: sy.TypeKey, Href: "/systems/" + url.PathEscape(sy.ID.String())})
			}
		}
		group("system", "Systems", "/systems")
	} else {
		failed("system", err)
	}

	{
		var cands []GlobalSearchHit
		for _, f := range h.mergedFacets(ctx, orgID) {
			cands = append(cands, GlobalSearchHit{Type: "facet", Label: f.Name, Sublabel: f.Slug, Href: "/service-facets/" + url.PathEscape(f.Slug)})
		}
		groups = append(groups, nameGroup("facet", "Service facets", "/service-facets", nq, cands))
	}

	if rows, err := h.Tags.List(ctx, orgID); err == nil {
		var cands []GlobalSearchHit
		for _, t := range rows {
			cands = append(cands, GlobalSearchHit{Type: "tag", Label: t.Name, Href: "/tags"})
		}
		groups = append(groups, nameGroup("tag", "Tags", "/tags", nq, cands))
	} else {
		failed("tag", err)
	}

	if rows, err := h.Metadata.ListFields(ctx, orgID); err == nil {
		var cands []GlobalSearchHit
		for _, f := range rows {
			cands = append(cands, GlobalSearchHit{Type: "metadata", Label: f.Label, Sublabel: f.Key, Href: "/metadata-fields"})
		}
		groups = append(groups, nameGroup("metadata", "Metadata fields", "/metadata-fields", nq, cands))
	} else {
		failed("metadata", err)
	}

	if rows, err := h.Maps.List(ctx, orgID); err == nil {
		var cands []GlobalSearchHit
		for _, m := range rows {
			cands = append(cands, GlobalSearchHit{Type: "map", Label: m.Name, Sublabel: m.Format, Href: "/maps"})
		}
		groups = append(groups, nameGroup("map", "Maps", "/maps", nq, cands))
	} else {
		failed("map", err)
	}

	if rows, err := h.visibleSchemas(r); err == nil {
		var cands []GlobalSearchHit
		for _, s := range rows {
			cands = append(cands, GlobalSearchHit{Type: "schema", Label: s.Name, Sublabel: s.Format, Href: "/schemas?q=" + url.QueryEscape(s.Name)})
		}
		groups = append(groups, nameGroup("schema", "Schemas", "/schemas", nq, cands))
	} else {
		failed("schema", err)
	}
	return groups, unavailable
}

// searchTelemetry finds messages, logs and metrics by free text, the
// three at once: the reader waits for the slowest and not for the sum.
func (h *Handlers) searchTelemetry(r *http.Request, q string) (groups []GlobalSearchGroup, unavailable []string) {
	tr := ParseRange(r, time.Hour)
	// The page a hit opens has its own time range, an hour by default, and
	// the hit may be days old. The link carries the range searched.
	rng := r.URL.Query().Get("range")
	access := h.telemetrySearchAccess(r, tr)

	sources := []struct {
		typ  string
		read func(context.Context) (GlobalSearchGroup, error)
	}{
		{"message", func(ctx context.Context) (GlobalSearchGroup, error) {
			if access.Messages.Empty {
				return GlobalSearchGroup{}, nil
			}
			rows, err := h.Store.FindMessages(ctx, q, tr.From, tr.To, globalSearchFetch, access.Messages.ServiceIn, access.Messages.Clause, access.Messages.Args)
			hits := make([]GlobalSearchHit, 0, len(rows))
			for _, m := range rows {
				hits = append(hits, GlobalSearchHit{Type: "message", Label: m.SpanName, Sublabel: m.Service, Href: "/traces/" + url.PathEscape(m.TraceID), Time: &m.At})
			}
			// No "see all": the Messages page filters by field and has no
			// free text to land on.
			return foundGroup("message", "Messages", "", hits), err
		}},
		{"log", func(ctx context.Context) (GlobalSearchGroup, error) {
			if access.Logs.EmptyAccess {
				return GlobalSearchGroup{}, nil
			}
			rows, err := h.Store.SearchLogs(ctx, store.LogQueryParams{ServiceIn: access.Logs.ServiceIn, From: tr.From, To: tr.To, Limit: globalSearchFetch, BodyContains: q})
			hits := make([]GlobalSearchHit, 0, len(rows))
			for _, l := range rows {
				hits = append(hits, GlobalSearchHit{Type: "log", Label: logSnippet(l.Body), Sublabel: l.ServiceName, Href: searchHref("/logs", rng, "logq", q, "log", l.LogID), Time: &l.Timestamp})
			}
			return foundGroup("log", "Logs", searchHref("/logs", rng, "logq", q), hits), err
		}},
		{"metric", func(ctx context.Context) (GlobalSearchGroup, error) {
			if access.Metrics.EmptyAccess {
				return GlobalSearchGroup{}, nil
			}
			rows, err := h.Store.FindMetricNames(ctx, q, tr.From, tr.To, globalSearchFetch, access.Metrics.ServiceIn)
			hits := make([]GlobalSearchHit, 0, len(rows))
			for _, m := range rows {
				hits = append(hits, GlobalSearchHit{Type: "metric", Label: m.Name, Sublabel: m.Type, Href: searchHref("/metrics", rng, "metric", m.Name)})
			}
			return foundGroup("metric", "Metrics", "/metrics", hits), err
		}},
	}

	groups = make([]GlobalSearchGroup, len(sources))
	errs := make([]error, len(sources))
	var wg sync.WaitGroup
	for i, src := range sources {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(r.Context(), globalSearchTimeout)
			defer cancel()
			groups[i], errs[i] = src.read(ctx)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err == nil {
			continue
		}
		groups[i] = GlobalSearchGroup{}
		// The box drops a search when the next letter is typed. That is
		// not a failure of the source.
		if r.Context().Err() == nil {
			h.Logger.Warn("global search: source failed", "source", sources[i].typ, "err", err)
			unavailable = append(unavailable, sources[i].typ)
		}
	}
	return groups, unavailable
}

// searchHref is a page address with the given query parameters, and the
// range searched when there is one.
func searchHref(path, rng string, kv ...string) string {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	if rng != "" {
		v.Set("range", rng)
	}
	return path + "?" + v.Encode()
}

// telemetryAccess is what a caller may find, per signal.
type telemetryAccess struct {
	Messages spanScope
	Logs     policyResolution
	Metrics  policyResolution
}

// telemetrySearchAccess resolves the caller's reach before any source is
// read, once and on the request's own goroutine. Each signal by its own
// grants; messages by the predicate of the Messages page (issue #28).
func (h *Handlers) telemetrySearchAccess(r *http.Request, tr TimeRange) telemetryAccess {
	return telemetryAccess{
		Messages: h.visibleSpanScope(r, identity.SignalMessages, uuid.Nil, tr.From, tr.To),
		Logs:     h.resolveServiceFilterSignal(r, "", nil, identity.SignalLogs),
		Metrics:  h.resolveServiceFilterSignal(r, "", nil, identity.SignalMetrics),
	}
}

// serviceVisibility is the Services list's rule as a predicate.
func (h *Handlers) serviceVisibility(r *http.Request) func(string) bool {
	visible, restricted := h.visibleServiceFilter(r)
	if !restricted {
		return func(string) bool { return true }
	}
	allow := serviceInSet(visible)
	return func(n string) bool { _, ok := allow[n]; return ok }
}

// integrationVisibility is the Integrations list's rule as a predicate:
// an integration the caller was granted, or one with a member service
// they may see. The memberships are read once, so a search over many
// integrations costs one query and not one each.
//
// Fails CLOSED on a membership error: a finder that misses a hit for a
// moment beats one that names an integration the list hides.
func (h *Handlers) integrationVisibility(r *http.Request) func(uuid.UUID) bool {
	granted, restricted := h.grantedIntegrations(r)
	if !restricted {
		return func(uuid.UUID) bool { return true }
	}
	visible, filtered := h.visibleServiceFilter(r)
	if !filtered {
		return func(uuid.UUID) bool { return true }
	}
	members, err := h.Catalog.IntegrationServicesBulk(r.Context(), middleware.OrgID(r))
	if err != nil {
		h.Logger.Warn("integration visibility: memberships failed; granted ones only", "err", err)
	}
	allow := serviceInSet(visible)
	return func(id uuid.UUID) bool {
		if _, ok := granted[id]; ok {
			return true
		}
		for _, m := range members[id] {
			if _, ok := allow[m]; ok {
				return true
			}
		}
		return false
	}
}

// serviceInSet turns a service list into a set for O(1) lookup.
func serviceInSet(serviceIn []string) map[string]struct{} {
	set := make(map[string]struct{}, len(serviceIn))
	for _, s := range serviceIn {
		set[s] = struct{}{}
	}
	return set
}

// logSnippet trims a log body to a single short line for the result row.
func logSnippet(body string) string {
	body = strings.TrimSpace(body)
	if i := strings.IndexByte(body, '\n'); i >= 0 {
		body = body[:i]
	}
	const max = 90
	if r := []rune(body); len(r) > max {
		return string(r[:max]) + "…"
	}
	return body
}
