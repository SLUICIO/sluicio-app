// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package api

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/pkg/httpserver"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/integrations"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// integrationTraffic: GET /api/v1/integrations/{id}/traffic
//
// The integration's messages over time: how many went through in each
// bucket of the window and how many of them failed. Read from the same
// slice, start-span gate and rollups as the integration's message count,
// which the response repeats, so the graph and the number cannot disagree.
func (h *Handlers) integrationTraffic(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid integration id")
		return
	}
	tr := ParseRange(r, time.Hour)
	orgID := middleware.OrgID(r)
	full, err := h.Integrations.Get(r.Context(), orgID, id)
	if err != nil {
		if errors.Is(err, integrations.ErrNotFound) {
			httpserver.WriteError(w, http.StatusNotFound, "integration not found")
			return
		}
		h.Logger.Error("get integration for traffic failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	memberNames, err := h.Catalog.IntegrationServices(r.Context(), id)
	if err != nil {
		h.Logger.Error("read integration_services for traffic failed", "err", err, "integration", id)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	memberNames, anyVisible := h.visibleIntegrationMembers(r, id, memberNames)
	if !anyVisible {
		httpserver.WriteError(w, http.StatusNotFound, "integration not found")
		return
	}
	// Failing to read the rules must not pass for "no gate": the graph
	// would then count every trace as a message.
	rules, err := h.TraceCompletion.ListForIntegration(r.Context(), orgID, id)
	if err != nil {
		h.Logger.Error("list completion rules for traffic failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	startSpans := StartSpansOf(rules)
	slice := integrationSlice(id, memberNames, full.Matchers, full.Integration.RuleMatch)
	slice.Groups = withRequestEnvironment(r.Context(), slice.Groups)

	var (
		wg               sync.WaitGroup
		messages, failed uint64
		totalErr         error
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		if len(startSpans) > 0 {
			messages, failed, totalErr = h.Store.DistinctTraceCountsGatedShared(r.Context(), memberNames, startSpans, tr.From, tr.To, slice.Groups)
			return
		}
		// The same shared read as the integration's page and the list.
		stats := h.sliceStatsShared(r.Context(), []store.IntegrationSlice{slice}, tr.From, tr.To, h.errorAcks(r.Context(), orgID), false)
		if stats == nil {
			totalErr = errors.New("message count unavailable")
			return
		}
		st := stats[slice.Key]
		messages, failed = st.Traces, st.ErrorTraces
	}()
	traffic, err := h.Store.IntegrationTraffic(r.Context(), slice, startSpans, tr.From, tr.To)
	wg.Wait()
	if err = errors.Join(err, totalErr); err != nil {
		h.Logger.Error("integration traffic failed", "err", err, "integration", id)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}

	buckets := make([]IntegrationTrafficBucket, len(traffic.Series))
	for i := range buckets {
		buckets[i] = IntegrationTrafficBucket{
			Start:    traffic.Grid.Start.Add(time.Duration(i) * traffic.Grid.Step),
			Messages: traffic.Series[i],
			Failed:   traffic.Failed[i],
		}
	}
	httpserver.WriteJSON(w, http.StatusOK, IntegrationTrafficResponse{
		Window:      tr.Window(),
		StepSeconds: int(traffic.Grid.Step / time.Second),
		Messages:    messages,
		Failed:      failed,
		Buckets:     buckets,
	})
}
