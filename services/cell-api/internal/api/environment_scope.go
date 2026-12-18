// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Who runs in the environments a request reads (#49). Reads of telemetry
// follow ?env= by themselves (WithEnvironmentParam); this is for what is
// listed from Postgres: the search, the bell, the topology.

package api

import (
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/envctx"
)

// environmentScopeLookback is how recently something must have run in an
// environment to count as running there, at the least: a flow that runs
// once a week does.
const environmentScopeLookback = 7 * 24 * time.Hour

// environmentScope says what runs in the environments a request reads. The
// zero value narrows nothing.
type environmentScope struct {
	envs      []string
	byService map[string][]string
}

// environmentScope reads it for the request, looking back to from or
// environmentScopeLookback, whichever is longer. When the read fails it
// narrows nothing: showing too much is better than an empty page that says
// nothing is there.
func (h *Handlers) environmentScope(r *http.Request, from time.Time) environmentScope {
	envs, narrowed := envctx.Set(r.Context())
	if !narrowed {
		return environmentScope{}
	}
	now := time.Now().UTC()
	if back := now.Add(-environmentScopeLookback); from.IsZero() || from.After(back) {
		from = back
	}
	byService, err := h.Catalog.ServiceEnvironments(r.Context(), middleware.OrgID(r), from, now)
	if err != nil {
		h.Logger.Warn("environment scope failed; not narrowed", "err", err)
		return environmentScope{}
	}
	return environmentScope{envs: envs, byService: byService}
}

// Service reports whether a service runs in the scope's environments.
func (s environmentScope) Service(name string) bool {
	return len(s.envs) == 0 || slices.ContainsFunc(s.byService[name], s.has)
}

// Integration reports whether an integration runs there: it declares one of
// them, a member runs there, or it has no members and so no environment.
// An integration that selects part of a shared service's traffic may still
// be silent there; its page says so.
func (s environmentScope) Integration(declared, members []string) bool {
	return len(s.envs) == 0 || slices.ContainsFunc(declared, s.has) || s.AnyOf(members)
}

// AnyOf reports whether one of the services runs there, or there are none.
func (s environmentScope) AnyOf(services []string) bool {
	return len(s.envs) == 0 || len(services) == 0 || slices.ContainsFunc(services, s.Service)
}

func (s environmentScope) has(env string) bool { return slices.Contains(s.envs, env) }

// membersWhenNarrowed is every integration's members, read only when the
// scope has a use for them.
func (h *Handlers) membersWhenNarrowed(r *http.Request, s environmentScope) map[uuid.UUID][]string {
	if len(s.envs) == 0 {
		return nil
	}
	members, err := h.Catalog.IntegrationServicesBulk(r.Context(), middleware.OrgID(r))
	if err != nil {
		h.Logger.Warn("environment scope: memberships failed", "err", err)
	}
	return members
}
