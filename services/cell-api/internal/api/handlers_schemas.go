// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/sluicio/sluicio-app/pkg/httpserver"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/schemas"
)

// listSchemas: GET /api/v1/schemas?q=&service=&content=0
//
// q keeps the names that contain it and service the schemas one service
// uses. content=0 leaves the bodies out, for a reader that wants the names
// and who uses them. discovery says whether schemas are read from telemetry.
func (h *Handlers) listSchemas(w http.ResponseWriter, r *http.Request) {
	rows, err := h.visibleSchemas(r)
	if err != nil {
		h.Logger.Error("list schemas failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	if q, service := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q"))), r.URL.Query().Get("service"); q != "" || service != "" {
		rows = slices.DeleteFunc(rows, func(s schemas.Schema) bool {
			return !strings.Contains(strings.ToLower(s.Name), q) ||
				(service != "" && !slices.ContainsFunc(s.Usage, func(u schemas.Usage) bool { return u.ServiceName == service }))
		})
	}
	if r.URL.Query().Get("content") == "0" {
		for i := range rows {
			rows[i].Content = ""
		}
	}
	st, err := h.Schemas.GetDiscovery(r.Context(), middleware.OrgID(r))
	if err != nil {
		h.Logger.Warn("schema discovery state failed", "err", err)
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"schemas":   rows,
		"discovery": map[string]any{"enabled": st.Config.Enabled(), "last_run_at": st.LastRunAt},
	})
}

// schemaForCaller loads one schema and who uses it, as the caller may see
// it, writing the response itself when there is none.
func (h *Handlers) schemaForCaller(w http.ResponseWriter, r *http.Request, id uuid.UUID) (sch schemas.Schema, usage []schemas.Usage, ok bool) {
	sch, err := h.Schemas.Get(r.Context(), middleware.OrgID(r), id)
	if errors.Is(err, schemas.ErrNotFound) {
		httpserver.WriteError(w, http.StatusNotFound, "schema not found")
		return sch, nil, false
	}
	var canSee func(string) bool
	if err == nil {
		canSee, _, err = h.visibleServiceChecker(r)
	}
	usageIn := func(inEnvironment func(string) bool) ([]schemas.Usage, error) {
		all, err := h.Schemas.UsageFor(r.Context(), middleware.OrgID(r), id, inEnvironment)
		if err != nil {
			return nil, err
		}
		granted, err := h.grantedSchemaUsage(r, inEnvironment)
		if err != nil {
			return nil, err
		}
		return withGrantedUsage(visibleUsage(all, canSee), granted[id]), nil
	}
	if err == nil {
		usage, err = usageIn(nil)
	}
	if err != nil {
		h.Logger.Error("get schema failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return sch, nil, false
	}
	if !schemaVisible(sch, usage) {
		// The same answer as for one that does not exist.
		httpserver.WriteError(w, http.StatusNotFound, "schema not found")
		return sch, nil, false
	}
	// Narrowed after that answer: a schema nobody uses in these
	// environments exists, with nobody using it.
	if in := environmentFilter(r); in != nil {
		if usage, err = usageIn(in); err != nil {
			h.Logger.Error("get schema failed", "err", err)
			httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
			return sch, nil, false
		}
	}
	return sch, usage, true
}

// getSchema: GET /api/v1/schemas/{id}
func (h *Handlers) getSchema(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid schema id")
		return
	}
	sch, usage, ok := h.schemaForCaller(w, r, id)
	if !ok {
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"schema": sch,
		"usage":  usage,
	})
}

