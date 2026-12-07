// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/pkg/httpserver"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/extlinks"
)

// External links of integrations, services and systems. Each subject's
// list is replaced as a whole: the editor shows every link at once, so a
// whole-list write keeps the order the person arranged.

type linksInput struct {
	Links []extlinks.Link `json:"links"`
}

type linksResponse struct {
	Links []extlinks.Link `json:"links"`
}

// integrationLinks returns an integration's links, never nil, so the
// detail response always carries the field.
func (h *Handlers) integrationLinks(ctx context.Context, orgID, id uuid.UUID) []extlinks.Link {
	if h.ExtLinks == nil {
		return []extlinks.Link{}
	}
	l, err := h.ExtLinks.ListForIntegration(ctx, orgID, id)
	if err != nil {
		h.Logger.Warn("list integration links failed", "err", err)
		return []extlinks.Link{}
	}
	return l
}

func (h *Handlers) serviceLinks(ctx context.Context, orgID uuid.UUID, name string) []extlinks.Link {
	if h.ExtLinks == nil {
		return []extlinks.Link{}
	}
	l, err := h.ExtLinks.ListForService(ctx, orgID, name)
	if err != nil {
		h.Logger.Warn("list service links failed", "err", err, "service", name)
		return []extlinks.Link{}
	}
	return l
}

// systemLinks returns a system's own links and those of its members.
// Member links are only those of members the caller can see, as with the
// member list itself.
func (h *Handlers) systemLinks(r *http.Request, id uuid.UUID, canSee func(string) bool) ([]extlinks.Link, []extlinks.MemberLink) {
	own, members := []extlinks.Link{}, []extlinks.MemberLink{}
	if h.ExtLinks == nil {
		return own, members
	}
	orgID := middleware.OrgID(r)
	if l, err := h.ExtLinks.ListForSystem(r.Context(), orgID, id); err != nil {
		h.Logger.Warn("list system links failed", "err", err)
	} else {
		own = l
	}
	ml, err := h.ExtLinks.ListForSystemMembers(r.Context(), orgID, id)
	if err != nil {
		h.Logger.Warn("list system member links failed", "err", err)
		return own, members
	}
	for _, m := range ml {
		if canSee(m.Service) {
			members = append(members, m)
		}
	}
	return own, members
}

// decodeLinks reads and validates a links body, writing the error itself.
func decodeLinks(w http.ResponseWriter, r *http.Request) ([]extlinks.Link, bool) {
	var in linksInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid body")
		return nil, false
	}
	links, err := extlinks.Normalize(in.Links)
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, err.Error())
		return nil, false
	}
	return links, true
}

func (h *Handlers) writeLinksError(w http.ResponseWriter, err error, notFound string) {
	switch {
	case errors.Is(err, extlinks.ErrNotFound):
		httpserver.WriteError(w, http.StatusNotFound, notFound)
	case extlinks.IsValidationError(err):
		httpserver.WriteError(w, http.StatusBadRequest, err.Error())
	default:
		h.Logger.Error("save links failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "save failed")
	}
}

// putIntegrationLinks: PUT /api/v1/integrations/{id}/links
func (h *Handlers) putIntegrationLinks(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid id")
		return
	}
	links, ok := decodeLinks(w, r)
	if !ok {
		return
	}
	if err := h.ExtLinks.ReplaceForIntegration(r.Context(), middleware.OrgID(r), id, links); err != nil {
		h.writeLinksError(w, err, "integration not found")
		return
	}
	h.recordAudit(r, "integration.links_updated", "integration", id.String(), map[string]any{"links": linkURLs(links)})
	httpserver.WriteJSON(w, http.StatusOK, linksResponse{Links: links})
}

// putServiceLinks: PUT /api/v1/services/{name}/links
func (h *Handlers) putServiceLinks(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	links, ok := decodeLinks(w, r)
	if !ok {
		return
	}
	if err := h.ExtLinks.ReplaceForService(r.Context(), middleware.OrgID(r), name, links); err != nil {
		h.writeLinksError(w, err, "service not found")
		return
	}
	h.recordAudit(r, "service.links_updated", "service", name, map[string]any{"links": linkURLs(links)})
	httpserver.WriteJSON(w, http.StatusOK, linksResponse{Links: links})
}

// putSystemLinks: PUT /api/v1/systems/{id}/links
func (h *Handlers) putSystemLinks(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid id")
		return
	}
	links, ok := decodeLinks(w, r)
	if !ok {
		return
	}
	if err := h.ExtLinks.ReplaceForSystem(r.Context(), middleware.OrgID(r), id, links); err != nil {
		h.writeLinksError(w, err, "system not found")
		return
	}
	h.recordAudit(r, "system.links_updated", "system", id.String(), map[string]any{"links": linkURLs(links)})
	httpserver.WriteJSON(w, http.StatusOK, linksResponse{Links: links})
}

// linkURLs is what the audit record keeps: the addresses as plain strings.
// Structs in audit metadata hash differently once read back, so the record
// holds only strings.
func linkURLs(links []extlinks.Link) []string {
	out := make([]string, 0, len(links))
	for _, l := range links {
		out = append(out, l.URL)
	}
	return out
}
