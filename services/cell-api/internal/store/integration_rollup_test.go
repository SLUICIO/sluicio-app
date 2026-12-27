// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/ClickHouse/clickhouse-go/v2/lib/proto"
)

// A roll stopped for its memory or its time is told apart from any other
// failure, also when wrapped, so only that one is retried by hour.
func TestQueryTooHeavy(t *testing.T) {
	for _, code := range []int32{241, 159} {
		ex := &proto.Exception{Code: code, Name: "DB::Exception"}
		if !QueryTooHeavy(ex) || !QueryTooHeavy(fmt.Errorf("roll up x (Hour): %w", ex)) {
			t.Errorf("code %d was not recognised", code)
		}
	}
	for _, err := range []error{nil, errors.New("Memory limit (for query) exceeded"), &proto.Exception{Code: 60, Message: "unknown table"}} {
		if QueryTooHeavy(err) {
			t.Errorf("%v taken for a query that is too heavy", err)
		}
	}
}

// heavyConn stops every roll longer than an hour with code, and records
// the ranges asked for.
type heavyConn struct {
	driver.Conn
	code  int32
	asked []time.Duration
}

func (c *heavyConn) Exec(_ context.Context, _ string, args ...any) error {
	// With no conditions and no start spans the range follows the
	// organization, the integration and the definition.
	d := args[4].(time.Time).Sub(args[3].(time.Time))
	c.asked = append(c.asked, d)
	if d > time.Hour {
		return &proto.Exception{Code: c.code}
	}
	return nil
}

// A day that takes more than one query may (memory or time) is rolled an
// hour per statement, and the integration's next day at once so: each day
// asked for whole first would cost another refusal. Any other failure is
// returned as it is.
func TestRollTooHeavyGoesByHour(t *testing.T) {
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	roll := func(s *Store, id string, from time.Time) error {
		return s.RollUpHours(context.Background(), "org", id, "def", []string{"orders"}, nil, nil, from, from.Add(24*time.Hour))
	}
	for _, code := range []int32{241, 159} {
		c := &heavyConn{code: code}
		s := New(c)
		if err := roll(s, "a", day); err != nil {
			t.Fatalf("code %d: %v", code, err)
		}
		if len(c.asked) != 25 {
			t.Fatalf("code %d: %d statements for the first day, want the day and its 24 hours", code, len(c.asked))
		}
		if err := roll(s, "a", day.Add(-24*time.Hour)); err != nil || len(c.asked) != 49 {
			t.Fatalf("code %d: %d statements after the second day, want 24 more (%v)", code, len(c.asked), err)
		}
		if err := roll(s, "b", day); err != nil || c.asked[49] != 24*time.Hour {
			t.Fatalf("code %d: another integration did not start with the whole day (%v)", code, err)
		}
	}
	c := &heavyConn{code: 60}
	if err := roll(New(c), "a", day); err == nil || len(c.asked) != 1 {
		t.Fatalf("another failure: %v after %d statements, want it returned after one", err, len(c.asked))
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

// A check's count covers exactly its window: the rollups' whole hours and
// minutes inside it, and from spans the head the minute rollups no longer
// reach, the parts of a minute at either end and the minutes a slow tick
// has not rolled. The cards' plan starts at the hour and drops that tail.
func TestExactMessagePlan(t *testing.T) {
	def := GatedRollupDefinition([]string{"orders"}, nil, []string{"Start"})
	now := time.Date(2026, 12, 20, 15, 5, 30, 0, time.UTC)
	hour := now.Truncate(time.Hour)
	hours := RollupCoverage{Definition: def, From: hour.Add(-30 * 24 * time.Hour), Until: hour.Add(-time.Hour)}
	// A slow tick: the minutes end four minutes back.
	minutes := RollupCoverage{Definition: def, From: now.Truncate(time.Minute).Add(-MinuteRollupHistory), Until: now.Truncate(time.Minute).Add(-4 * time.Minute)}
	at := func(d time.Duration) time.Time { return now.Add(d) }
	for _, c := range []struct {
		label    string
		def      string // the definition read
		from, to time.Time
		parts    []exactPart
		gaps     []timeRange
	}{
		{"two days", def, at(-48 * time.Hour), now,
			[]exactPart{
				{hourGrain, def, at(-48 * time.Hour).Truncate(time.Hour).Add(time.Hour), hours.Until},
				{minuteGrain, def, hours.Until, minutes.Until},
			},
			[]timeRange{{at(-48 * time.Hour), at(-48 * time.Hour).Truncate(time.Hour).Add(time.Hour)}, {minutes.Until, now}}},
		{"the last hour", def, at(-time.Hour), now,
			[]exactPart{{minuteGrain, def, at(-time.Hour).Truncate(time.Minute).Add(time.Minute), minutes.Until}},
			[]timeRange{{at(-time.Hour), at(-time.Hour).Truncate(time.Minute).Add(time.Minute)}, {minutes.Until, now}}},
		{"a day that ended on the hour", def, hour.Add(-48 * time.Hour), hour.Add(-24 * time.Hour),
			[]exactPart{{hourGrain, def, hour.Add(-48 * time.Hour), hour.Add(-24 * time.Hour)}}, nil},
		{"another gate", GatedRollupDefinition([]string{"orders"}, nil, []string{"Begin"}), at(-48 * time.Hour), now,
			nil, []timeRange{{at(-48 * time.Hour), now}}},
		{"the ungated slice", RollupDefinition([]string{"orders"}, nil), hour.Add(-3 * time.Hour), hour.Add(-2 * time.Hour),
			[]exactPart{{hourGrain, def, hour.Add(-3 * time.Hour), hour.Add(-2 * time.Hour)}}, nil},
	} {
		parts, gaps := exactMessagePlan(c.def, hours, minutes, c.from, c.to)
		if fmt.Sprint(parts) != fmt.Sprint(c.parts) || fmt.Sprint(gaps) != fmt.Sprint(c.gaps) {
			t.Errorf("%s: parts %v gaps %v, want %v and %v", c.label, parts, gaps, c.parts, c.gaps)
		}
		// Together they are the window, nothing more or less.
		var covered time.Duration
		for _, p := range parts {
			covered += p.until.Sub(p.from)
		}
		for _, g := range gaps {
			covered += g.To.Sub(g.From)
		}
		if covered != c.to.Sub(c.from) {
			t.Errorf("%s: %s covered of %s", c.label, covered, c.to.Sub(c.from))
		}
	}
}
