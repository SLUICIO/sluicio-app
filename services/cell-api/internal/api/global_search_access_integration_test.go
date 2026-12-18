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
	"encoding/json"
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
	"github.com/sluicio/sluicio-app/services/cell-api/internal/maps"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/metadata"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/schemas"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/servicetypes"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/tags"
)

func TestGlobalSearchFollowsTheGrants(t *testing.T) {
	pool, ctx := newIsolationDB(t)
	idStore := identity.NewStore(pool)
	ints := integrations.NewStore(pool)
	cat := catalog.NewStore(pool)
	h := &Handlers{
		Identity: idStore, Integrations: ints, Catalog: cat,
		Resolver: integrations.NewResolver(ints, time.Minute),
		Tags:     tags.NewStore(pool), Metadata: metadata.NewStore(pool),
		Maps: maps.NewStore(pool), Schemas: schemas.NewStore(pool),
		ServiceFacets: servicetypes.NewRegistry(),
		AuthMW:        &middleware.Resolver{Identity: idStore},
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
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
	integration("orders-returns", "orders-api")
	integration("payroll", "payroll-api")
	system := func(name, member string) {
		t.Helper()
		id := createSystem(t, ctx, pool, org, name)
		if member == "" {
			return
		}
		if _, err := pool.Exec(ctx, `UPDATE services SET is_system = true, system_id = $1 WHERE organization_id = $2 AND service_name = $3`, id, org, member); err != nil {
			t.Fatal(err)
		}
	}
	system("orders broker", "orders-api")
	system("orders empty", "")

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
	get := func(cookie string, fn http.HandlerFunc, query string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/global-search?"+query, nil)
		req.AddCookie(&http.Cookie{Name: middleware.SessionCookieName, Value: cookie})
		rec := httptest.NewRecorder()
		h.AuthMW.Require(fn)(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", query, rec.Code, rec.Body)
		}
		return rec
	}
	// found is what the names half returns, as "type:label".
	found := func(cookie, q string) []string {
		t.Helper()
		var resp GlobalSearchResponse
		if err := json.Unmarshal(get(cookie, h.globalSearch, "part=names&q="+q).Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.Unavailable) > 0 {
			t.Fatalf("sources failed: %v", resp.Unavailable)
		}
		out := []string{}
		for _, g := range resp.Groups {
			for _, hit := range g.Hits {
				out = append(out, hit.Type+":"+hit.Label)
			}
		}
		return out
	}
	reach := func(cookie string) (a telemetryAccess) {
		t.Helper()
		get(cookie, func(_ http.ResponseWriter, r *http.Request) { a = h.telemetrySearchAccess(r, ParseRange(r, time.Hour)) }, "q=x")
		return a
	}
	want := func(t *testing.T, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("found %q, want %q", got, want)
		}
	}

	t.Run("an admin finds everything", func(t *testing.T) {
		c := session("boss", identity.RoleAdmin, nil)
		want(t, found(c, "orders"), "integration:orders", "integration:orders-returns", "service:orders-api", "system:orders broker", "system:orders empty")
		want(t, found(c, "payroll"), "integration:payroll", "service:payroll-api")
		if a := reach(c); !a.Messages.Unrestricted || a.Logs.EmptyAccess || a.Metrics.EmptyAccess {
			t.Errorf("an admin is restricted: %+v", a)
		}
	})

	t.Run("a member of no team finds nothing", func(t *testing.T) {
		c := session("newcomer", identity.RoleViewer, nil)
		want(t, found(c, "orders"))
		if a := reach(c); !a.Messages.Empty || !a.Logs.EmptyAccess || !a.Metrics.EmptyAccess {
			t.Errorf("a member of no team has reach: %+v", a)
		}
	})

	t.Run("an integration grant reaches that integration and its messages", func(t *testing.T) {
		c := session("orders-desk", identity.RoleEditor, &identity.AccessPolicyInput{
			Kind: identity.PolicyIntegration, TargetIntegrationID: orders.String(),
		})
		want(t, found(c, "orders"), "integration:orders")
		want(t, found(c, "payroll"))
		a := reach(c)
		if a.Messages.Empty || a.Messages.Unrestricted || !slices.Equal(a.Messages.ServiceIn, []string{"orders-api"}) {
			t.Errorf("messages are not bounded to the granted slice: %+v", a.Messages)
		}
		if !a.Logs.EmptyAccess || !a.Metrics.EmptyAccess {
			t.Error("an integration grant opened logs or metrics across the cell")
		}
	})

	t.Run("a grant of messages reads no logs or metrics", func(t *testing.T) {
		c := session("messages-only", identity.RoleViewer, &identity.AccessPolicyInput{
			Kind: identity.PolicyService, TargetServiceName: "orders-api", Signals: []identity.Signal{identity.SignalMessages},
		})
		want(t, found(c, "orders"), "integration:orders", "integration:orders-returns", "service:orders-api", "system:orders broker")
		want(t, found(c, "payroll"))
		a := reach(c)
		if a.Messages.Empty {
			t.Error("the granted service's messages are not searched")
		}
		if !a.Logs.EmptyAccess || !a.Metrics.EmptyAccess {
			t.Error("a grant without logs and metrics reads them in the search")
		}
	})

	// A schema telemetry named is part of that telemetry: its name and who
	// uses it reach only those who may see a service that carried it (#52).
	t.Run("a discovered schema follows its services", func(t *testing.T) {
		d, err := schemas.Discovery{Attributes: []schemas.DiscoveryAttribute{{Key: "type"}}}.Normalize()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.Schemas.SaveDiscovery(ctx, org, d); err != nil {
			t.Fatal(err)
		}
		st, err := h.Schemas.GetDiscovery(ctx, org)
		if err != nil {
			t.Fatal(err)
		}
		var rows []store.SchemaValue
		for _, v := range [][2]string{{"payslip.sent", "payroll-api"}, {"payslip.shared", "payroll-api"}, {"payslip.shared", "orders-api"}} {
			rows = append(rows, store.SchemaValue{Attribute: "type", Value: v[0], ServiceName: v[1], SpanKind: "producer", Spans: 1, FirstSeenAt: now, LastSeenAt: now})
		}
		if _, err := h.Schemas.RecordSightings(ctx, org, st, rows, now); err != nil {
			t.Fatal(err)
		}
		if _, err := h.Schemas.Create(ctx, org, schemas.Input{Name: "payslip by hand"}); err != nil {
			t.Fatal(err)
		}
		listed := func(cookie string) (out []string) {
			t.Helper()
			var resp struct{ Schemas []schemas.Schema }
			if err := json.Unmarshal(get(cookie, h.listSchemas, "content=0").Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			for _, s := range resp.Schemas {
				for _, u := range s.Usage {
					out = append(out, s.Name+"<-"+u.ServiceName)
				}
				if len(s.Usage) != s.UsageCount {
					t.Errorf("%s says it has %d links and shows %d", s.Name, s.UsageCount, len(s.Usage))
				}
			}
			return out
		}
		boss, desk, newcomer := session("boss2", identity.RoleAdmin, nil),
			session("desk2", identity.RoleViewer, &identity.AccessPolicyInput{Kind: identity.PolicyService, TargetServiceName: "orders-api"}),
			session("newcomer2", identity.RoleViewer, nil)
		want(t, listed(boss), "payslip.sent<-payroll-api", "payslip.shared<-orders-api", "payslip.shared<-payroll-api")
		want(t, listed(desk), "payslip.shared<-orders-api")
		want(t, listed(newcomer))
		want(t, found(desk, "payslip"), "schema:payslip by hand", "schema:payslip.shared")
		want(t, found(newcomer, "payslip"), "schema:payslip by hand")

		var hidden uuid.UUID
		all, err := h.Schemas.List(ctx, org, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range all {
			if s.Name == "payslip.sent" {
				hidden = s.ID
			}
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/schemas/"+hidden.String(), nil)
		req.SetPathValue("id", hidden.String())
		req.AddCookie(&http.Cookie{Name: middleware.SessionCookieName, Value: desk})
		rec := httptest.NewRecorder()
		h.AuthMW.Require(h.getSchema)(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("a hidden schema answers %d %s", rec.Code, rec.Body)
		}
	})
}
