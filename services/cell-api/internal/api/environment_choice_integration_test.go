// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

// One environment choice for the whole app (#49): what is listed from
// Postgres follows ?env= like the telemetry does. The alerts, the bell, the
// schemas and the search each read every environment whatever was chosen.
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

	"github.com/sluicio/sluicio-app/services/cell-api/internal/alerting"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/catalog"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/envctx"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/identity"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/integrations"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/maps"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/metadata"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/schemas"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/servicetypes"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/settings"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/tags"
)

func TestListsFollowTheEnvironmentChoice(t *testing.T) {
	pool, ctx := newIsolationDB(t)
	idStore := identity.NewStore(pool)
	ints := integrations.NewStore(pool)
	cat := catalog.NewStore(pool)
	alerts := alerting.NewStore(pool)
	h := &Handlers{
		Identity: idStore, Integrations: ints, Catalog: cat, Alerts: alerts,
		Resolver: integrations.NewResolver(ints, time.Minute),
		Tags:     tags.NewStore(pool), Metadata: metadata.NewStore(pool),
		Maps: maps.NewStore(pool), Schemas: schemas.NewStore(pool), Settings: settings.NewStore(pool),
		ServiceFacets: servicetypes.NewRegistry(),
		AuthMW:        &middleware.Resolver{Identity: idStore},
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	orgs, err := idStore.ListOrgs(ctx)
	if err != nil || len(orgs) == 0 {
		t.Fatalf("no seeded org: %v", err)
	}
	org := orgs[0].Org.ID
	now := time.Now().UTC()
	old := now.Add(-60 * 24 * time.Hour)

	// orders runs in two production environments and in test; refunds is
	// new and runs in test alone; nobody has seen orders-batch for a month.
	_, err = cat.UpsertServices(ctx, org, []catalog.Discovery{
		{ServiceName: "orders-api", FirstSeen: old, LastSeen: now},
		{ServiceName: "orders-batch", FirstSeen: old, LastSeen: now.Add(-30 * 24 * time.Hour)},
		{ServiceName: "orders-refunds", FirstSeen: now.Add(-time.Hour), LastSeen: now},
	})
	must(err)
	seen := []catalog.EnvironmentSeen{
		{ServiceName: "orders-api", Environment: "prod-eu", FirstSeen: old, LastSeen: now},
		{ServiceName: "orders-api", Environment: "prod-us", FirstSeen: old, LastSeen: now},
		{ServiceName: "orders-api", Environment: "test", FirstSeen: old, LastSeen: now},
		{ServiceName: "orders-batch", Environment: "prod-eu", FirstSeen: old, LastSeen: now.Add(-30 * 24 * time.Hour)},
		{ServiceName: "orders-refunds", Environment: "test", FirstSeen: now.Add(-time.Hour), LastSeen: now},
	}
	must(cat.UpsertServiceEnvironments(ctx, org, seen, false))

	integration := func(name string, declared []string, services ...string) integrations.Integration {
		t.Helper()
		in, err := ints.Create(ctx, integrations.IntegrationWithMatchers{Integration: integrations.Integration{OrganizationID: org, Slug: name, Name: name}})
		must(err)
		must(cat.ReplaceIntegrationServices(ctx, in.ID, org, services))
		if declared != nil {
			must(ints.SetDeclaredEnvironments(ctx, org, in.ID, declared))
		}
		return in.Integration
	}
	orders := integration("orders", nil, "orders-api")
	integration("orders-refund", nil, "orders-refunds")
	integration("orders-planned", []string{"prod-us"}, "orders-refunds")

	rule, err := alerts.CreateRule(ctx, alerting.AlertRule{
		OrganizationID: org, IntegrationID: &orders.ID, Name: "Queue depth", Signal: "metric",
		Spec:     alerting.MetricRuleSpec{MetricName: "queue.depth", Aggregation: "max", Operator: alerting.OpGT, Threshold: 10, ForWindow: "5m"},
		Severity: "critical", Enabled: true, ResolveMode: alerting.ResolveAuto,
	})
	must(err)
	open := func(summary string, labels map[string]string) {
		t.Helper()
		_, err := alerts.OpenInstance(ctx, rule.ID, summary, labels, summary)
		must(err)
	}
	open("in prod-eu", map[string]string{alerting.EnvironmentLabel: "prod-eu"})
	open("in test", map[string]string{alerting.EnvironmentLabel: "test"})
	open("in test too", map[string]string{alerting.EnvironmentLabel: "test"})
	open("without one", map[string]string{alerting.EnvironmentLabel: ""})
	open("everywhere", map[string]string{})

	u, err := idStore.CreateUser(ctx, "boss@acme.test", "boss")
	must(err)
	must(idStore.AddMember(ctx, u.ID, org, identity.RoleAdmin))
	session, err := idStore.CreateSession(ctx, u.ID, time.Hour, "test")
	must(err)
	get := func(fn http.HandlerFunc, query string, into any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/x?"+query, nil)
		req.AddCookie(&http.Cookie{Name: middleware.SessionCookieName, Value: session.ID})
		rec := httptest.NewRecorder()
		h.AuthMW.Require(h.WithEnvironmentParam(fn).ServeHTTP)(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", query, rec.Code, rec.Body)
		}
		must(json.Unmarshal(rec.Body.Bytes(), into))
	}
	want := func(t *testing.T, what string, got []string, want ...string) {
		t.Helper()
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}

	t.Run("production is every environment with the role", func(t *testing.T) {
		for query, names := range map[string][]string{
			"env=@production":          {"prod-eu", "prod-us"},
			"env=@production&env=test": {"prod-eu", "prod-us", "test"},
			"env=(none)":               {""},
			"env=*":                    nil,
			"env=":                     nil,
			"":                         nil,
		} {
			var got []string
			var ignored any
			get(func(w http.ResponseWriter, r *http.Request) {
				got, _ = envctx.Set(r.Context())
				_, _ = w.Write([]byte("{}"))
			}, query, &ignored)
			want(t, query, slices.Clone(got), names...)
		}
	})

	t.Run("the picker lists them", func(t *testing.T) {
		var resp struct {
			Environments, Production []string
			OpenOn                   string `json:"open_on"`
		}
		get(h.listEnvironments, "range=7d&env=", &resp)
		want(t, "environments", resp.Environments, "prod-eu", "prod-us", "test")
		want(t, "production", resp.Production, "prod-eu", "prod-us")
		if resp.OpenOn != settings.OpenOnAll {
			t.Errorf("pages start on %q without a setting", resp.OpenOn)
		}
	})

	t.Run("alerts", func(t *testing.T) {
		listed := func(query string) (out []string) {
			var resp struct{ Instances []alerting.InstanceView }
			get(h.listAlertInstances, query, &resp)
			for _, i := range resp.Instances {
				out = append(out, i.Summary)
			}
			return out
		}
		want(t, "all", listed(""), "in prod-eu", "in test", "in test too", "without one", "everywhere")
		want(t, "production", listed("env=@production"), "in prod-eu", "everywhere")
		want(t, "none", listed("env=(none)"), "without one", "everywhere")
		// Narrowed before the limit, or newer alerts elsewhere push it out.
		if got := listed("env=prod-eu&limit=2"); len(got) != 2 {
			t.Errorf("limit 2 in prod-eu: %q", got)
		}
	})

	t.Run("a check's state", func(t *testing.T) {
		for query, n := range map[string]int{"": 5, "env=test": 3, "env=prod-us": 1} {
			var resp struct{ States map[string]alerting.RuleState }
			get(h.listAlertRules, query, &resp)
			if st := resp.States[rule.ID.String()]; st.FiringInstances != n {
				t.Errorf("%q: %d firing, want %d", query, st.FiringInstances, n)
			}
		}
	})

	t.Run("the bell counts here and says how many are elsewhere", func(t *testing.T) {
		var resp struct {
			NewServices []newServiceDigest `json:"new_services"`
			Failures    []failureDigest
			Counts      map[string]int
		}
		get(h.getDigest, "env=@production", &resp)
		if len(resp.NewServices) != 0 || len(resp.Failures) != 2 {
			t.Errorf("new services %+v, failures %+v", resp.NewServices, resp.Failures)
		}
		// Two alerts in test, one without an environment, and the new
		// service that runs in test.
		if resp.Counts["other_environments"] != 4 {
			t.Errorf("elsewhere: %d, want 4", resp.Counts["other_environments"])
		}
	})

	t.Run("the search finds what runs here and counts the rest", func(t *testing.T) {
		found := func(query string) (out []string) {
			var resp GlobalSearchResponse
			get(h.globalSearch, "part=names&q=orders"+query, &resp)
			for _, g := range resp.Groups {
				for _, hit := range g.Hits {
					out = append(out, hit.Type+":"+hit.Label)
				}
				for range g.InOtherEnvironments {
					out = append(out, g.Type+" elsewhere")
				}
			}
			return out
		}
		want(t, "all", found(""), "integration:orders", "integration:orders-planned", "integration:orders-refund",
			"service:orders-api", "service:orders-batch", "service:orders-refunds")
		want(t, "production", found("&env=@production"), "integration:orders", "integration:orders-planned", "integration elsewhere",
			"service:orders-api", "service elsewhere", "service elsewhere")
	})

	t.Run("schemas", func(t *testing.T) {
		d, err := schemas.Discovery{Attributes: []schemas.DiscoveryAttribute{{Key: "type"}}}.Normalize()
		must(err)
		_, err = h.Schemas.SaveDiscovery(ctx, org, d)
		must(err)
		st, err := h.Schemas.GetDiscovery(ctx, org)
		must(err)
		week := now.Add(-7 * 24 * time.Hour).Truncate(time.Microsecond)
		_, err = h.Schemas.RecordSightings(ctx, org, st, []store.SchemaValue{
			{Attribute: "type", Value: "order.created", ServiceName: "orders-api", SpanKind: "producer", Environment: "prod-eu", Spans: 1, FirstSeenAt: week, LastSeenAt: week},
			{Attribute: "type", Value: "order.created", ServiceName: "orders-refunds", SpanKind: "consumer", Environment: "test", Spans: 1, FirstSeenAt: now, LastSeenAt: now},
			{Attribute: "type", Value: "order.refunded", ServiceName: "orders-refunds", SpanKind: "producer", Environment: "test", Spans: 1, FirstSeenAt: now, LastSeenAt: now},
		}, now)
		must(err)
		_, err = h.Schemas.Create(ctx, org, schemas.Input{Name: "by hand"})
		must(err)
		var resp struct{ Schemas []schemas.Schema }
		get(h.listSchemas, "env=@production", &resp)
		var got []string
		for _, s := range resp.Schemas {
			got = append(got, s.Name)
			for _, u := range s.Usage {
				got = append(got, s.Name+"<-"+u.ServiceName)
			}
			if s.Name == "order.created" && (s.LastSeenAt == nil || !s.LastSeenAt.Equal(week)) {
				t.Errorf("last seen %v, want when it was seen in production (%v)", s.LastSeenAt, week)
			}
		}
		want(t, "production", got, "by hand", "order.created", "order.created<-orders-api")
	})

	// A changed environment attribute makes the stored ones wrong.
	must(cat.UpsertServiceEnvironments(ctx, org, seen[:1], true))
	if envs, err := cat.Environments(ctx, org); err != nil || !slices.Equal(envs, []string{"prod-eu", "prod-us"}) {
		t.Errorf("after a rebuild: %q %v (prod-us is declared)", envs, err)
	}
	// And an old one is forgotten.
	must(cat.PruneServiceEnvironments(ctx, org, now.Add(time.Hour)))
	if byService, err := cat.ServiceEnvironments(ctx, org, old, now); err != nil || len(byService) != 0 {
		t.Errorf("after pruning: %v %v", byService, err)
	}
}
