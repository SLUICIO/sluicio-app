// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

// An integration's matchers are read in one order by every reader. The
// rollup worker reads them for every integration at once and the pages one
// integration at a time, and the rollup definition hashes the conditions in
// the order they come: read in two orders, the worker built rows the pages
// never read, and they read spans instead.
package integrations_test

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/integrations"
)

func TestMatchersReadInOneOrder(t *testing.T) {
	ctx := context.Background()
	pool, org := newCloneDB(t)
	store := integrations.NewStore(pool)
	var ids []uuid.UUID
	for _, slug := range []string{"orders", "billing", "shipping"} {
		in, err := store.Create(ctx, integrations.IntegrationWithMatchers{Integration: integrations.Integration{OrganizationID: org, Slug: slug, Name: slug}})
		if err != nil {
			t.Fatal(err)
		}
		// Saved in one transaction, so they share created_at; groups out
		// of order.
		var ms []integrations.Matcher
		for i, g := range []int{2, 0, 1, 0, 2, 1, 0} {
			ms = append(ms, integrations.Matcher{Attribute: "flow", Operator: integrations.OperatorEquals, Value: slug + string(rune('a'+i)), MatchGroup: g})
		}
		if _, _, err := store.ReplaceMatchers(ctx, org, in.ID, ms, nil); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, in.ID)
	}
	// Rows rewritten move in the table, so the order they are stored in is
	// not the order they were saved in.
	if _, err := pool.Exec(ctx, `UPDATE integration_matchers SET value = value WHERE match_group = 0`); err != nil {
		t.Fatal(err)
	}

	all, err := store.AllMatchersWithIntegration(ctx, org)
	if err != nil {
		t.Fatal(err)
	}
	fromAll := map[uuid.UUID][]uuid.UUID{}
	for _, mi := range all {
		fromAll[mi.Integration.ID] = append(fromAll[mi.Integration.ID], mi.Matcher.ID)
	}
	for _, id := range ids {
		one, err := store.MatchersForIntegration(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var fromOne []uuid.UUID
		for i, m := range one {
			fromOne = append(fromOne, m.ID)
			if i > 0 {
				prev := one[i-1]
				if prev.MatchGroup > m.MatchGroup || (prev.MatchGroup == m.MatchGroup && prev.CreatedAt.Equal(m.CreatedAt) && prev.ID.String() > m.ID.String()) {
					t.Errorf("%s: matcher %d out of order after %d", id, i, i-1)
				}
			}
		}
		if !slices.Equal(fromOne, fromAll[id]) {
			t.Errorf("%s: the worker reads %v, the pages %v", id, fromAll[id], fromOne)
		}
	}
}
