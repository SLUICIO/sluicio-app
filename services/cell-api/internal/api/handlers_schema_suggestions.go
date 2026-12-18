// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Suggested schemas (#44, step two): schemas.Suggester finds where a
// registry's message definitions and the telemetry name the same message,
// and this files what it found as proposals. Approving one sends the request
// a person would send: the discovery setting with one alias more, or the
// service's schemas with one more.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/pkg/audit"
	"github.com/sluicio/sluicio-app/pkg/license"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/proposals"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/schemas"
)

const (
	proposalSchemaAlias   = "schema_alias"
	proposalServiceSchema = "service_schema"

	// maxSuggestionsWaiting bounds what the cell itself has in the inbox
	// at once, so a registry with hundreds of messages does not bury what
	// people and agents filed.
	maxSuggestionsWaiting = 50
)

var suggestionKinds = []string{proposalSchemaAlias, proposalServiceSchema}

// schemaAliasValue is the one change of a schema_alias proposal: messages
// the telemetry calls Value are SchemaID's.
type schemaAliasValue struct {
	Value    string    `json:"value"`
	SchemaID uuid.UUID `json:"schema_id"`
	Schema   string    `json:"schema"`
}

// serviceSchemaValue is the one change of a service_schema proposal.
type serviceSchemaValue struct {
	Service   string            `json:"service"`
	Direction schemas.Direction `json:"direction"`
	SchemaID  uuid.UUID         `json:"schema_id"`
	Schema    string            `json:"schema"`
	Version   string            `json:"version,omitempty"`
}

func oneChange[T any](changes []proposals.Change) (T, error) {
	var v T
	if len(changes) != 1 {
		return v, errors.New("the proposal carries one change")
	}
	if err := json.Unmarshal(changes[0].After, &v); err != nil {
		return v, errors.New("the proposed value is not what this kind takes")
	}
	return v, nil
}

func init() {
	proposalTargets[proposalSchemaAlias] = proposalTarget{
		fields:  map[string]bool{"alias": true},
		creates: true,
		check: func(h *Handlers, r *http.Request, _ *uuid.UUID, changes []proposals.Change) (string, string, error) {
			v, err := oneChange[schemaAliasValue](changes)
			if err != nil {
				return "", "", err
			}
			if v.Value = strings.TrimSpace(v.Value); v.Value == "" {
				return "", "", errors.New("alias: value is required")
			}
			sch, err := h.Schemas.Get(r.Context(), middleware.OrgID(r), v.SchemaID)
			if err != nil {
				return "", "", errors.New("alias: the schema was not found")
			}
			return aliasLabel(v.Value, sch.Name), "schema_alias:" + strings.ToLower(v.Value) + ":" + v.SchemaID.String(), nil
		},
		// Before is the schema's name the value leads to by an alias, so one
		// somebody made meanwhile shows as drift.
		snapshotOf: func(h *Handlers, ctx context.Context, orgID uuid.UUID, changes []proposals.Change) (map[string]json.RawMessage, string, error) {
			v, err := oneChange[schemaAliasValue](changes)
			if err != nil {
				return nil, "", err
			}
			sch, err := h.Schemas.Get(ctx, orgID, v.SchemaID)
			if err != nil {
				return nil, "", err
			}
			st, err := h.Schemas.GetDiscovery(ctx, orgID)
			if err != nil {
				return nil, "", err
			}
			before := json.RawMessage("null")
			if to, ok := st.Config.Aliases[strings.ToLower(v.Value)]; ok {
				before = mustJSON(to)
			}
			return map[string]json.RawMessage{"alias": before}, aliasLabel(v.Value, sch.Name), nil
		},
		apply: func(h *Handlers, r *http.Request, _ *uuid.UUID, changes []proposals.Change) error {
			v, err := oneChange[schemaAliasValue](changes)
			if err != nil {
				return err
			}
			sch, err := h.Schemas.Get(r.Context(), middleware.OrgID(r), v.SchemaID)
			if err != nil {
				return errors.New("the schema no longer exists")
			}
			st, err := h.Schemas.GetDiscovery(r.Context(), middleware.OrgID(r))
			if err != nil {
				return err
			}
			// The name as it is now: the registry may have changed it.
			st.Config.Aliases[strings.ToLower(v.Value)] = sch.Name
			return h.replayAsReviewer(r, http.MethodPut, "/api/v1/settings/schema-discovery", mustJSON(st.Config))
		},
	}

	proposalTargets[proposalServiceSchema] = proposalTarget{
		fields:  map[string]bool{"schema": true},
		creates: true,
		check: func(h *Handlers, r *http.Request, _ *uuid.UUID, changes []proposals.Change) (string, string, error) {
			v, err := oneChange[serviceSchemaValue](changes)
			if err != nil {
				return "", "", err
			}
			if v.Direction != schemas.DirectionIn && v.Direction != schemas.DirectionOut {
				return "", "", errors.New(`schema: direction is "in" or "out"`)
			}
			if v.Service == "" || !h.canSeeService(r, v.Service) {
				return "", "", errors.New("service not found")
			}
			sch, err := h.Schemas.Get(r.Context(), middleware.OrgID(r), v.SchemaID)
			if err != nil {
				return "", "", errors.New("schema: it was not found")
			}
			return pinLabel(v.Service, v.Direction, sch.Name, sch.Version),
				"service_schema:" + v.Service + ":" + string(v.Direction) + ":" + v.SchemaID.String(), nil
		},
		// Set already: the same as proposed, which differs from the nothing
		// that was there.
		snapshotOf: func(h *Handlers, ctx context.Context, orgID uuid.UUID, changes []proposals.Change) (map[string]json.RawMessage, string, error) {
			v, err := oneChange[serviceSchemaValue](changes)
			if err != nil {
				return nil, "", err
			}
			sch, err := h.Schemas.Get(ctx, orgID, v.SchemaID)
			if err != nil {
				return nil, "", err
			}
			in, out, err := h.manualSchemas(ctx, orgID, v.Service)
			if err != nil {
				return nil, "", err
			}
			before := json.RawMessage("null")
			if slices.Contains(map[schemas.Direction][]uuid.UUID{schemas.DirectionIn: in, schemas.DirectionOut: out}[v.Direction], v.SchemaID) {
				before = changes[0].After
			}
			return map[string]json.RawMessage{"schema": before}, pinLabel(v.Service, v.Direction, sch.Name, sch.Version), nil
		},
		apply: func(h *Handlers, r *http.Request, _ *uuid.UUID, changes []proposals.Change) error {
			v, err := oneChange[serviceSchemaValue](changes)
			if err != nil {
				return err
			}
			in, out, err := h.manualSchemas(r.Context(), middleware.OrgID(r), v.Service)
			if err != nil {
				return err
			}
			side := &in
			if v.Direction == schemas.DirectionOut {
				side = &out
			}
			if !slices.Contains(*side, v.SchemaID) {
				*side = append(*side, v.SchemaID)
			}
			return h.replayAsReviewer(r, http.MethodPut, "/api/v1/services/"+url.PathEscape(v.Service)+"/schemas",
				mustJSON(map[string]any{"in_schema_ids": in, "out_schema_ids": out}))
		},
	}
}

