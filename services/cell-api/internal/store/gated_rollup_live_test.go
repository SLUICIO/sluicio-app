//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// A gated integration's message counts from its rollups against a real
// ClickHouse: they must be what DistinctTraceCountsGated reads from the
// spans of the same window, and what the message list lists, for messages
// within one hour and across two, failed more than an hour after they
// started, of a slice whose spans all came hours after a start span outside
// it, twenty hours long, started on a span outside the slice, and after a
// start span or a failure came late. The rows are rolled the way the worker
// rolls them: forward a minute at a time, then backfilled, then rolled again
// for the late spans, and they must not change when rolled again by the
// day. The traffic graph read from the rollups must be the one read from
// the spans, and a low-traffic check's count (MessageCountsExact) the
// spans' over exactly its window. Needs a server it may create a database
// on.
//
//	GATED_ROLLUP_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestGatedRollupLive -v
//
// GATED_ROLLUP_PROBE_HAMMER=N then runs the gated reads six at a time N
// rounds and fails if the server dies (ClickHouse 24.8, see
// TestRollupLive). GATED_ROLLUP_PROBE_SPANS=N (a few million) times a week
// of N spans read from spans and from the rollups instead, and the rolls of
// the worker's sizes.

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
		writeGatedSpans(t, conn, spans)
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
		// Twenty hours from its start to its failure.
		span("b-twenty-hours", "rt", "step 0", "B", false, at(-21, 0, 0)), span("b-twenty-hours", "rt", "step 1", "B", false, at(-11, 0, 0)),
		span("b-twenty-hours", "rt", "step 2", "B", true, at(-1, 0, 0)),
		// Its spans of the slice all come two hours after a start span
		// outside it.
		span("b-far-from-start", "rt", "step 0", "A", false, at(-16, 0, 0)),
		span("b-far-from-start", "rt", "step 1", "B", false, at(-14, 10, 0)), span("b-far-from-start", "rt", "step 2", "B", false, at(-14, 30, 0)),
		// Failed eighty minutes after it started, two hours later.
		span("b-fails-80", "rt", "step 0", "B", false, at(-12, 50, 0)), span("b-fails-80", "rt", "step 1", "B", true, at(-10, 10, 0)),
		// Started in one hour, in the slice in the next.
		span("b-across", "rt", "step 0", "A", false, at(-10, 0, -10)), span("b-across", "rt", "step 1", "B", false, at(-10, 0, 10)),
		// Started in one hour, failed in the next.
		span("b-fails-later", "rt", "step 0", "B", false, at(-8, -5, 0)), span("b-fails-later", "rt", "step 1", "B", true, at(-8, 20, 0)),
		// A long job whose root span is exported when it ends: its steps
		// are rolled before the start span is there.
		span("b-late-root", "rt", "step 1", "B", false, at(-6, 30, 0)), span("b-late-root", "rt", "step 2", "B", true, at(-5, 40, 0)),
		span("b-late-root", "rt", "step 3", "B", false, at(-4, 50, 0)),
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
		span("b-late-root", "rt", "step 0", "B", false, at(-6, 29, 0)),
	}

	flowB := gatedProbeSlice{IntegrationSlice{Key: "33333333-0000-0000-0000-00000000000b", Services: []string{"rt"}, Groups: [][]LogAttrFilter{{
		{Key: serviceNameAttrKey, Op: AttrOpEq, Value: "rt"}, {Key: "flow", Op: AttrOpEq, Value: "B"},
	}}}, []string{"step 0"}}
	erp := gatedProbeSlice{IntegrationSlice{Key: "33333333-0000-0000-0000-0000000000e1", Services: []string{"erp"}}, []string{"step 0"}}
	probes := []gatedProbeSlice{flowB, erp}

	// The worker, from 22 hours back: forward a minute at a time, then the
	// history backfilled.
	w := &gatedProbeWorker{t: t, s: s, ctx: octx, hours: map[string]RollupCoverage{}, minutes: map[string]RollupCoverage{}}
	started := time.Now()
	w.forward(probes, hour.Add(-22*time.Hour), now)
	t.Logf("forward rolls, a minute at a time over 22 hours: %s", time.Since(started).Round(time.Millisecond))
	w.backfill(probes, hour.Add(-48*time.Hour), now.Truncate(time.Minute).Add(-MinuteRollupHistory))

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
		{"the hour of a failure 80 minutes after its start", at(-10, 0, 0), at(-9, 0, 0)},
		{"the slice two hours after its start", at(-14, 0, 0), at(-13, 0, 0)},
		{"the middle of a twenty-hour message", at(-12, 0, 0), at(-10, 0, 0)},
		{"the steps of a long job", at(-7, 0, 0), at(-4, 0, 0)},
	}
	// compare reads every window from the rollups, from the spans and from
	// the list, and returns what the rollups said over the last 24 hours.
	compare := func(stage string) map[string][2]uint64 {
		t.Helper()
		w.publish()
		day := map[string][2]uint64{}
		for _, win := range windows {
			for _, p := range probes {
				g, _ := grainFor(win.to.Sub(win.from))
				if _, _, ok := messageParts(g, p.IntegrationSlice, p.starts, win.from, win.to); !ok {
					t.Fatalf("%s, %s over %s: not read from the rollups", stage, p.Key, win.label)
				}
				total, errored, err := s.MessageCounts(octx, p.IntegrationSlice, p.starts, win.from, win.to)
				if err != nil {
					t.Fatal(err)
				}
				// The cards start a window at its minute (or hour); so do
				// these reads of the spans and the list.
				rawFrom := win.from.Truncate(time.Minute)
				if win.to.Sub(win.from) >= RollupMinWindow && rawFrom.Before(now.Truncate(time.Minute).Add(-MinuteRollupHistory)) {
					rawFrom = win.from.Truncate(time.Hour)
				}
				wantTotal, wantErrored, err := s.DistinctTraceCountsGated(octx, p.Services, p.starts, rawFrom, win.to, p.Groups)
				if err != nil {
					t.Fatal(err)
				}
				if total != wantTotal || errored != wantErrored {
					t.Errorf("%s, %s over %s: %d messages, %d failed from the rollups, %d and %d from spans", stage, p.Key, win.label, total, errored, wantTotal, wantErrored)
				}
				if listed, failed := listGated(t, s, octx, p, rawFrom, win.to); listed != wantTotal || failed != wantErrored {
					t.Errorf("%s, %s over %s: the list holds %d messages, %d failed, the spans %d and %d", stage, p.Key, win.label, listed, failed, wantTotal, wantErrored)
				}
				// A check's count, over exactly the window.
				exact, exactErrored, err := s.MessageCountsExact(octx, p.IntegrationSlice, p.starts, win.from, win.to)
				if err != nil {
					t.Fatal(err)
				}
				wantExact, wantExactErrored, err := s.DistinctTraceCountsGated(octx, p.Services, p.starts, win.from, win.to, p.Groups)
				if err != nil {
					t.Fatal(err)
				}
				if exact != wantExact || exactErrored != wantExactErrored {
					t.Errorf("%s, %s over %s: a check counts %d messages, %d failed, the spans %d and %d", stage, p.Key, win.label, exact, exactErrored, wantExact, wantExactErrored)
				}
				if win.label == "last 24h" {
					day[p.Key] = [2]uint64{total, errored}
				}
				// The graph, from the rollups and from spans.
				grid := TrafficGrid(win.from, win.to)
				rolled, err := s.integrationTraffic(octx, p.IntegrationSlice, p.starts, win.from, win.to, grid)
				if err != nil {
					t.Fatal(err)
				}
				rollupCoverageMap.Store(nil)
				minuteCoverageMap.Store(nil)
				live, err := s.integrationTraffic(octx, p.IntegrationSlice, p.starts, rawFrom, win.to, grid)
				w.publish()
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(rolled.Series, live.Series) || !slices.Equal(rolled.Failed, live.Failed) {
					t.Errorf("%s, %s over %s: graph from the rollups %v failed %v, from spans %v failed %v", stage, p.Key, win.label, rolled.Series, rolled.Failed, live.Series, live.Failed)
				}
			}
		}
		return day
	}

	// b-plain, b-started-by-a, b-twenty-hours (failed), b-far-from-start,
	// b-fails-80 (failed), b-across, b-fails-later (failed), b-other-fails,
	// b-late-failure; erp-plain and erp-across, both failed.
	if day := compare("forward and backfilled"); day[flowB.Key] != [2]uint64{9, 3} || day[erp.Key] != [2]uint64{2, 2} {
		t.Errorf("forward and backfilled, the last 24h: %v, want flow-b 9 and 3, erp 2 and 2", day)
	}
	// Rolled again a day at a time (a rebuild, a late re-roll), the rows
	// are the same.
	for _, p := range probes {
		w.rollHours(p, hour.Add(-48*time.Hour), w.hours[p.Key].Until)
	}
	if day := compare("rolled again by the day"); day[flowB.Key] != [2]uint64{9, 3} || day[erp.Key] != [2]uint64{2, 2} {
		t.Errorf("rolled again by the day, the last 24h: %v, want flow-b 9 and 3, erp 2 and 2", day)
	}

	// The late spans arrive, and the job rolls again what a start span
	// there makes messages of (StartSpanGates, lateDue.around).
	write(lateSpans...)
	for _, sp := range lateSpans {
		w.late(flowB, sp.at.Truncate(time.Minute))
	}
	// And b-late-start (failed) and b-late-root (failed).
	if day := compare("after the late spans"); day[flowB.Key] != [2]uint64{11, 6} {
		t.Errorf("after the late spans, the last 24h: %v, want flow-b 11 and 6", day)
	}

	// The shared read is the same answer.
	if total, errored, err := s.DistinctTraceCountsGatedShared(octx, flowB.IntegrationSlice, flowB.starts, now.Add(-24*time.Hour), now); err != nil || total != 11 || errored != 6 {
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

	checkEdges(t, s, octx, w, now)

	if n, _ := strconv.Atoi(os.Getenv("GATED_ROLLUP_PROBE_HAMMER")); n > 0 {
		hammerGated(t, addr, db, n, w.hours, w.minutes, []IntegrationSlice{flowB.IntegrationSlice, erp.IntegrationSlice}, flowB.starts, now)
	}
}

