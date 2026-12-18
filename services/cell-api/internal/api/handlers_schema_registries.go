// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Connections to schema registries (#44): where the organization keeps its
// message contracts, read into the schema catalogue. The job that reads
// them is schemas.RegistrySyncer.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/pkg/audit"
	"github.com/sluicio/sluicio-app/pkg/httpserver"
	"github.com/sluicio/sluicio-app/pkg/license"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/schemas"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/xregistry"
)

// registryTryLimit bounds the request that lists a registry's groups, which
// somebody is waiting for.
const registryTryLimit = 45 * time.Second

func (h *Handlers) writeRegistryError(w http.ResponseWriter, err error, what string) {
	switch {
	case errors.Is(err, schemas.ErrRegistryNotFound):
		httpserver.WriteError(w, http.StatusNotFound, "registry not found")
	case errors.Is(err, schemas.ErrRegistryNameExists):
		httpserver.WriteError(w, http.StatusConflict, "a registry with that name already exists")
	case errors.Is(err, schemas.ErrValidation):
		httpserver.WriteError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), schemas.ErrValidation.Error()+": "))
	default:
		h.Logger.Error(what+" failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, what+" failed")
	}
}

func (h *Handlers) registryWithState(reg schemas.Registry) schemas.Registry {
	reg.Syncing = h.SchemaRegistries.Syncing(reg.ID)
	return reg
}

// listSchemaRegistries: GET /api/v1/settings/schema-registries (admin)
//
// Never with the credential: secret_set says whether there is one.
func (h *Handlers) listSchemaRegistries(w http.ResponseWriter, r *http.Request) {
	regs, err := h.Schemas.ListRegistries(r.Context(), middleware.OrgID(r))
	if err != nil {
		h.writeRegistryError(w, err, "query")
		return
	}
	for i := range regs {
		regs[i] = h.registryWithState(regs[i])
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"registries": regs})
}

// registryFromPath loads the connection the path names, writing the refusal
// itself.
func (h *Handlers) registryFromPath(w http.ResponseWriter, r *http.Request) (schemas.Registry, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid registry id")
		return schemas.Registry{}, false
	}
	reg, err := h.Schemas.GetRegistry(r.Context(), middleware.OrgID(r), id)
	if err != nil {
		h.writeRegistryError(w, err, "query")
		return reg, false
	}
	return reg, true
}

func decodeRegistry(w http.ResponseWriter, r *http.Request, into any) bool {
	// A document takes more room inside a JSON string than as a file.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*schemas.MaxRegistryDocument)).Decode(into); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

// checkDocument refuses an uploaded document that is not a registry, while
// the person who picked the file is there to pick another.
func checkDocument(in schemas.RegistryInput) error {
	if in.Document == nil {
		return nil
	}
	if _, err := xregistry.DocumentGroups([]byte(*in.Document)); err != nil {
		return errors.Join(schemas.ErrValidation, err)
	}
	return nil
}

func registryAudit(in schemas.RegistryInput) map[string]any {
	groups := any("all")
	if len(in.Groups) > 0 {
		groups = in.Groups
	}
	return map[string]any{"name": in.Name, "source": in.Source, "url": in.URL, "auth": in.Auth, "groups": groups, "secret_changed": in.Secret != nil && *in.Secret != ""}
}

// createSchemaRegistry: POST /api/v1/settings/schema-registries (admin, not
// demo). The first sync starts at once.
func (h *Handlers) createSchemaRegistry(w http.ResponseWriter, r *http.Request) {
	var body schemas.RegistryInput
	if !decodeRegistry(w, r, &body) {
		return
	}
	in, err := body.Normalize(nil)
	if err == nil {
		err = checkDocument(in)
	}
	if err != nil {
		h.writeRegistryError(w, err, "save")
		return
	}
	reg, err := h.Schemas.CreateRegistry(r.Context(), middleware.OrgID(r), in)
	if err != nil {
		h.writeRegistryError(w, err, "save")
		return
	}
	h.SchemaRegistries.Ask(reg.ID)
	h.recordAudit(r, "schema_registry.created", "schema_registry", reg.ID.String(), registryAudit(in))
	httpserver.WriteJSON(w, http.StatusCreated, h.registryWithState(reg))
}

// updateSchemaRegistry: PUT /api/v1/settings/schema-registries/{id} (admin,
// not demo). secret and document stay as they are when left out.
func (h *Handlers) updateSchemaRegistry(w http.ResponseWriter, r *http.Request) {
	reg, ok := h.registryFromPath(w, r)
	if !ok {
		return
	}
	var body schemas.RegistryInput
	if !decodeRegistry(w, r, &body) {
		return
	}
	in, err := body.Normalize(&reg)
	if err == nil {
		err = checkDocument(in)
	}
	if err != nil {
		h.writeRegistryError(w, err, "save")
		return
	}
	if reg, err = h.Schemas.UpdateRegistry(r.Context(), middleware.OrgID(r), reg.ID, in); err != nil {
		h.writeRegistryError(w, err, "save")
		return
	}
	h.SchemaRegistries.Ask(reg.ID)
	h.recordAudit(r, "schema_registry.updated", "schema_registry", reg.ID.String(), registryAudit(in))
	httpserver.WriteJSON(w, http.StatusOK, h.registryWithState(reg))
}

// deleteSchemaRegistry: DELETE /api/v1/settings/schema-registries/{id}
// (admin, not demo)
//
// The schemas nothing uses go with it. kept counts the ones that stay.
func (h *Handlers) deleteSchemaRegistry(w http.ResponseWriter, r *http.Request) {
	reg, ok := h.registryFromPath(w, r)
	if !ok {
		return
	}
	kept, err := h.Schemas.DeleteRegistry(r.Context(), middleware.OrgID(r), reg.ID)
	if err != nil {
		h.writeRegistryError(w, err, "delete")
		return
	}
	h.recordAudit(r, "schema_registry.deleted", "schema_registry", reg.ID.String(), map[string]any{"name": reg.Name, "schemas_kept": kept})
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"kept": kept})
}

