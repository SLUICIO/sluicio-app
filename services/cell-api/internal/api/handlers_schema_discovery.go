// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Schemas from telemetry (#52): the setting that says which span attributes
// name a message type, a preview of what it would create, and the names
// somebody deleted. The job that reads the spans is schemas.Discoverer.

package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/pkg/httpserver"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/schemas"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// previewValues bounds the preview's list; the total is returned beside it.
const previewValues = 200

// getSchemaDiscovery: GET /api/v1/settings/schema-discovery (admin)
//
// Admin only, unlike other settings a reader needs: the ignored names and
// the examples are telemetry, from services the caller may not see.
func (h *Handlers) getSchemaDiscovery(w http.ResponseWriter, r *http.Request) {
	st, err := h.Schemas.GetDiscovery(r.Context(), middleware.OrgID(r))
	if err != nil {
		h.Logger.Error("get schema discovery failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	ignored, err := h.Schemas.IgnoredNames(r.Context(), middleware.OrgID(r))
	if err != nil {
		h.Logger.Error("list ignored schema names failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"attributes":          st.Config.Attributes,
		"aliases":             st.Config.Aliases,
		"assume_within_hours": int(st.Config.Window().Hours()),
		"stopped":             st.Stopped,
		"last_run_at":         st.LastRunAt,
		"ignored":             ignored,
		"limit":               schemas.DiscoveryLimit,
		"span_kinds":          store.SchemaSpanKinds,
	})
}

// decodeDiscovery reads and validates the setting from a request, writing
// the refusal itself.
func (h *Handlers) decodeDiscovery(w http.ResponseWriter, r *http.Request) (schemas.Discovery, bool) {
	var body schemas.Discovery
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&body); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return body, false
	}
	d, err := body.Normalize()
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), schemas.ErrValidation.Error()+": "))
		return d, false
	}
	return d, true
}

// putSchemaDiscovery: PUT /api/v1/settings/schema-discovery (admin, not demo)
//
// Applies to what was already seen at once, and has the job read the last
// seven days again.
func (h *Handlers) putSchemaDiscovery(w http.ResponseWriter, r *http.Request) {
	d, ok := h.decodeDiscovery(w, r)
	if !ok {
		return
	}
	change, err := h.Schemas.SaveDiscovery(r.Context(), middleware.OrgID(r), d)
	if err != nil {
		h.Logger.Error("put schema discovery failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "save failed")
		return
	}
	h.SchemaDiscovery.Kick()
	h.SchemaSuggester.Kick()
	keys := make([]string, 0, len(d.Attributes))
	for _, a := range d.Attributes {
		keys = append(keys, a.Key)
	}
	h.recordAudit(r, "schema_discovery.updated", "schema_discovery", middleware.OrgID(r).String(), map[string]any{
		"attributes": keys, "aliases": len(d.Aliases), "assume_within_hours": d.AssumeWithinHours, "created": len(change.Created), "removed": len(change.Removed),
	})
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"attributes": d.Attributes, "aliases": d.Aliases, "assume_within_hours": d.AssumeWithinHours, "created": change.Created, "removed": change.Removed,
	})
}

