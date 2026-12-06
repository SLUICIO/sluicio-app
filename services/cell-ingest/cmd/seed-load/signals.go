// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Logs and metrics of the load estate. Logs follow the spans: an entry
// span writes an INFO line now and then and a failed span always writes
// an ERROR line, with the trace and span ids, as an instrumented service
// does. Metrics are what a collector scrapes from each service at a fixed
// interval: a message counter, a queue depth gauge and a processing time
// histogram.

package main

import (
	"fmt"
	"time"

	"github.com/sluicio/sluicio-app/services/cell-ingest/internal/ingest"
)

// logShare is the chance an entry span that did not fail writes a line.
const logShare = 0.25

// logs appends the log lines of spans to out.
func (g *gen) logs(spans []ingest.SpanRow, out []ingest.LogRow) []ingest.LogRow {
	for i := range spans {
		s := &spans[i]
		entry := s.SpanKind == "Server" || s.SpanKind == "Consumer"
		failed := s.StatusCode == "Error"
		if !failed && !(entry && g.rng.Float64() < logShare) {
			continue
		}
		row := ingest.LogRow{
			Timestamp:          s.Timestamp.Add(time.Duration(s.DurationNs)),
			TraceID:            s.TraceID,
			SpanID:             s.SpanID,
			SeverityNumber:     9,
			SeverityText:       "INFO",
			ServiceName:        s.ServiceName,
			ServiceNamespace:   s.ServiceNamespace,
			OrganizationID:     g.org,
			ScopeName:          "com.example.integration",
			Body:               fmt.Sprintf("Processed message %s (%s) in %d ms", s.SpanAttributes["message.id"], s.SpanName, s.DurationNs/1e6),
			ResourceAttributes: s.ResourceAttributes,
			LogAttributes:      map[string]string{"logger.name": "IntegrationHandler", "thread.name": "worker-3"},
		}
		if failed {
			row.SeverityNumber, row.SeverityText = 17, "ERROR"
			row.Body = fmt.Sprintf("Failed to process message %s: %s", s.SpanAttributes["message.id"], s.StatusMessage)
			row.LogAttributes = map[string]string{"logger.name": "IntegrationHandler", "thread.name": "worker-3", "exception.type": s.EventsAttributes[0]["exception.type"]}
		}
		row.ObservedTimestamp = row.Timestamp
		out = append(out, row)
	}
	return out
}

// metrics appends one scrape of every service at t to out.
func (g *gen) metrics(services []string, env string, t, start time.Time, out []ingest.MetricRow) []ingest.MetricRow {
	for _, svc := range services {
		res := g.resource(svc, env)
		base := ingest.MetricRow{
			Timestamp: t, StartTimestamp: start,
			ServiceName: svc, ServiceNamespace: res["service.namespace"],
			OrganizationID: g.org, ResourceAttributes: res,
		}
		processed := base
		processed.MetricName, processed.MetricType, processed.IsMonotonic, processed.Unit = "messages.processed", "sum", 1, "{message}"
		processed.Value = float64(t.Sub(start)/time.Second) * (0.5 + g.rng.Float64())
		processed.MetricAttributes = map[string]string{"outcome": "success"}

		depth := base
		depth.MetricName, depth.MetricType, depth.Unit = "queue.depth", "gauge", "{message}"
		depth.Value = float64(g.rng.IntN(40))
		depth.MetricAttributes = map[string]string{"queue": svc + ".in"}

		took := base
		took.MetricName, took.MetricType, took.Unit = "process.duration", "histogram", "ms"
		took.Count = uint64(50 + g.rng.IntN(500))
		took.Value = float64(took.Count) * (20 + 40*g.rng.Float64())
		took.MetricAttributes = map[string]string{}

		out = append(out, processed, depth, took)
	}
	return out
}
