// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package clickhouse

import (
	"context"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// Query priorities. ClickHouse pauses a running query while any query
// of a more important priority (a smaller number) is running; 0 means
// the query takes no part. cell-api sends InteractivePriority on every
// query by default (Config.Priority) and its background loops lower
// theirs with WithBackground.
//
// The load test showed why: at 40-48M spans a 2-CPU ClickHouse averaged
// under one busy core, yet page reads that overlapped a background job
// (facet pass, catalog discovery, alert engine) were about nine times
// slower than those that did not. The jobs took every thread for a few
// seconds at a time. They can wait a little; a person cannot.
const (
	InteractivePriority = 1
	BackgroundPriority  = 10
)

// backgroundMaxThreads keeps a background read to one core, so a burst
// never occupies the whole server even when no page read is running to
// pause it.
const backgroundMaxThreads = 1

type settingsKey struct{}
type backgroundKey struct{}

// withSettings adds settings to the ones ctx already carries. The driver
// keeps a single settings map per context and WithSettings replaces it,
// so two helpers that each set their own (the table filter, background
// priority) would otherwise undo each other depending on the order.
func withSettings(ctx context.Context, add clickhouse.Settings) context.Context {
	merged := clickhouse.Settings{}
	if prev, ok := ctx.Value(settingsKey{}).(clickhouse.Settings); ok {
		for k, v := range prev {
			merged[k] = v
		}
	}
	for k, v := range add {
		merged[k] = v
	}
	ctx = context.WithValue(ctx, settingsKey{}, merged)
	return clickhouse.Context(ctx, clickhouse.WithSettings(merged))
}

// WithBackground marks every ClickHouse read made with the returned
// context as background work: lower priority than any page read, and one
// thread. Wrap a background loop's context once, where the loop starts;
// request handlers never use it.
func WithBackground(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, backgroundKey{}, true)
	return withSettings(ctx, clickhouse.Settings{
		"priority":    BackgroundPriority,
		"max_threads": backgroundMaxThreads,
	})
}

// IsBackground reports whether ctx was marked by WithBackground.
func IsBackground(ctx context.Context) bool {
	v, _ := ctx.Value(backgroundKey{}).(bool)
	return v
}
