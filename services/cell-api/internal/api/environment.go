// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Environments (issue #40): an integration is defined once and read for
// all environments or for one. The environment a request reads travels in
// its context, set from ?env=, and integrationGroups applies it, so
// everything that reads an integration's slice follows it.

package api

import (
	"context"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/alerting"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/erroracks"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/envctx"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/envrole"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// NoEnvironmentParam is how ?env= asks for telemetry with no environment.
const NoEnvironmentParam = envctx.NoneParam

// AllEnvironmentsParam is how ?env= says "all environments" explicitly,
// where its absence would mean the default environment to a page.
const AllEnvironmentsParam = "*"

// withRequestEnvironment narrows an integration's groups to the
// environments the context reads, if any. For the places that build
// groups from matchers they already hold rather than through
// integrationGroups.
func withRequestEnvironment(ctx context.Context, groups [][]store.LogAttrFilter) [][]store.LogAttrFilter {
	if envs, ok := envctx.Set(ctx); ok {
		return store.WithEnvironments(groups, envs)
	}
	return groups
}

// firingInRequest reports whether a check bound to integration id fires
// in any environment the request reads.
func firingInRequest(ctx context.Context, byEnv map[uuid.UUID]map[string]bool, id uuid.UUID) bool {
	envs, _ := envctx.Set(ctx)
	for _, env := range envs {
		if alerting.FiringIn(byEnv, id, env) {
			return true
		}
	}
	return false
}

// parseEnvironmentParam reads ?env=, repeated for several environments
// (a dashboard reading production and test). Absent, empty or * means
// all environments. envrole.ProductionToken comes back as it is; see
// expandProduction.
func parseEnvironmentParam(r *http.Request) ([]string, bool) {
	var envs []string
	for _, raw := range r.URL.Query()["env"] {
		switch raw {
		case "", AllEnvironmentsParam:
			return nil, false
		case NoEnvironmentParam:
			raw = store.NoEnvironment
		}
		envs = append(envs, raw)
	}
	if len(envs) > 20 {
		envs = envs[:20]
	}
	return envs, len(envs) > 0
}

// expandProduction replaces envrole.ProductionToken with the organization's
// production environments, so a link to production stays right when prod-us
// is added. With none, the token stays, which names no environment: asked
// for production, a cell without any shows nothing rather than everything.
func (h *Handlers) expandProduction(r *http.Request, envs []string) []string {
	if !envrole.HasToken(envs) {
		return envs
	}
	known, err := h.Catalog.Environments(r.Context(), middleware.OrgID(r))
	if err != nil {
		h.Logger.Warn("production environments failed", "err", err)
		return envs
	}
	var out []string
	add := func(e string) {
		if !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	for _, e := range envs {
		if e != envrole.ProductionToken {
			add(e)
			continue
		}
		for _, k := range known {
			if envrole.IsProduction(k) {
				add(k)
			}
		}
	}
	if len(out) == 0 {
		return envs
	}
	return out
}

// WithEnvironmentParam puts ?env= into the request context. Wraps the
// whole API, inside authentication.
//
// Besides the context value, every ClickHouse read the request makes is
// narrowed to those environments, beside its organization, through the
// table filter (pkg/clickhouse.WithTableFilter). A page read in one
// environment then reads it everywhere, a service's page as much as an
// integration's, without each reader being taught about it. A read that
// must see every environment (an environment picker listing them) sends
// an explicit empty env=, which narrows nothing.
func (h *Handlers) WithEnvironmentParam(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if envs, ok := parseEnvironmentParam(r); ok {
			envs = h.expandProduction(r, envs)
			ctx := envctx.WithSet(r.Context(), envs)
			org := ""
			if p, ok := middleware.PrincipalFromContext(ctx); ok && p.OrgID != uuid.Nil {
				org = p.OrgID.String()
			}
			r = r.WithContext(WithEnvironmentFilter(ctx, org, envs))
		}
		next.ServeHTTP(w, r)
	})
}

