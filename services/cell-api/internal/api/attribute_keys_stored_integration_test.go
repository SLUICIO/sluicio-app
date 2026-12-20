// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

// The Messages tab's attribute keys come from the days the attribute-key
// job keeps, not from the spans: an integration without conditions reads
// its members' keys, one with conditions the keys of its own spans, under
// the same mark the job wrote, and a page narrowed to an environment reads
// that environment's keys.
//
//	go test -tags integration -run TestStoredAttributeKeys ./services/cell-api/internal/api/

package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/attrkeys"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/catalog"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/envctx"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/identity"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/integrations"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

func TestStoredAttributeKeys(t *testing.T) {
	pool, ctx := newIsolationDB(t)
	idStore := identity.NewStore(pool)
	integs := integrations.NewStore(pool)
	cat := catalog.NewStore(pool)
	keys := attrkeys.NewStore(pool)
	// No ClickHouse: a request that fell back to reading the spans would
	// panic on the nil store, which is the point.
	h := &Handlers{
		Identity: idStore, Integrations: integs, Catalog: cat, AttributeKeys: keys,
		AuthMW: &middleware.Resolver{Identity: idStore},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/integrations/{id}/attribute-keys", h.AuthMW.Require(h.integrationAttributeKeys))

	orgs, err := idStore.ListOrgs(ctx)
	if err != nil || len(orgs) == 0 {
		t.Fatalf("no seeded org: %v", err)
	}
	org := orgs[0].Org.ID
	u, err := idStore.CreateUser(ctx, "admin@acme.test", "admin@acme.test")
	if err != nil {
		t.Fatal(err)
	}
	if err := idStore.AddMember(ctx, u.ID, org, identity.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	sess, err := idStore.CreateSession(ctx, u.ID, time.Hour, "test")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	if _, err := cat.UpsertServices(ctx, org, []catalog.Discovery{{ServiceName: "node-red", FirstSeen: now, LastSeen: now}, {ServiceName: "erp", FirstSeen: now, LastSeen: now}}); err != nil {
		t.Fatal(err)
	}
	create := func(slug string, ms ...integrations.Matcher) uuid.UUID {
		t.Helper()
		in, err := integs.Create(ctx, integrations.IntegrationWithMatchers{Integration: integrations.Integration{OrganizationID: org, Slug: slug, Name: slug}, Matchers: ms})
		if err != nil {
			t.Fatal(err)
		}
		return in.ID
	}
	// One flow of a shared Node-RED runtime, told apart by a condition
	// that sits in the same group as the service.
	orders := create("orders",
		integrations.Matcher{Attribute: "flow", Operator: integrations.OperatorEquals, Value: "orders"},
		integrations.Matcher{Attribute: integrations.ServiceNameAttribute, Operator: integrations.OperatorEquals, Value: "node-red"},
	)
	erp := create("erp", integrations.Matcher{Attribute: integrations.ServiceNameAttribute, Operator: integrations.OperatorEquals, Value: "erp"})
	for id, members := range map[uuid.UUID][]string{orders: {"node-red"}, erp: {"erp"}} {
		if err := cat.ReplaceIntegrationServices(ctx, id, org, members); err != nil {
			t.Fatal(err)
		}
	}

	day := now.Truncate(24 * time.Hour)
	row := func(svc, env, key string, spans uint64) store.AttributeKeyDay {
		return store.AttributeKeyDay{ServiceName: svc, Environment: env, Day: day, Source: "span", Key: key, Spans: spans, LastSeen: now.Add(-time.Minute)}
	}
	// What the job writes: the services' rows, and the integration's own
	// under the mark it names from the scopes it lists.
	if err := keys.Record(ctx, org, uuid.Nil, attrkeys.ServicesMark(), true, []store.AttributeKeyDay{
		row("node-red", "prod", "invoice.id", 50), row("node-red", "prod", "order.id", 30), row("erp", "prod", "erp.doc", 7), row("erp", "staging", "erp.debug", 2),
	}, now); err != nil {
		t.Fatal(err)
	}
	scopes, err := h.SlicedIntegrations(ctx, org)
	if err != nil || len(scopes) != 1 || scopes[0].ID != orders {
		t.Fatalf("sliced integrations %+v (%v), want orders alone", scopes, err)
	}
	if err := keys.Record(ctx, org, orders, attrkeys.SliceMark(orders, scopes[0].Services, scopes[0].Groups), true, []store.AttributeKeyDay{row("node-red", "prod", "order.id", 30)}, now); err != nil {
		t.Fatal(err)
	}

	get := func(id uuid.UUID, env ...string) map[string]uint64 {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/integrations/"+id.String()+"/attribute-keys?range=7d", nil)
		if len(env) > 0 {
			req = req.WithContext(envctx.WithSet(req.Context(), env))
		}
		req.AddCookie(&http.Cookie{Name: middleware.SessionCookieName, Value: sess.ID})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("attribute keys: %d %s", rec.Code, rec.Body.String())
		}
		var body struct {
			Keys []AttributeKeyInfo `json:"attribute_keys"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		out := map[string]uint64{}
		for _, k := range body.Keys {
			out[k.Key] = k.UseCount
		}
		return out
	}

	// The flow's own keys, not the runtime's: invoice.id is another flow's.
	if got := get(orders); len(got) != 1 || got["order.id"] != 30 {
		t.Errorf("orders: %v, want its own order.id alone", got)
	}
	if got := get(erp); len(got) != 2 || got["erp.doc"] != 7 || got["erp.debug"] != 2 {
		t.Errorf("erp: %v, want its member's keys", got)
	}
	if got := get(erp, "prod"); len(got) != 1 || got["erp.doc"] != 7 {
		t.Errorf("erp in prod: %v, want prod's key alone", got)
	}
}
