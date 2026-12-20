//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The hourly rollups against a real ClickHouse: three days of traffic are
// rolled up, and the list's and dashboard's numbers read from the rollups
// must match those read from the spans: the sparkline, the counts (within
// uniq's error), the open errors exactly, the p95 by rank, with and without
// an environment selected and with descendants. Needs a server it may
// create a database on.
//
//	ROLLUP_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestRollupLive -v
//
// ROLLUP_PROBE_HAMMER=N then runs the rollup reads and writes six at a time
// N rounds and fails if the server dies: ClickHouse 24.8 crashed (illegal
// instruction) on reads of stored states that a single run survived.

package store

import (
	"context"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
)

func TestRollupLive(t *testing.T) {
	addr := os.Getenv("ROLLUP_PROBE_CH")
	if addr == "" {
		t.Skip("set ROLLUP_PROBE_CH")
	}
	t.Cleanup(func() { rollupCoverageMap.Store(nil); minuteCoverageMap.Store(nil) })
	ctx := context.Background()
	admin, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}})
	if err != nil {
		t.Fatal(err)
	}
	db := "rollup_probe_" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := admin.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Exec(context.Background(), "DROP DATABASE "+db) })
	// With the setting every connection of the cell has: without it a read
	// of one slice's stored states can take the 24.8 server down.
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: db},
		Settings: clickhouse.Settings{"optimize_group_by_constant_keys": 0}})
	if err != nil {
		t.Fatal(err)
	}
	if err := imclickhouse.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	s := New(conn)
	const org = "11111111-2222-3333-4444-555555555555"
	octx := imclickhouse.WithOrgFilter(ctx, org)

	// Every 5 minutes for three days: hub (route /orders or /stock) with a
	// worker span below it; every 13th trace fails in the worker; odd
	// traces run in test, even ones in production; durations spread.
	// The spans below sit 17 s past every fifth minute. A window that
	// starts later in such a minute holds that trace when read from the
	// rollups (they start at the minute, see rollupWindow) and not when
	// read from spans. now is pinned there, 41 s into a fifth minute, so
	// the comparisons meet that boundary on every run rather than in one
	// minute out of five.
	now := time.Now().UTC().Truncate(5 * time.Minute).Add(41 * time.Second)
	if now.After(time.Now()) {
		now = now.Add(-5 * time.Minute)
	}
	start := now.Add(-72 * time.Hour).Truncate(time.Hour)
	batch, err := conn.PrepareBatch(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, ParentSpanId, SpanName, ServiceName, ResourceAttributes, SpanAttributes, StatusCode, DurationNs, OrganizationId, LinkTraceIds, LinkSpanIds)`)
	if err != nil {
		t.Fatal(err)
	}
	i := 0
	for ts := start; ts.Add(17 * time.Second).Before(now); ts = ts.Add(5 * time.Minute) {
		trace := fmt.Sprintf("rollup-%d", i)
		env := map[string]string{"deployment.environment.name": "production"}
		if i%2 == 1 {
			env = map[string]string{"deployment.environment.name": "test"}
		}
		route := "/orders"
		if i%3 == 0 {
			route = "/stock"
		}
		status := "Ok"
		if i%13 == 0 {
			status = "Error"
		}
		dur := uint64((i%40 + 1) * 5_000_000)
		// 17 s past the tick, so no span sits on a minute boundary, where a
		// live read (inclusive) and a rolled one (exclusive) would differ.
		at := ts.Add(17 * time.Second)
		if err := batch.Append(at, trace, "h", "", "receive", "hub", env, map[string]string{"http.route": route}, "Ok", dur, org, []string{}, []string{}); err != nil {
			t.Fatal(err)
		}
		// Every fourth worker span also picks up the previous trace's
		// message: a hand-off from hub to worker, on spans already
		// counted, so no other number moves.
		linkTraces, linkSpans := []string{}, []string{}
		if i%4 == 0 && i > 0 {
			linkTraces, linkSpans = []string{fmt.Sprintf("rollup-%d", i-1)}, []string{"h"}
		}
		if err := batch.Append(at.Add(time.Millisecond), trace, "w", "h", "work", "worker", env, map[string]string{}, status, dur/2, org, linkTraces, linkSpans); err != nil {
			t.Fatal(err)
		}
		i++
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}

	slices := []IntegrationSlice{
		{Key: "11111111-0000-0000-0000-000000000001", Services: []string{"hub", "worker"}},
		{Key: "11111111-0000-0000-0000-000000000002", Services: []string{"hub", "worker"}, Groups: [][]LogAttrFilter{{
			{Key: serviceNameAttrKey, Op: AttrOpEq, Value: "hub", Descendants: true},
			{Key: "http.route", Op: AttrOpEq, Value: "/orders", Descendants: true},
		}}},
		// No descendants: the worker's own spans never match, yet it took
		// part in every trace of the slice, and its member count says so.
		{Key: "11111111-0000-0000-0000-000000000003", Services: []string{"hub", "worker"}, Groups: [][]LogAttrFilter{{
			{Key: "http.route", Op: AttrOpEq, Value: "/orders"},
		}}},
	}
	current := now.Truncate(time.Hour)
	cov := map[string]RollupCoverage{}
	for _, sl := range slices {
		def := RollupDefinition(sl.Services, sl.Groups)
		if err := s.RollUpHours(octx, org, sl.Key, def, sl.Services, sl.Groups, start, current); err != nil {
			t.Fatal(err)
		}
		cov[sl.Key] = RollupCoverage{Definition: def, From: start, Until: current, CompleteFrom: start}
	}

	// Rolled an hour at a time (what a roll refused for memory falls back
	// to), the rows are those of the roll in one statement.
	for _, sl := range slices {
		def := RollupDefinition(sl.Services, sl.Groups)
		if err := s.rollUpByHour(octx, hourGrain, org, sl.Key+"-h", def, sl.Services, sl.Groups, start, current); err != nil {
			t.Fatal(err)
		}
		var hours, differ uint64
		if err := conn.QueryRow(octx, `
			SELECT count(), countIf(w != h) FROM (
			    SELECT Hour, Environment, anyIf(v, IntegrationId = ?) AS w, anyIf(v, IntegrationId = ?) AS h
			    FROM (
			        SELECT Hour, Environment, IntegrationId,
			               tuple(uniqMerge(Traces), uniqMerge(ErrorTraces), sum(Spans),
			                     uniqMapMerge(MemberTraces), uniqMapMerge(EdgeTraces), uniqMapMerge(LinkTraces)) AS v
			        FROM integration_hourly FINAL
			        WHERE IntegrationId IN (?, ?)
			        GROUP BY Hour, Environment, IntegrationId
			    )
			    GROUP BY Hour, Environment
			)`, sl.Key, sl.Key+"-h", sl.Key, sl.Key+"-h").Scan(&hours, &differ); err != nil {
			t.Fatal(err)
		}
		if hours < 72 || differ != 0 {
			t.Errorf("%s rolled an hour at a time: %d of %d hour rows differ from the roll in one statement", sl.Key, differ, hours)
		}
	}

	currentMinute := now.Truncate(time.Minute)
	minuteCov := map[string]RollupCoverage{}
	for _, sl := range slices {
		def := RollupDefinition(sl.Services, sl.Groups)
		mFrom := currentMinute.Add(-MinuteRollupHistory)
		if err := s.RollUpMinutes(octx, org, sl.Key, def, sl.Services, sl.Groups, mFrom, currentMinute); err != nil {
			t.Fatal(err)
		}
		minuteCov[sl.Key] = RollupCoverage{Definition: def, From: mFrom, Until: currentMinute, CompleteFrom: mFrom}
	}

	// Two days from the hourly rollups; six hours and one from the minute
	// ones. Each window starts at its unit, where a rolled read starts:
	// the minute (or hour) of the start is counted whole by design, and a
	// live read from the second would leave out a trace that is in it.
	clearedSome := 0
	for _, w := range []struct {
		label string
		from  time.Time
		g     rollupGrain
	}{
		{"48h", current.Add(-48 * time.Hour), hourGrain},
		{"6h", now.Add(-6 * time.Hour).Truncate(time.Minute), minuteGrain},
		{"1h", now.Add(-time.Hour).Truncate(time.Minute), minuteGrain},
	} {
		// Rolled reads end at the last minute rolled; the live read takes
		// the same window.
		clearedSome += compareRolled(t, s, ctx, octx, org, slices, w.label, w.from, currentMinute, w.g, cov, minuteCov)
	}
	if clearedSome == 0 {
		t.Error("no window had errors both cleared and open: the chips' watermark case was never compared")
	}

	// The shared read answers for every covered integration (a failure
	// would fall back to per-batch reads unseen, so ask it directly).
	SetRollupCoverage(cov)
	SetMinuteRollupCoverage(minuteCov)
	for _, w := range []struct {
		g    rollupGrain
		from time.Time
	}{{hourGrain, current.Add(-48 * time.Hour)}, {minuteGrain, now.Add(-time.Hour)}} {
		s.rolledAll = rolledAllCache{}
		all := s.readAllRollups(octx, w.g, w.from, currentMinute, SparklineGrid(w.from, currentMinute), true)
		for _, sl := range slices {
			if e, ok := all[sl.Key]; !ok || e.def != cov[sl.Key].Definition || e.stat.Traces == 0 {
				t.Errorf("%s: shared read for %s: %+v (present %v)", w.g.table, sl.Key, e, ok)
			}
		}
	}

	// The third slice has no errors of its own (they are in the worker).
	compareRolledErrors(t, s, ctx, octx, org, slices[:2], start, currentMinute, cov, minuteCov)

	if n, _ := strconv.Atoi(os.Getenv("ROLLUP_PROBE_HAMMER")); n > 0 {
		hammerRollups(t, addr, db, org, slices, n, cov, minuteCov, start, currentMinute)
	}

	from := current.Add(-48 * time.Hour)
	// A reader whose member list differs (one who may see only some
	// members) has another definition and reads spans.
	partial := IntegrationSlice{Key: slices[0].Key, Services: []string{"hub"}}
	if _, _, _, ok := rollupWindow(hourGrain, partial, from, now); ok {
		t.Error("a partial member list was read from the rollups")
	}
	// Nor do the rollups' member counts, calls or the shared read answer
	// for it: a reader who may see only some members must never get
	// numbers that include the others.
	SetRollupCoverage(cov)
	SetMinuteRollupCoverage(minuteCov)
	partial3 := IntegrationSlice{Key: slices[2].Key, Services: []string{"hub"}, Groups: slices[2].Groups}
	if _, ok, _ := s.RolledMemberCounts(octx, partial3, from, now); ok {
		t.Error("member counts for a partial member list came from the rollups")
	}
	if _, ok, _ := s.RolledEdges(octx, IntegrationSlice{Key: slices[0].Key, Services: []string{"hub", "worker", "other"}}, from, now); ok {
		t.Error("calls for another member list came from the rollups")
	}
	// The known calls and hand-offs span every covered hour, so a window
	// with no traffic still has the integration's shape, the same one the
	// live reads draw; another member list has none (it was never rolled
	// up).
	known, ok, err := s.KnownEdges(octx, slices[0])
	if err != nil || !ok || len(known) != 2 ||
		known[0] != (KnownEdge{Source: "hub", Target: "worker", LastSeen: known[0].LastSeen}) ||
		known[1] != (KnownEdge{Source: "hub", Target: "worker", Kind: EdgeKindLink, LastSeen: known[1].LastSeen}) {
		t.Errorf("known calls: %+v ok=%v err=%v", known, ok, err)
	} else {
		for _, k := range known {
			if k.LastSeen.Before(current.Add(-2*time.Hour)) || !k.LastSeen.Before(current) {
				t.Errorf("%+v was last seen in the hour starting %v, want one of the last two before %v", k, k.LastSeen, current)
			}
		}
	}
	liveLinks, err := s.ServiceLinkEdges(octx, slices[0].Services, start, current)
	if err != nil || len(liveLinks) != 1 || liveLinks[0].Source != "hub" || liveLinks[0].Target != "worker" {
		t.Errorf("live hand-offs: %+v err=%v", liveLinks, err)
	}
	if _, ok, _ := s.KnownEdges(octx, IntegrationSlice{Key: slices[0].Key, Services: []string{"hub", "worker", "other"}}); ok {
		t.Error("known calls for another member list came from the rollups")
	}
	s.rolledAll = rolledAllCache{}
	rolled, rest, err := s.readRollups(octx, []IntegrationSlice{partial, slices[1]}, from, now, SparklineGrid(from, now))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rolled[partial.Key]; ok || len(rest) != 1 || rest[0].Key != partial.Key {
		t.Errorf("the shared rollup read answered a partial member list (rolled %v, left %v)", rolled[partial.Key], rest)
	}
	if _, ok := rolled[slices[1].Key]; !ok {
		t.Error("the full slice beside it was not read from the rollups")
	}
	// Under MinuteRollupMinWindow reads spans.
	if _, ok := grainFor(10 * time.Minute); ok {
		t.Error("ten minutes were read from the rollups")
	}
	// The environments of the last day, from the minute rollups.
	SetMinuteRollupCoverage(minuteCov)
	envs, ok, err := s.RolledEnvironments(octx, slices[0], now.Add(-MinuteRollupHistory+time.Minute), now)
	if err != nil || !ok || strings.Join(envs, ",") != "production,test" && strings.Join(envs, ",") != "test,production" {
		t.Errorf("rolled environments %v ok=%v err=%v, want production and test", envs, ok, err)
	}
	if _, ok, _ := s.RolledEnvironments(octx, slices[0], now.Add(-48*time.Hour), now); ok {
		t.Error("two days were answered from a day of minute rollups")
	}
	// A minute coverage far behind the current minute is not used.
	SetMinuteRollupCoverage(map[string]RollupCoverage{slices[0].Key: {Definition: minuteCov[slices[0].Key].Definition, From: minuteCov[slices[0].Key].From, Until: currentMinute.Add(-time.Hour)}})
	if _, _, _, ok := rollupWindow(minuteGrain, slices[0], now.Add(-6*time.Hour), now); ok {
		t.Error("a minute coverage an hour behind was read")
	}
}

// compareRolled reads the slices over [from, to] live and from the rollups
// of grain g, with and without an environment selected, and requires the
// same numbers. It returns 1 when the environment chips were compared
// with a clear-errors watermark that left some errors open and some not.
func compareRolled(t *testing.T, s *Store, ctx, octx context.Context, org string, slices []IntegrationSlice, label string, from, now time.Time, g rollupGrain, hourCov, minuteCov map[string]RollupCoverage) int {
	clearedSome := 0
	t.Helper()
	for _, envs := range [][]string{nil, {"production"}} {
		rctx := octx
		read := slices
		name := label + " all environments"
		if envs != nil {
			name = label + " production"
			rctx = imclickhouse.WithTableFilters(ctx, org, func(table string) string {
				if IsRollupTable(table) {
					return RollupEnvironmentPredicate(envs)
				}
				return "(" + EnvironmentExprIn(PrimaryMapOf(table)) + ") IN ('production')"
			})
			read = nil
			for _, sl := range slices {
				sl.Groups = WithEnvironments(sl.Groups, envs)
				read = append(read, sl)
			}
		}
		// Live first, with no coverage published, then from the rollups.
		rollupCoverageMap.Store(nil)
		minuteCoverageMap.Store(nil)
		s.series, s.sliceStats, s.rolledAll = seriesCache{}, sliceStatCache{}, rolledAllCache{}
		liveSeries, err := s.IntegrationSeries(rctx, read, from, now)
		if err != nil {
			t.Fatal(err)
		}
		liveTraffic := map[string]SeriesStat{}
		for _, sl := range read {
			if liveTraffic[sl.Key], err = s.IntegrationTraffic(rctx, sl, nil, from, now); err != nil {
				t.Fatal(err)
			}
		}
		liveStats, err := s.SliceTraceStatsShared(rctx, read, SliceQuery{From: from, To: now})
		if err != nil {
			t.Fatal(err)
		}
		// The list's per-environment chips, read across all environments
		// only: with no clear-errors watermark, and with one inside the
		// window, which leaves fewer errors open than there are.
		envQueries := []SliceQuery{{From: from, To: now}}
		if envs == nil {
			acked := map[string]time.Time{}
			for _, n := range read[0].Services {
				acked[n] = from.Add(now.Sub(from) / 2)
			}
			envQueries = append(envQueries, SliceQuery{From: from, To: now, AckedUntil: acked})
		}
		var liveEnv []map[string]map[string]SliceStat
		for _, eq := range envQueries {
			le, err := s.SliceTraceStatsByEnvironment(rctx, read, eq)
			if err != nil {
				t.Fatal(err)
			}
			liveEnv = append(liveEnv, le)
		}
		if len(liveEnv) == 2 {
			var open, errs uint64
			for _, st := range liveEnv[1][read[0].Key] {
				open, errs = open+st.OpenErrorTraces, errs+st.ErrorTraces
			}
			if open == 0 || open >= errs {
				// Too few errors in this window to clear some and not
				// others; another window compares the case.
				envQueries, liveEnv = envQueries[:1], liveEnv[:1]
			} else {
				clearedSome = 1
			}
		}
		liveMembers := map[string]map[string][2]uint64{}
		liveEdges := map[string][]ServiceEdgeRow{}
		for _, sl := range read {
			if liveEdges[sl.Key], err = s.ServiceEdges(rctx, sl.Services, from, now, sl.Groups); err != nil {
				t.Fatal(err)
			}
			if len(sl.Groups) == 0 {
				continue
			}
			if liveMembers[sl.Key], err = s.ServiceTraceCountsFiltered(rctx, sl.Services, from, now, sl.Groups); err != nil {
				t.Fatal(err)
			}
		}
		SetRollupCoverage(hourCov)
		SetMinuteRollupCoverage(minuteCov)
		s.series, s.sliceStats, s.rolledAll = seriesCache{}, sliceStatCache{}, rolledAllCache{}
		for _, sl := range read {
			if _, _, _, ok := rollupWindow(g, sl, from, now); !ok {
				t.Fatalf("%s %s: not read from the rollups", name, sl.Key)
			}
		}
		rolledSeries, err := s.IntegrationSeries(rctx, read, from, now)
		if err != nil {
			t.Fatal(err)
		}
		rolledStats, err := s.SliceTraceStatsShared(rctx, read, SliceQuery{From: from, To: now})
		if err != nil {
			t.Fatal(err)
		}
		for i, eq := range envQueries {
			if envs != nil {
				break
			}
			s.envStats = sharedCache[map[string]SliceStat]{}
			if _, rest, err := s.rolledStatsByEnvironment(rctx, read, from, now); err != nil || len(rest) != 0 {
				t.Fatalf("%s: chips not read from the rollups (left %d, err %v)", name, len(rest), err)
			}
			rolledEnv, err := s.SliceTraceStatsByEnvironmentShared(rctx, read, eq)
			if err != nil {
				t.Fatal(err)
			}
			for _, sl := range read {
				l, r := liveEnv[i][sl.Key], rolledEnv[sl.Key]
				if len(l) < 2 || len(r) != len(l) {
					t.Errorf("%s %s (acks %v): environments %v from rollups, %v from spans", name, sl.Key, eq.AckedUntil, r, l)
					continue
				}
				for env, ls := range l {
					rs := r[env]
					if !within(int(rs.Traces), int(ls.Traces), 0.03) || !within(int(rs.ErrorTraces), int(ls.ErrorTraces), 0.05) {
						t.Errorf("%s %s %s (acks %v): chip %+v from rollups, %+v from spans", name, sl.Key, env, eq.AckedUntil, rs, ls)
					}
					if eq.AckedUntil == nil && !within(int(rs.OpenErrorTraces), int(ls.OpenErrorTraces), 0.05) || eq.AckedUntil != nil && rs.OpenErrorTraces != ls.OpenErrorTraces {
						t.Errorf("%s %s %s (acks %v): open errors %d from rollups, %d from spans", name, sl.Key, env, eq.AckedUntil, rs.OpenErrorTraces, ls.OpenErrorTraces)
					}
				}
			}
		}
		for _, sl := range read {
			l, r := liveSeries[sl.Key], rolledSeries[sl.Key]
			if sum(l.Series) == 0 || !within(sum(r.Series), sum(l.Series), 0.03) {
				t.Errorf("%s %s: sparkline totals %d from rollups, %d from spans", name, sl.Key, sum(r.Series), sum(l.Series))
			}
			// The integration's traffic graph, failures included.
			lt := liveTraffic[sl.Key]
			rt, err := s.IntegrationTraffic(rctx, sl, nil, from, now)
			if err != nil {
				t.Fatal(err)
			}
			if lt.Grid != rt.Grid || len(rt.Series) != rt.Grid.N || len(rt.Failed) != rt.Grid.N || sum(lt.Series) == 0 ||
				!within(sum(rt.Series), sum(lt.Series), 0.03) || !within(sum(rt.Failed), sum(lt.Failed), 0.05) {
				t.Errorf("%s %s: traffic %d (%d failed) on %+v from rollups, %d (%d failed) on %+v from spans", name, sl.Key,
					sum(rt.Series), sum(rt.Failed), rt.Grid, sum(lt.Series), sum(lt.Failed), lt.Grid)
			}
			for i := range lt.Series {
				if !within(rt.Series[i], lt.Series[i], 0.05) || !within(rt.Failed[i], lt.Failed[i], 0.1) {
					t.Errorf("%s %s: traffic bucket %d is %d (%d failed) from rollups, %d (%d failed) from spans", name, sl.Key, i,
						rt.Series[i], rt.Failed[i], lt.Series[i], lt.Failed[i])
				}
			}
			// The dashboard names a bucket by its time: both reads put
			// their buckets at the same times.
			if l.Grid != r.Grid || len(l.Series) != l.Grid.N || len(r.Series) != r.Grid.N {
				t.Errorf("%s %s: buckets %+v (%d) from rollups, %+v (%d) from spans", name, sl.Key, r.Grid, len(r.Series), l.Grid, len(l.Series))
			}
			if l.Samples != r.Samples {
				t.Errorf("%s %s: p95 over %d spans from rollups, %d from spans", name, sl.Key, r.Samples, l.Samples)
			}
			if !within(int(r.P95Ms), int(l.P95Ms), 0.1) {
				t.Errorf("%s %s: p95 %.1f from rollups, %.1f from spans", name, sl.Key, r.P95Ms, l.P95Ms)
			}
			ls, rs := liveStats[sl.Key], rolledStats[sl.Key]
			if ls.Traces == 0 || !within(int(rs.Traces), int(ls.Traces), 0.03) || !within(int(rs.ErrorTraces), int(ls.ErrorTraces), 0.05) {
				t.Errorf("%s %s: counts %+v from rollups, %+v from spans", name, sl.Key, rs, ls)
			}
			if rs.OpenErrorTraces != ls.OpenErrorTraces || rs.SampleTraceID != ls.SampleTraceID {
				t.Errorf("%s %s: open errors %d (%s) from rollups, %d (%s) from spans", name, sl.Key, rs.OpenErrorTraces, rs.SampleTraceID, ls.OpenErrorTraces, ls.SampleTraceID)
			}
			re, ok, err := s.RolledEdges(rctx, sl, from, now)
			if err != nil || !ok {
				t.Fatalf("%s %s: edges not read from the rollups (ok=%v, err=%v)", name, sl.Key, ok, err)
			}
			le := liveEdges[sl.Key]
			if len(le) == 0 || len(re) != len(le) {
				t.Errorf("%s %s: edges %+v from rollups, %+v from spans", name, sl.Key, re, le)
			} else {
				for i := range le {
					if re[i].Source != le[i].Source || re[i].Target != le[i].Target ||
						!within(int(re[i].TraceCount), int(le[i].TraceCount), 0.03) || !within(int(re[i].ErrorCount), int(le[i].ErrorCount), 0.05) {
						t.Errorf("%s %s: edge %+v from rollups, %+v from spans", name, sl.Key, re[i], le[i])
					}
				}
			}
			if len(sl.Groups) == 0 {
				continue
			}
			rm, ok, err := s.RolledMemberCounts(rctx, sl, from, now)
			if err != nil || !ok {
				t.Fatalf("%s %s: member counts not read from the rollups (ok=%v, err=%v)", name, sl.Key, ok, err)
			}
			lm := liveMembers[sl.Key]
			for _, svc := range sl.Services {
				l, r := lm[svc], rm[svc]
				if l[0] == 0 || !within(int(r[0]), int(l[0]), 0.03) || !within(int(r[1]), int(l[1]), 0.05) {
					t.Errorf("%s %s: %s took part in %v traces from rollups, %v from spans", name, sl.Key, svc, r, l)
				}
			}
		}
	}
	return clearedSome
}

func sum(xs []int) int {
	n := 0
	for _, x := range xs {
		n += x
	}
	return n
}

func within(a, b int, tol float64) bool {
	return math.Abs(float64(a-b)) <= tol*math.Max(float64(b), 1)+1
}

// compareRolledErrors requires the newest error per member over three days
// to be the same from the rollups as from spans, with and without an
// environment selected: fully covered, with the older hours not yet
// carrying errors per service (read from spans), and with the minutes not
// reaching the current hour.
func compareRolledErrors(t *testing.T, s *Store, ctx, octx context.Context, org string, slices []IntegrationSlice, from, to time.Time, hourCov, minuteCov map[string]RollupCoverage) {
	t.Helper()
	recent := map[string]RollupCoverage{}
	behind := map[string]RollupCoverage{}
	for k, c := range hourCov {
		c.CompleteFrom = c.Until.Add(-24 * time.Hour)
		recent[k] = c
	}
	for k, c := range minuteCov {
		c.Until = to.Truncate(time.Hour).Add(-2 * time.Hour)
		behind[k] = c
	}
	for _, envs := range [][]string{nil, {"production"}} {
		rctx := octx
		label := "all environments"
		if envs != nil {
			label = "production"
			rctx = imclickhouse.WithTableFilters(ctx, org, func(table string) string {
				if IsRollupTable(table) {
					return RollupEnvironmentPredicate(envs)
				}
				return "(" + EnvironmentExprIn(PrimaryMapOf(table)) + ") IN ('production')"
			})
		}
		for _, sl := range slices {
			live, err := s.ErrorTraceStatsScoped(rctx, sl.Services, from, to.Add(-time.Nanosecond), sl.Groups)
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]time.Time{}
			for _, st := range live {
				want[st.ServiceName] = st.LastErrorAt.UTC()
			}
			if len(want) == 0 {
				t.Fatalf("%s %s: no errors from spans to compare", label, sl.Key)
			}
			for _, c := range []struct {
				name          string
				hours, minute map[string]RollupCoverage
			}{
				{"covered", hourCov, minuteCov},
				{"older hours without errors", recent, minuteCov},
				{"minutes behind", hourCov, behind},
			} {
				SetRollupCoverage(c.hours)
				SetMinuteRollupCoverage(c.minute)
				got, ok, err := s.rolledErrorStats(rctx, sl, from, to)
				if err != nil || !ok {
					t.Fatalf("%s %s %s: ok=%v err=%v", label, sl.Key, c.name, ok, err)
				}
				have := map[string]time.Time{}
				for _, st := range got {
					have[st.ServiceName] = st.LastErrorAt.UTC()
				}
				if fmt.Sprint(have) != fmt.Sprint(want) {
					t.Errorf("%s %s %s: newest errors %v from rollups, %v from spans", label, sl.Key, c.name, have, want)
				}
			}
		}
	}
	rollupCoverageMap.Store(nil)
	minuteCoverageMap.Store(nil)
}

// hammerRollups runs every rollup read and a minute roll six at a time,
// rounds times, on a connection with cell-api's settings, and fails when
// the server stops answering.
func hammerRollups(t *testing.T, addr, db, org string, slices []IntegrationSlice, rounds int, hourCov, minuteCov map[string]RollupCoverage, start, now time.Time) {
	t.Helper()
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: db},
		Settings: clickhouse.Settings{"optimize_group_by_constant_keys": 0}})
	if err != nil {
		t.Fatal(err)
	}
	s := New(conn)
	octx := imclickhouse.WithOrgFilter(context.Background(), org)
	SetRollupCoverage(hourCov)
	SetMinuteRollupCoverage(minuteCov)
	reads := []func(context.Context) error{
		func(ctx context.Context) error {
			_, err := s.readAllRollupsOnce(ctx, hourGrain, hourCov, now.Add(-48*time.Hour).Truncate(time.Hour), now, SparklineGrid(now.Add(-48*time.Hour), now))
			return err
		},
		func(ctx context.Context) error {
			_, err := s.readAllRollupsOnce(ctx, minuteGrain, minuteCov, now.Add(-time.Hour).Truncate(time.Minute), now, SparklineGrid(now.Add(-time.Hour), now))
			return err
		},
		func(ctx context.Context) error {
			_, _, err := s.RolledMemberCounts(ctx, slices[2], now.Add(-48*time.Hour), now)
			return err
		},
		func(ctx context.Context) error {
			_, _, err := s.RolledMemberCounts(ctx, slices[1], now.Add(-6*time.Hour), now)
			return err
		},
		func(ctx context.Context) error {
			_, _, err := s.rolledErrorStats(ctx, slices[1], start, now)
			return err
		},
		func(ctx context.Context) error {
			_, _, err := s.KnownEdges(ctx, slices[0])
			return err
		},
		func(ctx context.Context) error {
			_, _, err := s.rolledStatsByEnvironment(ctx, slices, now.Add(-48*time.Hour), now)
			return err
		},
		func(ctx context.Context) error {
			_, _, err := s.rolledStatsByEnvironment(ctx, slices, now.Add(-6*time.Hour), now)
			return err
		},
		// The traffic graph, past its shared answer, by hour and by minute.
		func(ctx context.Context) error {
			from := now.Add(-48 * time.Hour)
			_, err := s.integrationTraffic(ctx, slices[0], nil, from, now, TrafficGrid(from, now))
			return err
		},
		func(ctx context.Context) error {
			from := now.Add(-6 * time.Hour)
			_, err := s.integrationTraffic(ctx, slices[1], nil, from, now, TrafficGrid(from, now))
			return err
		},
		func(ctx context.Context) error {
			sl := slices[2]
			return s.RollUpMinutes(ctx, org, sl.Key, RollupDefinition(sl.Services, sl.Groups), sl.Services, sl.Groups, now.Add(-time.Hour), now)
		},
	}
	for r := 0; r < rounds; r++ {
		var wg sync.WaitGroup
		errs := make([]error, len(reads))
		for i, read := range reads {
			wg.Add(1)
			go func(i int, read func(context.Context) error) {
				defer wg.Done()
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
	t.Logf("%d rounds of %d rollup reads and writes at once", rounds, len(reads))
}
