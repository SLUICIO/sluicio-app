// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Live traffic through cell-ingest over OTLP/HTTP, at a rate you set, to
// find where ingest stops keeping up. The history is written straight
// into ClickHouse (main.go); this is the path a customer's collectors use,
// so it pays for decoding, conversion and one ClickHouse insert per
// request, as they do.
//
// Each of -collectors sends one request per signal per second, gzip
// compressed, the way a collector's batch processor flushes. Spans follow
// the estate (with their logs); -log-rate adds log lines beyond those, and
// -series sets how many metric series report one point each per
// -metric-every, which is what metric cost scales with.
//
// Every request carries a heartbeat (service loadgen-heartbeat) stamped
// with the time it was sent, so the delay until it can be read is the
// ingest lag. Counters go to -stats every ten seconds for load-driver.

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/sluicio/sluicio-app/services/cell-ingest/internal/ingest"
)

// heartbeatService marks the rows that measure ingest lag.
const heartbeatService = "loadgen-heartbeat"

type otlpConfig struct {
	base        string
	spanRate    float64 // spans per second
	logRate     float64 // log lines per second beyond the spans' own
	series      int     // metric series
	metricEvery time.Duration
	collectors  int
	statsPath   string
}

// ingestStats are the generator's cumulative counters.
type ingestStats struct {
	At         time.Time `json:"at"`
	Spans      int64     `json:"spans"`
	Logs       int64     `json:"logs"`
	Points     int64     `json:"points"`
	Requests   int64     `json:"requests"`
	Rejected   int64     `json:"rejected"` // a non-2xx answer
	Retried    int64     `json:"retried"`  // sent again after a 429 or 503
	Failed     int64     `json:"failed"`   // no answer at all
	SpanRate   float64   `json:"target_span_rate"`
	LogRate    float64   `json:"target_log_rate"`
	Series     int       `json:"series"`
	PointRate  float64   `json:"target_point_rate"`
	Collectors int       `json:"collectors"`
	Queue      int       `json:"pending_requests"`
}

type sender struct {
	cfg    otlpConfig
	client *http.Client
	st     ingestStats
	mu     sync.Mutex
	// sem bounds requests in flight: a collector waits for its last
	// request before sending the next, so a slow cell shows as a growing
	// queue rather than unbounded concurrency.
	sem chan struct{}
}

func (s *sender) post(ctx context.Context, path string, msg proto.Message, items func(*ingestStats)) {
	body, err := proto.Marshal(msg)
	if err != nil {
		log.Printf("marshal: %v", err)
		return
	}
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, _ = w.Write(body)
	_ = w.Close()
	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return
	}
	go func() {
		defer func() { <-s.sem }()
		for attempt := 0; attempt < 3; attempt++ {
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.base+path, bytes.NewReader(gz.Bytes()))
			req.Header.Set("Content-Type", "application/x-protobuf")
			req.Header.Set("Content-Encoding", "gzip")
			resp, err := s.client.Do(req)
			s.mu.Lock()
			s.st.Requests++
			switch {
			case err != nil:
				s.st.Failed++
			case resp.StatusCode/100 == 2:
				items(&s.st)
			default:
				s.st.Rejected++
			}
			retry := err == nil && (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable)
			if retry {
				s.st.Retried++
			}
			s.mu.Unlock()
			if resp != nil {
				resp.Body.Close()
			}
			if !retry || ctx.Err() != nil {
				return
			}
			time.Sleep(time.Second << attempt)
		}
	}()
}

func (s *sender) writeStats() {
	if s.cfg.statsPath == "" {
		return
	}
	s.mu.Lock()
	st := s.st
	s.mu.Unlock()
	st.At = time.Now().UTC()
	st.Queue = len(s.sem)
	b, _ := json.Marshal(st)
	tmp := s.cfg.statsPath + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, s.cfg.statsPath)
	}
}