// syncSchemaRegistry: POST /api/v1/settings/schema-registries/{id}/sync
// (admin, not demo)
//
// Answers before the sync is done: the list says when it is.
func (h *Handlers) syncSchemaRegistry(w http.ResponseWriter, r *http.Request) {
	reg, ok := h.registryFromPath(w, r)
	if !ok {
		return
	}
	h.SchemaRegistries.Ask(reg.ID)
	httpserver.WriteJSON(w, http.StatusAccepted, h.registryWithState(reg))
}

// schemaRegistryGroups: POST /api/v1/settings/schema-registries/groups
// (admin, not demo)
//
// Body: a connection as it would be saved, with the id of the one it would
// change. Lists the registry's groups without saving anything: the choice
// for the form, and the test of the address and the credential.
func (h *Handlers) schemaRegistryGroups(w http.ResponseWriter, r *http.Request) {
	var body struct {
		schemas.RegistryInput
		ID *uuid.UUID `json:"id"`
	}
	if !decodeRegistry(w, r, &body) {
		return
	}
	var prev *schemas.Registry
	if body.ID != nil {
		reg, err := h.Schemas.GetRegistry(r.Context(), middleware.OrgID(r), *body.ID)
		if err != nil {
			h.writeRegistryError(w, err, "query")
			return
		}
		prev = &reg
	}
	if strings.TrimSpace(body.Name) == "" {
		body.Name = "new"
	}
	in, err := body.Normalize(prev)
	if err != nil {
		h.writeRegistryError(w, err, "query")
		return
	}
	var groups []xregistry.Group
	if in.Source == schemas.RegistryUpload {
		var doc []byte
		if in.Document != nil {
			doc = []byte(*in.Document)
		} else if doc, err = h.Schemas.RegistryDocument(r.Context(), middleware.OrgID(r), prev.ID); err != nil {
			h.writeRegistryError(w, err, "query")
			return
		}
		groups, err = xregistry.DocumentGroups(doc)
	} else {
		ctx, cancel := context.WithTimeout(r.Context(), registryTryLimit)
		defer cancel()
		from := schemas.Registry{}
		if prev != nil {
			from = *prev
		}
		groups, err = h.SchemaRegistries.Client.Groups(ctx, from.WithInput(in))
	}
	if err != nil {
		// The registry's fault, or the address: said as it is.
		httpserver.WriteError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"groups": groups})
}

// RecordRegistrySync writes a sync that changed the catalogue to the audit
// log. There is no request behind it, so the job is the actor.
func (h *Handlers) RecordRegistrySync(ctx context.Context, orgID uuid.UUID, reg schemas.Registry, res schemas.SyncResult) {
	meta := map[string]any{"name": reg.Name, "added": res.Added, "changed": res.Changed, "removed": res.Removed}
	const action, target = "schema_registry.synced", "schema_registry"
	h.emitConfigEvent(ctx, orgID, action, target, reg.ID.String(), meta)
	if h.Audit == nil || !h.featureEntitled(license.FeatureAuditLog) {
		return
	}
	if err := h.Audit.Record(ctx, audit.Entry{
		OrgID: orgID, ActorName: "Schema registry sync", Action: action, TargetType: target, TargetID: reg.ID.String(), Metadata: meta,
	}); err != nil {
		h.Logger.Warn("audit record failed", "err", err, "action", action)
	}
}
