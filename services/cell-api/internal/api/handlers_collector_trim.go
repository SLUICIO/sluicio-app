// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// A trim from the Trim ingestion panels (Metrics, a log record, a trace)
// as a change to a collector's configuration, the way an Advisor
// suggestion becomes one (handlers_collector_advise.go): the conditions
// someone picked go into one filter processor, filter/sluicio-trim, in
// every pipeline of their signal that sends to Sluicio alone, and the
// change then goes the way every configuration change goes: checked,
// reviewed, and sent, or proposed where the collector's team requires
// approval. Unlike an Advisor change it is not always proposed: the
// person trimming is someone who may change the collector.

package api

import (
	"encoding/json"
	"net/http"

	"github.com/sluicio/sluicio-app/pkg/httpserver"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/collectors"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/collectorversion"
)

// trimBody is a trim: OTTL conditions, each with the context it is
// written in ("metric", "datapoint", "log_record" or "span").
type trimBody struct {
	Conditions []struct {
		Context   string `json:"context"`
		Condition string `json:"condition"`
	} `json:"conditions"`
}

// readTrim decodes a trim, refusing an unknown context.
func readTrim(w http.ResponseWriter, r *http.Request) ([]collectors.FilterCondition, bool) {
	var body trimBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		httpserver.WriteError(w, http.StatusBadRequest, "invalid JSON body")
		return nil, false
	}
	if len(body.Conditions) == 0 {
		httpserver.WriteError(w, http.StatusBadRequest, "nothing to drop")
		return nil, false
	}
	out := make([]collectors.FilterCondition, 0, len(body.Conditions))
	for _, c := range body.Conditions {
		sig, ok := collectors.FilterSignalFor(c.Context)
		if !ok {
			httpserver.WriteError(w, http.StatusBadRequest, "unknown context "+c.Context+": use metric, datapoint, log_record or span")
			return nil, false
		}
		out = append(out, collectors.FilterCondition{Signal: sig, Condition: c.Condition})
	}
	return out, true
}

// trimCollector is the trim applied to one collector's configuration.
func (h *Handlers) trimCollector(r *http.Request, c collectors.Collector, conds []collectors.FilterCondition) advisorChange {
	out := advisorChange{FilterChange: collectors.FilterChange{Changed: []string{}, Skipped: []collectors.PipelineSkip{}}}
	masked, target, unavailable := h.changeBase(r, c)
	if unavailable != "" {
		out.Unavailable = unavailable
		return out
	}
	proc, err := collectorversion.Name(collectorversion.FilterProcessor, target)
	if err != nil {
		out.Unavailable = err.Error()
		return out
	}
	change, err := collectors.AddFilters(masked, proc, collectors.TrimProcessorName, conds, h.sluicioExporter(r))
	if err != nil {
		out.Unavailable = err.Error()
		return out
	}
	out.FilterChange, out.Before = change, masked
	if !change.AlreadyDropped && change.Config == "" {
		out.Unavailable = "none of its pipelines for this telemetry sends only to Sluicio"
	}
	return out
}

// listTrimCollectors: POST /api/v1/collectors/trim
//
// Every collector the caller may change, with whether and where the trim
// would change it. No configurations in the answer; preview one for that.
func (h *Handlers) listTrimCollectors(w http.ResponseWriter, r *http.Request) {
	conds, ok := readTrim(w, r)
	if !ok {
		return
	}
	list, err := h.Collectors.List(r.Context(), h.collectorScope(r))
	if err != nil {
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	type row struct {
		Collector      collectors.Collector      `json:"collector"`
		Changed        []string                  `json:"changed"`
		Skipped        []collectors.PipelineSkip `json:"skipped"`
		AlreadyDropped bool                      `json:"already_dropped"`
		Unavailable    string                    `json:"unavailable,omitempty"`
		Stamped        bool                      `json:"stamped"`
	}
	out := []row{}
	for _, c := range list {
		if c.Kind != collectors.KindSupervisor || !h.canPushCollector(r, c.GroupID) {
			continue
		}
		a := h.trimCollector(r, c, conds)
		out = append(out, row{Collector: c, Changed: a.Changed, Skipped: a.Skipped, AlreadyDropped: a.AlreadyDropped,
			Unavailable: a.Unavailable, Stamped: h.collectorStamped(r, c)})
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"collectors": out})
}

// previewTrimCollectorChange: POST /api/v1/collectors/{id}/trim
//
// The trim applied to this collector's configuration as written, masked:
// before and after, for review and sending.
func (h *Handlers) previewTrimCollectorChange(w http.ResponseWriter, r *http.Request) {
	c, ok := h.pushableCollector(w, r)
	if !ok {
		return
	}
	conds, ok := readTrim(w, r)
	if !ok {
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, h.trimCollector(r, c, conds))
}
