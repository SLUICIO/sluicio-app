// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

// A trim from the Trim ingestion panels applied to collectors through the
// real auth chain: only collectors the caller may change are offered,
// and the change goes into the pipelines that send to Sluicio alone.
//
//	go test -tags integration ./services/cell-api/internal/api/ -run TestTrimToCollector
package api

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/collectors"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/identity"
)

func TestTrimToCollector(t *testing.T) {
	pool, ctx := newIsolationDB(t)
	idStore := identity.NewStore(pool)
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	keys, err := collectors.ParseKeys(base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	store := collectors.New(pool, keys)
	h := &Handlers{
		Identity:   idStore,
		Collectors: store,
		AuthMW:     &middleware.Resolver{Identity: idStore},
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/collectors/trim", h.listTrimCollectors)
	mux.HandleFunc("POST /api/v1/collectors/{id}/trim", h.previewTrimCollectorChange)
	root := h.AuthMW.Wrap(nil, mux)

	org, _ := idStore.CreateOrg(ctx, "Acme", "acme")
	team, _ := idStore.CreateGroup(ctx, org.ID, identity.GroupInput{Name: "platform", Slug: "platform"})
	other, _ := idStore.CreateGroup(ctx, org.ID, identity.GroupInput{Name: "payments", Slug: "payments"})
	_, tok, _ := store.CreateToken(ctx, org.ID, team.ID, "t", nil)
	supervisorCaps := uint64(1 | 2 | 4 | 2048)
	sup, _, _ := store.Observe(ctx, collectors.Observation{OrgID: org.ID, GroupID: team.ID, TokenID: tok.ID, InstanceUID: "sup", Transport: "websocket",
		Capabilities: &supervisorCaps, Description: map[string]string{"host.name": "gw-1", "service.version": "0.166.0"}})
	stored := `exporters:
  otlp_http/sluicio:
    endpoint: https://ingest.example.test
    headers:
      authorization: Bearer real-secret
service:
  pipelines:
    logs:
      receivers: [otlp]
      processors: [batch]
      exporters: [otlp_http/sluicio]
`
	if _, err := store.RecordConfig(ctx, sup, []collectors.ConfigFile{{Body: "effective: {}"}, {Name: collectors.RawConfigFile, Body: stored}}); err != nil {
		t.Fatal(err)
	}

	session := func(email string, teamRole identity.Role, g uuid.UUID) string {
		u, _ := idStore.CreateUser(ctx, email, email)
		_ = idStore.AddMember(ctx, u.ID, org.ID, identity.RoleViewer)
		_ = idStore.AddGroupMember(ctx, u.ID, g, teamRole)
		s, _ := idStore.CreateSession(ctx, u.ID, time.Hour, "test")
		return s.ID
	}
	editor := session("editor@acme", identity.RoleEditor, team.ID)
	viewer := session("viewer@acme", identity.RoleViewer, team.ID)
	otherEditor := session("other@acme", identity.RoleEditor, other.ID)

	do := func(cookie, path string, body any) (int, map[string]any) {
		b, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", path, strings.NewReader(string(b)))
		req.AddCookie(&http.Cookie{Name: middleware.SessionCookieName, Value: cookie})
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	trim := map[string]any{"conditions": []map[string]string{
		{"context": "log_record", "condition": `resource.attributes["service.name"] == "orders" and severity_number < SEVERITY_NUMBER_WARN`},
	}}

	listed := func(who string) []any {
		code, out := do(who, "/api/v1/collectors/trim", trim)
		if code != http.StatusOK {
			t.Fatalf("list: %d %v", code, out)
		}
		return out["collectors"].([]any)
	}
	rows := listed(editor)
	if len(rows) != 1 {
		t.Fatalf("editor sees %d collectors, want 1", len(rows))
	}
	row := rows[0].(map[string]any)
	if ch, _ := row["changed"].([]any); len(ch) != 1 || ch[0] != "logs" {
		t.Fatalf("changed = %v (%v)", row["changed"], row["unavailable"])
	}
	// Only collectors the caller may change are offered.
	if n := len(listed(viewer)); n != 0 {
		t.Errorf("a team viewer was offered %d collectors", n)
	}
	if n := len(listed(otherEditor)); n != 0 {
		t.Errorf("another team's editor was offered %d collectors", n)
	}

	base := "/api/v1/collectors/" + sup.String() + "/trim"
	code, change := do(editor, base, trim)
	if code != http.StatusOK {
		t.Fatalf("preview: %d %v", code, change)
	}
	after, _ := change["config"].(string)
	for _, want := range []string{"filter/sluicio-trim:", "log_record:", "processors: [filter/sluicio-trim, batch]"} {
		if !strings.Contains(after, want) {
			t.Errorf("change lacks %q:\n%s", want, after)
		}
	}
	// What is reviewed is masked, before and after.
	if strings.Contains(after, "real-secret") || strings.Contains(change["before"].(string), "real-secret") {
		t.Error("a secret reached the preview")
	}
	if code, _ := do(viewer, base, trim); code != http.StatusForbidden {
		t.Errorf("viewer preview: %d, want 403", code)
	}
	bad := map[string]any{"conditions": []map[string]string{{"context": "resource", "condition": "true"}}}
	if code, _ := do(editor, base, bad); code != http.StatusBadRequest {
		t.Errorf("unknown context: %d, want 400", code)
	}
}
