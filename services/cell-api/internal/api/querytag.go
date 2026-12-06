// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package api

import (
	"net/http"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
)

// TagClickHouseQueries names every ClickHouse read of a request after its
// route pattern ("GET /api/v1/integrations/{id}") in ClickHouse's query
// log, so what a page costs can be read per endpoint. The nightly
// performance gate (deploy/loadtest) budgets bytes read per request this
// way; an operator can group system.query_log by log_comment the same.
// The pattern, not the path, so an id or a query string never lands in
// the log.
func TagClickHouseQueries(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern != "" {
			r = r.WithContext(imclickhouse.WithQueryTag(r.Context(), pattern))
		}
		mux.ServeHTTP(w, r)
	})
}
