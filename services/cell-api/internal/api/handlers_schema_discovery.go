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
// schema is narrowed to the services they may see, and a schema that only
// telemetry has named is left out when none of those services carried it:
// its name is part of that telemetry. What a person put in the catalogue is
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
	out := rows[:0]
	for _, s := range rows {
		s.Usage = visibleUsage(s.Usage, canSee)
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

func schemaVisible(s schemas.Schema, visible []schemas.Usage) bool {
	return s.Origin != schemas.OriginDiscovered || len(visible) > 0
}