// otlpLive sends the estate's traffic through cell-ingest until ctx ends.
func otlpLive(ctx context.Context, est estate, cfg config, oc otlpConfig) {
	envs, _ := envSetup(cfg.envKey)
	g := newGen(est, cfg.seed<<20|0xeeeee, defaultOrg, cfg.envKey, envs)
	g.lean = cfg.lean
	s := &sender{cfg: oc, client: &http.Client{Timeout: 60 * time.Second}, sem: make(chan struct{}, 4*oc.collectors)}
	s.st.SpanRate, s.st.LogRate, s.st.Series, s.st.Collectors = oc.spanRate, oc.logRate, oc.series, oc.collectors
	if oc.metricEvery > 0 {
		s.st.PointRate = float64(oc.series) / oc.metricEvery.Seconds()
	}
	log.Printf("otlp: %.0f spans/s, %.0f extra logs/s, %d series every %s, %d collectors, to %s",
		oc.spanRate, oc.logRate, oc.series, oc.metricEvery, oc.collectors, oc.base)

	traceRate := oc.spanRate / est.avgSpansPerTrace()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var pending []ingest.SpanRow // delayed hops, sent when their time comes
	var tCarry, lCarry float64
	series := newSeries(est, oc.series, envs[0].Value)
	scrapeSlot := 0
	stats := time.NewTicker(10 * time.Second)
	defer stats.Stop()
	defer s.writeStats()
	last := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-stats.C:
			s.writeStats()
		case now := <-tick.C:
			el := now.Sub(last).Seconds()
			last = now
			// Traces of the last second, split over the collectors.
			want := traceRate*el + tCarry
			n := int(want)
			tCarry = want - float64(n)
			var rows []ingest.SpanRow
			for i := 0; i < n; i++ {
				f := est.Flows[est.pick(g.rng)]
				rows = g.trace(f, now.Add(-time.Duration(g.rng.Int64N(int64(time.Second)))), rows)
			}
			all := append(pending, rows...)
			pending = nil
			var ready []ingest.SpanRow
			for _, r := range all {
				if r.Timestamp.After(now) {
					pending = append(pending, r)
				} else {
					ready = append(ready, r)
				}
			}
			logs := g.logs(ready, nil)
			logs = append(logs, g.extraLogsBeside(ready, int(float64(len(ready))*cfg.logsPerSpan))...)
			wantL := oc.logRate*el + lCarry
			nl := int(wantL)
			lCarry = wantL - float64(nl)
			logs = append(logs, g.extraLogs(nl, now)...)

			for c := 0; c < oc.collectors; c++ {
				part := shard(ready, c, oc.collectors)
				part = append(part, heartbeatSpan(g, now))
				nSpans := int64(len(part) - 1)
				s.post(ctx, "/v1/traces", spansRequest(part), func(st *ingestStats) { st.Spans += nSpans })
				lp := shard(logs, c, oc.collectors)
				lp = append(lp, heartbeatLog(g, now))
				nLogs := int64(len(lp) - 1)
				s.post(ctx, "/v1/logs", logsRequest(lp), func(st *ingestStats) { st.Logs += nLogs })
			}

			// Metrics: every series reports once per metricEvery, spread
			// over the interval a slice per tick. Every tick sends its
			// slice: gating on a deadline one second ahead skipped the
			// ticks that came a little early, and delivered about two
			// thirds of the rate asked.
			if oc.series > 0 && oc.metricEvery > 0 {
				slots := int(oc.metricEvery / time.Second)
				if slots < 1 {
					slots = 1
				}
				from, to := scrapeSlot*len(series)/slots, (scrapeSlot+1)*len(series)/slots
				scrapeSlot = (scrapeSlot + 1) % slots
				pts := series[from:to]
				for c := 0; c < oc.collectors; c++ {
					mp := shard(pts, c, oc.collectors)
					req := metricsRequest(g, mp, now)
					nPts := int64(len(mp))
					s.post(ctx, "/v1/metrics", req, func(st *ingestStats) { st.Points += nPts })
				}
			}
		}
	}
}

func shard[T any](xs []T, c, n int) []T {
	var out []T
	for i := c; i < len(xs); i += n {
		out = append(out, xs[i])
	}
	return out
}

func heartbeatSpan(g *gen, now time.Time) ingest.SpanRow {
	r := g.span(g.hex(32), "", "heartbeat", "INTERNAL", heartbeatService, map[string]string{"service.name": heartbeatService}, now, time.Millisecond)
	r.SpanAttributes = map[string]string{}
	return r
}

func heartbeatLog(g *gen, now time.Time) ingest.LogRow {
	return ingest.LogRow{Timestamp: now, ObservedTimestamp: now, ServiceName: heartbeatService, SeverityNumber: 9, SeverityText: "INFO",
		Body: "heartbeat", ResourceAttributes: map[string]string{"service.name": heartbeatService}, LogAttributes: map[string]string{}}
}

