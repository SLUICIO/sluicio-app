// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package api

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/integrations"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

func TestWithSources(t *testing.T) {
	m := 0
	members := []string{"orders-api"}
	memberGroups := [][]store.LogAttrFilter{{{Key: "flow", Op: store.AttrOpEq, Value: "x", RequireAllGroups: true, Member: &m}}}

	// Without sources nothing changes.
	if s, g := WithSources(members, memberGroups, nil, integrations.SourceMetrics); len(s) != 1 || len(g) != 1 || len(g[0]) != 1 {
		t.Fatalf("no sources: %v %v", s, g)
	}

	src := []ResolvedSource{{
		Services:    []string{"rabbitmq-prod"},
		Conditions:  []integrations.SourceCondition{{Attribute: "rabbitmq.queue.name", Operator: integrations.OperatorEquals, Value: "orders"}},
		MetricNames: []string{"rabbitmq.queue.*"},
	}}
	svcs, groups := WithSources(members, memberGroups, src, integrations.SourceMetrics)
	if len(svcs) != 2 || svcs[1] != "rabbitmq-prod" {
		t.Errorf("services: %v", svcs)
	}
	if len(groups) != 2 {
		t.Fatalf("groups: %+v", groups)
	}
	// The member group is pinned to the members, keeping its tags, so
	// it never reads the broker.
	pin := groups[0][1]
	if pin.Key != "service.name" || pin.Value != "^(?:orders-api)$" || !pin.RequireAllGroups || pin.Member != &m || pin.Source {
		t.Errorf("member pin: %+v", pin)
	}
	if len(memberGroups[0]) != 1 {
		t.Error("input modified")
	}
	sg := groups[1]
	if len(sg) != 3 || sg[0].Value != "^(?:rabbitmq-prod)$" || sg[1].Value != "orders" || sg[2].Key != store.MetricNameAttrKey || sg[2].Value != `^(?:rabbitmq\.queue\..*)$` {
		t.Errorf("source group: %+v", sg)
	}
	for _, f := range sg {
		if !f.Source {
			t.Errorf("unmarked source filter: %+v", f)
		}
	}

	// A log source takes no metric names, and members without
	// conditions still get pinned.
	_, lg := WithSources(members, nil, src, integrations.SourceLogs)
	if len(lg) != 2 || len(lg[0]) != 1 || len(lg[1]) != 2 {
		t.Errorf("logs: %+v", lg)
	}
}

func TestResolveSources(t *testing.T) {
	sys := uuid.New()
	sources := []integrations.Source{
		{Signal: integrations.SourceMetrics, OriginKind: integrations.OriginService, Origin: "rabbitmq-prod"},
		{Signal: integrations.SourceMetrics, OriginKind: integrations.OriginSystem, Origin: sys.String()},
		{Signal: integrations.SourceLogs, OriginKind: integrations.OriginService, Origin: "rabbitmq-prod"},
		{Signal: integrations.SourceMetrics, OriginKind: integrations.OriginSystem, Origin: uuid.NewString()}, // no members
	}
	members := func(_ context.Context, id uuid.UUID) ([]string, error) {
		if id == sys {
			return []string{"broker-1", "broker-2"}, nil
		}
		return nil, nil
	}
	got, err := ResolveSources(context.Background(), sources, integrations.SourceMetrics, members)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Services[0] != "rabbitmq-prod" || len(got[1].Services) != 2 {
		t.Errorf("resolved: %+v", got)
	}
}

func TestSourceNumericConditionCompiles(t *testing.T) {
	_, g := WithSources(nil, nil, []ResolvedSource{{
		Services:   []string{"gateway"},
		Conditions: []integrations.SourceCondition{{Attribute: "http.response.status_code", Operator: integrations.SourceOpGte, Value: " 500 "}},
	}}, integrations.SourceLogs)
	if f := g[0][1]; f.Op != store.AttrOpGte || f.Value != "500" || f.Key != "http.response.status_code" || !f.Source {
		t.Errorf("compiled: %+v", f)
	}
}

// A reader granted one integration reads the unsplit records of a member
// only that integration has, and only split records of a member another
// integration shares.
func TestSplitOnlyOnShared(t *testing.T) {
	m := 0
	g := []store.LogAttrFilter{
		{Key: "service.name", Op: store.AttrOpMatches, Value: "^(?:own|shared)$", Member: &m},
		{Key: "flow.id", Op: store.AttrOpEq, Value: "f1", Member: &m},
	}
	source := []store.LogAttrFilter{{Key: "service.name", Op: store.AttrOpEq, Value: "broker", Source: true}}
	members := []string{"own", "shared"}

	if out := SplitOnlyOnShared([][]store.LogAttrFilter{g, source}, members, nil); len(out) != 2 || len(out[0]) != 2 {
		t.Fatalf("nothing shared, nothing changes: %+v", out)
	}

	out := SplitOnlyOnShared([][]store.LogAttrFilter{g, source}, members, []string{"shared"})
	if len(out) != 3 {
		t.Fatalf("want the member group split in two beside the source: %+v", out)
	}
	ownG, sharedG := out[0], out[1]
	if pin := ownG[len(ownG)-1]; pin.Value != "^(?:own)$" || pin.SplitOnly || pin.Member != &m {
		t.Errorf("own members, every record, keeping the member tag: %+v", pin)
	}
	if pin := sharedG[len(sharedG)-1]; pin.Value != "^(?:shared)$" || !pin.SplitOnly {
		t.Errorf("shared members pinned and split only: %+v", pin)
	}
	for _, f := range sharedG {
		if !f.SplitOnly {
			t.Errorf("every filter of the shared group is split only: %+v", sharedG)
		}
	}
	if g[0].SplitOnly || len(g) != 2 {
		t.Errorf("the input was modified: %+v", g)
	}
	if out[2][0].SplitOnly || !out[2][0].Source {
		t.Errorf("a source group is left alone: %+v", out[2])
	}

	// Every member shared: one split-only group.
	if out := SplitOnlyOnShared([][]store.LogAttrFilter{g}, members, members); len(out) != 1 || !out[0][0].SplitOnly {
		t.Errorf("all shared: %+v", out)
	}
}
