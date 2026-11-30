// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

// A team's collector events reach only subscriptions the team or an org
// admin set up, and a team subscription's deliveries are read by the
// team and org admins: the people who can see the team's collectors.
//
//	go test -tags integration ./services/cell-api/internal/api/ -run TestCollectorEventsStayInTheTeam
package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sluicio/sluicio-app/pkg/license"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/alerting"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/eventsubs"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/identity"
)

func TestCollectorEventsStayInTheTeam(t *testing.T) {
	pool, ctx := newIsolationDB(t)
	idStore := identity.NewStore(pool)
	alerts := alerting.NewStore(pool)
	h := &Handlers{
		Identity:  idStore,
		Alerts:    alerts,
		EventSubs: eventsubs.NewStore(pool),
		License:   license.NewEntitledForTest(license.FeatureRBACAdvanced),
		AuthMW:    &middleware.Resolver{Identity: idStore},
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/event-subscriptions", h.createEventSubscription)
	mux.HandleFunc("PUT /api/v1/event-subscriptions/{id}", h.updateEventSubscription)
	mux.HandleFunc("GET /api/v1/event-subscriptions/{id}/deliveries", h.listEventDeliveries)
	root := h.AuthMW.Wrap(nil, mux)

	org, _ := idStore.CreateOrg(ctx, "Acme", "acme")
	team, _ := idStore.CreateGroup(ctx, org.ID, identity.GroupInput{Name: "platform", Slug: "platform"})
	ch, err := alerts.CreateChannel(ctx, alerting.NotificationChannel{OrganizationID: org.ID, Name: "hook", Kind: alerting.ChannelWebhook,
		Config: map[string]string{"url": "https://hooks.example.test/x"}})
	if err != nil {
		t.Fatal(err)
	}
	session := func(email string, role, teamRole identity.Role) string {
		u, _ := idStore.CreateUser(ctx, email, email)
		_ = idStore.AddMember(ctx, u.ID, org.ID, role)
		if teamRole != "" {
			_ = idStore.AddGroupMember(ctx, u.ID, team.ID, teamRole)
		}
		s, _ := idStore.CreateSession(ctx, u.ID, time.Hour, "test")
		return s.ID
	}
	outsider := session("org-editor@acme", identity.RoleEditor, "")
	member := session("member@acme", identity.RoleViewer, identity.RoleEditor)
	do := func(cookie, method, path string, body any) (int, map[string]any) {
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = strings.NewReader(string(b))
		}
		req := httptest.NewRequest(method, path, rd)
		req.AddCookie(&http.Cookie{Name: middleware.SessionCookieName, Value: cookie})
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	sub := func(filters ...string) map[string]any {
		return map[string]any{"name": "s", "group_id": team.ID.String(), "event_filters": filters, "channel_id": ch.ID.String()}
	}

	// An org editor outside the team manages its subscriptions, but not
	// one that would carry its collectors' events, whichever filter says so.
	for _, f := range []string{"com.sluicio.collector.plain_secret", "com.sluicio.*", "*"} {
		if code, out := do(outsider, "POST", "/api/v1/event-subscriptions", sub(f)); code != http.StatusForbidden {
			t.Errorf("outsider subscribed the team to %s: %d %v", f, code, out)
		}
	}
	code, out := do(outsider, "POST", "/api/v1/event-subscriptions", sub("com.sluicio.alert.fired"))
	if code != http.StatusCreated {
		t.Fatalf("outsider's alert subscription: %d %v", code, out)
	}
	id := out["id"].(string)
	if code, _ := do(outsider, "PUT", "/api/v1/event-subscriptions/"+id, sub("com.sluicio.*")); code != http.StatusForbidden {
		t.Errorf("outsider widened a team subscription to collector events: %d", code)
	}
	// The team itself may.
	if code, out := do(member, "POST", "/api/v1/event-subscriptions", sub("com.sluicio.collector.plain_secret")); code != http.StatusCreated {
		t.Fatalf("team member's collector subscription: %d %v", code, out)
	}
	// Deliveries of a team subscription are the team's to read.
	if code, _ := do(outsider, "GET", "/api/v1/event-subscriptions/"+id+"/deliveries", nil); code != http.StatusNotFound {
		t.Errorf("outsider read a team subscription's deliveries: %d", code)
	}
	if code, _ := do(member, "GET", "/api/v1/event-subscriptions/"+id+"/deliveries", nil); code != http.StatusOK {
		t.Errorf("team member reads its deliveries: %d", code)
	}
}
