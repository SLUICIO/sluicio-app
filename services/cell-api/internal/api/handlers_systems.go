// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Systems — first-class entities (docs/systems.md phase 2). A system is an
// instance of a system type that spans member services. The "mark as system"
// flag on a service attaches it to a system for its kind (find-or-create), so
// the flag flow keeps the entity layer populated. Visibility: a user sees a
// system if they can see at least one of its members (or it has none).

package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sluicio/sluicio-app/pkg/httpserver"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/catalog"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/identity"
)

// putServiceSystem: PUT /api/v1/services/{name}/system  (writer+)
// Body: { "is_system": bool, "system_kind": "rabbitmq" }. Marks/unmarks the
// service as a system; marking attaches it to a system entity for its kind.
func (h *Handlers) putServiceSystem(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "service name is required")
		return
	}
	var req struct {
		IsSystem   bool   `json:"is_system"`
		SystemKind string `json:"system_kind"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	kind := strings.ToLower(strings.TrimSpace(req.SystemKind))
	if !req.IsSystem {
		kind = ""
	}
	if err := h.Catalog.SetServiceSystem(r.Context(), middleware.OrgID(r), name, req.IsSystem, kind); err != nil {
		if h.refusedByEntityLimit(w, err) {
			return
		}
		h.Logger.Error("set service system failed", "err", err, "service", name)
		httpserver.WriteError(w, http.StatusInternalServerError, "save failed")
		return
	}
	h.recordAudit(r, "service_system.set", "service", name, map[string]any{"is_system": req.IsSystem, "system_kind": kind})
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"service_name": name,
		"is_system":    req.IsSystem,
		"system_kind":  kind,
	})
}

// visibleServiceChecker resolves the request's visible-service predicate once
// (admins / wildcard see all).
func (h *Handlers) visibleServiceChecker(r *http.Request) (func(string) bool, bool, error) {
	ref, restricted := h.visibilityMember(r)
	if !restricted {
		return func(string) bool { return true }, true, nil
	}
	visible, wildcard, err := h.Identity.ResolveVisibleServiceSetMember(r.Context(), ref, middleware.Principal(r).OrgID, h.integrationExpander, h.systemExpander, h.serviceUniverse)
	if err != nil {
		return nil, false, err
	}
	if wildcard {
		return func(string) bool { return true }, true, nil
	}
	return func(n string) bool { _, ok := visible[n]; return ok }, false, nil
}

type systemDTO struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	TypeKey     string   `json:"type_key"`
	Description string   `json:"description"`
	Members     []string `json:"members"`
	MemberCount int      `json:"member_count"`
	// Status is the rollup of member health ("ok"/"errors"/"unhealthy"/"quiet").
	Status string `json:"status,omitempty"`
	// DocsURL is the reference page for this system's TYPE, when the type
	// has one. Carried on the system (not just the type catalogue) so an
	// agent looking at a specific broker can cite the docs without a
	// second lookup. Empty for custom types.
	DocsURL string `json:"docs_url,omitempty"`
	// BadgePublic: this system exposes a public status badge.
	BadgePublic bool `json:"badge_public"`
}

func systemToDTO(sy catalog.System) systemDTO {
	if sy.Members == nil {
		sy.Members = []string{}
	}
	return systemDTO{
		ID: sy.ID.String(), Name: sy.Name, TypeKey: sy.TypeKey, Description: sy.Description,
		Members: sy.Members, MemberCount: len(sy.Members),
		DocsURL: docsURLForSystemType(sy.TypeKey),
	}
}

// systemWithBadge is systemToDTO plus the public-badge flag, which only
// the detail view reports.
func systemWithBadge(sy catalog.System) systemDTO {
	dto := systemToDTO(sy)
	dto.BadgePublic = sy.BadgePublic
	return dto
}

// listSystems: GET /api/v1/systems — system entities, visibility-filtered.
func (h *Handlers) listSystems(w http.ResponseWriter, r *http.Request) {
	orgID := middleware.OrgID(r)
	systems, err := h.Catalog.ListSystems(r.Context(), orgID)
	if err != nil {
		h.Logger.Error("list systems failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	canSee, all, err := h.visibleServiceChecker(r)
	if err != nil {
		h.Logger.Error("list systems: visibility failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	// Member health for the rollup status (serviceSummaries is visibility-safe).
	statusByName := map[string]string{}
	if summaries, serr := h.serviceSummaries(r, ParseRange(r, time.Hour)); serr == nil {
		for _, s := range summaries {
			statusByName[s.ServiceName] = s.Status
		}
	}
	// A check bound to the system itself makes it unhealthy on its own —
	// "the cluster is unhealthy" must not depend on some individual
	// broker also looking unhealthy.
	firingSystems, fsErr := h.Alerts.FiringHealthSystems(r.Context(), middleware.OrgID(r))
	if fsErr != nil {
		h.Logger.Warn("firing health systems failed", "err", fsErr)
		firingSystems = map[uuid.UUID]bool{}
	}
	// Systems that are watched at all. Without this, a system whose health
	// is defined ENTIRELY by its own checks — no members, because one
	// service emits several systems' telemetry — rolled up over an empty
	// member list and read "quiet", i.e. unmonitored, when its checks were
	// passing. Quiet should mean nothing is watching, not that everything
	// is fine.
	checkedSystems, csErr := h.Alerts.SystemsWithHealthChecks(r.Context(), middleware.OrgID(r))
	if csErr != nil {
		h.Logger.Warn("systems with health checks failed", "err", csErr)
		checkedSystems = map[uuid.UUID]bool{}
	}
	out := make([]systemDTO, 0, len(systems))
	for _, sy := range systems {
		vis := make([]string, 0, len(sy.Members))
		statuses := make([]string, 0, len(sy.Members))
		for _, m := range sy.Members {
			if canSee(m) {
				vis = append(vis, m)
				if st, ok := statusByName[m]; ok {
					statuses = append(statuses, st)
				}
			}
		}
		// Hide systems the caller can see no member of — INCLUDING the
		// memberless ones (issue #32).
		//
		// The old rule showed an empty system to everybody, on the
		// reasoning that there is no telemetry behind it to leak and
		// that hiding it would keep a freshly created system from the
		// person who made it. Both halves turned out to be wrong.
		//
		// The NAME leaks, and names describe the estate: a reader scoped
		// to one integration could enumerate every system in the cell and
		// read what each is called. And the creator it protected is an
		// admin or an editor — an admin is unrestricted here anyway, so
		// the carve-out was covering a case that did not need it while
		// opening one that did.
		//
		// Nothing ties a memberless system to any scope, so under
		// deny-by-default there is no basis on which to show it. If
		// somebody should see one, the answer is a policy rather than a
		// hole.
		if !all && len(vis) == 0 {
			continue
		}
		dto := systemToDTO(sy)
		dto.Members, dto.MemberCount = vis, len(vis)
		dto.Status = systemRollupStatus(statuses, checkedSystems[sy.ID], firingSystems[sy.ID])
		out = append(out, dto)
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"systems": out})
}

// getSystem: GET /api/v1/systems/{id} — the system + its member services as
// summaries (with health), visibility-filtered.
func (h *Handlers) getSystem(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid id")
		return
	}
	orgID := middleware.OrgID(r)
	sy, ok, err := h.Catalog.GetSystem(r.Context(), orgID, id)
	if err != nil {
		h.Logger.Error("get system failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	if !ok {
		httpserver.WriteError(w, http.StatusNotFound, "system not found")
		return
	}
	canSee, all, err := h.visibleServiceChecker(r)
	if err != nil {
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	memberSet := make(map[string]struct{}, len(sy.Members))
	visibleMembers := 0
	for _, m := range sy.Members {
		memberSet[m] = struct{}{}
		if canSee(m) {
			visibleMembers++
		}
	}
	// Same rule as the list and the shared gates (issue #32): a
	// restricted caller sees a system only through a member they can
	// see, memberless ones included. The three had drifted — the list
	// hid it and the deep link served it, which is the worst pairing
	// available: it looks fixed and is not.
	if !all && visibleMembers == 0 {
		httpserver.WriteError(w, http.StatusNotFound, "system not found")
		return
	}
	// Member health: serviceSummaries is already visibility-filtered.
	tr := ParseRange(r, time.Hour)
	summaries, err := h.serviceSummaries(r, tr)
	if err != nil {
		h.Logger.Error("get system: summaries failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	members := make([]ServiceSummary, 0, len(sy.Members))
	statuses := make([]string, 0, len(sy.Members))
	for _, s := range summaries {
		if _, ok := memberSet[s.ServiceName]; ok {
			members = append(members, s)
			statuses = append(statuses, s.Status)
		}
	}
	// The detail view returned NO status at all, so the page fell back to
	// "quiet" while the list — computing it properly — said unhealthy. Two
	// pages about the same system disagreeing is worse than either being
	// wrong on its own: there is no way to tell which to believe.
	//
	// Same rollup as listSystems, deliberately via the shared function so
	// the two cannot drift again.
	firingSystems, fsErr := h.Alerts.FiringHealthSystems(r.Context(), orgID)
	if fsErr != nil {
		h.Logger.Warn("get system: firing health systems failed", "err", fsErr)
		firingSystems = map[uuid.UUID]bool{}
	}
	checkedSystems, csErr := h.Alerts.SystemsWithHealthChecks(r.Context(), orgID)
	if csErr != nil {
		h.Logger.Warn("get system: systems with health checks failed", "err", csErr)
		checkedSystems = map[uuid.UUID]bool{}
	}
	dto := systemWithBadge(sy)
	dto.Status = systemRollupStatus(statuses, checkedSystems[id], firingSystems[id])
	// A service marked as a system brings its links along: the system
	// shows its own links and those of its visible members.
	links, memberLinks := h.systemLinks(r, id, canSee)
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"window":       tr.Window(),
		"can_manage":   h.canManageSystem(r, id),
		"system":       dto,
		"members":      members,
		"links":        links,
		"member_links": memberLinks,
	})
}

type systemInput struct {
	Name        string `json:"name"`
	TypeKey     string `json:"type_key"`
	Description string `json:"description"`
}

// createSystem: POST /api/v1/systems  (writer+)
func (h *Handlers) createSystem(w http.ResponseWriter, r *http.Request) {
	var in systemInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid body")
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "name is required")
		return
	}
	sy, err := h.Catalog.CreateSystem(r.Context(), middleware.OrgID(r), name, strings.ToLower(strings.TrimSpace(in.TypeKey)), strings.TrimSpace(in.Description))
	if err != nil {
		if h.refusedByEntityLimit(w, err) {
			return
		}
		if isUniqueViolation(err) {
			httpserver.WriteError(w, http.StatusConflict, "a system with that name already exists")
			return
		}
		h.Logger.Error("create system failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "create failed")
		return
	}
	h.recordAudit(r, "system.created", "system", sy.ID.String(), map[string]any{"name": sy.Name, "type_key": sy.TypeKey})
	httpserver.WriteJSON(w, http.StatusCreated, systemToDTO(sy))
}

// updateSystem: PUT /api/v1/systems/{id}  (writer+)
func (h *Handlers) updateSystem(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var in systemInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid body")
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "name is required")
		return
	}
	sy, ok, err := h.Catalog.UpdateSystem(r.Context(), middleware.OrgID(r), id, name, strings.ToLower(strings.TrimSpace(in.TypeKey)), strings.TrimSpace(in.Description))
	if err != nil {
		if isUniqueViolation(err) {
			httpserver.WriteError(w, http.StatusConflict, "a system with that name already exists")
			return
		}
		h.Logger.Error("update system failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "update failed")
		return
	}
	if !ok {
		httpserver.WriteError(w, http.StatusNotFound, "system not found")
		return
	}
	h.recordAudit(r, "system.updated", "system", sy.ID.String(), map[string]any{"name": sy.Name})
	httpserver.WriteJSON(w, http.StatusOK, systemToDTO(sy))
}

// deleteSystem: DELETE /api/v1/systems/{id}  (writer+)
func (h *Handlers) deleteSystem(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid id")
		return
	}
	// The health checks bound to the system go with it, in the same
	// transaction (see catalog.DeleteSystem).
	checks, err := h.Catalog.DeleteSystem(r.Context(), middleware.OrgID(r), id)
	if err != nil {
		if err == catalog.ErrSystemNotFound {
			httpserver.WriteError(w, http.StatusNotFound, "system not found")
			return
		}
		h.Logger.Error("delete system failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "delete failed")
		return
	}
	// Shares point at this system without an FK — clear them.
	if err := h.Identity.DeleteSharesForResource(r.Context(), middleware.OrgID(r), identity.ShareSystem, id); err != nil {
		h.Logger.Warn("delete system: clear shares failed", "err", err)
	}
	for _, c := range checks {
		h.recordAudit(r, "alert_rule.deleted", "alert_rule", c.ID.String(), map[string]any{
			"name": c.Name, "deleted_with": "system", "system_id": id.String(),
		})
	}
	h.recordAudit(r, "system.deleted", "system", id.String(), map[string]any{"health_checks_deleted": len(checks)})
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "health_checks_deleted": len(checks)})
}

// systemDeleteImpact: GET /api/v1/systems/{id}/delete-impact
//
// What deleting the system would take with it; see
// integrationDeleteImpact for why the count is unfiltered.
func (h *Handlers) systemDeleteImpact(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid id")
		return
	}
	n, err := h.Catalog.CountSystemChecks(r.Context(), middleware.OrgID(r), id)
	if err != nil {
		h.Logger.Error("system delete impact failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"health_checks": n})
}

// attachSystemService: POST /api/v1/systems/{id}/services  (writer+)
// Body: { "service_name": "..." }
func (h *Handlers) attachSystemService(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid id")
		return
	}
	var req struct {
		ServiceName string `json:"service_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid body")
		return
	}
	name := strings.TrimSpace(req.ServiceName)
	// Scoped manage: attaching pulls a service into this system's blast
	// radius — the service itself must be in the caller's managed set.
	if name != "" && !h.canManageService(r, name) {
		httpserver.WriteError(w, http.StatusForbidden, "that service is outside your managed scope")
		return
	}
	if name == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "service_name is required")
		return
	}
	if !h.canSeeService(r, name) {
		httpserver.WriteError(w, http.StatusForbidden, "not allowed")
		return
	}
	ok, err := h.Catalog.AttachService(r.Context(), middleware.OrgID(r), id, name)
	if err != nil {
		h.Logger.Error("attach service failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "attach failed")
		return
	}
	if !ok {
		httpserver.WriteError(w, http.StatusNotFound, "system or service not found")
		return
	}
	h.recordAudit(r, "system_service.attached", "system", id.String(), map[string]any{"service_name": name})
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"attached": true})
}

