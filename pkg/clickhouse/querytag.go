// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package clickhouse

import (
	"context"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// WithQueryTag names, in ClickHouse's query log (system.query_log's
// log_comment), what sent every read made with the returned context.
// cell-api tags each request with its route pattern, so the cost of a
// page can be read per endpoint, as the nightly performance gate does
// (deploy/loadtest), rather than recognised by the shape of its SQL.
// Background loops stay untagged. An empty tag returns ctx unchanged.
func WithQueryTag(ctx context.Context, tag string) context.Context {
	if tag == "" {
		return ctx
	}
	return withSettings(ctx, clickhouse.Settings{"log_comment": tag})
}

// QueryTag is the tag WithQueryTag put on ctx, or "".
func QueryTag(ctx context.Context) string {
	s, _ := ctx.Value(settingsKey{}).(clickhouse.Settings)
	tag, _ := s["log_comment"].(string)
	return tag
}
