// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

// The reconciler rewrites every integration's membership on every
// 30-second tick. It used to delete and re-insert all rows each time,
// which churned Postgres and reset matched_at on rows that had matched
// for months. Only the difference is written now.
//
//	go test -tags integration ./services/cell-api/internal/api/...

package api

import (
	"slices"
	"testing"
	"time"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/catalog"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/identity"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/integrations"
)

func TestMembershipRewriteWritesOnlyTheDifference(t *testing.T) {
	pool, ctx := newIsolationDB(t)
	orgs, err := identity.NewStore(pool).ListOrgs(ctx)
	if err != nil || len(orgs) == 0 {
		t.Fatalf("no seeded org: %v", err)
	}
	org := orgs[0].Org.ID
	cat := catalog.NewStore(pool)
	in, err := integrations.NewStore(pool).Create(ctx, integrations.IntegrationWithMatchers{
		Integration: integrations.Integration{OrganizationID: org, Slug: "orders", Name: "orders"},
		Matchers:    []integrations.Matcher{{Attribute: "service.name", Operator: "prefix", Value: "orders-"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	members := func() map[string]time.Time {
		t.Helper()
		rows, err := pool.Query(ctx, `SELECT service_name, matched_at FROM integration_services WHERE integration_id = $1`, in.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]time.Time{}
		for rows.Next() {
			var name string
			var at time.Time
			if err := rows.Scan(&name, &at); err != nil {
				t.Fatal(err)
			}
			out[name] = at
		}
		return out
	}
	names := func(m map[string]time.Time) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}

	if err := cat.ReplaceIntegrationServices(ctx, in.ID, org, []string{"orders-api", "orders-db"}); err != nil {
		t.Fatal(err)
	}
	first := members()

	// The same set again, as on almost every tick: nothing is rewritten.
	time.Sleep(10 * time.Millisecond)
	if err := cat.ReplaceIntegrationServices(ctx, in.ID, org, []string{"orders-api", "orders-db"}); err != nil {
		t.Fatal(err)
	}
	again := members()
	if !again["orders-api"].Equal(first["orders-api"]) {
		t.Errorf("an unchanged member was rewritten: matched_at %s, then %s", first["orders-api"], again["orders-api"])
	}

	// A member leaves and another arrives.
	if err := cat.ReplaceIntegrationServices(ctx, in.ID, org, []string{"orders-db", "orders-queue"}); err != nil {
		t.Fatal(err)
	}
	after := members()
	if got := names(after); !slices.Equal(got, []string{"orders-db", "orders-queue"}) {
		t.Fatalf("members = %v, want [orders-db orders-queue]", got)
	}
	if !after["orders-db"].Equal(first["orders-db"]) {
		t.Error("the member that stayed lost its matched_at")
	}

	// No members at all empties the set.
	if err := cat.ReplaceIntegrationServices(ctx, in.ID, org, nil); err != nil {
		t.Fatal(err)
	}
	if got := members(); len(got) != 0 {
		t.Fatalf("members = %v after an empty rewrite, want none", names(got))
	}
}