// detachSystemService: DELETE /api/v1/systems/{id}/services/{name}  (writer+)
func (h *Handlers) detachSystemService(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid id")
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "service name is required")
		return
	}
	ok, err := h.Catalog.DetachService(r.Context(), middleware.OrgID(r), id, name)
	if err != nil {
		h.Logger.Error("detach service failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "detach failed")
		return
	}
	if !ok {
		httpserver.WriteError(w, http.StatusNotFound, "service not a member of this system")
		return
	}
	h.recordAudit(r, "system_service.detached", "system", id.String(), map[string]any{"service_name": name})
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"detached": true})
}

// canSeeSystem: a user can see a system if it has a member they can see.
//
// A memberless system is visible only to an unrestricted caller (issue
// #32). It used to be visible to everyone, which let a reader scoped to
// one integration enumerate every system in the cell by name — see
// listSystems for why the "no telemetry to leak" reasoning did not hold.
func (h *Handlers) canSeeSystem(r *http.Request, sy catalog.System) bool {
	canSee, all, err := h.visibleServiceChecker(r)
	if err != nil {
		return false
	}
	if all {
		return true
	}
	if len(sy.Members) == 0 {
		return false
	}
	for _, m := range sy.Members {
		if canSee(m) {
			return true
		}
	}
	return false
}

