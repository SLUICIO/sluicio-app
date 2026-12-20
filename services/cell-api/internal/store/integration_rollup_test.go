// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/proto"
)

// A roll refused for the per-query memory ceiling is told apart from any
// other failure, also when wrapped, so only that one is retried by hour.
func TestIsMemoryLimit(t *testing.T) {
	limit := &proto.Exception{Code: 241, Name: "DB::Exception", Message: "Memory limit (for query) exceeded"}
	if !isMemoryLimit(limit) || !isMemoryLimit(fmt.Errorf("roll up x (Hour): %w", limit)) {
		t.Error("a memory limit refusal was not recognised")
	}
	for _, err := range []error{nil, errors.New("Memory limit (for query) exceeded"), &proto.Exception{Code: 159, Message: "timeout"}} {
		if isMemoryLimit(err) {
			t.Errorf("%v taken for a memory limit refusal", err)
		}
	}
}

// A gated integration's rows answer every reader of its slice, and its
// message counts only for the start spans they were rolled for.
func TestGatedRollupDefinition(t *testing.T) {
	t.Cleanup(func() { rollupCoverageMap.Store(nil); minuteCoverageMap.Store(nil) })
	svcs := []string{"orders", "billing"}
	slice := RollupDefinition(svcs, nil)
	if GatedRollupDefinition(svcs, nil, nil) != slice {
		t.Error("no start span is not the slice's own definition")
	}
	gated := GatedRollupDefinition(svcs, nil, []string{"Start", "Begin"})
	if gated != GatedRollupDefinition([]string{"billing", "orders"}, nil, []string{"Begin", "Start", "Start"}) {
		t.Error("the order of members or start spans changed the definition")
	}
	if other := GatedRollupDefinition(svcs, nil, []string{"Start"}); other == gated || !strings.HasPrefix(gated, slice) {
		t.Errorf("gated %q, other start spans %q", gated, other)
	}
	for _, c := range []struct {
		rows, read string
		want       bool
	}{
		{slice, slice, true},
		{gated, slice, true},
		{gated, gated, true},
		{slice, gated, false},
		{GatedRollupDefinition(svcs, nil, []string{"Start"}), gated, false},
		{GatedRollupDefinition([]string{"orders"}, nil, []string{"Start"}), RollupDefinition([]string{"orders", "shipping"}, nil), false},
		{gated, "", false},
	} {
		if got := holdsSlice(c.rows, c.read); got != c.want {
			t.Errorf("rows %q read for %q: %v, want %v", c.rows, c.read, got, c.want)
		}
	}

	now := time.Date(2026, 12, 20, 15, 5, 30, 0, time.UTC)
	SetRollupCoverage(map[string]RollupCoverage{"i": {Definition: gated, From: now.Add(-48 * time.Hour).Truncate(time.Hour), Until: now.Truncate(time.Hour)}})
	SetMinuteRollupCoverage(map[string]RollupCoverage{"i": {Definition: gated, From: now.Add(-24 * time.Hour).Truncate(time.Minute), Until: now.Truncate(time.Minute)}})
	sl := IntegrationSlice{Key: "i", Services: svcs}
	// The sparkline, the members and the calls read the gated rows.
	if p, ok := rollupWindow(hourGrain, sl, now.Add(-24*time.Hour), now); !ok || p.def != gated {
		t.Errorf("the slice's own read: %+v %v", p, ok)
	}
	// The messages of the gate they were rolled for, never of another.
	inner, _, ok := messageParts(hourGrain, sl, []string{"Begin", "Start"}, now.Add(-24*time.Hour), now)
	if !ok || !strings.Contains(strings.Join(inner, ""), "GatedTraces") {
		t.Errorf("gated messages not read from the rollups: %v %v", ok, inner)
	}
	if _, _, ok := messageParts(hourGrain, sl, []string{"Start"}, now.Add(-24*time.Hour), now); ok {
		t.Error("messages of other start spans were read from the rollups")
	}
	if inner, _, ok := messageParts(minuteGrain, sl, nil, now.Add(-time.Hour), now); !ok || strings.Contains(strings.Join(inner, ""), "Gated") {
		t.Errorf("the slice's traces not read from the gated rows: %v %v", ok, inner)
	}
}
