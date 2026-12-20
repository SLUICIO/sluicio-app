// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/identity"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/sluicio/sluicio-app/pkg/httpserver"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/demand"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/integrations"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/messageviews"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/tracecompletion"
)

// MessageViewWire is the JSON shape returned to the frontend. It
// mirrors the SavedView interface in the FilterEditor: id, name,
// filters[], plus presentation hints (mine, pinned, lastEditedAt,
// resultCount, scope) and who sees and manages it (visibility, groupId,
// canManage).
type MessageViewWire struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Mine        bool   `json:"mine"`
	Pinned      bool   `json:"pinned"`
	// Shared is false for a private view; kept for clients that predate
	// Visibility.
	Shared     bool                    `json:"shared"`
	Visibility messageviews.Visibility `json:"visibility"`
	// GroupID is the team of a team view.
	GroupID   string                `json:"groupId,omitempty"`
	GroupName string                `json:"groupName,omitempty"`
	CanManage bool                  `json:"canManage"`
	Filters   []messageviews.Filter `json:"filters"`
	// Scope is always emitted (even when empty) so the frontend can
	// safely read view.scope.integrationId without checking presence.
	Scope messageviews.Scope `json:"scope"`
	// MessageColumns is this view's own column set, absent when the
	// view has no opinion and inherits the integration's. Absent and
	// empty are DIFFERENT and both round-trip.
	MessageColumns *json.RawMessage `json:"messageColumns,omitempty"`
	ResultCount    *int64           `json:"resultCount,omitempty"`
	LastEditedAt   time.Time        `json:"lastEditedAt"`
	CreatedAt      time.Time        `json:"createdAt"`
	UpdatedAt      time.Time        `json:"updatedAt"`
}

// validateScope enforces the shape of a scope object on inbound
// requests: integration IDs must parse as UUIDs (the migration column
// is UUID-typed), service IDs are bounded in length. The store also
// silently drops malformed UUIDs, but rejecting at the API boundary
// gives the caller a clear 400 instead of a quiet drop to NULL.
func validateScope(s messageviews.Scope) error {
	if s.IntegrationID != "" {
		if _, err := uuid.Parse(s.IntegrationID); err != nil {
			return errors.New("scope.integrationId must be a UUID")
		}
	}
	if len(s.ServiceID) > 256 {
		return errors.New("scope.serviceId is too long")
	}
	return nil
}

// normalizeViewColumns validates and normalises a view's column set,
// so a view and an integration cannot disagree about what a column set
// is. Without it a view could store a key with no label and render a
// blank heading — the integration path has normalised since day one,
// and two paths to the same stored shape must apply the same rules.
//
// nil in, nil out: the view is inheriting, and there is nothing to
// check. An explicit empty list stays empty — that is a decision.
func normalizeViewColumns(raw *json.RawMessage) (*json.RawMessage, error) {
	if raw == nil {
		return nil, nil
	}
	var cols []integrations.MessageColumn
	if err := json.Unmarshal(*raw, &cols); err != nil {
		return nil, errors.New("messageColumns must be an array of {kind,key,label}")
	}
	normalized, err := integrations.NormalizeMessageColumns(cols)
	if err != nil {
		return nil, err
	}
	if normalized == nil {
		normalized = []integrations.MessageColumn{}
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return nil, err
	}
	out := json.RawMessage(encoded)
	return &out, nil
}

func toWire(v messageviews.View) MessageViewWire {
	var group string
	if v.GroupID != nil {
		group = v.GroupID.String()
	}
	return MessageViewWire{
		ID:             v.ID.String(),
		Name:           v.Name,
		Description:    v.Description,
		Mine:           v.Mine,
		Pinned:         v.Pinned,
		Shared:         v.Shared,
		Visibility:     v.Visibility,
		GroupID:        group,
		GroupName:      v.GroupName,
		CanManage:      v.CanManage,
		Filters:        v.Filters,
		Scope:          v.Scope,
		MessageColumns: v.MessageColumns,
		ResultCount:    v.ResultCount,
		LastEditedAt:   v.LastEditedAt,
		CreatedAt:      v.CreatedAt,
		UpdatedAt:      v.UpdatedAt,
	}
}

// viewAccess snapshots, once per request, what decides which saved
// views the caller sees and manages: a private view is its owner's
// alone, whatever their role, and team and org-wide views follow the
// same rule as dashboards (canSeeTeamScoped, canManageTeamScoped).
type viewAccess struct {
	all         bool // no-auth dev mode: everything visible and manageable
	caller      *uuid.UUID
	orgWrite    bool
	scopeCapped bool
	roles       map[uuid.UUID]identity.Role
}

func (h *Handlers) messageViewAccess(r *http.Request) viewAccess {
	if h.AuthMW == nil {
		return viewAccess{all: true}
	}
	orgWrite, capped, roles := h.dashboardAccessCtx(r)
	return viewAccess{
		caller:      middleware.Principal(r).UserID,
		orgWrite:    orgWrite,
		scopeCapped: capped,
		roles:       roles,
	}
}

func (a viewAccess) owns(v messageviews.View) bool {
	return a.caller != nil && v.OwnerUserID != nil && *v.OwnerUserID == *a.caller
}

func (a viewAccess) canSee(v messageviews.View) bool {
	if a.all {
		return true
	}
	if v.Visibility == messageviews.VisibilityPrivate {
		return a.owns(v)
	}
	return canSeeTeamScoped(v.GroupID, a.orgWrite, a.roles)
}