// getSystemMetadata: GET /api/v1/systems/{id}/metadata — the fields that apply
// to this system's type + its saved values (keyed by field key).
func (h *Handlers) getSystemMetadata(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid id")
		return
	}
	orgID := middleware.OrgID(r)
	sy, ok, err := h.Catalog.GetSystem(r.Context(), orgID, id)
	if err != nil {
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	if !ok || !h.canSeeSystem(r, sy) {
		httpserver.WriteError(w, http.StatusNotFound, "system not found")
		return
	}
	fields, err := h.Metadata.SystemFields(r.Context(), orgID, sy.TypeKey)
	if err != nil {
		h.Logger.Error("system metadata: fields failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	vals, err := h.Metadata.SystemValues(r.Context(), id)
	if err != nil {
		h.Logger.Error("system metadata: values failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"fields":          fields,
		"metadata_values": remapByKey(fields, vals),
	})
}

// putSystemMetadata: PUT /api/v1/systems/{id}/metadata  (writer+)
func (h *Handlers) putSystemMetadata(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid id")
		return
	}
	orgID := middleware.OrgID(r)
	sy, ok, err := h.Catalog.GetSystem(r.Context(), orgID, id)
	if err != nil {
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	if !ok || !h.canSeeSystem(r, sy) {
		httpserver.WriteError(w, http.StatusNotFound, "system not found")
		return
	}
	values, err := decodeValueMap(r)
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := h.Metadata.SetSystemValues(r.Context(), orgID, id, sy.TypeKey, values); err != nil {
		if writeMetadataValidationError(w, err) {
			return
		}
		h.Logger.Error("set system metadata failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "save failed")
		return
	}
	h.recordAudit(r, "system_metadata.updated", "system", id.String(), nil)
	fields, _ := h.Metadata.SystemFields(r.Context(), orgID, sy.TypeKey)
	vals, _ := h.Metadata.SystemValues(r.Context(), id)
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"fields":          fields,
		"metadata_values": remapByKey(fields, vals),
	})
}

// applySystemTemplateAll: POST /api/v1/systems/{id}/apply-template  (writer+)
// Applies the system type's starter checks to every member service. Body:
// { channel_ids?: [] }. A system-level convenience over the per-service apply.
func (h *Handlers) applySystemTemplateAll(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid id")
		return
	}
	orgID := middleware.OrgID(r)
	sy, ok, err := h.Catalog.GetSystem(r.Context(), orgID, id)
	if err != nil {
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	if !ok || !h.canSeeSystem(r, sy) {
		httpserver.WriteError(w, http.StatusNotFound, "system not found")
		return
	}
	var body struct {
		ChannelIDs []string `json:"channel_ids"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	channels := parseChannelIDList(body.ChannelIDs)

	tmpl, has, terr := h.templateByKind(r.Context(), orgID, sy.TypeKey)
	if terr != nil {
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	if !has || len(tmpl.Checks) == 0 {
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{
			"type_key": sy.TypeKey, "members": 0, "created": 0, "updated": 0, "skipped": 0,
			"message": "no template for this system's type",
		})
		return
	}
	created, updated, skipped, applied := 0, 0, 0, 0
	for _, m := range sy.Members {
		if !h.canSeeService(r, m) {
			continue
		}
		c, u, s, aerr := h.createTemplateChecks(r, orgID, m, tmpl.Checks, channels)
		if aerr != nil {
			h.Logger.Error("apply system template: member failed", "err", aerr, "service", m)
			continue
		}
		created, updated, skipped, applied = created+c, updated+u, skipped+s, applied+1
	}
	h.recordAudit(r, "system_template.applied", "system", id.String(), map[string]any{"type_key": sy.TypeKey})
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"type_key": sy.TypeKey, "members": applied,
		"created": created, "updated": updated, "skipped": skipped,
	})
}

// systemRollupStatus combines a system's member health with the checks
// bound to the system itself.
//
// An enabled check that is not firing is a positive signal, so it lifts
// "quiet" (nothing is watching) to "ok" (watched, and fine). Without that
// step a system whose health is defined ENTIRELY by its own checks — no
// members, because one service emits several systems' telemetry — read as
// unmonitored while its checks were passing.
//
// It does not paper over members: an unhealthy member keeps the system
// unhealthy whatever its checks say. A FIRING system check outranks
// everything, which is the point of binding a check to the cluster rather
// than to one broker.
func systemRollupStatus(memberStatuses []string, hasChecks, firing bool) string {
	st := aggregateStatus(memberStatuses)
	if st == "quiet" && hasChecks {
		st = "ok"
	}
	if firing {
		st = "unhealthy"
	}
	return st
}
