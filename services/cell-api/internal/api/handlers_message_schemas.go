// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sluicio/sluicio-app/pkg/httpserver"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/envctx"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/integrations"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/messageviews"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/schemas"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// schemaDiscovery is the organization's setting. Off when it cannot be
// read: messages without their schemas are better than no messages.
func (h *Handlers) schemaDiscovery(r *http.Request) schemas.Discovery {
	if h.Schemas == nil {
		return schemas.Discovery{}
	}
	st, err := h.Schemas.GetDiscovery(r.Context(), middleware.OrgID(r))
	if err != nil {
		h.Logger.Warn("message schemas: read setting", "err", err)
		return schemas.Discovery{}
	}
	return st.Config
}

// resolveMessageSchemas: POST /api/v1/message-schemas {trace_ids, from, integration?}
//
// The schema column of a message list, fetched after the list has rendered,
// like the payload links. With an integration, only its slice counts.
func (h *Handlers) resolveMessageSchemas(w http.ResponseWriter, r *http.Request) {
	traceIDs, from, integID, ok := h.decodeMessagePage(w, r)
	if !ok {
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"schemas": h.messageSchemasFor(r, traceIDs, from, integID),
	})
}

// messageSchemasFor reads the schemas of the given traces, as far as the
// reader may see them. A failure leaves the messages without them.
func (h *Handlers) messageSchemasFor(r *http.Request, traceIDs []string, from time.Time, integID uuid.UUID) map[string]schemas.MessageSchemas {
	out := map[string]schemas.MessageSchemas{}
	ids, from := messagePage(traceIDs, from)
	if len(ids) == 0 || h.Store == nil {
		return out
	}
	d := h.schemaDiscovery(r)
	if !d.Enabled() {
		return out
	}
	reach, ok := h.messagePageReach(r, integID, from)
	if !ok {
		return out
	}
	if integID != uuid.Nil {
		reach.Clause, reach.Args = store.SpanAttrGroupsClause(h.integrationGroups(r.Context(), integID), from, time.Now())
	}
	rows, err := h.Store.MessageSchemaValues(r.Context(), ids, d.ReadAttributes(), reach, from)
	if err != nil {
		h.Logger.Warn("message schemas: read spans", "err", err)
		return out
	}
	names := make([]string, 0, len(rows))
	seen := map[string]bool{}
	for _, row := range rows {
		if n := d.NameFor(row.Value); !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	named, err := h.Schemas.Named(r.Context(), middleware.OrgID(r), names)
	if err != nil {
		h.Logger.Warn("message schemas: catalogue", "err", err)
		return out
	}
	return d.CollectMessages(rows, named)
}

// fillSpanSchemas sets what each span of one trace carried.
func (h *Handlers) fillSpanSchemas(r *http.Request, spans []SpanSummary) {
	d := h.schemaDiscovery(r)
	if !d.Enabled() {
		return
	}
	values := make([]string, len(spans))
	var names []string
	for i, sp := range spans {
		if values[i] = d.ValueOn(sp.SpanAttributes, sp.ServiceName, sp.SpanKind); values[i] != "" {
			names = append(names, d.NameFor(values[i]))
		}
	}
	named, err := h.Schemas.Named(r.Context(), middleware.OrgID(r), names)
	if err != nil {
		h.Logger.Warn("span schemas: catalogue", "err", err)
		return
	}
	for i, v := range values {
		if v == "" {
			continue
		}
		if n, ok := named[d.NameFor(v)]; ok {
			spans[i].Schema = &schemas.SpanSchema{
				ID: n.ID, Name: n.Name, Value: v,
				Direction: schemas.DirectionOf(store.SchemaSpanKind(spans[i].SpanKind)),
			}
		}
	}
}

// addSchemaClauses turns the schema rows of a search into conditions on
// its spans.
func (h *Handlers) addSchemaClauses(r *http.Request, plan *messageviews.SQL) error {
	if len(plan.Schemas) == 0 {
		return nil
	}
	if h.Schemas == nil {
		plan.Clauses = append(plan.Clauses, "0")
		return nil
	}
	st, err := h.Schemas.GetDiscovery(r.Context(), middleware.OrgID(r))
	if err != nil {
		return err
	}
	for _, names := range plan.Schemas {
		exact, folded, err := h.Schemas.ValuesOf(r.Context(), middleware.OrgID(r), st.Config, names)
		if err != nil {
			return err
		}
		clause, args := store.SchemaClause(st.Config.ReadAttributes(), exact, folded)
		plan.Clauses = append(plan.Clauses, clause)
		plan.Args = append(plan.Args, args...)
	}
	return nil
}

// defaultIntegrationColumns is the column set of an integration nobody has
// chosen columns for: with the schema where its telemetry names any.
func (h *Handlers) defaultIntegrationColumns(r *http.Request, full integrations.IntegrationWithMatchers) []integrations.MessageColumn {
	if h.Schemas == nil || h.Catalog == nil {
		return integrations.DefaultMessageColumns()
	}
	members, err := h.Catalog.IntegrationServices(r.Context(), full.Integration.ID)
	if err != nil {
		h.Logger.Warn("default message columns: members", "err", err)
		return integrations.DefaultMessageColumns()
	}
	seen, err := h.Schemas.AnySeen(r.Context(), middleware.OrgID(r), members, schemaSlice(full))
	if err != nil {
		h.Logger.Warn("default message columns: schemas", "err", err)
	}
	if !seen {
		return integrations.DefaultMessageColumns()
	}
	return integrations.DefaultMessageColumnsWithSchema()
}

// schemaSlice is the integration whose own spans say what its members
// carry, or none when it takes all their traffic.
func schemaSlice(full integrations.IntegrationWithMatchers) uuid.UUID {
	if integrations.SelectsSlice(full.Matchers, full.Integration.RuleMatch) {
		return full.Integration.ID
	}
	return uuid.Nil
}

// knownSchemaNames are the schemas the messages of these services carry,
// for the filter's picker.
func (h *Handlers) knownSchemaNames(r *http.Request, services []string) []string {
	if h.Schemas == nil {
		return nil
	}
	names, err := h.Schemas.SeenNames(r.Context(), middleware.OrgID(r), services, uuid.Nil,
		func(env string) bool { return envctx.In(r.Context(), env) })
	if err != nil {
		h.Logger.Warn("message fields: schemas", "err", err)
	}
	return names
}

// decodeMessagePage reads the body shared by the columns that are fetched
// after the list: the traces of a page, the earliest start, and the
// integration whose list it is.
func (h *Handlers) decodeMessagePage(w http.ResponseWriter, r *http.Request) (traceIDs []string, from time.Time, integID uuid.UUID, ok bool) {
	var body struct {
		TraceIDs    []string  `json:"trace_ids"`
		From        time.Time `json:"from"`
		Integration string    `json:"integration,omitempty"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return nil, from, integID, false
	}
	if len(body.TraceIDs) > 1000 {
		httpserver.WriteError(w, http.StatusBadRequest, "at most 1000 trace ids")
		return nil, from, integID, false
	}
	if ref := strings.TrimSpace(body.Integration); ref != "" {
		id, err := uuid.Parse(ref)
		if err != nil {
			httpserver.WriteError(w, http.StatusBadRequest, "invalid integration id")
			return nil, from, integID, false
		}
		if _, ok := h.gateIntegrationMembers(w, r, id); !ok {
			return nil, from, integID, false
		}
		integID = id
	}
	return body.TraceIDs, body.From, integID, true
}

// messageStart is where a page's reads of whole messages begin. A row's time
// is its first step that met the filters, and steps before it belong to the
// message too, so this is an hour earlier, as the search's own summary reads
// it, and never further back than the longest message window, whatever the
// client sends.
func messageStart(from time.Time) time.Time {
	if floor := time.Now().Add(-45 * 24 * time.Hour); from.IsZero() || from.Before(floor) {
		return floor
	}
	return from.Add(-time.Hour)
}

// messagePage is the ids of a page, normalized, and where to read from.
func messagePage(traceIDs []string, from time.Time) ([]string, time.Time) {
	ids := make([]string, 0, len(traceIDs))
	for _, id := range traceIDs {
		if id = strings.ToLower(strings.TrimSpace(id)); id != "" {
			ids = append(ids, id)
		}
	}
	return ids, messageStart(from)
}
