//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// A gated integration's message counts from its rollups against a real
// ClickHouse: they must be what DistinctTraceCountsGated reads from the
// spans of the same window, for messages within one hour and across two,
// failed in another hour than they started, started on a span outside the
// slice, and after a start span or a failure came late. The traffic graph
// read from the rollups must be the one read from the spans. Needs a
// server it may create a database on.
//
//	GATED_ROLLUP_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestGatedRollupLive -v
//
// GATED_ROLLUP_PROBE_HAMMER=N then runs the gated reads six at a time N
// rounds and fails if the server dies (ClickHouse 24.8, see
// TestRollupLive). GATED_ROLLUP_PROBE_SPANS=N (a few million) times a week
// of N spans read from spans and from the rollups instead.

package store

import (
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
)

const gatedProbeOrg = "22222222-3333-4444-5555-666666666666"

// gatedProbeDB creates a migrated database of its own, with cell-api's
// connection settings.
func gatedProbeDB(t *testing.T, env string) (clickhouse.Conn, string, string) {
	t.Helper()
	addr := os.Getenv(env)
	if addr == "" {
		t.Skip("set " + env)
	}
	t.Cleanup(func() { rollupCoverageMap.Store(nil); minuteCoverageMap.Store(nil) })
	ctx := context.Background()
	admin, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}})
	if err != nil {
		t.Fatal(err)
	}
	db := "gated_probe_" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := admin.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Exec(context.Background(), "DROP DATABASE "+db) })
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: db},
		Settings: clickhouse.Settings{"optimize_group_by_constant_keys": 0}, ReadTimeout: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if err := imclickhouse.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	return conn, addr, db
}

type gatedProbeSpan struct {
	trace, svc, name, flow string
	failed                 bool
	at                     time.Time
}

