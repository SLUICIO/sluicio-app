//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The reads that carry an explicit PREWHERE (traceScope.prewhere and the
// environment PREWHERE of SignalVolumesIn) under the table filter every
// request carries, against a real ClickHouse. A request reads with
// additional_table_filters for its organization (middleware.Auth) and,
// with ?env=, its environments (api.WithEnvironmentFilter); the other
// probes of these reads open connections with no filter at all, so a
// server that refused the combination, or applied the filter to one side
// of a subquery only, would show in production alone.
//
// Each read runs on a database holding two organizations and two
// environments, sharing trace ids, with the filter built the way a
// request builds it, and must answer exactly what the same read answers
// unfiltered on a database holding only the rows the filter allows. The
// other organization's and environment's rows are made so that any of
// them leaking into the outer read or a membership lookup changes the
// answer, and the unfiltered read of the whole database is checked to
// differ, so the comparison cannot pass by the poison being invisible.
// Needs a server it may create databases on.
//
//	TABLEFILTER_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestPrewhereUnderTableFilterLive -v

package store_test

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

const (
	tfOrgA, tfOrgB = "tf-org-a", "tf-org-b"
	tfProd, tfStg  = "production", "staging"
	tfAPI, tfWrk   = "api", "worker"
	tfOutsider     = "outsider"
)

type tfSpan struct {
	org, env                                                     string
	at                                                           time.Time
	trace, id, parent, svc, name, route, flow, exception, status string
}

type tfLog struct {
	org, env         string
	at               time.Time
	trace, span, svc string
}

type tfMetric struct {
	org, env string
	at       time.Time
	svc      string
	value    float64
}

type tfEstate struct {
	spans   []tfSpan
	logs    []tfLog
	metrics []tfMetric
}

// tfBuild is the allowed organization's production rows (the shapes of
// error_attribution_live_test.go and signal_volumes_live_test.go), and
// in every other (organization, environment) rows on the same trace ids
// that would change every read if they leaked: an anchor of the
// condition (which makes a trace a member), a failing span below it,
// failures later than any allowed one, logs on the allowed traces and a
// metric point.
func tfBuild(now time.Time) tfEstate {
	var e tfEstate
	base := []tfSpan{
		{trace: "under", id: "r", svc: tfAPI, name: "POST /sync", route: "full-sync", flow: "a", status: "Ok"},
		{trace: "under", id: "w", parent: "r", svc: tfWrk, name: "write", flow: "a", exception: "TimeoutException", status: "Error"},
		{trace: "beside", id: "root", svc: tfWrk, name: "poll", flow: "b", status: "Ok"},
		{trace: "beside", id: "r", parent: "root", svc: tfAPI, name: "POST /sync", route: "full-sync", flow: "b", status: "Ok"},
		{trace: "beside", id: "w", parent: "root", svc: tfWrk, name: "read", flow: "b", exception: "IOException", status: "Error"},
		{trace: "other", id: "r", svc: tfAPI, name: "POST /sync", route: "other", flow: "c", status: "Ok"},
		{trace: "other", id: "w", parent: "r", svc: tfWrk, name: "write", flow: "c", exception: "TimeoutException", status: "Error"},
		{trace: "self", id: "r", svc: tfAPI, name: "POST /sync", route: "full-sync", flow: "a", status: "Error"},
		{trace: "twice", id: "r", svc: tfAPI, name: "POST /sync", route: "full-sync", flow: "a", status: "Ok"},
		{trace: "twice", id: "w1", parent: "r", svc: tfWrk, name: "write", flow: "a", exception: "TimeoutException", status: "Error"},
		{trace: "twice", id: "w2", parent: "r", svc: tfWrk, name: "read", flow: "a", exception: "TimeoutException", status: "Error"},
		{trace: "foreign", id: "r", svc: tfAPI, name: "POST /sync", route: "full-sync", flow: "a", status: "Ok"},
		{trace: "foreign", id: "x", parent: "r", svc: tfOutsider, name: "call", flow: "a", status: "Error"},
		{trace: "clean", id: "r", svc: tfAPI, name: "POST /sync", route: "full-sync", flow: "a", status: "Ok"},
		{trace: "clean", id: "w", parent: "r", svc: tfWrk, name: "write", flow: "a", status: "Ok"},
	}
	for i, sp := range base {
		sp.org, sp.env, sp.at = tfOrgA, tfProd, now.Add(-time.Duration(100-i)*time.Second)
		e.spans = append(e.spans, sp)
	}
	e.logs = append(e.logs,
		tfLog{tfOrgA, tfProd, now.Add(-50 * time.Second), "under", "w", tfWrk},
		tfLog{tfOrgA, tfProd, now.Add(-49 * time.Second), "under", "w", tfWrk},
		tfLog{tfOrgA, tfProd, now.Add(-48 * time.Second), "other", "w", tfWrk},
		tfLog{tfOrgA, tfProd, now.Add(-47 * time.Second), "", "", tfWrk},
	)
	e.metrics = append(e.metrics, tfMetric{tfOrgA, tfProd, now.Add(-46 * time.Second), tfAPI, 1})

	traces := []string{"under", "beside", "other", "self", "twice", "foreign", "clean", "leak"}
	for k, c := range []struct{ org, env, tag string }{
		{tfOrgA, tfStg, "as"}, {tfOrgB, tfProd, "bp"}, {tfOrgB, tfStg, "bs"},
	} {
		at := func(i int) time.Time { return now.Add(-time.Duration(30-10*k-i) * time.Second) }
		for i, tr := range traces {
			// A failing anchor of the integration's condition: with it a
			// trace is a member, under the plain condition, the descendant
			// walk and the all-members gate alike, and a read that counts
			// matching failing spans counts it.
			e.spans = append(e.spans, tfSpan{c.org, c.env, at(0), tr, "y" + c.tag, "", tfAPI, "POST /sync", "full-sync", "z-" + c.tag, "", "Error"})
			// A failure below it, later than every allowed one.
			e.spans = append(e.spans, tfSpan{c.org, c.env, at(1), tr, "x" + c.tag, "y" + c.tag, tfWrk, "leak-" + c.tag, "", "z-" + c.tag, "Leak" + c.tag, "Error"})
			if i == 0 {
				e.logs = append(e.logs,
					tfLog{c.org, c.env, at(2), "under", "w", tfWrk},
					tfLog{c.org, c.env, at(2), "other", "w", tfWrk},
					tfLog{c.org, c.env, at(2), "leak", "x" + c.tag, tfWrk},
					tfLog{c.org, c.env, at(2), "", "", tfWrk},
				)
				e.metrics = append(e.metrics, tfMetric{c.org, c.env, at(2), tfAPI, float64(10 + k)})
			}
		}
	}
	return e
}

