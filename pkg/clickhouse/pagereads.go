// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package clickhouse

import "sync/atomic"

// pageRequests counts the requests cell-api is serving right now, so
// background work that can wait (the rollup backfill) starts its next step
// in a gap between page reads instead of beside them. ClickHouse's own
// query priority was tried for this and dropped; a count kept in cell-api
// costs nothing and needs nothing from the server.
var pageRequests atomic.Int64

// PageRequest marks a request as being served until the returned func is
// called.
func PageRequest() (done func()) {
	pageRequests.Add(1)
	return func() { pageRequests.Add(-1) }
}

// PagesBusy reports whether any request is being served.
func PagesBusy() bool { return pageRequests.Load() > 0 }