func TestGatedRollupLive(t *testing.T) {
	conn, addr, db := gatedProbeDB(t, "GATED_ROLLUP_PROBE_CH")
	s := New(conn)
	ctx := context.Background()
	octx := imclickhouse.WithOrgFilter(ctx, gatedProbeOrg)
	write := func(spans ...gatedProbeSpan) {
		t.Helper()
		b, err := conn.PrepareBatch(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, SpanName, ServiceName, SpanAttributes, StatusCode, OrganizationId)`)
		if err != nil {
			t.Fatal(err)
		}
		for i, sp := range spans {
			attrs := map[string]string{}
			if sp.flow != "" {
				attrs["flow"] = sp.flow
			}
			status := "Ok"
			if sp.failed {
				status = "Error"
			}
			if err := b.Append(sp.at, sp.trace, fmt.Sprintf("%s-%d", sp.trace, i), sp.name, sp.svc, attrs, status, gatedProbeOrg); err != nil {
				t.Fatal(err)
			}
		}
		if err := b.Send(); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC()
	hour := now.Truncate(time.Hour).Add(-time.Hour)
	at := func(h, m, sec int) time.Time {
		return hour.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(sec)*time.Second)
	}
	span := func(trace, svc, name, flow string, failed bool, t time.Time) gatedProbeSpan {
		return gatedProbeSpan{trace, svc, name, flow, failed, t}
	}
	// "flow-b" is the spans of rt that say B, and its messages start with
	// step 0 on rt, B or not. "erp" is erp's spans, started with step 0 on
	// erp: one on shop does not start it.
	write(
		span("b-plain", "rt", "step 0", "B", false, at(-20, 10, 0)), span("b-plain", "rt", "step 1", "B", false, at(-20, 10, 1)),
		span("b-started-by-a", "rt", "step 0", "A", false, at(-19, 30, 0)), span("b-started-by-a", "rt", "step 1", "B", false, at(-19, 30, 1)),
		// Started in one hour, in the slice in the next.
		span("b-across", "rt", "step 0", "A", false, at(-10, 0, -10)), span("b-across", "rt", "step 1", "B", false, at(-10, 0, 10)),
		// Started in one hour, failed in the next.
		span("b-fails-later", "rt", "step 0", "B", false, at(-8, -5, 0)), span("b-fails-later", "rt", "step 1", "B", true, at(-8, 20, 0)),
		// No start span: no message, failed or not.
		span("b-stray", "rt", "step 1", "B", true, at(-6, 0, 0)),
		// Another flow's failure is not this one's.
		span("b-other-fails", "rt", "step 0", "B", false, at(-5, 0, 0)), span("b-other-fails", "rt", "step 1", "A", true, at(-5, 0, 1)),
		// Its start span comes late, from the hour before.
		span("b-late-start", "rt", "step 1", "B", true, at(-4, 0, 5)),
		// Its failure comes late, in the next hour.
		span("b-late-failure", "rt", "step 0", "B", false, at(-3, -2, 0)),
		span("erp-plain", "erp", "step 0", "", false, at(-20, 0, 0)), span("erp-plain", "erp", "step 1", "", true, at(-20, 0, 1)),
		span("erp-from-shop", "shop", "step 0", "", false, at(-15, 0, 0)), span("erp-from-shop", "erp", "step 1", "", false, at(-15, 0, 1)),
		span("erp-across", "erp", "step 0", "", false, at(-12, 0, -5)), span("erp-across", "erp", "step 1", "", true, at(-12, 0, 5)),
	)
	lateSpans := []gatedProbeSpan{
		span("b-late-start", "rt", "step 0", "A", false, at(-4, 0, -10)),
		span("b-late-failure", "rt", "step 1", "B", true, at(-3, 3, 0)),
	}

	type probeSlice struct {
		IntegrationSlice
		starts []string
	}
	flowB := probeSlice{IntegrationSlice{Key: "33333333-0000-0000-0000-00000000000b", Services: []string{"rt"}, Groups: [][]LogAttrFilter{{
		{Key: serviceNameAttrKey, Op: AttrOpEq, Value: "rt"}, {Key: "flow", Op: AttrOpEq, Value: "B"},
	}}}, []string{"step 0"}}
	erp := probeSlice{IntegrationSlice{Key: "33333333-0000-0000-0000-0000000000e1", Services: []string{"erp"}}, []string{"step 0"}}
	probes := []probeSlice{flowB, erp}

	currentMinute := now.Truncate(time.Minute)
	hours, minutes := map[string]RollupCoverage{}, map[string]RollupCoverage{}
	// The rolls the job makes: hours a day at a time, minutes two hours at
	// a time.
	rollHours := func(p probeSlice, def string, from, to time.Time) {
		t.Helper()
		for f := from; f.Before(to); f = f.Add(24 * time.Hour) {
			if err := s.RollUpHours(octx, gatedProbeOrg, p.Key, def, p.Services, p.Groups, p.starts, f, earliest(f.Add(24*time.Hour), to)); err != nil {
				t.Fatal(err)
			}
		}
	}
	rollMinutes := func(p probeSlice, def string, from, to time.Time) {
		t.Helper()
		for f := from; f.Before(to); f = f.Add(2 * time.Hour) {
			if err := s.RollUpMinutes(octx, gatedProbeOrg, p.Key, def, p.Services, p.Groups, p.starts, f, earliest(f.Add(2*time.Hour), to)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, p := range probes {
		def := GatedRollupDefinition(p.Services, p.Groups, p.starts)
		rollHours(p, def, hour.Add(-48*time.Hour), hour)
		rollMinutes(p, def, currentMinute.Add(-MinuteRollupHistory), currentMinute)
		hours[p.Key] = RollupCoverage{Definition: def, From: hour.Add(-48 * time.Hour), Until: hour, CompleteFrom: hour.Add(-48 * time.Hour)}
		minutes[p.Key] = RollupCoverage{Definition: def, From: currentMinute.Add(-MinuteRollupHistory), Until: currentMinute, CompleteFrom: currentMinute.Add(-MinuteRollupHistory)}
	}

	windows := []struct {
		label    string
		from, to time.Time
	}{
		{"last 24h", now.Add(-24 * time.Hour), now},
		{"two days to the hour", hour.Add(-47 * time.Hour), hour},
		{"a day that ended earlier", hour.Add(-30 * time.Hour), at(-5, 30, 0)},
		{"last 6h", now.Add(-6 * time.Hour), now},
		{"12 hours cut through a message", at(-10, 0, 0), at(2, 0, 0).Add(-time.Hour)},
		{"an hour cut through a failure", at(-8, 0, 0), at(-7, 0, 0)},
	}
	// compare reads every window from the rollups and from the spans, and
	// returns what the rollups said over the last 24 hours.
	compare := func(stage string) map[string][2]uint64 {
		t.Helper()
		SetRollupCoverage(hours)
		SetMinuteRollupCoverage(minutes)
		day := map[string][2]uint64{}
		for _, w := range windows {
			for _, p := range probes {
				g, _ := grainFor(w.to.Sub(w.from))
				if _, _, ok := messageParts(g, p.IntegrationSlice, p.starts, w.from, w.to); !ok {
					t.Fatalf("%s, %s over %s: not read from the rollups", stage, p.Key, w.label)
				}
				total, errored, err := s.MessageCounts(octx, p.IntegrationSlice, p.starts, w.from, w.to)
				if err != nil {
					t.Fatal(err)
				}
				// The rollups start a window at its minute (or hour); so
				// does this read of the spans.
				rawFrom := w.from.Truncate(time.Minute)
				if w.to.Sub(w.from) >= RollupMinWindow && rawFrom.Before(currentMinute.Add(-MinuteRollupHistory)) {
					rawFrom = w.from.Truncate(time.Hour)
				}
				wantTotal, wantErrored, err := s.DistinctTraceCountsGated(octx, p.Services, p.starts, rawFrom, w.to, p.Groups)
				if err != nil {
					t.Fatal(err)
				}
				if total != wantTotal || errored != wantErrored {
					t.Errorf("%s, %s over %s: %d messages, %d failed from the rollups, %d and %d from spans", stage, p.Key, w.label, total, errored, wantTotal, wantErrored)
				}
				if w.label == "last 24h" {
					day[p.Key] = [2]uint64{total, errored}
				}
				// The graph, from the rollups and from spans.
				grid := TrafficGrid(w.from, w.to)
				rolled, err := s.integrationTraffic(octx, p.IntegrationSlice, p.starts, w.from, w.to, grid)
				if err != nil {
					t.Fatal(err)
				}
				rollupCoverageMap.Store(nil)
				minuteCoverageMap.Store(nil)
				live, err := s.integrationTraffic(octx, p.IntegrationSlice, p.starts, rawFrom, w.to, grid)
				SetRollupCoverage(hours)
				SetMinuteRollupCoverage(minutes)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(rolled.Series, live.Series) || !slices.Equal(rolled.Failed, live.Failed) {
					t.Errorf("%s, %s over %s: graph from the rollups %v failed %v, from spans %v failed %v", stage, p.Key, w.label, rolled.Series, rolled.Failed, live.Series, live.Failed)
				}
			}
		}
		return day
	}

	// b-plain, b-started-by-a, b-across, b-fails-later (failed),
	// b-other-fails, b-late-failure; erp-plain and erp-across, both failed.
	if day := compare("before the late spans"); day[flowB.Key] != [2]uint64{6, 1} || day[erp.Key] != [2]uint64{2, 2} {
		t.Errorf("before the late spans, the last 24h: %v, want flow-b 6 and 1, erp 2 and 2", day)
	}

	// The late spans arrive, and the job rolls their minutes and hours
	// again with an hour around them (lateDue.around).
	write(lateSpans...)
	for _, sp := range lateSpans {
		minute := sp.at.Truncate(time.Minute)
		def := GatedRollupDefinition(flowB.Services, flowB.Groups, flowB.starts)
		rollMinutes(flowB, def, minute.Add(-StartSpanContext), minute.Add(StartSpanContext+time.Minute))
		rollHours(flowB, def, minute.Add(-StartSpanContext).Truncate(time.Hour), minute.Add(StartSpanContext).Truncate(time.Hour).Add(time.Hour))
	}
	if day := compare("after the late spans"); day[flowB.Key] != [2]uint64{7, 3} {
		t.Errorf("after the late spans, the last 24h: %v, want flow-b 7 and 3", day)
	}

	// The shared read is the same answer.
	if total, errored, err := s.DistinctTraceCountsGatedShared(octx, flowB.IntegrationSlice, flowB.starts, now.Add(-24*time.Hour), now); err != nil || total != 7 || errored != 3 {
		t.Errorf("shared read: %d, %d (%v)", total, errored, err)
	}
	// A reader of the slice without the rules (the sparkline, the members)
	// reads the same rows; another gate reads spans.
	if _, ok := rollupWindow(hourGrain, flowB.IntegrationSlice, now.Add(-24*time.Hour), now); !ok {
		t.Error("the slice's own reads do not use the gated rows")
	}
	if _, _, ok := messageParts(hourGrain, flowB.IntegrationSlice, []string{"step 1"}, now.Add(-24*time.Hour), now); ok {
		t.Error("another gate was read from these rows")
	}

	if n, _ := strconv.Atoi(os.Getenv("GATED_ROLLUP_PROBE_HAMMER")); n > 0 {
		hammerGated(t, addr, db, n, hours, minutes, []IntegrationSlice{flowB.IntegrationSlice, erp.IntegrationSlice}, flowB.starts, now)
	}
}

// hammerGated runs the gated reads six at a time, rounds times, and fails
// when the server stops answering.
func hammerGated(t *testing.T, addr, db string, rounds int, hours, minutes map[string]RollupCoverage, sls []IntegrationSlice, starts []string, now time.Time) {
	t.Helper()
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: db},
		Settings: clickhouse.Settings{"optimize_group_by_constant_keys": 0}})
	if err != nil {
		t.Fatal(err)
	}
	s := New(conn)
	octx := imclickhouse.WithOrgFilter(context.Background(), gatedProbeOrg)
	SetRollupCoverage(hours)
	SetMinuteRollupCoverage(minutes)
	var reads []func(context.Context) error
	for _, sl := range sls {
		for _, w := range []time.Duration{48 * time.Hour, 24 * time.Hour, 6 * time.Hour} {
			from := now.Add(-w)
			reads = append(reads,
				func(ctx context.Context) error { _, _, err := s.MessageCounts(ctx, sl, starts, from, now); return err },
				func(ctx context.Context) error {
					_, err := s.integrationTraffic(ctx, sl, starts, from, now, TrafficGrid(from, now))
					return err
				})
		}
	}
	for r := 0; r < rounds; r++ {
		var wg sync.WaitGroup
		errs := make([]error, len(reads))
		sem := make(chan struct{}, 6)
		for i, read := range reads {
			wg.Add(1)
			sem <- struct{}{}
			go func(i int, read func(context.Context) error) {
				defer wg.Done()
				defer func() { <-sem }()
				errs[i] = read(octx)
			}(i, read)
		}
		wg.Wait()
		if err := conn.Ping(context.Background()); err != nil {
			t.Fatalf("server gone after round %d: %v (reads: %v)", r+1, err, errs)
		}
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d, read %d: %v", r+1, i, err)
			}
		}
	}
	t.Logf("%d rounds of %d gated reads, six at a time", rounds, len(reads))
}

// A week of a gated integration's traffic read from spans and from its
// rollups, on a cell's scale: GATED_ROLLUP_PROBE_SPANS spans over seven
// days, through a busy service shared with another flow.
func TestGatedRollupTimingLive(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("GATED_ROLLUP_PROBE_SPANS"))
	if n <= 0 {
		t.Skip("set GATED_ROLLUP_PROBE_SPANS")
	}
	conn, _, _ := gatedProbeDB(t, "GATED_ROLLUP_PROBE_CH")
	s := New(conn)
	ctx := context.Background()
	octx := imclickhouse.WithOrgFilter(ctx, gatedProbeOrg)
	now := time.Now().UTC()
	hour := now.Truncate(time.Hour)
	from := hour.Add(-7 * 24 * time.Hour)
	// Traces of four spans on rt, a second apart, half of them flow B; the
	// first is step 0 in two traces out of three; one in 50 fails.
	started := time.Now()
	if err := conn.Exec(ctx, fmt.Sprintf(`
		INSERT INTO traces (Timestamp, TraceId, SpanId, SpanName, ServiceName, SpanAttributes, StatusCode, DurationNs, OrganizationId)
		SELECT toDateTime64(?, 9) + toIntervalMillisecond(intDiv(number, 4) * %[2]d + (number %% 4) * 1000) AS ts,
		       concat('t', toString(intDiv(number, 4))) AS trace,
		       concat('s', toString(number)),
		       if(number %% 4 = 0 AND intDiv(number, 4) %% 3 != 0, 'step 0', concat('step ', toString(number %% 4 + 1))),
		       'rt',
		       map('flow', if(intDiv(number, 4) %% 2 = 0, 'B', 'A'), 'order.id', toString(number)),
		       if(number %% 4 = 3 AND intDiv(number, 4) %% 50 = 0, 'Error', 'Ok'),
		       toUInt64(1000000 + number %% 997 * 1000),
		       ?
		FROM numbers(%[1]d)`, n, int64(7*24*time.Hour/time.Millisecond)*4/int64(n)), from, gatedProbeOrg); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d spans written in %s", n, time.Since(started).Round(time.Millisecond))

	sl := IntegrationSlice{Key: "33333333-0000-0000-0000-0000000000ff", Services: []string{"rt"}, Groups: [][]LogAttrFilter{{
		{Key: serviceNameAttrKey, Op: AttrOpEq, Value: "rt"}, {Key: "flow", Op: AttrOpEq, Value: "B"},
	}}}
	starts := []string{"step 0"}
	def := GatedRollupDefinition(sl.Services, sl.Groups, starts)
	started = time.Now()
	for f := from.Add(-24 * time.Hour); f.Before(hour); f = f.Add(24 * time.Hour) {
		if err := s.RollUpHours(octx, gatedProbeOrg, sl.Key, def, sl.Services, sl.Groups, starts, f, earliest(f.Add(24*time.Hour), hour)); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("eight days rolled up in %s", time.Since(started).Round(time.Millisecond))
	SetRollupCoverage(map[string]RollupCoverage{sl.Key: {Definition: def, From: from.Add(-24 * time.Hour), Until: hour, CompleteFrom: from.Add(-24 * time.Hour)}})
	minuteCoverageMap.Store(nil)

	timed := func(label string, read func() (uint64, uint64, error)) (uint64, uint64) {
		t.Helper()
		var total, errored uint64
		var best time.Duration
		for i := 0; i < 3; i++ {
			started := time.Now()
			var err error
			total, errored, err = read()
			if err != nil {
				t.Fatal(err)
			}
			if d := time.Since(started); i == 0 || d < best {
				best = d
			}
		}
		t.Logf("%s: %d messages, %d failed, best of three %s", label, total, errored, best.Round(time.Millisecond))
		return total, errored
	}
	rt, re := timed("a week from spans", func() (uint64, uint64, error) {
		return s.DistinctTraceCountsGated(octx, sl.Services, starts, from, hour, sl.Groups)
	})
	gt, ge := timed("a week from the rollups", func() (uint64, uint64, error) {
		return s.MessageCounts(octx, sl, starts, from, hour)
	})
	// uniq is exact to 65536 and within a few percent past that.
	near := func(a, b uint64) bool { return math.Abs(float64(a)-float64(b)) <= 0.02*float64(b) }
	if !near(gt, rt) || !near(ge, re) {
		t.Errorf("rollups %d and %d, spans %d and %d", gt, ge, rt, re)
	}
}

func earliest(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