func (e tfEstate) only(keep func(org, env string) bool) tfEstate {
	var o tfEstate
	for _, s := range e.spans {
		if keep(s.org, s.env) {
			o.spans = append(o.spans, s)
		}
	}
	for _, l := range e.logs {
		if keep(l.org, l.env) {
			o.logs = append(o.logs, l)
		}
	}
	for _, m := range e.metrics {
		if keep(m.org, m.env) {
			o.metrics = append(o.metrics, m)
		}
	}
	return o
}

// tfDatabase is a migrated database of its own holding e.
func tfDatabase(t *testing.T, addr, name string, e tfEstate) driver.Conn {
	t.Helper()
	ctx := context.Background()
	admin, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}})
	if err != nil {
		t.Fatal(err)
	}
	db := "tfprobe_" + name + "_" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := admin.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Exec(context.Background(), "DROP DATABASE "+db) })
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: db},
		Settings: clickhouse.Settings{"optimize_group_by_constant_keys": 0}})
	if err != nil {
		t.Fatal(err)
	}
	if err := imclickhouse.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	env := func(e string) map[string]string { return map[string]string{"deployment.environment.name": e} }

	sb, err := conn.PrepareBatch(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, ParentSpanId, SpanName, ServiceName, ResourceAttributes, SpanAttributes, StatusCode, OrganizationId)`)
	if err != nil {
		t.Fatal(err)
	}
	for _, sp := range e.spans {
		attrs := map[string]string{"flow.id": sp.flow}
		if sp.route != "" {
			attrs["http.route"] = sp.route
		}
		if sp.exception != "" {
			attrs["exception.type"] = sp.exception
		}
		if err := sb.Append(sp.at, sp.trace, sp.id, sp.parent, sp.name, sp.svc, env(sp.env), attrs, sp.status, sp.org); err != nil {
			t.Fatal(err)
		}
	}
	if err := sb.Send(); err != nil {
		t.Fatal(err)
	}
	lb, err := conn.PrepareBatch(ctx, `INSERT INTO logs (Timestamp, TraceId, SpanId, ServiceName, Body, ResourceAttributes, LogAttributes, OrganizationId)`)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range e.logs {
		if err := lb.Append(l.at, l.trace, l.span, l.svc, "x", env(l.env), map[string]string{}, l.org); err != nil {
			t.Fatal(err)
		}
	}
	if err := lb.Send(); err != nil {
		t.Fatal(err)
	}
	mb, err := conn.PrepareBatch(ctx, `INSERT INTO metrics (Timestamp, MetricName, MetricType, ServiceName, Value, ResourceAttributes, MetricAttributes, OrganizationId)`)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range e.metrics {
		if err := mb.Append(m.at, "queue.depth", "gauge", m.svc, m.value, env(m.env), map[string]string{}, m.org); err != nil {
			t.Fatal(err)
		}
	}
	if err := mb.Send(); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestPrewhereUnderTableFilterLive(t *testing.T) {
	addr := os.Getenv("TABLEFILTER_PROBE_CH")
	if addr == "" {
		t.Skip("set TABLEFILTER_PROBE_CH")
	}
	now := time.Now().UTC()
	estate := tfBuild(now)
	full := tfDatabase(t, addr, "full", estate)
	from, to := now.Add(-time.Hour), now.Add(time.Minute)
	members := []string{tfAPI, tfWrk}

	one, two := 0, 1
	conditions := []struct {
		name   string
		groups [][]store.LogAttrFilter
	}{
		{"descendants", [][]store.LogAttrFilter{{
			{Key: "service.name", Op: store.AttrOpEq, Value: tfAPI, Descendants: true},
			{Key: "http.route", Op: store.AttrOpEq, Value: "full-sync", Descendants: true},
		}}},
		{"plain condition", [][]store.LogAttrFilter{{{Key: "http.route", Op: store.AttrOpEq, Value: "full-sync"}}}},
		{"all members", [][]store.LogAttrFilter{
			{{Key: "service.name", Op: store.AttrOpEq, Value: tfAPI, RequireAllGroups: true, Member: &one}},
			{{Key: "service.name", Op: store.AttrOpEq, Value: tfWrk, RequireAllGroups: true, Member: &two}},
		}},
		{"no conditions", nil},
	}

	// The reads, each a fresh Store so no shared answer is handed between
	// databases or filters.
	type read struct {
		name string
		run  func(ctx context.Context, s *store.Store) (any, error)
	}
	var reads []read
	for _, c := range conditions {
		reads = append(reads,
			read{"error attribution/" + c.name, func(ctx context.Context, s *store.Store) (any, error) {
				return s.ErrorAttributionIn(ctx, members, from, to, c.groups, "flow.id", 50)
			}},
			read{"open-error scan/" + c.name, func(ctx context.Context, s *store.Store) (any, error) {
				st, err := s.ErrorTraceStatsScoped(ctx, members, from, to, c.groups)
				sort.Slice(st, func(i, j int) bool { return st[i].ServiceName < st[j].ServiceName })
				return st, err
			}},
			read{"list error counts/" + c.name, func(ctx context.Context, s *store.Store) (any, error) {
				sl := []store.IntegrationSlice{{Key: "k", Services: members, Groups: c.groups}}
				return s.SliceTraceStats(ctx, sl, store.SliceQuery{From: from, To: to, ErrorsOnly: true})
			}},
			read{"list error counts by environment/" + c.name, func(ctx context.Context, s *store.Store) (any, error) {
				sl := []store.IntegrationSlice{{Key: "k", Services: members, Groups: c.groups}}
				return s.SliceTraceStatsByEnvironment(ctx, sl, store.SliceQuery{From: from, To: to, ErrorsOnly: true})
			}},
			read{"signal volumes/" + c.name, func(ctx context.Context, s *store.Store) (any, error) {
				return s.SignalVolumesIn(ctx, members, c.groups, from, to, []string{tfProd, tfStg})
			}},
		)
	}

	bg := context.Background()
	for _, f := range []struct {
		name string
		ctx  context.Context
		keep func(org, env string) bool
	}{{
		name: "organization",
		ctx:  imclickhouse.WithOrgFilter(bg, tfOrgA),
		keep: func(org, _ string) bool { return org == tfOrgA },
	}, {
		// The alert engine's loops read for the organization on one thread.
		name: "organization in the background",
		ctx:  imclickhouse.WithBackground(imclickhouse.WithOrgFilter(bg, tfOrgA)),
		keep: func(org, _ string) bool { return org == tfOrgA },
	}, {
		// What a request with ?env=production carries: the organization
		// from authentication, replaced by organization and environment
		// in WithEnvironmentParam.
		name: "organization and environment",
		ctx:  api.WithEnvironmentFilter(imclickhouse.WithOrgFilter(bg, tfOrgA), tfOrgA, []string{tfProd}),
		keep: func(org, env string) bool { return org == tfOrgA && env == tfProd },
	}} {
		t.Run(f.name, func(t *testing.T) {
			allowed := tfDatabase(t, addr, "only", estate.only(f.keep))
			for _, r := range reads {
				t.Run(r.name, func(t *testing.T) {
					want, err := r.run(bg, store.New(allowed))
					if err != nil {
						t.Fatalf("allowed rows alone: %v", err)
					}
					if tfEmpty(want) {
						t.Fatalf("allowed rows alone read nothing: the probe compares nothing")
					}
					got, err := r.run(f.ctx, store.New(full))
					if err != nil {
						t.Fatalf("filtered: %v", err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Errorf("filtered read of every row differs from the allowed rows alone\n got %s\nwant %s", tfShow(got), tfShow(want))
					}
					unfiltered, err := r.run(bg, store.New(full))
					if err != nil {
						t.Fatalf("unfiltered: %v", err)
					}
					if reflect.DeepEqual(unfiltered, want) {
						t.Errorf("the other rows change nothing unfiltered, so the probe proves nothing: %s", tfShow(unfiltered))
					}
				})
			}
		})
	}
}

func tfShow(v any) string { return fmt.Sprintf("%+v", v) }

func tfEmpty(v any) bool {
	if a, ok := v.(store.ErrorAttribution); ok {
		return a.Total == 0
	}
	return reflect.ValueOf(v).Len() == 0
}