func (a viewAccess) canManage(v messageviews.View) bool {
	if a.all {
		return true
	}
	if v.Visibility == messageviews.VisibilityPrivate {
		return a.owns(v)
	}
	return canManageTeamScoped(v.GroupID, a.orgWrite, a.scopeCapped, a.roles)
}

// stamp fills the per-caller fields of a view the caller can see.
func (a viewAccess) stamp(v messageviews.View) messageviews.View {
	v.Mine = a.owns(v)
	v.CanManage = a.canManage(v)
	return v
}

// listMessageViews: GET /api/v1/message-views
//
// Returns the views visible to the CALLER: their own private views,
// their teams' views and the org-wide ones.
func (h *Handlers) listMessageViews(w http.ResponseWriter, r *http.Request) {
	views, err := h.MessageViews.List(r.Context(), middleware.OrgID(r), nil)
	if err != nil {
		h.Logger.Error("list message views failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	access := h.messageViewAccess(r)
	out := make([]MessageViewWire, 0, len(views))
	for _, v := range views {
		if !access.canSee(v) {
			continue
		}
		out = append(out, toWire(access.stamp(v)))
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"views": out})
}

// loadVisibleView fetches a view and answers 404 when the caller may not
// see it, so someone else's private view reads as nonexistent.
func (h *Handlers) loadVisibleView(w http.ResponseWriter, r *http.Request, access viewAccess) (messageviews.View, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid view id")
		return messageviews.View{}, false
	}
	v, err := h.MessageViews.Get(r.Context(), middleware.OrgID(r), id, nil)
	if errors.Is(err, messageviews.ErrNotFound) || (err == nil && !access.canSee(v)) {
		httpserver.WriteError(w, http.StatusNotFound, "view not found")
		return messageviews.View{}, false
	}
	if err != nil {
		h.Logger.Error("get message view failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return messageviews.View{}, false
	}
	return v, true
}

// requireManageView loads a view the caller may see and enforces the
// manage rule.
func (h *Handlers) requireManageView(w http.ResponseWriter, r *http.Request, access viewAccess) (messageviews.View, bool) {
	v, ok := h.loadVisibleView(w, r, access)
	if !ok {
		return v, false
	}
	if !access.canManage(v) {
		httpserver.WriteError(w, http.StatusForbidden, "you don't manage this view")
		return v, false
	}
	return v, true
}

// getMessageView: GET /api/v1/message-views/{id}
func (h *Handlers) getMessageView(w http.ResponseWriter, r *http.Request) {
	access := h.messageViewAccess(r)
	v, ok := h.loadVisibleView(w, r, access)
	if !ok {
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, toWire(access.stamp(v)))
}

// createMessageView: POST /api/v1/message-views
//
// Anyone may save a private view, a viewer included: it is theirs and
// nobody else sees it. A team view needs an editor role in that team
// (or an org editor), an org-wide view an org editor, as for dashboards.
func (h *Handlers) createMessageView(w http.ResponseWriter, r *http.Request) {
	var req messageviews.CreateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "name is required")
		return
	}
	if len(req.Name) > 200 {
		httpserver.WriteError(w, http.StatusBadRequest, "name is too long")
		return
	}
	if err := validateScope(req.Scope); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Visibility == "" {
		req.Visibility = messageviews.VisibilityPrivate
		if req.Shared {
			req.Visibility = messageviews.VisibilityOrg
		}
	}
	access := h.messageViewAccess(r)
	switch req.Visibility {
	case messageviews.VisibilityPrivate:
		req.GroupID = nil
		if !access.all && access.caller == nil {
			httpserver.WriteError(w, http.StatusBadRequest, "a private view needs a signed-in user")
			return
		}
	case messageviews.VisibilityOrg:
		req.GroupID = nil
		if !access.all && !access.orgWrite {
			httpserver.WriteError(w, http.StatusForbidden, "org-wide views require an org-wide editor role")
			return
		}
	case messageviews.VisibilityTeam:
		if req.GroupID == nil {
			httpserver.WriteError(w, http.StatusBadRequest, "a team view needs a team")
			return
		}
		if !access.all && !canManageTeamScoped(req.GroupID, access.orgWrite, access.scopeCapped, access.roles) {
			httpserver.WriteError(w, http.StatusForbidden, "you need an editor role in that team")
			return
		}
		// The team must exist in the caller's org (the foreign key alone
		// would answer 500).
		if _, err := h.Identity.GetGroup(r.Context(), middleware.OrgID(r), *req.GroupID); err != nil {
			httpserver.WriteError(w, http.StatusBadRequest, "unknown team")
			return
		}
	default:
		httpserver.WriteError(w, http.StatusBadRequest, "visibility must be private, team or org")
		return
	}
	cols, err := normalizeViewColumns(req.MessageColumns)
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.MessageColumns = cols
	v, err := h.MessageViews.Create(r.Context(), middleware.OrgID(r), access.caller, req)
	if err != nil {
		// Surface validation errors as 400 — they come from
		// messageviews.ValidateAll.
		if strings.HasPrefix(err.Error(), "filter[") {
			httpserver.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		h.Logger.Error("create message view failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "create failed")
		return
	}
	httpserver.WriteJSON(w, http.StatusCreated, toWire(access.stamp(v)))
}

// updateMessageView: PUT /api/v1/message-views/{id}
//
// Who sees the view is fixed at create, like a dashboard's team.
func (h *Handlers) updateMessageView(w http.ResponseWriter, r *http.Request) {
	access := h.messageViewAccess(r)
	existing, ok := h.requireManageView(w, r, access)
	if !ok {
		return
	}
	var req messageviews.UpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "name is required")
		return
	}
	if len(req.Name) > 200 {
		httpserver.WriteError(w, http.StatusBadRequest, "name is too long")
		return
	}
	if err := validateScope(req.Scope); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	cols, err := normalizeViewColumns(req.MessageColumns)
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.MessageColumns = cols
	v, err := h.MessageViews.Update(r.Context(), middleware.OrgID(r), existing.ID, nil, req)
	if errors.Is(err, messageviews.ErrNotFound) {
		httpserver.WriteError(w, http.StatusNotFound, "view not found")
		return
	}
	if err != nil {
		if strings.HasPrefix(err.Error(), "filter[") {
			httpserver.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
		h.Logger.Error("update message view failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "update failed")
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, toWire(access.stamp(v)))
}

// deleteMessageView: DELETE /api/v1/message-views/{id}
func (h *Handlers) deleteMessageView(w http.ResponseWriter, r *http.Request) {
	access := h.messageViewAccess(r)
	existing, ok := h.requireManageView(w, r, access)
	if !ok {
		return
	}
	err := h.MessageViews.Delete(r.Context(), middleware.OrgID(r), existing.ID)
	if errors.Is(err, messageviews.ErrNotFound) {
		httpserver.WriteError(w, http.StatusNotFound, "view not found")
		return
	}
	if err != nil {
		h.Logger.Error("delete message view failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "delete failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// MessageFieldDescriptor is one entry returned by /messages/fields. It
// tells the frontend FieldPicker what fields the search engine
// understands, which operators each accepts, and (for closed-set
// fields) the enumerable values.
type MessageFieldDescriptor struct {
	Field       string `json:"field"`
	Label       string `json:"label"`
	Description string `json:"description"`
	// Operators is the closed list of operators the API will accept
	// for this field. Mirrors the picker's per-field hint.
	Operators []string `json:"operators"`
	// EnumValues lists the picker presets for closed-set fields
	// (status, time, …). Empty for open-text fields.
	EnumValues []string `json:"enumValues,omitempty"`
	// AttributeKeys lists the discovered keys for the payload field.
	// Each entry includes source ("span" / "resource") and a usage
	// count so the picker can sort by relevance.
	AttributeKeys []AttributeKeyInfo `json:"attributeKeys,omitempty"`
}

// AttributeKeyInfo is one entry in the dynamically-discovered list
// of payload attribute keys, surfaced to populate the FieldPicker's
// "payload field path" autocompletion.
type AttributeKeyInfo struct {
	Key      string `json:"key"`
	Source   string `json:"source"`
	UseCount uint64 `json:"useCount"`
	// Label is what the picker shows instead of the raw key, when the
	// integration in scope has given this attribute a name (issue #31).
	// Display only — the query, the stored filter and the audit trail
	// all keep Key.
	Label string `json:"label,omitempty"`
}

// fieldsCatalog: GET /api/v1/messages/fields?range=24h
//
// Returns the field catalog the FilterEditor renders. Closed-set
// fields (status, time, integration) return their preset enums;
// payload returns the recently-seen attribute keys so users can pick
// one without typing.
func (h *Handlers) fieldsCatalog(w http.ResponseWriter, r *http.Request) {
	tr := ParseRange(r, 24*time.Hour)

	// Prefer the persisted attribute-key catalog (the reconciler keeps it
	// complete + current, so a rarely-emitted key isn't missed) and fall
	// back to a live ClickHouse sample only while it's still empty — a
	// fresh install before the first reconcile tick.
	var flat []AttributeKeyInfo
	if persisted, perr := h.Identity.ListAttributeKeys(r.Context(), middleware.OrgID(r)); perr == nil && len(persisted) > 0 {
		flat = make([]AttributeKeyInfo, 0, len(persisted))
		for _, k := range persisted {
			flat = append(flat, AttributeKeyInfo{Key: k.Key, Source: k.Source})
		}
	} else {
		keys, err := h.Store.DistinctAttributeKeys(r.Context(), tr.From, tr.To, 2000)
		if err != nil {
			h.Logger.Warn("distinct attribute keys failed", "err", err)
			keys = nil
		}
		// De-dup keys that show up in both maps; prefer the higher count.
		bySource := map[string]AttributeKeyInfo{}
		for _, k := range keys {
			existing, ok := bySource[k.Key]
			if !ok || k.UseCount > existing.UseCount {
				bySource[k.Key] = AttributeKeyInfo{Key: k.Key, Source: k.Source, UseCount: k.UseCount}
			}
		}
		flat = make([]AttributeKeyInfo, 0, len(bySource))
		for _, v := range bySource {
			flat = append(flat, v)
		}
		sort.Slice(flat, func(i, j int) bool {
			if flat[i].UseCount != flat[j].UseCount {
				return flat[i].UseCount > flat[j].UseCount
			}
			return flat[i].Key < flat[j].Key
		})
	}

	// Narrow the attribute list to what this integration exposes, and
	// label each one, when the caller says which integration they are
	// filtering (issue #31). Where a service emits a hundred attributes
	// the picker is a haystack; the point of the feature is that an
	// editor names the handful worth filtering on.
	//
	// An integration with no list configured is unrestricted, so the
	// full catalogue comes back and nothing changes for anyone who has
	// not asked for this.
	if want := strings.TrimSpace(r.URL.Query().Get("integration")); want != "" {
		if id, ok := h.integrationIDByName(r.Context(), want); ok {
			if full, err := h.Integrations.Get(r.Context(), middleware.OrgID(r), id); err == nil && len(full.MessageFilters) > 0 {
				labels := make(map[string]string, len(full.MessageFilters))
				for _, f := range full.MessageFilters {
					labels[f.Key] = f.Label
				}
				narrowed := make([]AttributeKeyInfo, 0, len(full.MessageFilters))
				for _, k := range flat {
					if label, ok := labels[k.Key]; ok {
						k.Label = label
						narrowed = append(narrowed, k)
					}
				}
				// A configured key with no telemetry yet still belongs in
				// the picker: the editor put it there deliberately, and
				// a monthly flow's attribute is absent most of the time.
				for _, f := range full.MessageFilters {
					found := false
					for _, k := range narrowed {
						if k.Key == f.Key {
							found = true
							break
						}
					}
					if !found {
						narrowed = append(narrowed, AttributeKeyInfo{Key: f.Key, Source: "span", Label: f.Label})
					}
				}
				flat = narrowed
			}
		}
	}

	// List the integrations in the org for the integration field's
	// closed-set value picker.
	var integrationNames []string
	if ints, err := h.Integrations.List(r.Context(), middleware.OrgID(r)); err == nil {
		integrationNames = make([]string, 0, len(ints))
		for _, it := range ints {
			integrationNames = append(integrationNames, it.Name)
		}
	}

	// List service NAMES for the service field's value picker — the UI
	// filters services by name, never by id. Visibility-filtered so a
	// restricted caller only sees services they're allowed to.
	var serviceNames []string
	if svcs, err := h.Catalog.AllServices(r.Context(), middleware.OrgID(r)); err == nil {
		if filtered, ok := h.applyServiceVisibility(r, svcs); ok {
			svcs = filtered
		}
		serviceNames = make([]string, 0, len(svcs))
		for _, s := range svcs {
			serviceNames = append(serviceNames, s.ServiceName)
		}
		sort.Strings(serviceNames)
	}

	errorTypes, etErr := h.Store.DistinctErrorTypes(r.Context(), tr.From, tr.To, 50)
	if etErr != nil {
		h.Logger.Warn("distinct error types failed", "err", etErr)
		errorTypes = nil
	}

	descriptors := []MessageFieldDescriptor{
		{
			// Wire value stays "payload" (saved views + share URLs depend
			// on it); the LABEL says what it actually matches. Sluicio
			// stores no message payloads — deliberately.
			Field:         "payload",
			Label:         "attribute",
			Description:   "Match a value inside a specific span or resource attribute (e.g. orderId, http.route). Sluicio does not store message payloads.",
			Operators:     []string{"equals", "contains", "matches", "in"},
			AttributeKeys: flat,
		},
		{
			Field:       "time",
			Label:       "time",
			Description: "Restrict the search to a relative time window. Overrides the global window selector.",
			Operators:   []string{"is"},
			EnumValues:  []string{"last 15 minutes", "last 1 hour", "last 24 hours", "last 7 days"},
		},
		{
			Field:       "integration",
			Label:       "integration",
			Description: "Restrict to messages flowing through a specific integration.",
			Operators:   []string{"is", "in"},
			EnumValues:  integrationNames,
		},
		{
			Field:       "status",
			Label:       "status",
			Description: "Filter by the overall trace status.",
			Operators:   []string{"is"},
			EnumValues:  []string{"any (ok, warn, err)", "ok only", "err only", "warn or err"},
		},
		{
			Field:       "service",
			Label:       "service",
			Description: "Restrict to a specific service. Supports a comma-separated list with the in operator.",
			Operators:   []string{"is", "in"},
			EnumValues:  serviceNames,
		},
		{
			Field:       "errorType",
			Label:       "error type",
			Description: "Match the span's StatusMessage, its recorded exception's type, or an exception.type attribute.",
			Operators:   []string{"equals", "contains", "matches", "in"},
			// Observed error identifiers in the window (not a static
			// vocabulary — whatever the telemetry emits), so the picker
			// offers real values instead of a blind text box. Free text
			// stays available for values outside the window.
			EnumValues: errorTypes,
		},
	}

	if names := h.knownSchemaNames(r, serviceNames); len(names) > 0 {
		descriptors = append(descriptors, MessageFieldDescriptor{
			Field:       "schema",
			Label:       "schema",
			Description: "Restrict to messages where a step received or sent this schema, by its name in the catalogue.",
			Operators:   []string{"is", "in"},
			EnumValues:  names,
		})
	}

	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"window": tr.Window(),
		"fields": descriptors,
	})
}

// disallowedFilterField returns the first attribute key the request
// filters on that the integration does not expose, or "" when every
// filter is allowed.
//
// Only attribute filters are checked. The structural fields — time,
// status, service, traceId and the rest — are part of the product's own
// vocabulary rather than the customer's telemetry, and restricting them
// would break the message view itself rather than tidy it.
func disallowedFilterField(filters []messageviews.Filter, allowed []integrations.MessageFilter) string {
	if len(allowed) == 0 {
		return ""
	}
	for _, f := range filters {
		switch f.Field {
		case messageviews.FieldPayload:
			key := strings.TrimSpace(f.FieldPath)
			if key == "" {
				continue
			}
			if !integrations.MessageFilterAllowed(allowed, key) {
				return key
			}
		case messageviews.FieldTime, messageviews.FieldIntegration:
			// Never curated. Time is the window picker and integration
			// is the page you are on, so refusing either would break the
			// view rather than tidy it.
			continue
		default:
			if !integrations.BuiltinFilterAllowed(allowed, string(f.Field)) {
				return string(f.Field)
			}
		}
	}
	return ""
}

// searchMessages: POST /api/v1/messages/search
//
// Body shape (see messageviews.SearchRequest):
//
//	{
//	  "range": "1h",                     // optional; query string range= also accepted
//	  "limit": 200,                      // optional; default 200, cap 1000
//	  "filters": [
//	    {"field":"payload","fieldPath":"orderId","op":"equals","value":"1323"},
//	    {"field":"status","op":"is","value":"err only"},
//	    {"field":"time","op":"is","value":"last 24 hours"}
//	  ]
//	}
//
// Returns the same SearchResponse shape as /api/v1/search so the
// frontend's TraceSearchResult rendering stays a single code path.
func (h *Handlers) searchMessages(w http.ResponseWriter, r *http.Request) {
	var req messageviews.SearchRequest
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpserver.WriteError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	if err := messageviews.ValidateAll(req.Filters); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	limit := req.Limit
	if limit <= 0 || limit > 1000 {
		limit = 200
	}

	// Range precedence: filter time > body range > URL range > default.
	tr := h.resolveRange(r, req)

	plan, err := messageviews.Build(req.Filters)
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := h.addSchemaClauses(r, &plan); err != nil {
		h.Logger.Error("resolve schema filter failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}

	// Resolve integration filter → service-name allowlist.
	serviceFilter := plan.ServiceNameLiterals
	// The column set for this result. Sourced from the integration when
	// the search is scoped to one, then overridden by the saved view
	// when the view has an opinion — see resolveMessageColumns.
	//
	// Resolved for EVERY search, not only integration-scoped ones: a
	// view can be pinned to a service or be global, and its columns are
	// no less its own for that.
	var messageColumns []integrations.MessageColumn
	resolvedColumns := false
	// The integration's own conditions, kept apart from the query's rows
	// so each message's summary can be bounded to the slice as well.
	var sliceClauses []string
	var sliceArgs []any
	var integID uuid.UUID
	var startSpans, startServices []string
	if plan.IntegrationName != "" {
		names, err := h.resolveIntegrationServices(r.Context(), plan.IntegrationName, tr)
		if err != nil {
			h.Logger.Error("resolve integration filter failed", "err", err)
			httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
			return
		}
		// An attribute-defined integration (producer=abc OR consumer=dce, …)
		// also AND-s its DNF attribute predicate onto the span search, so the
		// Messages view shows only the integration's slice of its services'
		// traffic.
		if id, ok := h.integrationIDByName(r.Context(), plan.IntegrationName); ok {
			integID = id
			// An integration whose trace-completion rules name a start
			// span counts only the traces that have one. Its list holds
			// the same messages, or it shows more than the dashboard says
			// there are.
			if h.TraceCompletion != nil {
				rules, err := h.TraceCompletion.ListForIntegration(r.Context(), middleware.OrgID(r), id)
				if err != nil {
					h.Logger.Error("list completion rules for messages failed", "err", err)
					httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
					return
				}
				startSpans, startServices = StartSpansOf(rules), names
			}
			if clause, cargs := store.SpanAttrGroupsClause(h.integrationGroups(r.Context(), id), tr.From, tr.To); clause != "" {
				plan.Clauses = append(plan.Clauses, clause)
				plan.Args = append(plan.Args, cargs...)
				sliceClauses = append(sliceClauses, clause)
				sliceArgs = append(sliceArgs, cargs...)
			}
			// Read the columns here rather than trusting the client to
			// send them: the query and the headers then come from one
			// source, so a stale client cannot label column 2 with
			// column 1's heading.
			if full, err := h.Integrations.Get(r.Context(), middleware.OrgID(r), id); err == nil {
				if messageColumns = full.MessageColumns; len(messageColumns) == 0 {
					messageColumns = h.defaultIntegrationColumns(r, full)
				}
				// Enforce the integration's filter-field list, not merely
				// offer it (issue #31). Curating the picker alone would
				// leave the promise hollow for anyone calling the API,
				// and "these are the fields you may use" would not be
				// true. An empty list allows everything, so this only
				// binds where somebody configured it.
				if bad := disallowedFilterField(req.Filters, full.MessageFilters); bad != "" {
					httpserver.WriteError(w, http.StatusBadRequest, fmt.Sprintf(
						"this integration cannot be filtered by %q. Allowed fields: %s",
						bad, strings.Join(integrations.MessageFilterKeys(full.MessageFilters), ", ")))
					return
				}
			}
		}
		messageColumns = h.resolveMessageColumns(r, req.ViewID, messageColumns)
		resolvedColumns = true
		if len(serviceFilter) == 0 {
			serviceFilter = names
		} else {
			serviceFilter = intersectStrings(serviceFilter, names)
		}
		if len(serviceFilter) == 0 {
			// Integration matched nothing → empty result. The columns
			// still travel: an empty list should show the headers it
			// WOULD have, not fall back to a different table shape the
			// moment there is nothing in it.
			httpserver.WriteJSON(w, http.StatusOK, SearchResponse{
				Window:         tr.Window(),
				Total:          0,
				Results:        []TraceSearchResult{},
				MessageColumns: messageColumns,
			})
			return
		}
	}
	// The non-integration paths — a service-scoped or global search —
	// reach here without having resolved anything yet.
	if !resolvedColumns {
		messageColumns = h.resolveMessageColumns(r, req.ViewID, nil)
	}

	// G5: enforce policy-based service visibility. Intersect the
	// existing serviceFilter (from filter literals + integration
	// expansion) with what the caller is allowed to see.
	// Access is a PREDICATE, not just an allowlist (issue #28). A caller
	// granted an integration but not its services reaches that
	// integration's slice of their traffic and nothing else, so
	// widening the service list alone would hand back every sibling
	// flow on the same runtime.
	scope := h.visibleSpanScope(r, identity.SignalMessages, integID, tr.From, tr.To)
	if scope.Empty {
		httpserver.WriteJSON(w, http.StatusOK, SearchResponse{
			Window:         tr.Window(),
			Total:          0,
			Results:        []TraceSearchResult{},
			MessageColumns: messageColumns,
		})
		return
	}
	var accessClause []string
	var accessArgs []any
	if !scope.Unrestricted {
		narrowed, ok := intersectServiceIn(serviceFilter, scope)
		if !ok {
			httpserver.WriteJSON(w, http.StatusOK, SearchResponse{
				Window:         tr.Window(),
				Total:          0,
				Results:        []TraceSearchResult{},
				MessageColumns: messageColumns,
			})
			return
		}
		serviceFilter = narrowed
		accessClause = append(accessClause, scope.Clause)
		accessArgs = append(accessArgs, scope.Args...)
	}

	// A row asked for the steps below its matches. Everything the query
	// says - the rows, the integration's own slice, the caller's reach -
	// picks the anchor steps, and the search then reads those steps and
	// all their descendants, so a message's status and its highlighted
	// steps cover the children too.
	//
	// The reach goes into the anchor AS WELL AS staying on every step.
	// On the steps it keeps a child the caller may not see out of the
	// result; in the anchor it keeps a step the caller may not see from
	// deciding which of their own steps match, which would otherwise
	// answer "does a hidden step carry abc = 123".
	if plan.Descendants && len(plan.Clauses) > 0 {
		anchorParts := append([]string{}, plan.Clauses...)
		anchorArgs := append([]any{}, plan.Args...)
		if len(serviceFilter) > 0 {
			anchorParts = append(anchorParts, "ServiceName IN ("+placeholders(len(serviceFilter))+")")
			for _, n := range serviceFilter {
				anchorArgs = append(anchorArgs, n)
			}
		}
		anchorParts = append(anchorParts, accessClause...)
		anchorArgs = append(anchorArgs, accessArgs...)
		sub, subArgs := store.SpanSubtreeClause("("+strings.Join(anchorParts, " AND ")+")", anchorArgs, tr.From, tr.To)
		plan.Clauses = []string{sub}
		plan.Args = subArgs
	}

	countedBy := startSpans
	if req.AllTraces {
		startSpans = nil
	}
	rows, err := h.Store.SearchMessages(r.Context(), store.MessagesSearchParams{
		StartSpans:    startSpans,
		StartServices: startServices,
		From:          tr.From,
		To:            tr.To,
		Limit:         limit,
		ServiceFilter: serviceFilter,
		OnlyFailed:    plan.OnlyFailed,
		StatusOK:      plan.StatusOK,
		// The access predicate rides alongside the query's own clauses,
		// ANDed by the store. Order matters only in that each clause
		// consumes its own binds, so the args concatenate in the same
		// order as the clauses.
		Clauses:      append(append([]string{}, plan.Clauses...), accessClause...),
		Args:         append(append([]any{}, plan.Args...), accessArgs...),
		Before:       parseMessageCursor(req.Cursor),
		PromotedKeys: integrations.MessageColumnKeys(messageColumns),
		// Negated rows, as their positive forms. The store anti-joins
		// them so they mean "no step in this message", which is what a
		// reader means by "messages that did not go via X".
		ExcludeClauses: plan.ExcludeClauses,
		ExcludeArgs:    plan.ExcludeArgs,
		// Inside an integration, or for a reader who sees only part of
		// the estate, a message's numbers and columns come from the spans
		// of that slice: a member calling a service outside it does not
		// lend the row that service's spans or attribute values.
		SliceSummary: plan.IntegrationName != "" || !scope.Unrestricted,
		SliceClauses: append(append([]string{}, sliceClauses...), accessClause...),
		SliceArgs:    append(append([]any{}, sliceArgs...), accessArgs...),
	})
	if err != nil {
		h.Logger.Error("messages search failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}

	results := make([]TraceSearchResult, 0, len(rows))
	for _, t := range rows {
		results = append(results, TraceSearchResult{
			TraceID:          t.TraceID,
			TraceStart:       t.TraceStart,
			DurationMs:       t.DurationMs,
			HasError:         t.HasError,
			TotalSpans:       t.TotalSpans,
			ServiceCount:     t.ServiceCount,
			MatchedService:   t.MatchedService,
			MatchedSpanName:  t.MatchedSpanName,
			MatchedSpanIDs:   t.MatchedSpanIDs,
			ExceptionType:    t.ExceptionType,
			ExceptionMessage: t.ExceptionMessage,
			Attributes:       mergeAttributes(t.MatchedResourceAttrs, t.MatchedSpanAttrs),
			Promoted:         promotedByKey(messageColumns, t.Promoted),
		})
	}

	// Asked for inline (the MCP search) rather than for the completion
	// column: the Messages view fetches that separately, after the list
	// has rendered, so the list never waits for it (completionStatus).
	if integID != uuid.Nil && req.Completion {
		ids, from := completionTargets(results)
		byTrace := h.completionStatuses(r, integID, ids, from)
		for i := range results {
			results[i].Completion = byTrace[results[i].TraceID]
		}
	}

	if req.PayloadLinks {
		ids, from := completionTargets(results)
		byTrace := h.payloadLinksFor(r, ids, from, integID)
		for i := range results {
			results[i].PayloadLinks = byTrace[results[i].TraceID]
		}
	}

	if req.Schemas {
		ids, from := completionTargets(results)
		byTrace := h.messageSchemasFor(r, ids, from, integID)
		for i := range results {
			if m, ok := byTrace[results[i].TraceID]; ok {
				results[i].Schemas = &m
			}
		}
	}

	// Messages is the most-used view in the product, so it is also the
	// truest statement of what people consume. Recording it here — after
	// the query has succeeded, never on the 400/500 paths above — is what
	// keeps the advisor's ledger from sitting at zero on a cell where
	// everyone browses traces and nobody opens Logs or Metrics.
	//
	// serviceFilter is the post-policy set, so demand is credited to the
	// services actually served. When it is empty the query was org-wide;
	// recordDemandServices records that as whole-signal demand.
	h.recordDemandServices(r, demand.SignalTrace, serviceFilter, messageAttrKeys(req.Filters)...)

	httpserver.WriteJSON(w, http.StatusOK, SearchResponse{
		Window:         tr.Window(),
		Total:          len(results),
		Results:        results,
		NextCursor:     nextMessageCursor(rows, limit),
		MessageColumns: messageColumns,
		StartSpans:     countedBy,
	})
}

// resolveMessageColumns applies the column precedence: a saved view's
// own set, then the integration's, then the defaults.
//
// A view overrides because that is what a view is FOR — two people
// watching the same integration for different reasons want different
// columns, and a view is where that difference belongs. But only when
// it has an opinion: a view with no column set inherits, so improving
// an integration's default reaches every view that never disagreed.
//
// The distinction between "no opinion" and "chose nothing" is carried
// all the way from the database (NULL vs '[]') to here, because
// collapsing it would turn every view that predates this into one that
// shows no columns at all.
func (h *Handlers) resolveMessageColumns(r *http.Request, viewID string, fromIntegration []integrations.MessageColumn) []integrations.MessageColumn {
	if id := strings.TrimSpace(viewID); id != "" {
		if vid, err := uuid.Parse(id); err == nil {
			v, err := h.MessageViews.Get(r.Context(), middleware.OrgID(r), vid, nil)
			// A view the caller may not see lends it nothing, not even
			// its columns.
			if err == nil && v.MessageColumns != nil && h.messageViewAccess(r).canSee(v) {
				var cols []integrations.MessageColumn
				if err := json.Unmarshal(*v.MessageColumns, &cols); err == nil {
					// Returned even when empty: this view deliberately
					// shows only the fixed chrome, and falling through
					// to the defaults would overrule the user.
					if cols == nil {
						cols = []integrations.MessageColumn{}
					}
					return cols
				}
			}
		}
	}
	if len(fromIntegration) > 0 {
		return fromIntegration
	}
	return integrations.DefaultMessageColumns()
}

// parseMessageCursor turns the request's keyset cursor into the store
// form, or nil when absent/unparseable (treated as "first page").
func parseMessageCursor(c *messageviews.SearchCursor) *store.MessageCursor {
	if c == nil {
		return nil
	}
	ts := strings.TrimSpace(c.TS)
	id := strings.TrimSpace(c.ID)
	if ts == "" || id == "" {
		return nil
	}
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return nil
	}
	return &store.MessageCursor{FirstMatchNano: n, TraceID: id}
}

// nextMessageCursor builds the cursor for the following page from the
// last row, or nil when this page wasn't full (no more rows).
func nextMessageCursor(rows []store.SearchTraceRow, limit int) *MessageCursorJSON {
	if limit <= 0 || len(rows) < limit {
		return nil
	}
	last := rows[len(rows)-1]
	return &MessageCursorJSON{
		TS: strconv.FormatInt(last.FirstMatch.UnixNano(), 10),
		ID: last.TraceID,
	}
}

// resolveRange picks the most specific time window: a `time` filter
// preset in the body, an explicit range in the body, or the URL
// query-param range; falls back to 1h.
func (h *Handlers) resolveRange(r *http.Request, req messageviews.SearchRequest) TimeRange {
	// Body filter preset wins.
	for _, f := range req.Filters {
		if f.Field == messageviews.FieldTime {
			if preset := durationFromPreset(f.Value); preset != "" {
				return rangeFromRelative(preset)
			}
		}
	}
	if strings.TrimSpace(req.Range) != "" {
		// Reuse the URL parser by stamping the preset onto a cloned
		// request — keeps a single code path for the duration grammar.
		stub := r.Clone(r.Context())
		q := stub.URL.Query()
		q.Set("range", req.Range)
		stub.URL.RawQuery = q.Encode()
		return ParseRange(stub, time.Hour)
	}
	return ParseRange(r, time.Hour)
}

func durationFromPreset(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	v = strings.TrimPrefix(v, "last ")
	switch v {
	case "15 minutes", "15m":
		return "15m"
	case "1 hour", "1h":
		return "1h"
	case "24 hours", "24h", "1 day":
		return "24h"
	case "7 days", "7d", "1 week":
		return "168h"
	}
	return ""
}

func rangeFromRelative(s string) TimeRange {
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		now := time.Now().UTC()
		return TimeRange{From: now.Add(-time.Hour), To: now}
	}
	now := time.Now().UTC()
	return TimeRange{From: now.Add(-d), To: now}
}

// resolveIntegrationServices looks up the integration by name (the UI
// stores names, not IDs, in the value pill) and resolves it to the
// list of service names that match its matcher rules.
//
// The candidates are the catalog's services, not the services seen in the
// period: that was a read of every span's service name over the period on
// each page of results (a week on the Messages tab), to narrow a search
// whose own read of the period finds nothing of a member that sent nothing.
func (h *Handlers) resolveIntegrationServices(ctx context.Context, name string, _ TimeRange) ([]string, error) {
	all, err := h.Integrations.List(ctx, middleware.OrgIDFromContext(ctx))
	if err != nil {
		return nil, err
	}
	var target *integrations.Integration
	for i := range all {
		if strings.EqualFold(all[i].Name, name) {
			target = &all[i]
			break
		}
	}
	if target == nil {
		return nil, nil
	}
	candidates, err := h.catalogServiceNames(ctx)
	if err != nil {
		return nil, err
	}
	return h.Resolver.ServicesForIntegration(ctx, target.ID, candidates)
}

// intersectStrings returns the elements present in both slices,
// preserving the order of the first slice. Used to combine the
// service literal allowlist with the integration-resolved one.
func intersectStrings(a, b []string) []string {
	bset := make(map[string]struct{}, len(b))
	for _, x := range b {
		bset[x] = struct{}{}
	}
	out := make([]string, 0, len(a))
	for _, x := range a {
		if _, ok := bset[x]; ok {
			out = append(out, x)
		}
	}
	return out
}

// completionTargets is a result page's trace ids and the earliest of
// their times (messageStart says where a read of them begins).
func completionTargets(results []TraceSearchResult) ([]string, time.Time) {
	ids := make([]string, 0, len(results))
	var from time.Time
	for _, res := range results {
		if res.TraceID == "" {
			continue
		}
		ids = append(ids, res.TraceID)
		if from.IsZero() || res.TraceStart.Before(from) {
			from = res.TraceStart
		}
	}
	return ids, from
}

// completionStatuses is where each trace stands against every enabled
// trace-completion rule of the integration, classified as the evaluator
// does when it decides what to fire, so the list and the alerts agree.
// The rules are read concurrently: each is one ClickHouse query over the
// given traces. A failure leaves those traces without a status rather
// than failing the caller: the messages are the answer, their
// completion is an annotation.
func (h *Handlers) completionStatuses(r *http.Request, integID uuid.UUID, ids []string, from time.Time) map[string][]tracecompletion.TraceStatus {
	from = messageStart(from)
	out := map[string][]tracecompletion.TraceStatus{}
	if h.TraceCompletion == nil || h.TraceCompletionEvaluator == nil || len(ids) == 0 {
		return out
	}
	rules, err := h.TraceCompletion.ListForIntegration(r.Context(), middleware.OrgID(r), integID)
	if err != nil {
		h.Logger.Warn("completion status: rules", "err", err)
		return out
	}
	var enabled []tracecompletion.Rule
	for _, rule := range rules {
		if rule.Enabled {
			enabled = append(enabled, rule)
		}
	}
	perRule := make([]map[string]tracecompletion.TraceStatus, len(enabled))
	var wg sync.WaitGroup
	for i, rule := range enabled {
		wg.Add(1)
		go func(i int, rule tracecompletion.Rule) {
			defer wg.Done()
			byTrace, err := h.TraceCompletionEvaluator.StatusOf(r.Context(), rule, ids, from)
			if err != nil {
				h.Logger.Warn("completion status", "rule_id", rule.ID, "err", err)
				return
			}
			perRule[i] = byTrace
		}(i, rule)
	}
	wg.Wait()
	// In rule order, so a message's pills do not shuffle between loads.
	for _, byTrace := range perRule {
		for _, id := range ids {
			if st, ok := byTrace[id]; ok {
				out[id] = append(out[id], st)
			}
		}
	}
	return out
}

// completionStatus: POST /api/v1/integrations/{id}/completion-status
// {trace_ids, from}
//
// The completion column of the Messages view. Fetched after the list has
// rendered rather than inside the search, so showing the column never
// makes the list itself slower: a page of messages spread over a week
// costs a read of their spans per rule. Gated like the integration's
// other completion reads; the traces are read within its services only.
func (h *Handlers) completionStatus(w http.ResponseWriter, r *http.Request) {
	integID, ok := h.parsePathUUID(w, r, "id")
	if !ok {
		return
	}
	if _, vok := h.gateIntegrationMembers(w, r, integID); !vok {
		return
	}
	var body struct {
		TraceIDs []string  `json:"trace_ids"`
		From     time.Time `json:"from"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if len(body.TraceIDs) > 1000 {
		httpserver.WriteError(w, http.StatusBadRequest, "at most 1000 trace ids")
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"statuses": h.completionStatuses(r, integID, body.TraceIDs, body.From)})
}