// WithEnvironmentFilter narrows every ClickHouse read made with ctx to
// envs, beside org, as a request's ?env= does. For a background reader
// acting for some environments (a check of the alert engine) that reads
// the rollups: their rows keep every environment apart in a column the
// slice's conditions do not reach, and only this narrows them.
func WithEnvironmentFilter(ctx context.Context, org string, envs []string) context.Context {
	return imclickhouse.WithTableFilters(ctx, org, func(table string) string {
		return environmentPredicate(table, envs)
	})
}

// environmentPredicate is "the row's environment is one of envs", over
// the canonical environment of the table's rows, which reads the table's
// own record attributes as well as the resource.
func environmentPredicate(table string, envs []string) string {
	// The rollups store each span's environment as a column of their own,
	// before the aliases.
	if store.IsRollupTable(table) {
		return store.RollupEnvironmentPredicate(envs)
	}
	lits := make([]string, len(envs))
	for i, e := range envs {
		lits[i] = "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(e) + "'"
	}
	return "(" + store.EnvironmentExprIn(store.PrimaryMapOf(table)) + ") IN (" + strings.Join(lits, ", ") + ")"
}

// envStatusOrder orders statuses worst first, for the per-environment
// chips.
var envStatusOrder = map[string]int{"unhealthy": 0, "errors": 1, "ok": 2, "quiet": 3}

// fillEnvironmentStatuses sets each summary's per-environment status from
// one batched read of every row's slice split by environment. The fold is
// integrationRollupStatus over that environment's traffic and the checks
// firing for it, with the integration's own rules for the rest: open
// error traces colour a slice only, and member checks speak for it as
// they do across all environments (they know no environment).
//
// shared is for the list: its numbers come from the rollups and are
// shared between readers like the rows beside them. The integration's own
// page and the state export read them fresh from spans.
func (h *Handlers) fillEnvironmentStatuses(
	ctx context.Context, summaries []IntegrationSummary, slices []store.IntegrationSlice,
	firingByEnv map[uuid.UUID]map[string]bool, memberFiringBy map[uuid.UUID]alerting.ServiceFiring,
	sliceBy map[uuid.UUID]bool, tr TimeRange, acks map[string]erroracks.Ack, shared bool,
) {
	acked := make(map[string]time.Time, len(acks))
	for name, a := range acks {
		acked[name] = a.AcknowledgedUntil
	}
	byEnv := map[string]map[string]store.SliceStat{}
	if len(slices) > 0 {
		var err error
		q := store.SliceQuery{From: tr.From, To: tr.To, AckedUntil: acked}
		if shared {
			byEnv, err = h.Store.SliceTraceStatsByEnvironmentShared(ctx, slices, q)
		} else {
			byEnv, err = h.Store.SliceTraceStatsByEnvironment(ctx, slices, q)
		}
		if err != nil {
			h.Logger.Warn("integration environment stats failed", "err", err)
			return
		}
	}
	for i := range summaries {
		s := &summaries[i]
		stats := byEnv[s.ID.String()]
		names := map[string]bool{}
		for env := range stats {
			names[env] = true
		}
		declared := map[string]bool{}
		for _, env := range s.DeclaredEnvironments {
			names[env] = true
			declared[env] = true
		}
		out := make([]EnvironmentStatus, 0, len(names))
		for env := range names {
			st := stats[env]
			// The integration's own rule for what colours it, read in
			// this environment: open error traces count for a slice only,
			// exactly as on the integration's overall status.
			health := integrationHealth{
				Slice:             sliceBy[s.ID],
				Active:            st.Traces > 0,
				MemberFiring:      memberFiringBy[s.ID],
				IntegrationFiring: alerting.FiringIn(firingByEnv, s.ID, env),
			}
			if health.Slice {
				health.OpenSliceErrors = st.OpenErrorTraces
			}
			out = append(out, EnvironmentStatus{
				Environment:     env,
				Status:          integrationRollupStatus(health),
				TraceCount:      st.Traces,
				ErrorTraceCount: st.ErrorTraces,
				Declared:        declared[env],
				Production:      envrole.IsProduction(env),
			})
		}
		sort.Slice(out, func(a, b int) bool {
			if ra, rb := envStatusOrder[out[a].Status], envStatusOrder[out[b].Status]; ra != rb {
				return ra < rb
			}
			return out[a].Environment < out[b].Environment
		})
		s.Environments = out
	}
}
