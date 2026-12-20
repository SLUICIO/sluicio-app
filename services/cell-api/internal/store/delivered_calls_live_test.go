//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Every reader of calls and hand-offs against a real ClickHouse, on the
// trace shape that drew one message as two edges: a dapr consumer whose
// span is parented on the publish span and links to its own sidecar's
// delivery span in the same trace. The call came through the sidecar; a
// link into another trace is still a hand-off.
//
//	ROLLUP_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestDeliveredCallsLive -v

package store

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
)

func TestDeliveredCallsLive(t *testing.T) {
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
	db := "delivered_probe_" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := admin.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Exec(context.Background(), "DROP DATABASE "+db) })
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: db}})
	if err != nil {
		t.Fatal(err)
	}
	if err := imclickhouse.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	s := New(conn)
	const org = "11111111-2222-3333-4444-555555555555"
	octx := imclickhouse.WithOrgFilter(ctx, org)

	// Six messages, each its own trace: extractor -> its sidecar publishes
	// -> the loader's sidecar delivers -> the loader processes (parent: the
	// publish span; link: the delivery span, same trace). An archiver
	// picks each processed message up later in a trace of its own, linking
	// back to it: a hand-off.
	now := time.Now().UTC()
	hour := now.Add(-3 * time.Hour).Truncate(time.Hour)
	batch, err := conn.PrepareBatch(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, ParentSpanId, SpanName, ServiceName, StatusCode, DurationNs, OrganizationId, LinkTraceIds, LinkSpanIds)`)
	if err != nil {
		t.Fatal(err)
	}
	none := []string{}
	for i := 0; i < 6; i++ {
		tr, at := fmt.Sprintf("msg-%d", i), hour.Add(time.Duration(10+i)*time.Minute)
		for _, sp := range []struct {
			id, parent, name, svc string
			links, linkSpans      []string
			trace                 string
			at                    time.Time
		}{
			{"send", "", "send orders", "extractor", none, none, tr, at},
			{"publish", "send", "PublishEvent", "extractor-dapr", none, none, tr, at.Add(time.Millisecond)},
			{"deliver", "publish", "pubsub/orders", "loader-dapr", none, none, tr, at.Add(2 * time.Millisecond)},
			{"process", "publish", "process orders", "loader", []string{tr}, []string{"deliver"}, tr, at.Add(3 * time.Millisecond)},
			{"archive", "", "archive orders", "archiver", []string{tr}, []string{"process"}, "arc-" + tr, at.Add(time.Minute)},
		} {
			if err := batch.Append(sp.at, sp.trace, sp.id, sp.parent, sp.name, sp.svc, "Ok", uint64(time.Millisecond), org, sp.links, sp.linkSpans); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}
	members := []string{"archiver", "extractor", "extractor-dapr", "loader", "loader-dapr"}
	from, to := hour, now

	edgeSet := func(rows []ServiceEdgeRow) string {
		var out []string
		for _, r := range rows {
			out = append(out, fmt.Sprintf("%s>%s=%d", r.Source, r.Target, r.TraceCount))
		}
		sort.Strings(out)
		return strings.Join(out, " ")
	}
	calls, err := s.ServiceEdges(octx, members, from, to, nil)
	if want := "extractor-dapr>loader-dapr=6 extractor>extractor-dapr=6 loader-dapr>loader=6"; err != nil || edgeSet(calls) != want {
		t.Errorf("calls: %s (err %v), want %s", edgeSet(calls), err, want)
	}
	links, err := s.ServiceLinkEdges(octx, members, from, to)
	if want := "loader>archiver=6"; err != nil || edgeSet(links) != want {
		t.Errorf("hand-offs: %s (err %v), want %s", edgeSet(links), err, want)
	}
	neighbours := func(rows []ServiceNeighborRow) string {
		var out []string
		for _, r := range rows {
			out = append(out, r.Direction+":"+r.ServiceName)
		}
		sort.Strings(out)
		return strings.Join(out, " ")
	}
	n, err := s.ServiceNeighbors(octx, "loader", from, to)
	if want := "upstream:loader-dapr"; err != nil || neighbours(n) != want {
		t.Errorf("loader's callers: %s (err %v), want %s", neighbours(n), err, want)
	}
	n, err = s.ServiceNeighbors(octx, "extractor-dapr", from, to)
	if want := "downstream:loader-dapr upstream:extractor"; err != nil || neighbours(n) != want {
		t.Errorf("the extractor sidecar's neighbours: %s (err %v), want %s", neighbours(n), err, want)
	}
	n, err = s.ServiceLinkNeighbors(octx, "loader", from, to)
	if want := "downstream:archiver"; err != nil || neighbours(n) != want {
		t.Errorf("loader's hand-offs: %s (err %v), want %s", neighbours(n), err, want)
	}

	// The chain between traces: a trace's link into itself is not a step.
	back, err := s.LinksFrom(octx, []string{"msg-0", "arc-msg-0"})
	if err != nil || len(back["msg-0"]) != 0 || strings.Join(back["arc-msg-0"], ",") != "msg-0" {
		t.Errorf("links from: %v (err %v), want only arc-msg-0 -> msg-0", back, err)
	}
	fwd, err := s.TracesLinkingTo(octx, []string{"msg-0"}, time.Time{})
	if err != nil || len(fwd) != 1 || fwd[0].TraceID != "arc-msg-0" {
		t.Errorf("traces linking to msg-0: %+v (err %v), want only arc-msg-0", fwd, err)
	}

	// The rollups, and the shape remembered from them.
	key := "22222222-0000-0000-0000-000000000001"
	def := RollupDefinition(members, nil)
	// Two days, since a window under a day is read from the minute rollups.
	current := now.Truncate(time.Hour)
	since := current.Add(-48 * time.Hour)
	if err := s.RollUpHours(octx, org, key, def, members, nil, nil, since, current); err != nil {
		t.Fatal(err)
	}
	// The current hour of an hourly read comes from the minute rollups.
	minute := now.Truncate(time.Minute)
	if err := s.RollUpMinutes(octx, org, key, def, members, nil, nil, current, minute); err != nil {
		t.Fatal(err)
	}
	SetRollupCoverage(map[string]RollupCoverage{key: {Definition: def, From: since, Until: current, CompleteFrom: since}})
	SetMinuteRollupCoverage(map[string]RollupCoverage{key: {Definition: def, From: current, Until: minute, CompleteFrom: current}})
	sl := IntegrationSlice{Key: key, Services: members}
	rolled, ok, err := s.RolledEdges(octx, sl, since, now)
	if want := "extractor-dapr>loader-dapr=6 extractor>extractor-dapr=6 loader-dapr>loader=6"; err != nil || !ok || edgeSet(rolled) != want {
		t.Errorf("rolled calls: %s (ok %v err %v), want %s", edgeSet(rolled), ok, err, want)
	}
	known, ok, err := s.KnownEdges(octx, sl)
	var got []string
	for _, k := range known {
		got = append(got, k.Kind+":"+k.Source+">"+k.Target)
		if !k.LastSeen.Equal(hour) {
			t.Errorf("%+v last seen in the hour starting %v, want %v", k, k.LastSeen, hour)
		}
	}
	sort.Strings(got)
	if want := ":extractor-dapr>loader-dapr :extractor>extractor-dapr :loader-dapr>loader link:loader>archiver"; err != nil || !ok || strings.Join(got, " ") != want {
		t.Errorf("remembered: %s (ok %v err %v), want %s", strings.Join(got, " "), ok, err, want)
	}

	// After an upgrade the older hours are in an old shape until rebuilt,
	// newest first: only the rebuilt ones are remembered, and with none
	// rebuilt there is nothing to remember.
	SetRollupCoverage(map[string]RollupCoverage{key: {Definition: def, From: since, Until: current, CompleteFrom: hour.Add(time.Hour)}})
	if known, ok, err := s.KnownEdges(octx, sl); err != nil || !ok || len(known) != 0 {
		t.Errorf("remembered from hours not yet rebuilt: %+v (ok %v err %v)", known, ok, err)
	}
	SetRollupCoverage(map[string]RollupCoverage{key: {Definition: def, From: since, Until: current, CompleteFrom: current}})
	if _, ok, _ := s.KnownEdges(octx, sl); ok {
		t.Error("remembered with no hour rebuilt")
	}

	envsBefore, err := s.ServiceEnvironments(octx, from, to)
	if err != nil || len(envsBefore["archiver"]) != 1 || envsBefore["archiver"][0].Messages != 6 {
		t.Fatalf("archiver's environments: %+v (err %v), want one with 6 messages", envsBefore["archiver"], err)
	}

	// A seventh hand-off: the flow, the Services list and every other
	// reader of the same window keep the shared answer until its TTL; the
	// members in another order are the same question, another
	// organization is not.
	b2, err := conn.PrepareBatch(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, ParentSpanId, SpanName, ServiceName, StatusCode, DurationNs, OrganizationId, LinkTraceIds, LinkSpanIds)`)
	if err != nil {
		t.Fatal(err)
	}
	if err := b2.Append(hour.Add(30*time.Minute), "arc-msg-0b", "archive", "", "archive orders", "archiver", "Ok", uint64(time.Millisecond), org, []string{"msg-0"}, []string{"process"}); err != nil {
		t.Fatal(err)
	}
	if err := b2.Send(); err != nil {
		t.Fatal(err)
	}
	reversed := slices.Clone(members)
	slices.Reverse(reversed)
	if shared, err := s.ServiceLinkEdges(octx, reversed, from, to); err != nil || edgeSet(shared) != "loader>archiver=6" {
		t.Errorf("shared hand-offs: %s (err %v), want the shared loader>archiver=6", edgeSet(shared), err)
	}
	if fresh, err := s.serviceLinkEdges(octx, members, from, to); err != nil || edgeSet(fresh) != "loader>archiver=7" {
		t.Errorf("unshared hand-offs: %s (err %v), want loader>archiver=7", edgeSet(fresh), err)
	}
	other := imclickhouse.WithOrgFilter(ctx, "99999999-2222-3333-4444-555555555555")
	if theirs, err := s.ServiceLinkEdges(other, members, from, to); err != nil || len(theirs) != 0 {
		t.Errorf("another organization was answered with this one's hand-offs: %s (err %v)", edgeSet(theirs), err)
	}
	if envs, err := s.ServiceEnvironments(octx, from, to); err != nil || envs["archiver"][0].Messages != 6 {
		t.Errorf("shared environments: archiver %+v (err %v), want the shared 6 messages", envs["archiver"], err)
	}
	if envs, err := s.ServiceEnvironments(other, from, to); err != nil || len(envs) != 0 {
		t.Errorf("another organization was answered with this one's environments: %v (err %v)", envs, err)
	}
}