// previewSchemaDiscovery: POST /api/v1/settings/schema-discovery/preview (admin)
//
// What a setting would find in the last seven days, without saving it.
func (h *Handlers) previewSchemaDiscovery(w http.ResponseWriter, r *http.Request) {
	d, ok := h.decodeDiscovery(w, r)
	if !ok {
		return
	}
	now := time.Now().UTC()
	rows, err := h.Store.SchemaValues(r.Context(), d.ReadAttributes(), nil, now.Add(-schemas.DiscoveryBackfill), now)
	if err != nil {
		h.Logger.Error("preview schema discovery failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	ignored, err := h.Schemas.IgnoredNames(r.Context(), middleware.OrgID(r))
	if err != nil {
		h.Logger.Error("list ignored schema names failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	// A name somebody deleted does not come back, so it is not promised.
	values := slices.DeleteFunc(d.Preview(rows), func(v schemas.PreviewValue) bool {
		return slices.ContainsFunc(ignored, func(i schemas.IgnoredName) bool { return i.Name == v.Name })
	})
	totals := map[string]int{}
	for _, v := range values {
		totals[v.Attribute]++
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"values": values[:min(previewValues, len(values))],
		"totals": totals,
		"limit":  schemas.DiscoveryLimit,
		"days":   int(schemas.DiscoveryBackfill.Hours() / 24),
	})
}

// restoreIgnoredSchema: POST /api/v1/settings/schema-discovery/restore
// {name} (admin, not demo)
func (h *Handlers) restoreIgnoredSchema(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil || body.Name == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "name is required")
		return
	}
	if err := h.Schemas.Unignore(r.Context(), middleware.OrgID(r), body.Name); err != nil {
		if errors.Is(err, schemas.ErrNotFound) {
			httpserver.WriteError(w, http.StatusNotFound, "that name is not ignored")
			return
		}
		h.Logger.Error("restore ignored schema failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "save failed")
		return
	}
	h.SchemaDiscovery.Kick()
	h.recordAudit(r, "schema_discovery.restored", "schema_discovery", middleware.OrgID(r).String(), map[string]any{"name": body.Name})
	w.WriteHeader(http.StatusNoContent)
}

// visibleSchemas is the catalogue as the caller may see it. Who uses a
// schema is narrowed to the services they may see, with what the
// integrations granted to them carry, and a schema that only telemetry has
// named is left out when that leaves nobody: its name is part of that
// telemetry. What a person put in the catalogue is
// the organization's and stays.
func (h *Handlers) visibleSchemas(r *http.Request) ([]schemas.Schema, error) {
	rows, err := h.Schemas.List(r.Context(), middleware.OrgID(r), environmentFilter(r))
	if err != nil {
		return nil, err
	}
	canSee, all, err := h.visibleServiceChecker(r)
	if err != nil {
		return nil, err
	}
	// A read in some environments drops what telemetry named in others the
	// same way: nobody uses it there.
	if all && environmentFilter(r) == nil {
		return rows, nil
	}
	granted, err := h.grantedSchemaUsage(r, environmentFilter(r))
	if err != nil {
		return nil, err
	}
	out := rows[:0]
	for _, s := range rows {
		s.Usage = withGrantedUsage(visibleUsage(s.Usage, canSee), granted[s.ID])
		s.UsageCount = len(s.Usage)
		if schemaVisible(s, s.Usage) {
			out = append(out, s)
		}
	}
	return out, nil
}

func visibleUsage(usage []schemas.Usage, canSee func(string) bool) []schemas.Usage {
	out := make([]schemas.Usage, 0, len(usage))
	for _, u := range usage {
		if canSee(u.ServiceName) {
			out = append(out, u)
		}
	}
	return out
}

// grantedSchemaUsage is who uses each schema within the integrations granted
// to the caller directly, by schema id. Such a grant opens no service (#28),
// yet the integration's pages name its members' schemas, so each has to open
// from there. An integration that selects part of its members' traffic adds
// what its own spans carried, never what a member carries for another one.
func (h *Handlers) grantedSchemaUsage(r *http.Request, inEnvironment func(string) bool) (map[uuid.UUID][]schemas.Usage, error) {
	granted, restricted := h.grantedIntegrations(r)
	if !restricted || len(granted) == 0 {
		return nil, nil
	}
	orgID := middleware.OrgID(r)
	members, err := h.Catalog.IntegrationServicesBulk(r.Context(), orgID)
	if err != nil {
		return nil, err
	}
	sliced, err := h.SlicedIntegrations(r.Context(), orgID)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID][]schemas.Usage{}
	add := func(services []string, slice uuid.UUID) error {
		links, err := h.Schemas.LinksFor(r.Context(), orgID, services, slice, inEnvironment)
		for service, list := range links {
			for _, l := range list {
				out[l.SchemaID] = withGrantedUsage(out[l.SchemaID], []schemas.Usage{{ServiceName: service, Link: l.Link}})
			}
		}
		return err
	}
	// The integrations that take all their members' traffic first, in one
	// read: what they say of a service is the whole of it.
	var whole []string
	for id := range granted {
		if !slices.ContainsFunc(sliced, func(s IntegrationFacetScope) bool { return s.ID == id }) {
			whole = append(whole, members[id]...)
		}
	}
	if err := add(whole, uuid.Nil); err != nil {
		return nil, err
	}
	for _, s := range sliced {
		if _, ok := granted[s.ID]; !ok {
			continue
		}
		if err := add(s.Services, s.ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// withGrantedUsage adds the links usage does not have yet, in the order of
// the services.
func withGrantedUsage(usage, granted []schemas.Usage) []schemas.Usage {
	for _, g := range granted {
		if !slices.ContainsFunc(usage, func(u schemas.Usage) bool {
			return u.ServiceName == g.ServiceName && u.Direction == g.Direction
		}) {
			usage = append(usage, g)
		}
	}
	slices.SortStableFunc(usage, func(a, b schemas.Usage) int { return strings.Compare(a.ServiceName, b.ServiceName) })
	return usage
}

func schemaVisible(s schemas.Schema, visible []schemas.Usage) bool {
	return s.Origin != schemas.OriginDiscovered || len(visible) > 0
}