func aliasLabel(value, schema string) string { return value + " is " + schema }

func pinLabel(service string, dir schemas.Direction, schema, version string) string {
	verb := " receives "
	if dir == schemas.DirectionOut {
		verb = " sends "
	}
	return service + verb + versioned(schema, version)
}

func versioned(schema, version string) string {
	if version == "" {
		return schema
	}
	return schema + " version " + version
}

// manualSchemas are the schemas a person set on a service, never nil.
func (h *Handlers) manualSchemas(ctx context.Context, orgID uuid.UUID, service string) (in, out []uuid.UUID, err error) {
	in, out = []uuid.UUID{}, []uuid.UUID{}
	links, err := h.Schemas.LinksFor(ctx, orgID, []string{service}, uuid.Nil, nil)
	if err != nil {
		return nil, nil, err
	}
	for _, l := range links[service] {
		switch {
		case !l.Manual:
		case l.Direction == schemas.DirectionIn:
			in = append(in, l.SchemaID)
		case l.Direction == schemas.DirectionOut:
			out = append(out, l.SchemaID)
		}
	}
	return in, out, nil
}

// canSeeProposal hides what would tell somebody about a service they may
// not see. An alias concerns every service that carries the message, and
// only an administrator can make one.
func (h *Handlers) canSeeProposal(r *http.Request, p proposals.Proposal) bool {
	switch p.TargetKind {
	case proposalSchemaAlias:
		return h.AuthMW == nil || middleware.Principal(r).Role.CanAdmin()
	case proposalServiceSchema:
		v, err := oneChange[serviceSchemaValue](p.Changes)
		return err == nil && h.canSeeService(r, v.Service)
	}
	return true
}

// pendingProposals counts those waiting that the caller may see.
func (h *Handlers) pendingProposals(r *http.Request) (int, error) {
	n, err := h.Proposals.PendingCount(r.Context(), middleware.OrgID(r))
	if err != nil || n == 0 {
		return n, err
	}
	waiting, err := h.Proposals.PendingOfKinds(r.Context(), middleware.OrgID(r), suggestionKinds)
	if err != nil {
		return 0, err
	}
	for _, p := range waiting {
		if !h.canSeeProposal(r, p) {
			n--
		}
	}
	return n, nil
}

// SchemaSuggestions is the inbox schemas.Suggester files in.
type SchemaSuggestions struct{ H *Handlers }

