// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

// Suggested schemas (#44, step two) from a registry's sync to a person's
// answer: what the registry defines and the telemetry carries is filed once,
// only those who may see the service see it, approving does what doing it by
// hand does, and a no stays a no.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/catalog"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/identity"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/integrations"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/proposals"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/schemas"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/xregistry"
)

// spansRead stands in for ClickHouse: it answers with the spans the
// attributes asked for match, once per pass.
type spansRead struct {
	spans []store.SchemaValue
	reads int
}

func (s *spansRead) SchemaValues(_ context.Context, attrs []store.SchemaAttribute, _ *store.IntegrationSlice, from, to time.Time) ([]store.SchemaValue, error) {
	s.reads++
	var out []store.SchemaValue
	for _, v := range s.spans {
		for _, a := range attrs {
			if a.Key == v.Attribute && slices.Contains(a.OnlyValues, v.Value) && slices.Contains(a.Kinds, v.SpanKind) &&
				!v.LastSeenAt.Before(from) && v.LastSeenAt.Before(to) {
				out = append(out, v)
				break
			}
		}
	}
	return out, nil
}

func TestSchemaSuggestions(t *testing.T) {
	pool, ctx := newIsolationDB(t)
	idStore := identity.NewStore(pool)
	ints := integrations.NewStore(pool)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := &Handlers{
		Identity: idStore, Integrations: ints, Catalog: catalog.NewStore(pool), Proposals: proposals.NewStore(pool), Schemas: schemas.NewStore(pool),
		Resolver: integrations.NewResolver(ints, time.Minute), AuthMW: &middleware.Resolver{Identity: idStore}, Logger: log,
	}
	mux := http.NewServeMux()
	h.Mount(mux)
	server := h.AuthMW.Wrap(nil, mux)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	org := createOrg(t, ctx, pool, "org-a", "Org A")
	now := time.Now().UTC()
	for _, s := range []string{"shop", "erp"} {
		_, err := pool.Exec(ctx, `INSERT INTO services (organization_id, service_name, first_seen_at, last_seen_at) VALUES ($1, $2, now(), now())`, org, s)
		must(err)
	}

	// An editor who sees only shop, and an administrator.
	session := func(email string, role identity.Role, service string) string {
		t.Helper()
		u, err := idStore.CreateUser(ctx, email, email)
		must(err)
		must(idStore.AddMember(ctx, u.ID, org, role))
		if service != "" {
			g, err := idStore.CreateGroup(ctx, org, identity.GroupInput{Name: email, Slug: service})
			must(err)
			_, err = idStore.CreatePolicy(ctx, g.ID, identity.AccessPolicyInput{Kind: identity.PolicyService, TargetServiceName: service})
			must(err)
			must(idStore.AddGroupMember(ctx, u.ID, g.ID, identity.RoleEditor))
		}
		s, err := idStore.CreateSession(ctx, u.ID, time.Hour, "test")
		must(err)
		return s.ID
	}
	admin, editor := session("admin@example.test", identity.RoleAdmin, ""), session("editor@example.test", identity.RoleEditor, "shop")
	do := func(sess, method, path string, body any) (int, map[string]any) {
		t.Helper()
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(b))
		req.AddCookie(&http.Cookie{Name: middleware.SessionCookieName, Value: sess})
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	ids := map[string]string{}
	inbox := func(sess string) []string {
		t.Helper()
		_, out := do(sess, http.MethodGet, "/api/v1/proposals?state=pending", nil)
		labels := []string{}
		for _, p := range out["proposals"].([]any) {
			m := p.(map[string]any)
			labels = append(labels, m["target_label"].(string))
			ids[m["target_label"].(string)] = m["id"].(string)
		}
		slices.Sort(labels)
		if n := int(out["pending_count"].(float64)); n != len(labels) {
			t.Errorf("pending_count %d beside %d proposals", n, len(labels))
		}
		return labels
	}
	want := func(what string, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}

	// The registry, and what it says its messages carry.
	in, err := schemas.RegistryInput{Name: "contracts", URL: "https://registry.example"}.Normalize(nil)
	must(err)
	reg, err := h.Schemas.CreateRegistry(ctx, org, in)
	must(err)
	body := "{}"
	version := func(schema, v string, def bool) xregistry.Version {
		return xregistry.Version{Group: "g", Schema: schema, Version: v, Default: def, Content: &body, Epoch: 1}
	}
	read := xregistry.Read{
		Versions: []xregistry.Version{version("Order", "1", false), version("Order", "2", true), version("Parcel", "1", true)},
		Messages: []xregistry.Message{
			{Group: "m", ID: "created", Name: "Order created", Type: "com.example.order.created", SchemaGroup: "g", Schema: "Order"},
			{Group: "m", ID: "sent", SchemaGroup: "g", Schema: "Parcel", Destinations: []string{"parcels"}},
			{Group: "m", ID: "lost", Type: "lost", SchemaGroup: "not-read", Schema: "Other"},
		},
	}
	res, err := h.Schemas.ApplyRegistry(ctx, org, reg, read, now)
	must(err)
	if res.Messages != 3 {
		t.Errorf("messages %d", res.Messages)
	}
	span := func(attr, value, svc, kind string) store.SchemaValue {
		return store.SchemaValue{Attribute: attr, Value: value, ServiceName: svc, SpanKind: kind, Environment: "prod", Spans: 3, FirstSeenAt: now.Add(-time.Hour), LastSeenAt: now.Add(-time.Hour)}
	}
	ch := &spansRead{spans: []store.SchemaValue{
		span("cloudevents.event_type", "com.example.order.created", "shop", "producer"),
		span("cloudevents.event_type", "com.example.order.created", "erp", "consumer"),
		span("messaging.destination.name", "parcels", "erp", "producer"),
		span("cloudevents.event_type", "lost", "erp", "producer"),
	}}
	suggester := &schemas.Suggester{CH: ch, Store: h.Schemas, Inbox: SchemaSuggestions{H: h}, Org: org, Log: log}
	pass := func(at time.Time) { t.Helper(); must(suggester.Pass(ctx, at)) }

	// Without discovery there is one per service. The editor sees shop's.
	pass(now)
	want("the administrator's inbox", inbox(admin), "erp receives Order version 2", "erp sends Parcel version 1", "shop sends Order version 2")
	want("the editor's", inbox(editor), "shop sends Order version 2")
	if code, _ := do(editor, http.MethodPost, "/api/v1/proposals/"+ids["erp sends Parcel version 1"]+"/reject", nil); code != http.StatusNotFound {
		t.Errorf("a proposal about a hidden service: %d", code)
	}
	list, err := h.Proposals.List(ctx, org, "", 0)
	must(err)
	if p := list[0]; p.ProposedByKind != "cell" || p.ProposedByLabel != "Schema registry contracts" || !strings.Contains(p.Rationale, "The registry contracts says the message") {
		t.Errorf("filed as %+v", p)
	}

	// Approving adds the schema beside what is there.
	parcel := func() uuid.UUID {
		rows, err := h.Schemas.List(ctx, org, nil)
		must(err)
		return rows[slices.IndexFunc(rows, func(s schemas.Schema) bool { return s.Name == "Parcel" })].ID
	}()
	must(h.Schemas.SetServiceSchemas(ctx, org, "shop", nil, []uuid.UUID{parcel}))
	if code, out := do(editor, http.MethodPost, "/api/v1/proposals/"+ids["shop sends Order version 2"]+"/approve", nil); code != http.StatusOK {
		t.Fatalf("approve: %d %v", code, out)
	}
	set := func(svc string) []string {
		links, err := h.Schemas.LinksFor(ctx, org, []string{svc}, uuid.Nil, nil)
		must(err)
		out := []string{}
		for _, l := range links[svc] {
			out = append(out, string(l.Direction)+" "+l.Name+" "+l.Version)
		}
		return out
	}
	want("shop's schemas", set("shop"), "out Order 2", "out Parcel 1")

	// An answer is an answer: rejected, or approved and taken off again.
	if code, _ := do(admin, http.MethodPost, "/api/v1/proposals/"+ids["erp sends Parcel version 1"]+"/reject", nil); code != http.StatusOK {
		t.Errorf("reject: %d", code)
	}
	must(h.Schemas.SetServiceSchemas(ctx, org, "shop", nil, nil))
	reads := ch.reads
	_, err = pool.Exec(ctx, `DELETE FROM background_watermarks`)
	must(err)
	pass(now)
	want("after another look at the same spans", inbox(admin), "erp receives Order version 2")
	pass(now.Add(time.Minute))
	if ch.reads != reads+7+1 {
		t.Errorf("%d reads: a week once, then only what is new", ch.reads-reads)
	}

	// With discovery reading the attribute, the question is about the name.
	conf, err := schemas.Discovery{Attributes: []schemas.DiscoveryAttribute{{Key: "cloudevents.event_type"}}}.Normalize()
	must(err)
	_, err = h.Schemas.SaveDiscovery(ctx, org, conf)
	must(err)
	st, err := h.Schemas.GetDiscovery(ctx, org)
	must(err)
	_, err = h.Schemas.RecordSightings(ctx, org, st, ch.spans[:2], now)
	must(err)
	pass(now)
	const alias = "com.example.order.created is Order"
	want("with discovery", inbox(admin), alias, "erp receives Order version 2")
	want("an alias is an administrator's", inbox(editor))
	if code, _ := do(editor, http.MethodPost, "/api/v1/proposals/"+ids[alias]+"/approve", nil); code != http.StatusNotFound {
		t.Errorf("the editor approves an alias: %d", code)
	}
	if code, out := do(admin, http.MethodPost, "/api/v1/proposals/"+ids[alias]+"/approve", nil); code != http.StatusOK {
		t.Fatalf("approve: %d %v", code, out)
	}
	st, err = h.Schemas.GetDiscovery(ctx, org)
	must(err)
	if !reflect.DeepEqual(st.Config.Aliases, map[string]string{"com.example.order.created": "Order"}) {
		t.Errorf("aliases %v", st.Config.Aliases)
	}
	want("seen on erp", set("erp"), "in Order 2")
	rows, err := h.Schemas.List(ctx, org, nil)
	must(err)
	if slices.ContainsFunc(rows, func(s schemas.Schema) bool { return s.Name == "com.example.order.created" }) {
		t.Error("the name still has a schema of its own")
	}

	// A sync that could not read the definitions leaves them; one that
	// finds none takes them away.
	for _, c := range []struct {
		messages []xregistry.Message
		left     int
	}{{nil, 2}, {[]xregistry.Message{}, 0}} {
		read.Messages = c.messages
		_, err = h.Schemas.ApplyRegistry(ctx, org, reg, read, now)
		must(err)
		defs, err := h.Schemas.Definitions(ctx, org)
		must(err)
		if len(defs) != c.left {
			t.Errorf("%d definitions, want %d", len(defs), c.left)
		}
	}
}

// Only so many wait at once; the rest come when there is room.
func TestSchemaSuggestionsLeaveRoom(t *testing.T) {
	pool, ctx := newIsolationDB(t)
	h := &Handlers{Proposals: proposals.NewStore(pool), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	org := createOrg(t, ctx, pool, "org-a", "Org A")
	found := make([]schemas.Suggestion, maxSuggestionsWaiting+5)
	for i := range found {
		found[i] = schemas.Suggestion{Key: uuid.NewString(), Service: "s", Direction: schemas.DirectionIn, Schema: "x"}
	}
	in := SchemaSuggestions{H: h}
	if left, err := in.File(ctx, org, found); err != nil || left != 5 {
		t.Fatalf("left %d, %v", left, err)
	}
	if room, err := in.Room(ctx, org); err != nil || room != 0 {
		t.Errorf("room %d, %v", room, err)
	}
	if left, err := in.File(ctx, org, found[:10]); err != nil || left != 0 {
		t.Errorf("the same again: left %d, %v", left, err)
	}
}