// extraLogsBeside are n application log lines written around the spans
// of a batch, for an estate whose services log far more than they trace
// (Maxbo stores ~2.9 log lines per span).
func (g *gen) extraLogsBeside(spans []ingest.SpanRow, n int) []ingest.LogRow {
	if len(spans) == 0 || n <= 0 {
		return nil
	}
	out := make([]ingest.LogRow, 0, n)
	for i := 0; i < n; i++ {
		s := spans[g.rng.IntN(len(spans))]
		out = append(out, ingest.LogRow{
			Timestamp: s.Timestamp.Add(time.Duration(g.rng.Int64N(int64(time.Second)))), ServiceName: s.ServiceName,
			ServiceNamespace: s.ServiceNamespace, OrganizationID: g.org,
			SeverityNumber: 9, SeverityText: "INFO", ScopeName: "com.example.integration",
			Body:               fmt.Sprintf("Polled %s inbox: %d new documents, cursor %s", s.ServiceName, g.rng.IntN(20), g.hex(12)),
			ResourceAttributes: s.ResourceAttributes,
			LogAttributes:      map[string]string{"logger.name": "InboxPoller", "thread.name": "poller-1"},
		})
		out[len(out)-1].ObservedTimestamp = out[len(out)-1].Timestamp
	}
	return out
}

// extraLogs are application log lines with no span, for the log ramp.
func (g *gen) extraLogs(n int, now time.Time) []ingest.LogRow {
	services := g.est.services()
	out := make([]ingest.LogRow, 0, n)
	for i := 0; i < n; i++ {
		svc := services[g.rng.IntN(len(services))]
		res := g.resource(svc, g.env())
		out = append(out, ingest.LogRow{
			Timestamp: now.Add(-time.Duration(g.rng.Int64N(int64(time.Second)))), ServiceName: svc,
			SeverityNumber: 9, SeverityText: "INFO", ScopeName: "com.example.integration",
			Body:               fmt.Sprintf("Polled %s inbox: %d new documents, cursor %s", svc, g.rng.IntN(20), g.hex(12)),
			ResourceAttributes: res,
			LogAttributes:      map[string]string{"logger.name": "InboxPoller", "thread.name": "poller-1"},
		})
	}
	return out
}

// metricSeries is one metric series: a service, a metric and the
// attribute that makes it distinct.
type metricSeries struct {
	service  string
	resource map[string]string
	name     string
	instance string
}

var seriesMetrics = []string{"queue.depth", "connection.pool.active", "jvm.memory.used", "http.client.active_requests", "batch.size", "consumer.lag", "cache.entries", "thread.pool.busy"}

func newSeries(est estate, n int, env string) []metricSeries {
	g := newGen(est, 99, defaultOrg, "environment", []envChoice{{env, 1}})
	services := est.services()
	out := make([]metricSeries, 0, n)
	for i := 0; i < n; i++ {
		svc := services[i%len(services)]
		m := seriesMetrics[(i/len(services))%len(seriesMetrics)]
		out = append(out, metricSeries{service: svc, resource: g.resource(svc, env), name: m,
			instance: fmt.Sprintf("%s-%d", m, i/(len(services)*len(seriesMetrics)))})
	}
	return out
}

func kv(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func kvs(m map[string]string) []*commonpb.KeyValue {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]*commonpb.KeyValue, 0, len(m))
	for _, k := range keys {
		out = append(out, kv(k, m[k]))
	}
	return out
}

func unhex(s string) []byte {
	b, _ := hex.DecodeString(s)
	return b
}

var otlpKind = map[string]tracepb.Span_SpanKind{
	"Internal": tracepb.Span_SPAN_KIND_INTERNAL, "Server": tracepb.Span_SPAN_KIND_SERVER,
	"Client": tracepb.Span_SPAN_KIND_CLIENT, "Producer": tracepb.Span_SPAN_KIND_PRODUCER,
	"Consumer": tracepb.Span_SPAN_KIND_CONSUMER,
}

