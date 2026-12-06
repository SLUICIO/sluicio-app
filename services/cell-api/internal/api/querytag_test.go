// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
)

// A read is tagged with the route it served, never the path with its id
// or query string, and a path no route serves is not tagged at all.
func TestTagClickHouseQueriesUsesTheRoutePattern(t *testing.T) {
	mux := http.NewServeMux()
	var got string
	mux.HandleFunc("GET /api/v1/integrations/{id}", func(w http.ResponseWriter, r *http.Request) {
		got = imclickhouse.QueryTag(r.Context())
	})
	h := TagClickHouseQueries(mux)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/integrations/abc?range=1h&env=prd", nil))
	if got != "GET /api/v1/integrations/{id}" {
		t.Errorf("tag %q", got)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nowhere", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("unrouted path answered %d", rec.Code)
	}
}

// A request counts as a page read while it is served, so the rollup
// backfill waits for it; a server-sent event stream, open for as long as a
// client listens, does not.
func TestRequestsCountAsPageReadsButStreamsDoNot(t *testing.T) {
	mux := http.NewServeMux()
	var busy bool
	mux.HandleFunc("GET /api/v1/mcp", func(w http.ResponseWriter, r *http.Request) { busy = imclickhouse.PagesBusy() })
	h := TagClickHouseQueries(mux)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/mcp", nil))
	if !busy {
		t.Error("a request in flight is not counted")
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/mcp", nil)
	req.Header.Set("Accept", "text/event-stream")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if busy {
		t.Error("an event stream is counted as a page read")
	}
	if imclickhouse.PagesBusy() {
		t.Error("a finished request is still counted")
	}
}
