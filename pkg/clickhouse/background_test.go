// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package clickhouse

import (
	"context"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
)

func carried(ctx context.Context) clickhouse.Settings {
	s, _ := ctx.Value(settingsKey{}).(clickhouse.Settings)
	return s
}

// The driver replaces a context's settings map rather than merging it, so
// a background loop that set its priority and then its organization
// filter lost the priority, or the other way round lost the tenant
// boundary. Either order must keep both.
func TestBackgroundAndTableFilterKeepEachOther(t *testing.T) {
	org := "00000000-0000-0000-0000-000000000001"
	for name, ctx := range map[string]context.Context{
		"background first": WithOrgFilter(WithBackground(context.Background()), org),
		"filter first":     WithBackground(WithOrgFilter(context.Background(), org)),
	} {
		s := carried(ctx)
		if s["priority"] != BackgroundPriority || s["max_threads"] != backgroundMaxThreads {
			t.Errorf("%s: background settings lost: %v", name, s)
		}
		if s["additional_table_filters"] == nil {
			t.Errorf("%s: tenant filter lost: %v", name, s)
		}
		if !IsBackground(ctx) {
			t.Errorf("%s: not marked background", name)
		}
	}
}

func TestRequestContextsAreNotBackground(t *testing.T) {
	ctx := WithOrgFilter(context.Background(), "00000000-0000-0000-0000-000000000001")
	if IsBackground(ctx) || carried(ctx)["priority"] != nil {
		t.Fatal("a request context carries background priority")
	}
}

func TestPriorityIsOnlySentWhenConfigured(t *testing.T) {
	if s := withPriority(0, clickhouse.Settings{}); s["priority"] != nil {
		t.Error("cell-ingest's connection would take part in priorities")
	}
	if s := withPriority(InteractivePriority, clickhouse.Settings{}); s["priority"] != InteractivePriority {
		t.Error("configured priority not sent")
	}
}