// spansRequest groups rows by resource into one OTLP request.
func spansRequest(rows []ingest.SpanRow) *coltracepb.ExportTraceServiceRequest {
	byRes := map[string]*tracepb.ResourceSpans{}
	var order []string
	for _, r := range rows {
		key := r.ServiceName + "\x00" + fmt.Sprint(len(r.ResourceAttributes)) + r.ResourceAttributes["environment"] + r.ResourceAttributes["deployment.environment.name"]
		rs := byRes[key]
		if rs == nil {
			rs = &tracepb.ResourceSpans{
				Resource:   &resourcepb.Resource{Attributes: kvs(r.ResourceAttributes)},
				ScopeSpans: []*tracepb.ScopeSpans{{Scope: &commonpb.InstrumentationScope{Name: "com.example.integration"}}},
			}
			byRes[key] = rs
			order = append(order, key)
		}
		sp := &tracepb.Span{
			TraceId: unhex(r.TraceID), SpanId: unhex(r.SpanID), ParentSpanId: unhex(r.ParentSpanID),
			Name: r.SpanName, Kind: otlpKind[r.SpanKind],
			StartTimeUnixNano: uint64(r.Timestamp.UnixNano()), EndTimeUnixNano: uint64(r.Timestamp.UnixNano()) + r.DurationNs,
			Attributes: kvs(r.SpanAttributes),
		}
		if r.StatusCode == "Error" {
			sp.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: r.StatusMessage}
		}
		for i, name := range r.EventsName {
			sp.Events = append(sp.Events, &tracepb.Span_Event{TimeUnixNano: uint64(r.EventsTimestamp[i].UnixNano()), Name: name, Attributes: kvs(r.EventsAttributes[i])})
		}
		rs.ScopeSpans[0].Spans = append(rs.ScopeSpans[0].Spans, sp)
	}
	req := &coltracepb.ExportTraceServiceRequest{}
	for _, k := range order {
		req.ResourceSpans = append(req.ResourceSpans, byRes[k])
	}
	return req
}

func logsRequest(rows []ingest.LogRow) *collogspb.ExportLogsServiceRequest {
	byRes := map[string]*logspb.ResourceLogs{}
	var order []string
	for _, r := range rows {
		key := r.ServiceName + "\x00" + r.ResourceAttributes["environment"] + r.ResourceAttributes["deployment.environment.name"]
		rl := byRes[key]
		if rl == nil {
			rl = &logspb.ResourceLogs{
				Resource:  &resourcepb.Resource{Attributes: kvs(r.ResourceAttributes)},
				ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: "com.example.integration"}}},
			}
			byRes[key] = rl
			order = append(order, key)
		}
		rl.ScopeLogs[0].LogRecords = append(rl.ScopeLogs[0].LogRecords, &logspb.LogRecord{
			TimeUnixNano: uint64(r.Timestamp.UnixNano()), ObservedTimeUnixNano: uint64(r.Timestamp.UnixNano()),
			SeverityNumber: logspb.SeverityNumber(r.SeverityNumber), SeverityText: r.SeverityText,
			Body:       &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: r.Body}},
			Attributes: kvs(r.LogAttributes), TraceId: unhex(r.TraceID), SpanId: unhex(r.SpanID),
		})
	}
	req := &collogspb.ExportLogsServiceRequest{}
	for _, k := range order {
		req.ResourceLogs = append(req.ResourceLogs, byRes[k])
	}
	return req
}

// metricsRequest is one gauge point for each series, plus a heartbeat.
func metricsRequest(g *gen, series []metricSeries, now time.Time) *colmetricspb.ExportMetricsServiceRequest {
	type key struct{ svc, name string }
	byRes := map[string]*metricspb.ResourceMetrics{}
	byMetric := map[key]*metricspb.Gauge{}
	var order []string
	add := func(svc string, res map[string]string, name, instance string, v float64) {
		rm := byRes[svc]
		if rm == nil {
			rm = &metricspb.ResourceMetrics{
				Resource:     &resourcepb.Resource{Attributes: kvs(res)},
				ScopeMetrics: []*metricspb.ScopeMetrics{{Scope: &commonpb.InstrumentationScope{Name: "com.example.integration"}}},
			}
			byRes[svc] = rm
			order = append(order, svc)
		}
		gauge := byMetric[key{svc, name}]
		if gauge == nil {
			gauge = &metricspb.Gauge{}
			byMetric[key{svc, name}] = gauge
			rm.ScopeMetrics[0].Metrics = append(rm.ScopeMetrics[0].Metrics, &metricspb.Metric{Name: name, Data: &metricspb.Metric_Gauge{Gauge: gauge}})
		}
		gauge.DataPoints = append(gauge.DataPoints, &metricspb.NumberDataPoint{
			TimeUnixNano: uint64(now.UnixNano()), Attributes: []*commonpb.KeyValue{kv("instance", instance)},
			Value: &metricspb.NumberDataPoint_AsDouble{AsDouble: v},
		})
	}
	for _, s := range series {
		add(s.service, s.resource, s.name, s.instance, float64(g.rng.IntN(1000)))
	}
	add(heartbeatService, map[string]string{"service.name": heartbeatService}, "heartbeat", "0", 1)
	req := &colmetricspb.ExportMetricsServiceRequest{}
	for _, k := range order {
		req.ResourceMetrics = append(req.ResourceMetrics, byRes[k])
	}
	return req
}
