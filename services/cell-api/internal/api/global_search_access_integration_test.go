// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

// The top-bar search may never name something its own page would hide.
// It listed every integration of the organization to a reader who was
// granted one, and read logs and metrics through the grants for messages,
// so a policy that left logs out still showed their bodies here.
//
//	go test -tags integration ./services/cell-api/internal/api/...

package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/catalog"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/identity"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/integrations"
)

func TestGlobalSearchFollowsTheGrants(t *testing.T) {
	pool, ctx := newIsolationDB(t)
	idStore := identity.NewStore(pool)
	ints := integrations.NewStore(pool)
	cat := catalog.NewStore(pool)
	h := &Handlers{
		Identity: idStore, Integrations: ints, Catalog: cat,
		Resolver: integrations.NewResolver(ints, time.Minute),
		AuthMW:   &middleware.Resolver{Identity: idStore},
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	orgs, err := idStore.ListOrgs(ctx)
	if err != nil || len(orgs) == 0 {
		t.Fatalf("no seeded org: %v", err)
	}
	org := orgs[0].Org.ID

	now := time.Now().UTC()
	if _, err := cat.UpsertServices(ctx, org, []catalog.Discovery{
		{ServiceName: "orders-api", FirstSeen: now, LastSeen: now},
		{ServiceName: "payroll-api", FirstSeen: now, LastSeen: now},
	}); err != nil {
		t.Fatal(err)
	}
	integration := func(slug, service string) uuid.UUID {
		t.Helper()
		in, err := ints.Create(ctx, integrations.IntegrationWithMatchers{
			Integration: integrations.Integration{OrganizationID: org, Slug: slug, Name: slug},
			Matchers:    []integrations.Matcher{{Attribute: "service.name", Operator: "equals", Value: service}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := cat.ReplaceIntegrationServices(ctx, in.ID, org, []string{service}); err != nil {
			t.Fatal(err)
		}
		return in.ID
	}
	orders := integration("orders", "orders-api")
	ordersSibling := integration("orders-returns", "orders-api")
	payroll := integration("payroll", "payroll-api")

	// session is a member whose one team carries the given policy.
	session := func(name string, role identity.Role, policy *identity.AccessPolicyInput) string {
		t.Helper()
		u, err := idStore.CreateUser(ctx, name+"@acme.test", name)
		if err != nil {
			t.Fatal(err)
		}
		if err := idStore.AddMember(ctx, u.ID, org, role); err != nil {
			t.Fatal(err)
		}
		if policy != nil {
			g, err := idStore.CreateGroup(ctx, org, identity.GroupInput{Name: name, Slug: name})
			if err != nil {
				t.Fatal(err)
			}
			if err := idStore.AddGroupMember(ctx, u.ID, g.ID, identity.RoleViewer); err != nil {
				t.Fatal(err)
			}
			if _, err := idStore.CreatePolicy(ctx, g.ID, *policy); err != nil {
				t.Fatal(err)
			}
		}
		s, err := idStore.CreateSession(ctx, u.ID, time.Hour, "test")
		if err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	resolve := func(cookie string) (a searchAccess) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/global-search?q=x", nil)
		req.AddCookie(&http.Cookie{Name: middleware.SessionCookieName, Value: cookie})
		rec := httptest.NewRecorder()
		h.AuthMW.Require(func(_ http.ResponseWriter, r *http.Request) {
			a = h.globalSearchAccess(r, ParseRange(r, time.Hour))
		})(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("resolve: %d", rec.Code)
		}
		return a
	}

	t.Run("an admin finds everything", func(t *testing.T) {
		a := resolve(session("boss", identity.RoleAdmin, nil))
		if !a.Integration(orders) || !a.Integration(payroll) || !a.Service("payroll-api") || !a.Messages.Unrestricted {
			t.Errorf("an admin is restricted: %+v", a.Messages)
		}
	})

	t.Run("a member of no team finds nothing", func(t *testing.T) {
		a := resolve(session("newcomer", identity.RoleViewer, nil))
		if a.Integration(orders) || a.AnyService || !a.Messages.Empty || !a.Logs.EmptyAccess || !a.Metrics.EmptyAccess {
			t.Errorf("a member of no team has reach: services %v messages %v", a.AnyService, !a.Messages.Empty)
		}
	})

	t.Run("an integration grant reaches that integration and its messages", func(t *testing.T) {
		a := resolve(session("orders-desk", identity.RoleEditor, &identity.AccessPolicyInput{
			Kind: identity.PolicyIntegration, TargetIntegrationID: orders.String(),
		}))
		if !a.Integration(orders) {
			t.Error("the granted integration is not found")
		}
		if a.Integration(payroll) || a.Integration(ordersSibling) {
			t.Error("an integration that was not granted is named")
		}
		if a.Messages.Empty || a.Messages.Unrestricted || !slices.Equal(a.Messages.ServiceIn, []string{"orders-api"}) {
			t.Errorf("messages are not bounded to the granted slice: %+v", a.Messages)
		}
		if !a.Logs.EmptyAccess || !a.Metrics.EmptyAccess {
			t.Error("an integration grant opened logs or metrics across the cell")
		}
	})

	t.Run("a grant of messages reads no logs or metrics", func(t *testing.T) {
		a := resolve(session("messages-only", identity.RoleViewer, &identity.AccessPolicyInput{
			Kind: identity.PolicyService, TargetServiceName: "orders-api", Signals: []identity.Signal{identity.SignalMessages},
		}))
		if a.Messages.Empty || !a.Service("orders-api") || a.Service("payroll-api") {
			t.Error("the granted service's messages are not searched, or another service is")
		}
		if !a.Integration(orders) || a.Integration(payroll) {
			t.Error("integrations do not follow their member services")
		}
		if !a.Logs.EmptyAccess || !a.Metrics.EmptyAccess {
			t.Error("a grant without logs and metrics reads them in the search")
		}
	})
}