// Room implements schemas.SuggestionInbox.
func (s SchemaSuggestions) Room(ctx context.Context, orgID uuid.UUID) (int, error) {
	waiting, err := s.H.Proposals.PendingOfKinds(ctx, orgID, suggestionKinds)
	if err != nil {
		return 0, err
	}
	n := maxSuggestionsWaiting
	for _, p := range waiting {
		if p.ProposedByKind == "cell" {
			n--
		}
	}
	return n, nil
}

// File implements schemas.SuggestionInbox. What somebody approved or
// rejected is not asked again: a schema taken off a service afterwards was
// taken off on purpose.
func (s SchemaSuggestions) File(ctx context.Context, orgID uuid.UUID, found []schemas.Suggestion) (int, error) {
	if len(found) == 0 {
		return 0, nil
	}
	keys := make([]string, len(found))
	for i, f := range found {
		keys[i] = f.Key
	}
	asked, err := s.H.Proposals.Asked(ctx, orgID, suggestionKinds, keys)
	if err != nil {
		return 0, err
	}
	room, err := s.Room(ctx, orgID)
	if err != nil {
		return 0, err
	}
	left := 0
	for _, f := range found {
		if asked[f.Key] {
			continue
		}
		if room <= 0 {
			left++
			continue
		}
		p, err := s.H.Proposals.Create(ctx, suggestionProposal(orgID, f), s.H.proposalTTL(ctx, orgID))
		if errors.Is(err, proposals.ErrDuplicatePending) {
			continue
		}
		if err != nil {
			return 0, err
		}
		room--
		s.record(ctx, orgID, p)
	}
	return left, nil
}

func suggestionProposal(orgID uuid.UUID, f schemas.Suggestion) proposals.Proposal {
	p := proposals.Proposal{
		OrgID: orgID, Rationale: suggestionReason(f), DedupKey: f.Key,
		ProposedByKind: "cell", ProposedByLabel: "Schema registry " + f.Registry, Via: "registry",
	}
	var field string
	var after any
	if f.Alias {
		p.TargetKind, p.TargetLabel, field = proposalSchemaAlias, aliasLabel(f.Value, f.Schema), "alias"
		after = schemaAliasValue{Value: f.Value, SchemaID: f.SchemaID, Schema: f.Schema}
	} else {
		p.TargetKind, p.TargetLabel, field = proposalServiceSchema, pinLabel(f.Service, f.Direction, f.Schema, f.Version), "schema"
		after = serviceSchemaValue{Service: f.Service, Direction: f.Direction, SchemaID: f.SchemaID, Schema: f.Schema, Version: f.Version}
	}
	p.Changes = []proposals.Change{{Field: field, Before: json.RawMessage("null"), After: mustJSON(after)}}
	return p
}

// suggestionReason is the evidence: what the spans said, what the registry
// says, and what approving does.
func suggestionReason(f schemas.Suggestion) string {
	on := f.Services
	more := ""
	if len(on) > 5 {
		more = fmt.Sprintf(" and %d more", len(on)-5)
		on = on[:5]
	}
	times := "once"
	if f.Spans != 1 {
		times = fmt.Sprintf("%d times", f.Spans)
	}
	seen := fmt.Sprintf("last %s UTC", f.LastSeen.UTC().Format("2006-01-02 15:04"))
	says := fmt.Sprintf("The registry %s says the message %s carries %s.", f.Registry, f.Message, versioned(f.Schema, f.Version))
	if f.Alias {
		return fmt.Sprintf("Spans on %s%s name the message type %s in %s (%s, %s). %s Approving reads that type as %s on every service, in the past too, instead of keeping a schema of its own for the name.",
			strings.Join(on, ", "), more, f.Value, f.Attribute, times, seen, says, f.Schema)
	}
	kind := "Consumer"
	if f.Direction == schemas.DirectionOut {
		kind = "Producer"
	}
	return fmt.Sprintf("%s spans on %s have %s = %s (%s, %s). %s", kind, f.Service, f.Attribute, f.Value, times, seen, says)
}

// record audits a filed suggestion. There is no request behind it, so the
// job is the actor.
func (s SchemaSuggestions) record(ctx context.Context, orgID uuid.UUID, p proposals.Proposal) {
	h := s.H
	meta := map[string]any{"target_kind": p.TargetKind, "target_label": p.TargetLabel, "via": p.Via}
	h.emitConfigEvent(ctx, orgID, "proposal.created", "proposal", p.ID.String(), meta)
	if h.Audit == nil || !h.featureEntitled(license.FeatureAuditLog) {
		return
	}
	if err := h.Audit.Record(ctx, audit.Entry{
		OrgID: orgID, ActorName: p.ProposedByLabel, Action: "proposal.created", TargetType: "proposal", TargetID: p.ID.String(), Metadata: meta,
	}); err != nil {
		h.Logger.Warn("audit record failed", "err", err, "action", "proposal.created")
	}
}