// checkEdges: a low-traffic check counts exactly its window where the cards
// do not. Over two days the minute rollups do not reach its start, so the
// cards start at the hour, and the minute rollups lag a slow tick behind its
// end, which the cards leave out; the check reads both from spans.
func checkEdges(t *testing.T, s *Store, ctx context.Context, w *gatedProbeWorker, now time.Time) {
	t.Helper()
	sl := gatedProbeSlice{IntegrationSlice{Key: "33333333-0000-0000-0000-0000000000ed", Services: []string{"edges"}}, []string{"step 0"}}
	from := now.Add(-48 * time.Hour)
	head := from.Truncate(time.Hour).Add(time.Hour)
	if !head.After(from.Add(2 * time.Second)) {
		t.Skip("the window starts on the hour: no head to read")
	}
	message := func(trace string, at time.Time) []gatedProbeSpan {
		return []gatedProbeSpan{{trace, "edges", "step 0", "", false, at}, {trace, "edges", "step 1", "", false, at.Add(time.Second)}}
	}
	var spans []gatedProbeSpan
	spans = append(spans, message("before-the-window", from.Add(-from.Sub(from.Truncate(time.Hour))/2-time.Second))...)
	spans = append(spans, message("in-the-head", from.Add(head.Sub(from)/2-time.Second))...)
	spans = append(spans, message("in-the-middle", now.Add(-30*time.Hour))...)
	spans = append(spans, message("lagging-1", now.Add(-2*time.Minute))...)
	spans = append(spans, message("lagging-2", now.Add(-90*time.Second))...)
	writeGatedSpans(t, s.conn, spans)

	hour := now.Truncate(time.Hour).Add(-time.Hour)
	currentMinute := now.Truncate(time.Minute)
	w.rollHours(sl, hour.Add(-72*time.Hour), hour)
	w.rollMinutes(sl, currentMinute.Add(-MinuteRollupHistory), currentMinute.Add(-4*time.Minute))
	def := GatedRollupDefinition(sl.Services, sl.Groups, sl.starts)
	w.hours[sl.Key] = RollupCoverage{Definition: def, From: hour.Add(-72 * time.Hour), Until: hour, CompleteFrom: hour.Add(-72 * time.Hour)}
	w.minutes[sl.Key] = RollupCoverage{Definition: def, From: currentMinute.Add(-MinuteRollupHistory), Until: currentMinute.Add(-4 * time.Minute)}
	w.publish()

	_, gaps := exactMessagePlan(def, w.hours[sl.Key], w.minutes[sl.Key], from, now)
	if len(gaps) != 2 || !gaps[0].From.Equal(from) || !gaps[0].To.Equal(head) || !gaps[1].To.Equal(now) {
		t.Fatalf("the check's window leaves %v to spans, want its head and its tail", gaps)
	}
	exact, _, err := s.MessageCountsExact(ctx, sl.IntegrationSlice, sl.starts, from, now)
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := s.DistinctTraceCountsGated(ctx, sl.Services, sl.starts, from, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	card, _, err := s.MessageCounts(ctx, sl.IntegrationSlice, sl.starts, from, now)
	if err != nil {
		t.Fatal(err)
	}
	// The head, the middle and the two lagging; the card has the one before
	// the window instead of the lagging two.
	if exact != 4 || raw != 4 || card != 3 {
		t.Errorf("a check counts %d, the spans %d, the card %d; want 4, 4 and 3", exact, raw, card)
	}
}

type gatedProbeSlice struct {
	IntegrationSlice
	starts []string
}

func writeGatedSpans(t *testing.T, conn clickhouse.Conn, spans []gatedProbeSpan) {
	t.Helper()
	ctx := context.Background()
	b, err := conn.PrepareBatch(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, SpanName, ServiceName, SpanAttributes, StatusCode, OrganizationId)`)
	if err != nil {
		t.Fatal(err)
	}
	for _, sp := range spans {
		attrs := map[string]string{}
		if sp.flow != "" {
			attrs["flow"] = sp.flow
		}
		status := "Ok"
		if sp.failed {
			status = "Error"
		}
		if err := b.Append(sp.at, sp.trace, sp.trace+"-"+sp.name, sp.name, sp.svc, attrs, status, gatedProbeOrg); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Send(); err != nil {
		t.Fatal(err)
	}
}

// listGated counts the messages the list holds over [from, to] and how many
// of them failed, as the Messages tab asks for an integration's.
func listGated(t *testing.T, s *Store, ctx context.Context, p gatedProbeSlice, from, to time.Time) (listed, failed uint64) {
	t.Helper()
	params := MessagesSearchParams{From: from, To: to, Limit: 1000, ServiceFilter: p.Services,
		StartSpans: p.starts, StartServices: p.Services, SliceSummary: true}
	if clause, args := SpanAttrGroupsClause(p.Groups, from, to); clause != "" {
		params.Clauses, params.Args = []string{clause}, args
		params.SliceClauses, params.SliceArgs = []string{clause}, args
	}
	rows, err := s.SearchMessages(ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		listed++
		if r.HasError {
			failed++
		}
	}
	return listed, failed
}

// gatedProbeWorker rolls as rollup.Worker does (which this package cannot
// import): forward each minute the minutes closed since the last tick with
// ten before them and, when an hour closes ten minutes after it ended, the
// hours since the last with two before them; history backwards, a day of
// hours and two hours of minutes a step; late spans' units again, in the
// same steps.
type gatedProbeWorker struct {
	t              *testing.T
	s              *Store
	ctx            context.Context
	hours, minutes map[string]RollupCoverage
}

func (w *gatedProbeWorker) rollHours(p gatedProbeSlice, from, to time.Time) {
	w.t.Helper()
	def := GatedRollupDefinition(p.Services, p.Groups, p.starts)
	for f := from; f.Before(to); f = f.Add(24 * time.Hour) {
		if err := w.s.RollUpHours(w.ctx, gatedProbeOrg, p.Key, def, p.Services, p.Groups, p.starts, f, earliest(f.Add(24*time.Hour), to)); err != nil {
			w.t.Fatal(err)
		}
	}
}

func (w *gatedProbeWorker) rollMinutes(p gatedProbeSlice, from, to time.Time) {
	w.t.Helper()
	def := GatedRollupDefinition(p.Services, p.Groups, p.starts)
	for f := from; f.Before(to); f = f.Add(2 * time.Hour) {
		if err := w.s.RollUpMinutes(w.ctx, gatedProbeOrg, p.Key, def, p.Services, p.Groups, p.starts, f, earliest(f.Add(2*time.Hour), to)); err != nil {
			w.t.Fatal(err)
		}
	}
}

// forward ticks every minute from start to now.
func (w *gatedProbeWorker) forward(probes []gatedProbeSlice, start, now time.Time) {
	w.t.Helper()
	for _, p := range probes {
		def := GatedRollupDefinition(p.Services, p.Groups, p.starts)
		h := start.Add(-10 * time.Minute).Truncate(time.Hour)
		m := start.Truncate(time.Minute)
		w.hours[p.Key] = RollupCoverage{Definition: def, From: h, Until: h, CompleteFrom: h}
		w.minutes[p.Key] = RollupCoverage{Definition: def, From: m, Until: m, CompleteFrom: m}
	}
	for tick := start.Add(time.Minute); !tick.After(now); tick = tick.Add(time.Minute) {
		current, minute := tick.Add(-10*time.Minute).Truncate(time.Hour), tick.Truncate(time.Minute)
		for _, p := range probes {
			if hc := w.hours[p.Key]; hc.Until.Before(current) {
				w.rollHours(p, latest(hc.Until.Add(-2*time.Hour), hc.From), current)
				hc.Until = current
				w.hours[p.Key] = hc
			}
			if mc := w.minutes[p.Key]; mc.Until.Before(minute) {
				w.rollMinutes(p, latest(mc.Until.Add(-10*time.Minute), mc.From), minute)
				mc.Until = minute
				w.minutes[p.Key] = mc
			}
		}
	}
}

// backfill rolls the history back to oldest (hours) and oldestMinute.
func (w *gatedProbeWorker) backfill(probes []gatedProbeSlice, oldest, oldestMinute time.Time) {
	w.t.Helper()
	for _, p := range probes {
		hc, mc := w.hours[p.Key], w.minutes[p.Key]
		for hc.From.After(oldest) {
			from := latest(hc.From.Add(-24*time.Hour).Truncate(24*time.Hour), oldest)
			w.rollHours(p, from, hc.From)
			hc.From, hc.CompleteFrom = from, from
		}
		for mc.From.After(oldestMinute) {
			from := latest(mc.From.Add(-2*time.Hour), oldestMinute)
			w.rollMinutes(p, from, mc.From)
			mc.From, mc.CompleteFrom = from, from
		}
		w.hours[p.Key], w.minutes[p.Key] = hc, mc
	}
}

// late rolls again the units a late span at minute reaches for a gated
// integration, where the rollups cover them.
func (w *gatedProbeWorker) late(p gatedProbeSlice, minute time.Time) {
	w.t.Helper()
	from, to := StartSpanGates(minute)
	to = to.Add(time.Minute)
	hc, mc := w.hours[p.Key], w.minutes[p.Key]
	if f, u := latest(from.Truncate(time.Hour), hc.From), earliest(to, hc.Until); u.After(f) {
		w.rollHours(p, f, u)
	}
	if f, u := latest(from, mc.From), earliest(to, mc.Until); u.After(f) {
		w.rollMinutes(p, f, u)
	}
}

func (w *gatedProbeWorker) publish() {
	SetRollupCoverage(w.hours)
	SetMinuteRollupCoverage(w.minutes)
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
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
					_, _, err := s.MessageCountsExact(ctx, sl, starts, from, now)
					return err
				},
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

	// What the start-span lookup of a forward roll reads (a day and an hour
	// of the members' start spans, StartSpanBefore), and the rolls of the
	// worker's sizes with the gate and without it: rows and bytes read, and
	// the best of three.
	minute := hour.Add(-time.Hour) // the spans end before the hour
	var est struct {
		parts, rows, marks uint64
	}
	estRows, err := conn.Query(octx, `EXPLAIN ESTIMATE
		SELECT TraceId, groupArray(Timestamp) FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ? AND ServiceName IN ('rt') AND SpanName IN ('step 0')
		GROUP BY TraceId`, minute.Add(-11*time.Minute-StartSpanBefore), minute.Add(StartSpanAfter))
	if err != nil {
		t.Fatal(err)
	}
	for estRows.Next() {
		var dbName, table string
		var parts, rows, marks uint64
		if err := estRows.Scan(&dbName, &table, &parts, &rows, &marks); err != nil {
			t.Fatal(err)
		}
		est.parts, est.rows, est.marks = est.parts+parts, est.rows+rows, est.marks+marks
	}
	estRows.Close()
	t.Logf("the start-span lookup of a forward roll: %d rows in %d marks of %d parts", est.rows, est.marks, est.parts)
	for _, gate := range [][]string{nil, starts} {
		d := GatedRollupDefinition(sl.Services, sl.Groups, gate)
		for _, r := range []struct {
			label    string
			minutes  bool
			from, to time.Time
		}{
			{"a forward minute roll (11 minutes)", true, minute.Add(-11 * time.Minute), minute},
			{"a forward hour roll (3 hours)", false, hour.Add(-3 * time.Hour), hour},
			{"a minute backfill step (2 hours)", true, minute.Add(-4 * time.Hour), minute.Add(-2 * time.Hour)},
			{"an hour backfill step (a day)", false, hour.Add(-48 * time.Hour), hour.Add(-24 * time.Hour)},
		} {
			var best time.Duration
			var read, bytes uint64
			for i := 0; i < 3; i++ {
				id := fmt.Sprintf("gated-timing-%d-%d", time.Now().UnixNano(), i)
				qctx := clickhouse.Context(octx, clickhouse.WithQueryID(id))
				started := time.Now()
				roll := s.RollUpHours
				if r.minutes {
					roll = s.RollUpMinutes
				}
				if err := roll(qctx, gatedProbeOrg, sl.Key, d, sl.Services, sl.Groups, gate, r.from, r.to); err != nil {
					t.Fatal(err)
				}
				if took := time.Since(started); i == 0 || took < best {
					best = took
					if err := conn.Exec(ctx, "SYSTEM FLUSH LOGS"); err != nil {
						t.Fatal(err)
					}
					if err := conn.QueryRow(ctx, `SELECT read_rows, read_bytes FROM system.query_log WHERE query_id = ? AND type = 'QueryFinish'`, id).Scan(&read, &bytes); err != nil {
						t.Fatal(err)
					}
				}
			}
			t.Logf("%s, gate %v: %s, %d rows and %.1f MiB read", r.label, gate, best.Round(time.Millisecond), read, float64(bytes)/(1<<20))
		}
	}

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
