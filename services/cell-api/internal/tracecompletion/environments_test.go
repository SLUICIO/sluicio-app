// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package tracecompletion

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/envrole"
)

func TestEnvironmentScopeCovers(t *testing.T) {
	envrole.Set(envrole.Config{Roles: map[string]string{"blablablbu": envrole.Production}})
	defer envrole.Set(envrole.Config{})
	for _, c := range []struct {
		name  string
		scope EnvironmentScope
		env   string
		want  bool
	}{
		{"a rule from before scopes covers everything", EnvironmentScope{}, "test", true},
		{"each covers everything", EnvironmentScope{EnvironmentMode: EnvironmentEach}, "", true},
		{"only covers a listed one", EnvironmentScope{EnvironmentOnly, []string{"test"}}, "test", true},
		{"only leaves out another", EnvironmentScope{EnvironmentOnly, []string{"test"}}, "production", false},
		{"and a trace that names none", EnvironmentScope{EnvironmentOnly, []string{"test"}}, "", false},
		{"unless none is listed", EnvironmentScope{EnvironmentOnly, []string{""}}, "", true},
		{"the production role by name", EnvironmentScope{EnvironmentOnly, []string{envrole.ProductionToken}}, "prod-us", true},
		{"the production role as confirmed", EnvironmentScope{EnvironmentOnly, []string{envrole.ProductionToken}}, "blablablbu", true},
		{"the production role is not test", EnvironmentScope{EnvironmentOnly, []string{envrole.ProductionToken}}, "test", false},
	} {
		if got := c.scope.Covers(c.env); got != c.want {
			t.Errorf("%s: covers %q = %v", c.name, c.env, got)
		}
	}
}

func TestEnvironmentScopeInput(t *testing.T) {
	s := EnvironmentScope{EnvironmentOnly, []string{" test ", "production", "test"}}
	s.NormalizeEnvironments()
	if !reflect.DeepEqual(s.Environments, []string{"production", "test"}) {
		t.Errorf("trimmed, deduplicated and sorted: %q", s.Environments)
	}
	// Left over from "only" when the mode goes back to each.
	s.EnvironmentMode = ""
	s.NormalizeEnvironments()
	if s.EnvironmentMode != EnvironmentEach || s.Environments == nil || len(s.Environments) != 0 {
		t.Errorf("each lists no environments: %+v", s)
	}
	if err := (EnvironmentScope{EnvironmentMode: EnvironmentOnly}).validateEnvironments(); err == nil {
		t.Error("only without an environment is refused")
	}
	if err := (EnvironmentScope{EnvironmentMode: "some"}).validateEnvironments(); err == nil {
		t.Error("an unknown mode is refused")
	}
}

// Narrowing a rule closes the delays of the environments it no longer
// covers, and tells whoever was paged for them.
func TestCloseUncovered(t *testing.T) {
	alerts := &fakeAlertStore{active: &AlertInstance{ID: uuid.New(), Environment: "test"}}
	e := testEvaluator(alerts)
	rule, _ := testRuleAndDelay()
	rule.EnvironmentScope = EnvironmentScope{EnvironmentOnly, []string{"production"}}
	prod, test := "production", "test"
	kept := e.closeUncovered(context.Background(), rule, []OpenFiring{
		{Fingerprint: "a#1", TraceID: "a", Environment: &prod},
		{Fingerprint: "b#1", TraceID: "b", Environment: &test},
		{Fingerprint: "c#1", TraceID: "c"}, // names none: may be from before firings did
	})
	if len(kept) != 2 || kept[0].TraceID != "a" || kept[1].TraceID != "c" {
		t.Fatalf("kept %+v, want a and c", kept)
	}
	if alerts.resolved != 1 || len(alerts.enqueued) != 1 {
		t.Fatalf("resolved %d, notified %d, want one of each", alerts.resolved, len(alerts.enqueued))
	}

	rule.EnvironmentScope = EnvironmentScope{}
	if kept := e.closeUncovered(context.Background(), rule, []OpenFiring{{Fingerprint: "b#1", TraceID: "b", Environment: &test}}); len(kept) != 1 || alerts.resolved != 1 {
		t.Fatal("a rule for every environment closes nothing")
	}
}

// The late sweep reads from before the oldest open firing by the rule's
// chained timeouts or its lookback, whichever is longer, and an hour.
func TestSweepSince(t *testing.T) {
	opened := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	stages := []EffectiveStage{{TimeoutSeconds: 600}, {TimeoutSeconds: 1200}}
	firings := []OpenFiring{{StartedAt: opened.Add(time.Hour)}, {StartedAt: opened}}
	if got, want := sweepSince(RuleSpec{}, stages, firings), opened.Add(-30*time.Minute-time.Hour); !got.Equal(want) {
		t.Errorf("chained timeouts: since %s, want %s", got, want)
	}
	if got, want := sweepSince(RuleSpec{LookbackSeconds: 6 * 3600}, stages, firings), opened.Add(-7*time.Hour); !got.Equal(want) {
		t.Errorf("longer lookback: since %s, want %s", got, want)
	}
	if got := sweepSince(RuleSpec{}, stages, []OpenFiring{{StartedAt: opened}, {}}); !got.IsZero() {
		t.Errorf("a firing without its start: since %s, want no bound", got)
	}
}