// createSchema: POST /api/v1/schemas
func (h *Handlers) createSchema(w http.ResponseWriter, r *http.Request) {
	var in schemas.Input
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	sch, err := h.Schemas.Create(r.Context(), middleware.OrgID(r), in)
	if err != nil {
		if writeSchemaValidationError(w, err) {
			return
		}
		h.Logger.Error("create schema failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "save failed")
		return
	}
	h.recordAudit(r, "schema.created", "schema", sch.ID.String(), map[string]any{"name": sch.Name})
	httpserver.WriteJSON(w, http.StatusCreated, sch)
}

// updateSchema: PATCH /api/v1/schemas/{id}
func (h *Handlers) updateSchema(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid schema id")
		return
	}
	var in schemas.Input
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if _, _, ok := h.schemaForCaller(w, r, id); !ok {
		return
	}
	sch, err := h.Schemas.Update(r.Context(), middleware.OrgID(r), id, in)
	if err != nil {
		if errors.Is(err, schemas.ErrNotFound) {
			httpserver.WriteError(w, http.StatusNotFound, "schema not found")
			return
		}
		if writeSchemaValidationError(w, err) {
			return
		}
		h.Logger.Error("update schema failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "save failed")
		return
	}
	h.recordAudit(r, "schema.updated", "schema", sch.ID.String(), map[string]any{"name": sch.Name})
	httpserver.WriteJSON(w, http.StatusOK, sch)
}

// deleteSchema: DELETE /api/v1/schemas/{id}
func (h *Handlers) deleteSchema(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid schema id")
		return
	}
	sch, _, ok := h.schemaForCaller(w, r, id)
	if !ok {
		return
	}
	ignored, err := h.Schemas.Delete(r.Context(), middleware.OrgID(r), id)
	if err != nil {
		if errors.Is(err, schemas.ErrNotFound) {
			httpserver.WriteError(w, http.StatusNotFound, "schema not found")
			return
		}
		if errors.Is(err, schemas.ErrReadOnly) {
			httpserver.WriteError(w, http.StatusConflict, "the registry still has this schema, so it would come back: remove it there first")
			return
		}
		h.Logger.Error("delete schema failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "delete failed")
		return
	}
	meta := map[string]any{"name": sch.Name}
	if ignored != "" {
		// Discovery will not create it again until it is brought back.
		meta["ignored"] = ignored
	}
	h.recordAudit(r, "schema.deleted", "schema", id.String(), meta)
	w.WriteHeader(http.StatusNoContent)
}

// putServiceSchemas: PUT /api/v1/services/{name}/schemas
//
// Body: {"in_schema_ids": ["..."], "out_schema_ids": ["..."]}: the schemas
// set by hand, replacing the ones set before. What telemetry shows is not
// touched. {"in_schema_id": "...", "out_schema_id": "..."}, from when a
// service could have one of each, is still taken.
func (h *Handlers) putServiceSchemas(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "service name is required")
		return
	}
	var req struct {
		InSchemaID   *string     `json:"in_schema_id"`
		OutSchemaID  *string     `json:"out_schema_id"`
		InSchemaIDs  []uuid.UUID `json:"in_schema_ids"`
		OutSchemaIDs []uuid.UUID `json:"out_schema_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	in, out := req.InSchemaIDs, req.OutSchemaIDs
	if in == nil && out == nil {
		for _, side := range []struct {
			field string
			raw   *string
			ids   *[]uuid.UUID
		}{{"in_schema_id", req.InSchemaID, &in}, {"out_schema_id", req.OutSchemaID, &out}} {
			id, err := parseOptionalUUID(side.raw)
			if err != nil {
				httpserver.WriteError(w, http.StatusBadRequest, side.field+": "+err.Error())
				return
			}
			if id != nil {
				*side.ids = []uuid.UUID{*id}
			}
		}
	}
	if err := h.Schemas.SetServiceSchemas(r.Context(), middleware.OrgID(r), name, in, out); err != nil {
		if errors.Is(err, schemas.ErrNotFound) {
			httpserver.WriteError(w, http.StatusBadRequest, "one of the schemas does not exist")
			return
		}
		if errors.Is(err, schemas.ErrUnknownService) {
			httpserver.WriteError(w, http.StatusBadRequest,
				"service is not in the catalog yet (no telemetry seen) — try again after the reconciler picks it up")
			return
		}
		h.Logger.Error("set service schemas failed", "err", err, "service", name)
		httpserver.WriteError(w, http.StatusInternalServerError, "save failed")
		return
	}
	h.recordAudit(r, "service_schemas.updated", "service", name, map[string]any{"in": len(in), "out": len(out)})
	// Echo the now-saved links back to the caller.
	links, err := h.Schemas.ForService(r.Context(), middleware.OrgID(r), name, nil)
	if err != nil {
		h.Logger.Warn("re-read service schemas failed", "err", err)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, links)
}

func parseOptionalUUID(s *string) (*uuid.UUID, error) {
	if s == nil || strings.TrimSpace(*s) == "" {
		return nil, nil
	}
	u, err := uuid.Parse(strings.TrimSpace(*s))
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func writeSchemaValidationError(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, schemas.ErrNameExists):
		httpserver.WriteError(w, http.StatusConflict, "a schema with that name already exists")
		return true
	case errors.Is(err, schemas.ErrReadOnly):
		httpserver.WriteError(w, http.StatusConflict, "this schema is kept by a registry: change it there")
		return true
	case errors.Is(err, schemas.ErrValidation),
		errors.Is(err, schemas.ErrBadDirection),
		errors.Is(err, schemas.ErrBadKind):
		httpserver.WriteError(w, http.StatusBadRequest, err.Error())
		return true
	}
	return false
}
