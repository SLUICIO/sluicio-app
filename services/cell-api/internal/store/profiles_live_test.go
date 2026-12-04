//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The facet profiles against a real ClickHouse: they read the attribute
// maps' keys rather than the maps, and run with a query-level setting, so
// their SQL shape is only proven by running it.
//
//	PROFILE_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestProfilesLive -v

package store

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/facetmappings"
)

func TestProfilesLive(t *testing.T) {
	addr := os.Getenv("PROFILE_PROBE_CH")
	if addr == "" {
		t.Skip("set PROFILE_PROBE_CH")
	}
	ctx := context.Background()
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: "telemetry"}})
	if err != nil {
		t.Fatal(err)
	}
	s := New(conn)
	run := time.Now().UnixNano()
	svc := fmt.Sprintf("profile-svc-%d", run)
	now := time.Now().UTC()

	batch, err := conn.PrepareBatch(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, SpanName, ServiceName, SpanKind, ResourceAttributes, SpanAttributes, StatusCode, OrganizationId)`)
	if err != nil {
		t.Fatal(err)
	}
	spans := []struct {
		kind  string
		attrs map[string]string
	}{
		{"Server", map[string]string{"io.kind": "file", "io.role": "input", "flow": "a"}},
		{"Internal", map[string]string{"flow": "b", "only.in.b": "1"}},
	}
	for i, sp := range spans {
		if err := batch.Append(now.Add(-time.Duration(i+1)*time.Second), fmt.Sprintf("t%d-%d", i, run), "s", "op", svc, sp.kind,
			map[string]string{"host.name": "h"}, sp.attrs, "Ok", "profile-probe"); err != nil {
			t.Fatal(err)
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}
	from, to := now.Add(-time.Hour), now.Add(time.Minute)
	resolver := facetmappings.IdentityResolver()

	all, err := s.ServiceProfiles(ctx, resolver, []string{svc}, from, to)
	if err != nil {
		t.Fatal(err)
	}
	p := all[svc]
	if !slices.Contains(p.ResourceAttrKeys, "host.name") || !slices.Contains(p.SpanAttrKeys, "only.in.b") ||
		!slices.Contains(p.IOFacets, "file:input") || len(p.SpanKinds) != 2 {
		t.Errorf("service profile: %+v", p)
	}

	// The integration's own slice: flow a only.
	groups := [][]LogAttrFilter{{{Key: "flow", Op: AttrOpEq, Value: "a"}}}
	ip, err := s.IntegrationProfile(ctx, resolver, []string{svc}, groups, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(ip.SpanAttrKeys, "only.in.b") || !slices.Contains(ip.IOFacets, "file:input") ||
		!slices.Equal(ip.SpanKinds, []string{"Server"}) || !slices.Contains(ip.ResourceAttrKeys, "host.name") {
		t.Errorf("integration profile: %+v", ip)
	}
}
