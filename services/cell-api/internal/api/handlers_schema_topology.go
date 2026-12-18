// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The schema topology (#53): which schema leads to which, through which
// service, and the dependencies that are assumed where the trace stops and
// the same schema turns up in another service. Read from what the discovery
// job stored; no spans are scanned here.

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
	"github.com/sluicio/sluicio-app/services/cell-api/internal/envctx"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/integrations"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/schemas"
)

// SchemaTopologyResponse is the topology with what the view needs beside it.
type SchemaTopologyResponse struct {
	Window WindowSummary `json:"window"`
	// Enabled: an attribute that names the message type is configured.
	// Without one there is nothing to show.
	Enabled bool `json:"enabled"`
	schemas.Topology
	// Integrations are the integrations that carry each schema, by schema
	// id, of those the caller may see.
	Integrations map[string][]IntegrationRef `json:"integrations"`
}

// environmentFilter is the request's environment choice as a test on one
// environment, nil when none was made.
func environmentFilter(r *http.Request) func(string) bool {
	if _, narrowed := envctx.Set(r.Context()); !narrowed {
		return nil
	}
	return func(env string) bool { return envctx.In(r.Context(), env) }
}

// schemaTopology: GET /api/v1/schema-topology?range=7d&service=orders
//
// service narrows it to one service's steps and dependencies.
func (h *Handlers) schemaTopology(w http.ResponseWriter, r *http.Request) {
	tr := ParseRange(r, 7*24*time.Hour)
	orgID := middleware.OrgID(r)
	fail := func(msg string, err error) {
		h.Logger.Error(msg, "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
	}
	canSee, _, err := h.visibleServiceChecker(r)
	if err != nil {
		fail("schema topology: visibility resolve failed", err)
		return
	}
	st, err := h.Schemas.GetDiscovery(r.Context(), orgID)
	if err != nil {
		fail("schema topology: discovery setting failed", err)
		return
	}
	topo, err := h.Schemas.Topology(r.Context(), orgID, schemas.TopologyQuery{
		From: tr.From, To: tr.To, InEnvironment: environmentFilter(r), CanSee: canSee,
	})
	if err != nil {
		fail("schema topology failed", err)
		return
	}
	if service := r.URL.Query().Get("service"); service != "" {
		topo = topo.For(service)
	}
	resp := SchemaTopologyResponse{Window: tr.Window(), Enabled: st.Config.Enabled(), Topology: topo, Integrations: map[string][]IntegrationRef{}}
	if err := h.schemaIntegrations(r, &resp); err != nil {
		// Degraded, not fatal: the topology stands without them.
		h.Logger.Warn("schema topology: integrations failed", "err", err)
	}
	httpserver.WriteJSON(w, http.StatusOK, resp)
}

// schemaIntegrations fills in which integrations carry each schema. One
// that selects part of its members' traffic carries what its own spans
// hold, not everything a shared member does.
func (h *Handlers) schemaIntegrations(r *http.Request, resp *SchemaTopologyResponse) error {
	orgID := middleware.OrgID(r)
	all, err := h.Integrations.List(r.Context(), orgID)
	if err != nil {
		return err
	}
	members, err := h.Catalog.IntegrationServicesBulk(r.Context(), orgID)
	if err != nil {
		return err
	}
	sliced, err := h.SlicedIntegrations(r.Context(), orgID)
	if err != nil {
		return err
	}
	inSlice, err := h.Schemas.SliceSchemas(r.Context(), orgID, environmentFilter(r))
	if err != nil {
		return err
	}
	visible := h.integrationVisibility(r)
	for _, i := range all {
		if !visible(i.ID) {
			continue
		}
		selects := slices.ContainsFunc(sliced, func(s IntegrationFacetScope) bool { return s.ID == i.ID })
		for _, s := range resp.Schemas {
			carries := inSlice[i.ID][s.ID]
			if !selects {
				carries = slices.ContainsFunc(slices.Concat(s.Senders, s.Receivers, s.Handlers), func(service string) bool {
					return slices.Contains(members[i.ID], service)
				})
			}
			if carries {
				resp.Integrations[s.ID.String()] = append(resp.Integrations[s.ID.String()], toIntegrationRefs([]integrations.Integration{i})...)
			}
		}
	}
	return nil
}

// putSchemaDependency: PUT /api/v1/schema-dependencies
// {schema_id, source, target, decision} (editor)
//
// decision is confirmed, dismissed, or empty to leave it to the telemetry.
func (h *Handlers) putSchemaDependency(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SchemaID uuid.UUID `json:"schema_id"`
		Source   string    `json:"source"`
		Target   string    `json:"target"`
		Decision string    `json:"decision"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil || body.SchemaID == uuid.Nil || body.Source == "" || body.Target == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "schema_id, source and target are required")
		return
	}
	canSee, _, err := h.visibleServiceChecker(r)
	if err != nil {
		h.Logger.Error("schema dependency: visibility resolve failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	const missing = "no such dependency: the first service was not seen sending this schema, or the second not receiving it"
	if !canSee(body.Source) || !canSee(body.Target) {
		// The same answer as for one that does not exist.
		httpserver.WriteError(w, http.StatusNotFound, missing)
		return
	}
	p := middleware.Principal(r)
	by := p.Name
	if by == "" {
		by = p.Email
	}
	name, err := h.Schemas.DecideDependency(r.Context(), middleware.OrgID(r), body.SchemaID, body.Source, body.Target, body.Decision, by)
	switch {
	case errors.Is(err, schemas.ErrValidation):
		httpserver.WriteError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), schemas.ErrValidation.Error()+": "))
		return
	case errors.Is(err, schemas.ErrNotFound):
		httpserver.WriteError(w, http.StatusNotFound, missing)
		return
	case err != nil:
		h.Logger.Error("schema dependency failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "save failed")
		return
	}
	action := "schema_dependency." + body.Decision
	if body.Decision == "" {
		action = "schema_dependency.reset"
	}
	h.recordAudit(r, action, "schema", body.SchemaID.String(), map[string]any{"name": name, "source": body.Source, "target": body.Target})
	w.WriteHeader(http.StatusNoContent)
}

// confirmedDependencies are the confirmed ones between services the caller
// may see, in the chosen environments. A failure leaves them out: the call
// graph is worth showing without them.
func (h *Handlers) confirmedDependencies(r *http.Request) []schemas.ConfirmedDependency {
	if h.Schemas == nil {
		return nil
	}
	canSee, _, err := h.visibleServiceChecker(r)
	if err == nil {
		var deps []schemas.ConfirmedDependency
		if deps, err = h.Schemas.ConfirmedDependencies(r.Context(), middleware.OrgID(r), environmentFilter(r)); err == nil {
			return slices.DeleteFunc(deps, func(d schemas.ConfirmedDependency) bool { return !canSee(d.Source) || !canSee(d.Target) })
		}
	}
	h.Logger.Warn("confirmed schema dependencies failed", "err", err)
	return nil
}

// confirmedEdges are those dependencies as flow edges, where drawn does not
// already have a call or a hand-off between the two.
func (h *Handlers) confirmedEdges(r *http.Request, drawn []FlowEdge) []FlowEdge {
	var out []FlowEdge
	for _, d := range h.confirmedDependencies(r) {
		if !slices.ContainsFunc(drawn, func(e FlowEdge) bool { return e.Source == d.Source && e.Target == d.Target }) {
			out = append(out, FlowEdge{Source: d.Source, Target: d.Target, Kind: "confirmed", Schemas: d.Schemas})
		}
	}
	return out
}
