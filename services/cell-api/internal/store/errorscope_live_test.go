//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The scoped open-error scan gathers only traces with an error in the
// members (see subtreeClauseWithin). That narrowing must not change which
// errors it counts: an error under an anchor still counts, an error beside
// one or in a trace without one still does not, and the all-members gate
// still holds.
//
//	ERRSCOPE_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestErrorScopeLive -v

package store

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

func TestErrorScopeLive(t *testing.T) {
	addr := os.Getenv("ERRSCOPE_PROBE_CH")
	if addr == "" {
		t.Skip("set ERRSCOPE_PROBE_CH")
	}
	ctx := context.Background()
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: "telemetry"}})
	if err != nil {
		t.Fatal(err)
	}
	s := New(conn)
	run := time.Now().UnixNano()
	api, worker := fmt.Sprintf("errscope-api-%d", run), fmt.Sprintf("errscope-worker-%d", run)
	tr := func(name string) string { return fmt.Sprintf("errscope-%s-%d", name, run) }
	now := time.Now().UTC()

	type span struct{ trace, id, parent, svc, route, status string }
	spans := []span{
		// An error below the anchor: counted, for the worker.
		{tr("under"), "r", "", api, "full-sync", "Ok"},
		{tr("under"), "w", "r", worker, "", "Error"},
		// An error beside the anchor, under a root that is not one.
		{tr("beside"), "root", "", worker, "", "Ok"},
		{tr("beside"), "r", "root", api, "full-sync", "Ok"},
		{tr("beside"), "w", "root", worker, "", "Error"},
		// No anchor at all: another route.
		{tr("other"), "r", "", api, "other", "Ok"},
		{tr("other"), "w", "r", worker, "", "Error"},
		// An anchor and no error: gathered before, never counted.
		{tr("clean"), "r", "", api, "full-sync", "Ok"},
		{tr("clean"), "w", "r", worker, "", "Ok"},
		// An error on the anchor itself: counted, for the api.
		{tr("self"), "r", "", api, "full-sync", "Error"},
	}
	batch, err := conn.PrepareBatch(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, ParentSpanId, SpanName, ServiceName, SpanAttributes, StatusCode, OrganizationId)`)
	if err != nil {
		t.Fatal(err)
	}
	for i, sp := range spans {
		attrs := map[string]string{}
		if sp.route != "" {
			attrs["http.route"] = sp.route
		}
		if err := batch.Append(now.Add(-time.Duration(len(spans)-i)*time.Millisecond), sp.trace, sp.id, sp.parent, "op", sp.svc, attrs, sp.status, "errscope-probe"); err != nil {
			t.Fatal(err)
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}
	from, to := now.Add(-time.Hour), now.Add(time.Minute)
	members := []string{api, worker}

	count := func(groups [][]LogAttrFilter) map[string]uint64 {
		t.Helper()
		stats, err := s.ErrorTraceStatsScoped(ctx, members, from, to, groups)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]uint64{}
		for _, st := range stats {
			out[st.ServiceName] = st.ErrorTraces
		}
		return out
	}

	// The api's full-sync route and everything below it.
	descendants := [][]LogAttrFilter{{
		{Key: serviceNameAttrKey, Op: AttrOpEq, Value: api, Descendants: true},
		{Key: "http.route", Op: AttrOpEq, Value: "full-sync", Descendants: true},
	}}
	got := count(descendants)
	if got[worker] != 1 || got[api] != 1 || len(got) != 2 {
		t.Errorf("descendants: %v, want one error trace each for %s and %s", got, worker, api)
	}

	// Both members in one trace (the all-members gate), no descendants.
	one, two := 0, 1
	gated := [][]LogAttrFilter{
		{{Key: serviceNameAttrKey, Op: AttrOpEq, Value: api, RequireAllGroups: true, Member: &one}},
		{{Key: serviceNameAttrKey, Op: AttrOpEq, Value: worker, RequireAllGroups: true, Member: &two}},
	}
	got = count(gated)
	// under, beside and other each hold both members and a worker error;
	// self holds the api alone, so its error falls outside the gate.
	if got[worker] != 3 || got[api] != 0 {
		t.Errorf("all members: %v, want 3 for %s and none for %s", got, worker, api)
	}
}
