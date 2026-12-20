//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The error breakdown in one read (ErrorAttributionIn) against a real
// ClickHouse: membership is per trace, buckets come from the failing span,
// a trace counts once in the total and once in every bucket it failed in,
// and gathering only the failing traces (the scope, read as a PREWHERE)
// changes none of it, with descendant conditions, plain ones, the
// all-members gate and none at all. Needs a server it may create a
// database on.
//
//	ERRATTR_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestErrorAttributionLive -v

package store

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
)

func TestErrorAttributionLive(t *testing.T) {
	addr := os.Getenv("ERRATTR_PROBE_CH")
	if addr == "" {
		t.Skip("set ERRATTR_PROBE_CH")
	}
	ctx := context.Background()
	admin, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}})
	if err != nil {
		t.Fatal(err)
	}
	db := "errattr_probe_" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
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
	s := New(conn)
	const api, worker, outsider = "api", "worker", "outsider"
	now := time.Now().UTC()

	type span struct {
		trace, id, parent, svc, name, route, flow, exception, status string
	}
	spans := []span{
		// Fails below the anchor.
		{"under", "r", "", api, "POST /sync", "full-sync", "a", "", "Ok"},
		{"under", "w", "r", worker, "write", "", "a", "TimeoutException", "Error"},
		// Fails beside the anchor: the trace holds a member span that
		// matches, so it is the integration's, though the failing span
		// is not below the anchor.
		{"beside", "root", "", worker, "poll", "", "b", "", "Ok"},
		{"beside", "r", "root", api, "POST /sync", "full-sync", "b", "", "Ok"},
		{"beside", "w", "root", worker, "read", "", "b", "IOException", "Error"},
		// Another route: not the integration's.
		{"other", "r", "", api, "POST /sync", "other", "c", "", "Ok"},
		{"other", "w", "r", worker, "write", "", "c", "TimeoutException", "Error"},
		// Fails on the anchor itself, with a status only.
		{"self", "r", "", api, "POST /sync", "full-sync", "a", "", "Error"},
		// Fails at two places: once in the total, once in each bucket.
		{"twice", "r", "", api, "POST /sync", "full-sync", "a", "", "Ok"},
		{"twice", "w1", "r", worker, "write", "", "a", "TimeoutException", "Error"},
		{"twice", "w2", "r", worker, "read", "", "a", "TimeoutException", "Error"},
		// Fails on a service that is no member.
		{"foreign", "r", "", api, "POST /sync", "full-sync", "a", "", "Ok"},
		{"foreign", "x", "r", outsider, "call", "", "a", "", "Error"},
		// An anchor and no failure.
		{"clean", "r", "", api, "POST /sync", "full-sync", "a", "", "Ok"},
		{"clean", "w", "r", worker, "write", "", "a", "", "Ok"},
	}
	batch, err := conn.PrepareBatch(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, ParentSpanId, SpanName, ServiceName, SpanAttributes, StatusCode, OrganizationId)`)
	if err != nil {
		t.Fatal(err)
	}
	for i, sp := range spans {
		attrs := map[string]string{"flow.id": sp.flow}
		if sp.route != "" {
			attrs["http.route"] = sp.route
		}
		if sp.exception != "" {
			attrs["exception.type"] = sp.exception
		}
		if err := batch.Append(now.Add(-time.Duration(len(spans)-i)*time.Second), "errattr-"+sp.trace, sp.id, sp.parent,
			sp.name, sp.svc, attrs, sp.status, "errattr-probe"); err != nil {
			t.Fatal(err)
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}
	from, to := now.Add(-time.Hour), now.Add(time.Minute)
	members := []string{api, worker}

	one, two := 0, 1
	for _, c := range []struct {
		name   string
		groups [][]LogAttrFilter
		want   ErrorAttribution
	}{{
		name: "descendants",
		groups: [][]LogAttrFilter{{
			{Key: serviceNameAttrKey, Op: AttrOpEq, Value: api, Descendants: true},
			{Key: "http.route", Op: AttrOpEq, Value: "full-sync", Descendants: true},
		}},
		want: ErrorAttribution{
			Total:      4,
			Spans:      []ErrorBucket{{"read", 2}, {"write", 2}, {"POST /sync", 1}},
			Attribute:  []ErrorBucket{{"a", 3}, {"b", 1}},
			Exceptions: []ErrorBucket{{"TimeoutException", 2}, {"IOException", 1}},
		},
	}, {
		name:   "plain condition",
		groups: [][]LogAttrFilter{{{Key: "http.route", Op: AttrOpEq, Value: "full-sync"}}},
		want: ErrorAttribution{
			Total:      4,
			Spans:      []ErrorBucket{{"read", 2}, {"write", 2}, {"POST /sync", 1}},
			Attribute:  []ErrorBucket{{"a", 3}, {"b", 1}},
			Exceptions: []ErrorBucket{{"TimeoutException", 2}, {"IOException", 1}},
		},
	}, {
		// Both members in one trace: self holds the api alone.
		name: "all members",
		groups: [][]LogAttrFilter{
			{{Key: serviceNameAttrKey, Op: AttrOpEq, Value: api, RequireAllGroups: true, Member: &one}},
			{{Key: serviceNameAttrKey, Op: AttrOpEq, Value: worker, RequireAllGroups: true, Member: &two}},
		},
		want: ErrorAttribution{
			Total:      4,
			Spans:      []ErrorBucket{{"write", 3}, {"read", 2}},
			Attribute:  []ErrorBucket{{"a", 2}, {"b", 1}, {"c", 1}},
			Exceptions: []ErrorBucket{{"TimeoutException", 3}, {"IOException", 1}},
		},
	}, {
		name: "no conditions",
		want: ErrorAttribution{
			Total:      5,
			Spans:      []ErrorBucket{{"write", 3}, {"read", 2}, {"POST /sync", 1}},
			Attribute:  []ErrorBucket{{"a", 3}, {"b", 1}, {"c", 1}},
			Exceptions: []ErrorBucket{{"TimeoutException", 3}, {"IOException", 1}},
		},
	}} {
		t.Run(c.name, func(t *testing.T) {
			got, err := s.ErrorAttributionIn(ctx, members, from, to, c.groups, "flow.id", 50)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %+v\nwant %+v", got, c.want)
			}
		})
	}

	t.Run("no attribute asked, a limit per dimension", func(t *testing.T) {
		got, err := s.ErrorAttributionIn(ctx, members, from, to, nil, "", 1)
		if err != nil {
			t.Fatal(err)
		}
		want := ErrorAttribution{Total: 5, Spans: []ErrorBucket{{"write", 3}}, Exceptions: []ErrorBucket{{"TimeoutException", 3}}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v, want %+v", got, want)
		}
	})

	t.Run("no failure in the window reads nothing", func(t *testing.T) {
		got, err := s.ErrorAttributionIn(ctx, members, now.Add(-2*time.Hour), now.Add(-90*time.Minute), nil, "flow.id", 50)
		if err != nil {
			t.Fatal(err)
		}
		if got.Total != 0 || len(got.Spans) != 0 || len(got.Attribute) != 0 || len(got.Exceptions) != 0 {
			t.Errorf("got %+v", got)
		}
	})
}
