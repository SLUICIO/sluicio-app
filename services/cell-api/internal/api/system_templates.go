// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Built-in monitoring templates. A template is a per-kind bundle of metric
// health checks; "apply" creates them on a service via the normal alert-rule
// engine, so they drive the service's health, show in the health-checks list,
// and can be tuned like any check. The optional channel_ids route notification
// channels onto the created checks so they actually alert.
//
// One catalog covers two cases: system kinds (brokers — RabbitMQ, Artemis —
// also flagged as "systems") and service-type kinds (OTel Collector, .NET
// service). DetectPrefixes let us auto-suggest a kind from a service's emitted
// metrics. Health-check evaluation aggregates the raw metric value (no
// counter-rate), so templates use gauge/UpDownCounter metrics (peak via max),
// never cumulative counters.
//
// Grounding: RabbitMQ (OTel rabbitmqreceiver + Prometheus plugin) and the .NET
// service template are grounded in metrics this stack emits. Artemis and OTel
// Collector are best-effort against standard exporter names — tune after apply.

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sluicio/sluicio-app/pkg/httpserver"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/alerting"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/api/middleware"
)

// systemCheck is one health check in a template. Signal "" / "metric" builds a
// metric rule (Metric/Agg/Op/Threshold/Attrs); Signal "log" builds a log rule
// (MinSeverity/BodyContains/LogThreshold) for failure modes metrics can't see
// — e.g. a collector logging "Exporting failed" without moving a watched
// counter.
type systemCheck struct {
	Name        string
	Description string
	Signal      string // "" | "metric" | "log"
	// metric-signal fields
	Metric    string
	Agg       alerting.Aggregation
	Op        alerting.Operator
	Threshold float64
	Attrs     []alerting.AttrFilter
	// SplitBy evaluates per distinct value of this metric attribute and
	// the firing enumerates each breaching value ("DLQ depth > 0 split
	// by queue" names WHICH queue backed up).
	SplitBy string
	// Scope declares what the check is ABOUT: alerting.CheckScopeProcess
	// (the service as a process, so true of every flow on it) or
	// alerting.CheckScopeFlow (rows belonging to one flow). Empty leaves
	// it inferred.
	//
	// It decides whether an integration holding a SLICE of the service
	// reads the check as its own, which is why the shared-runtime types
	// declare theirs: the inference cannot tell a filter that selects a
	// flow from one that selects a series of the same process.
	Scope string
	// FireOnNoData makes the ABSENCE of the metric a firing condition,
	// which is the only way to write a heartbeat: a process that dies
	// stops emitting, so a threshold on what it emits has nothing left to
	// breach. Guarded in the engine by "has this rule ever seen a
	// reading", so it cannot fire on a metric that never existed.
	FireOnNoData bool
	// log-signal fields
	MinSeverity  int32  // OTLP severity floor (error≈17); 0 = any
	BodyContains string // case-insensitive substring; "" = no text filter
	LogThreshold int    // matches over the window that fire; default 1
	// trace-signal fields. Signal "trace_error" fires on >= TraceThreshold
	// failed traces (Attrs narrow which error spans count); "trace_latency"
	// fires when p95 span latency >= ThresholdMs; "trace_volume" fires when
	// the distinct trace count drops BELOW TraceThreshold (dead-man).
	TraceThreshold int // trace_error / trace_volume; default 1
	ThresholdMs    int // trace_latency
	WindowSeconds  int // trailing window for trace checks; default 300
	// shared
	Severity alerting.Severity
	Unit     string
	Display  bool // surface latest reading as a value tile (metric checks only)
}

// monitoringTemplate is a per-kind starter bundle. System=true marks the broker
// kinds that also appear in the Systems view. DetectPrefixes are metric-name
// prefixes that auto-identify the kind from emitted telemetry.
type monitoringTemplate struct {
	Kind           string
	Label          string
	System         bool
	DetectPrefixes []string
	// DetectSpanAttrs identifies a kind from the SPAN ATTRIBUTE keys a
	// service emits, for runtimes that have no metrics of their own to
	// be recognised by.
	//
	// Node-RED is the case that forced it: its OpenTelemetry integration
	// is a tracing integration, and the only metrics it exports are HTTP
	// request metrics from http in nodes, under generic semantic-
	// convention names that every HTTP service emits. There is no
	// Node-RED metric name to match, and there never will be - but every
	// span it emits carries node_red.* attributes.
	//
	// Matched the same way as DetectPrefixes: prefix, one hit is enough.
	// A template may declare either or both; both are ORed.
	DetectSpanAttrs []string
	Checks          []systemCheck
	// Runbook is the type-level "what to do about this kind of thing".
	// Empty on the built-ins for now — they're code-defined, and writing
	// generic advice that reads as authoritative would be worse than
	// none. Custom and overridden types carry the org's own.
	Runbook string
}

var monitoringTemplates = []monitoringTemplate{
	{
		Kind: "rabbitmq", Label: "RabbitMQ", System: true,
		DetectPrefixes: []string{"rabbitmq"},
		Checks: []systemCheck{
			{Name: "RabbitMQ memory alarm", Description: "Broker hit the memory watermark — publishers are blocked.", Metric: "rabbitmq_alarms_memory_used_watermark", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Severity: alerting.SeverityCritical},
			{Name: "RabbitMQ disk alarm", Description: "Free disk dropped below the watermark.", Metric: "rabbitmq_alarms_free_disk_space_watermark", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Severity: alerting.SeverityCritical},
			{Name: "RabbitMQ file-descriptor alarm", Description: "File-descriptor usage hit the limit.", Metric: "rabbitmq_alarms_file_descriptor_limit", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Severity: alerting.SeverityCritical},
			{Name: "RabbitMQ queue backlog", Description: "Ready (undelivered) messages are building up.", Metric: "rabbitmq.message.current", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 5000, Attrs: []alerting.AttrFilter{{Key: "state", Op: "eq", Value: "ready"}}, Severity: alerting.SeverityWarning, Unit: "msgs", Display: true},
			{Name: "RabbitMQ no consumers", Description: "A queue has no consumers attached.", Metric: "rabbitmq.consumer.count", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, Severity: alerting.SeverityWarning, Unit: "consumers", Display: true},
			{Name: "RabbitMQ low free disk", Description: "Node free disk is running low (< 2 GiB).", Metric: "rabbitmq.node.disk_free", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 2147483648, Severity: alerting.SeverityWarning, Unit: "bytes", Display: true},
		},
	},
	{
		// Best-effort — verify metric names against your Artemis Prometheus
		// exporter and tune thresholds after applying.
		Kind: "artemis", Label: "ActiveMQ Artemis", System: true,
		DetectPrefixes: []string{"artemis"},
		Checks: []systemCheck{
			{Name: "Artemis queue backlog", Description: "Messages building up on an address/queue.", Metric: "artemis_message_count", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 5000, Severity: alerting.SeverityWarning, Unit: "msgs", Display: true},
			{Name: "Artemis no consumers", Description: "An address/queue has no consumers.", Metric: "artemis_consumer_count", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, Severity: alerting.SeverityWarning, Unit: "consumers", Display: true},
			{Name: "Artemis address memory", Description: "Address memory usage is high.", Metric: "artemis_address_memory_usage", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Severity: alerting.SeverityWarning, Unit: "bytes", Display: true},
		},
	},
	{
		// Grounded in the Integrio azureservicebusreceiver's documented
		// metrics (github.com/Integrio/azureservicebusreceiver — an OTel
		// Collector receiver scraping Azure APIs; all gauges, attributes
		// queue / topic / subscription). Backlog thresholds mirror the
		// RabbitMQ defaults — tune to your traffic.
		Kind: "azure-servicebus", Label: "Azure Service Bus", System: true,
		DetectPrefixes: []string{"servicebus."},
		Checks: []systemCheck{
			{Name: "Service Bus dead-lettered messages", Description: "Messages are landing in a queue's dead-letter sub-queue — processing is failing.", Metric: "servicebus.queue.deadletter_messages", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, SplitBy: "queue", Severity: alerting.SeverityWarning, Unit: "msgs", Display: true},
			{Name: "Service Bus dead-lettered messages (subscriptions)", Description: "Messages are landing in a topic subscription's dead-letter sub-queue.", Metric: "servicebus.topic.subscription.deadletter_messages", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, SplitBy: "subscription", Severity: alerting.SeverityWarning, Unit: "msgs"},
			{Name: "Service Bus queue backlog", Description: "Active (undelivered) messages are building up on a queue.", Metric: "servicebus.queue.active_messages", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 5000, SplitBy: "queue", Severity: alerting.SeverityWarning, Unit: "msgs", Display: true},
			{Name: "Service Bus subscription backlog", Description: "Active messages are building up on a topic subscription.", Metric: "servicebus.topic.subscription.active_messages", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 5000, SplitBy: "subscription", Severity: alerting.SeverityWarning, Unit: "msgs"},
		},
	},
	{
		// Grounded in what krakend-otel actually emits (verified against
		// KrakenD 2.13): krakend.* histograms drive detection; the checks
		// use trace signals since the gateway's failures live in spans.
		// NOTE: KrakenD reports 5xx only as the http.response.status_code
		// attribute (span status stays OK), so the failed-trace check needs
		// the cell setting "Treat HTTP 5xx as errors" (Settings → System)
		// to see them — the check description says so.
		Kind: "krakend", Label: "KrakenD API Gateway", System: true,
		DetectPrefixes: []string{"krakend."},
		Checks: []systemCheck{
			{Name: "KrakenD 5xx responses", Description: "The gateway returned server errors. Requires the 'Treat HTTP 5xx as errors' system setting — KrakenD records 5xx only as a span attribute, not as span status.", Signal: "trace_error", TraceThreshold: 1, WindowSeconds: 300, Attrs: []alerting.AttrFilter{{Key: "http.response.status_code", Op: "gte", Value: "500"}}, Severity: alerting.SeverityWarning},
			{Name: "KrakenD response time", Description: "p95 gateway latency is high — tune the threshold to your traffic.", Signal: "trace_latency", ThresholdMs: 2000, WindowSeconds: 300, Severity: alerting.SeverityWarning, Unit: "ms"},
			{Name: "KrakenD gateway silent", Description: "No traces at all in 15 minutes — the gateway (or its telemetry pipeline) is down. Disable if this gateway legitimately idles.", Signal: "trace_volume", TraceThreshold: 1, WindowSeconds: 900, Severity: alerting.SeverityWarning},
			// Transport-level failures — a different class than 5xx: the
			// backend didn't answer at all. krakend-otel emits these
			// counters only once such events occur (verified live).
			{Name: "KrakenD backend unreachable", Description: "Requests to a backend failed at the transport level (connection refused/reset) — the backend is down or unreachable, not merely erroring.", Metric: "http.client.request.failed.count", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, Severity: alerting.SeverityWarning, Unit: "requests", Display: true},
			{Name: "KrakenD backend timeouts", Description: "Backend calls exceeded the gateway's timeout budget — names the cause behind 500s and latency alerts.", Metric: "http.client.request.timedout.count", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, Severity: alerting.SeverityWarning, Unit: "requests"},
		},
	},
	{
		// Best-effort — WSO2 API-M's native OTel support is TRACING only
		// ([apim.open_telemetry] in deployment.toml, OTLP remote tracer), so
		// the core checks are trace signals like KrakenD's. Whether gateway
		// faults set span status ERROR varies by version/handler — if 5xx
		// only shows as a status-code attribute, enable "Treat HTTP 5xx as
		// errors" (Settings → System). The JVM heap check needs JVM metrics
		// (OTel Java agent's stable-semconv jvm.memory.used); detection
		// prefixes cover the jmx_exporter path (org_wso2_* / wso2_*) since
		// jvm.* is too generic to claim.
		Kind: "wso2-apim", Label: "WSO2 API Manager", System: true,
		DetectPrefixes: []string{"wso2", "org_wso2"},
		Checks: []systemCheck{
			{Name: "WSO2 API-M failed API invocations", Description: "API invocations through the gateway are failing. If faults surface only as a 5xx status-code attribute (not span status), enable the 'Treat HTTP 5xx as errors' system setting.", Signal: "trace_error", TraceThreshold: 1, WindowSeconds: 300, Severity: alerting.SeverityWarning},
			{Name: "WSO2 API-M response time", Description: "p95 gateway latency is high — tune the threshold to your traffic.", Signal: "trace_latency", ThresholdMs: 2000, WindowSeconds: 300, Severity: alerting.SeverityWarning, Unit: "ms"},
			{Name: "WSO2 API-M gateway silent", Description: "No traces at all in 15 minutes — the gateway (or its telemetry pipeline) is down. Disable if this gateway legitimately idles.", Signal: "trace_volume", TraceThreshold: 1, WindowSeconds: 900, Severity: alerting.SeverityWarning},
			{Name: "WSO2 API-M error logs spiking", Description: "Error-level entries in wso2carbon.log are spiking — tune the threshold to your baseline.", Signal: alerting.SignalLog, MinSeverity: 17, LogThreshold: 10, Severity: alerting.SeverityWarning},
			{Name: "WSO2 API-M JVM heap high", Description: "JVM heap usage is high (> 1.5 GiB, assumes a 2 GiB max heap) — tune to your -Xmx. Needs JVM metrics (e.g. the OTel Java agent).", Metric: "jvm.memory.used", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 1610612736, Attrs: []alerting.AttrFilter{{Key: "jvm.memory.type", Op: "eq", Value: "heap"}}, Severity: alerting.SeverityWarning, Unit: "bytes", Display: true},
		},
	},
	{
		// kgateway is two processes with disjoint telemetry, so it is two
		// types, like Airflow: a check belongs where its metric exists,
		// and applying a type to a system puts every check on every
		// member. This one is the gateway PROXY, the service in the
		// traffic path; kgateway-controller below is the control plane.
		//
		// Every name here was read off kgateway v2.5.2 on a kind cluster,
		// with the proxy's /metrics scraped through the collector's
		// prometheus receiver and traces exported by the ListenerPolicy's
		// OpenTelemetry provider, not taken from documentation.
		//
		// # It does not auto-detect, deliberately
		//
		// The proxy is plain Envoy. Its metrics are envoy_*, its spans are
		// Envoy's own ("ingress", with upstream_cluster, response_flags),
		// and nothing in either names kgateway. Detecting on envoy_ would
		// offer "kgateway" to every Istio gateway, Envoy Gateway and
		// Contour as well, so the type is picked by hand on the gateway's
		// service, once.
		//
		// # What the proxy says about a failure
		//
		// Envoy sets span status ERROR on a 5xx and leaves a 4xx unset, so
		// the failed-request check needs no "Treat HTTP 5xx as errors"
		// setting. response_flags names why the gateway itself failed:
		// NC when a route's backend does not exist (kgateway accepts the
		// route and answers 500), UH when the backend has no healthy
		// endpoints, UF when it refuses connections, UT on a route
		// timeout. The per-backend counters below cover UH, UF and UT;
		// NC never reaches a cluster, so only the trace can say it.
		//
		// The proxy's /metrics is Envoy's usedonly view: a counter exists
		// only once it has counted something. A backend's first failures
		// since the proxy started arrive as a new series, which increase
		// (max - min within the window) sees from the second scrape on.
		Kind: "kgateway", Label: "kgateway", System: true,
		Checks: []systemCheck{
			{Name: "Requests failing", Description: "The gateway answered 5xx: Envoy marks those spans failed, whether the backend returned the error or the gateway could not reach it. The span names the URL and the upstream cluster.", Signal: "trace_error", TraceThreshold: 1, WindowSeconds: 300, Scope: alerting.CheckScopeFlow, Severity: alerting.SeverityWarning},
			{Name: "Route points at a missing backend", Description: "A route sends to a backend that does not exist, so the gateway answers 500 without trying (response flag NC). kgateway still accepts the route, with ResolvedRefs false. No backend counter sees this, because no cluster is involved.", Signal: "trace_error", TraceThreshold: 1, WindowSeconds: 300, Attrs: []alerting.AttrFilter{{Key: "response_flags", Op: "matches", Value: `(^|,)NC(,|$)`}}, Scope: alerting.CheckScopeFlow, Severity: alerting.SeverityWarning},
			{Name: "No healthy backend", Description: "Requests found no healthy endpoint for a backend (response flag UH): the Service has no ready pods. Split by Envoy cluster, which kgateway names kube_<namespace>_<service>_<port>.", Metric: "envoy_cluster_upstream_cx_none_healthy", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, SplitBy: "envoy_cluster_name", Attrs: []alerting.AttrFilter{{Key: "envoy_cluster_name", Op: "neq", Value: "xds_cluster"}}, Scope: alerting.CheckScopeFlow, Severity: alerting.SeverityWarning, Unit: "requests", Display: true},
			{Name: "Backend refusing connections", Description: "Connections to a backend failed (response flag UF): pods are there but nothing listens on the port, or they are restarting. The control plane's own cluster is left out: losing it is what 'Proxy lost the control plane' reports.", Metric: "envoy_cluster_upstream_cx_connect_fail", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, SplitBy: "envoy_cluster_name", Attrs: []alerting.AttrFilter{{Key: "envoy_cluster_name", Op: "neq", Value: "xds_cluster"}}, Scope: alerting.CheckScopeFlow, Severity: alerting.SeverityWarning, Unit: "connections"},
			{Name: "Backend timeouts", Description: "Requests to a backend ran past the route's timeout and the gateway answered 504 (response flag UT).", Metric: "envoy_cluster_upstream_rq_timeout", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, SplitBy: "envoy_cluster_name", Scope: alerting.CheckScopeFlow, Severity: alerting.SeverityWarning, Unit: "requests"},
			{Name: "Slow requests", Description: "p95 request time through the gateway is high. Tune to your routes: a gateway in front of batch endpoints and one in front of a UI do not share a threshold.", Signal: "trace_latency", ThresholdMs: 2000, WindowSeconds: 300, Scope: alerting.CheckScopeFlow, Severity: alerting.SeverityWarning, Unit: "ms"},
			{Name: "Gateway silent", Description: "No requests at all in 15 minutes: the gateway, or its trace export, has stopped. Disable on a gateway that legitimately idles.", Signal: "trace_volume", TraceThreshold: 1, WindowSeconds: 900, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityWarning},
			{Name: "Proxy lost the control plane", Description: "The proxy is not connected to kgateway's control plane. It keeps serving its last configuration, so traffic looks fine, but no route or policy change reaches it until the connection is back.", Metric: "envoy_control_plane_connected_state", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityWarning, Display: true},
			{Name: "Gateway proxy not running", Description: "The proxy stopped reporting envoy_server_live. Fires on the absence of the metric, because a proxy that is gone has nothing left to threshold.", Metric: "envoy_server_live", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, FireOnNoData: true, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityCritical},
		},
	},
	{
		// kgateway's control plane: it translates Gateway API resources
		// into Envoy configuration and serves it to every proxy over xDS.
		// Read off kgateway v2.5.2 like the proxy type above. Detection is
		// the kgateway_ prefix, which only the control plane emits.
		//
		// # The failure nothing else shows
		//
		// When a proxy rejects configuration (a NACK, for example an
		// HTTPRoute regex Envoy's RE2 cannot compile), it keeps its last
		// accepted route table for that gateway. Every route changed or
		// added afterwards still reports Accepted, ResolvedRefs and
		// Programmed, and is not served: verified, a new route answered
		// 404 for as long as the rejected one existed. The rejection shows
		// in kgateway_envoy_xds_rejects_active and in a controller log
		// line, nowhere else.
		Kind: "kgateway-controller", Label: "kgateway control plane", System: true,
		DetectPrefixes: []string{"kgateway_"},
		Checks: []systemCheck{
			{Name: "Gateway rejected its configuration", Description: "A proxy rejected the configuration it was sent and keeps serving the last version it accepted. Routes changed since then report Programmed and are not served. The controller log names the resource and the reason (\"xds error\").", Metric: "kgateway_envoy_xds_rejects_active", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, SplitBy: "gateway_name", Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityCritical, Unit: "rejections", Display: true},
			{Name: "Control plane not running", Description: "The controller stopped reporting kgateway_build_info. Proxies keep serving their last configuration, so traffic carries on, but nothing changes until it is back. Fires on the absence of the metric.", Metric: "kgateway_build_info", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, FireOnNoData: true, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityCritical},
			{Name: "Reconcile errors", Description: "Reconciles of Gateways or GatewayClasses keep failing. One error per controller at startup is normal and succeeds on retry, so this fires on more than three in the window.", Metric: "kgateway_controller_reconciliations_total", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 3, Attrs: []alerting.AttrFilter{{Key: "result", Op: "eq", Value: "error"}}, SplitBy: "controller", Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityWarning, Unit: "reconciles"},
			{Name: "Translation failing", Description: "Translating a gateway's resources into Envoy configuration did not succeed, so that gateway's proxies are not getting new configuration.", Metric: "kgateway_translator_translations_total", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "result", Op: "neq", Value: "success"}}, SplitBy: "name", Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityWarning, Unit: "translations"},
			{Name: "Status writes failing", Description: "The controller cannot write status to Gateway API resources, so what kubectl shows about routes and gateways is stale.", Metric: "kgateway_status_writes_total", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "result", Op: "eq", Value: "error"}}, SplitBy: "kind", Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityWarning, Unit: "writes"},
		},
	},
	{
		// Grounded in the OTel Collector kafkametrics receiver's documented
		// metrics (all gauges; attributes group/topic/partition). Lag and
		// backlog thresholds are starting points — tune to your traffic.
		Kind: "kafka", Label: "Apache Kafka", System: true,
		DetectPrefixes: []string{"kafka."},
		Checks: []systemCheck{
			{Name: "Kafka consumer lag", Description: "A consumer group is falling behind the head of the log — messages are piling up faster than they're consumed.", Metric: "kafka.consumer_group.lag_sum", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 1000, SplitBy: "group", Severity: alerting.SeverityWarning, Unit: "msgs", Display: true},
			{Name: "Kafka consumer group empty", Description: "A known consumer group has no members attached — nothing is consuming.", Metric: "kafka.consumer_group.members", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, SplitBy: "group", Severity: alerting.SeverityWarning, Unit: "consumers"},
			{Name: "Kafka partition without in-sync replicas", Description: "A partition has zero in-sync replicas — it is unavailable for reliable writes.", Metric: "kafka.partition.replicas_in_sync", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, Severity: alerting.SeverityCritical, Unit: "replicas"},
			{Name: "Kafka brokers visible", Description: "Broker count as seen by the metrics receiver — raise the threshold to your cluster size so a lost broker fires.", Metric: "kafka.brokers", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, Severity: alerting.SeverityWarning, Unit: "brokers", Display: true},
		},
	},
	{
		// Grounded in the Confluent Cloud Metrics API export endpoint
		// (api.telemetry.confluent.cloud/v2/metrics/cloud/export) scraped by
		// the collector's prometheus receiver — names arrive underscored
		// (confluent_kafka_server_*). cluster_load_percent is a 0–1 ratio.
		Kind: "confluent-kafka", Label: "Confluent Kafka", System: true,
		DetectPrefixes: []string{"confluent_kafka_", "confluent.kafka."},
		Checks: []systemCheck{
			{Name: "Confluent consumer lag", Description: "A consumer group is falling behind — lag in offsets between group members and the latest offset.", Metric: "confluent_kafka_server_consumer_lag_offsets", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 1000, SplitBy: "consumer_group_id", Severity: alerting.SeverityWarning, Unit: "offsets", Display: true},
			{Name: "Confluent cluster load high", Description: "Cluster load is above 80% — throttling and latency follow. (Dedicated clusters report this; ratio 0–1.)", Metric: "confluent_kafka_server_cluster_load_percent", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0.8, Severity: alerting.SeverityWarning, Display: true},
			{Name: "Confluent hot partition (ingress)", Description: "A partition is receiving disproportionate produce traffic — a hot key or skewed partitioner.", Metric: "confluent_kafka_server_hot_partition_ingress", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Severity: alerting.SeverityWarning},
		},
	},
	{
		// Best-effort against prometheus-nats-exporter's gnatsd_varz_* names
		// (the most common NATS metrics path; nats-surveyor uses nats_core_*
		// instead — adjust the metric names if you run surveyor).
		// slow_consumers is a monotonic total, so the check uses the delta.
		Kind: "nats", Label: "NATS", System: true,
		DetectPrefixes: []string{"gnatsd_", "nats_"},
		Checks: []systemCheck{
			{Name: "NATS slow consumers", Description: "The server disconnected slow consumers — subscribers can't keep up and messages to them were dropped.", Metric: "gnatsd_varz_slow_consumers", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, Severity: alerting.SeverityWarning, Unit: "consumers", Display: true},
			{Name: "NATS no client connections", Description: "No clients are connected to the server.", Metric: "gnatsd_varz_connections", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, Severity: alerting.SeverityWarning, Unit: "connections", Display: true},
			{Name: "NATS memory high", Description: "Server resident memory is high (> 1 GiB) — tune to your deployment.", Metric: "gnatsd_varz_mem", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 1073741824, Severity: alerting.SeverityWarning, Unit: "bytes"},
		},
	},
	{
		// Grounded in what a Pulsar 5.0.1 broker sent both ways it exports
		// metrics (testdata/pulsar-5.0.1.txt). A broker is either scraped
		// (pulsar_* from /metrics/) or exports OTLP itself (pulsar.broker.*),
		// and the two name every metric differently. They are two types
		// rather than one holding both sets, because a check on the scheme a
		// broker does not use finds no data and wears the "no data" warning
		// forever. Each detects on its own broker prefix only, so a Pulsar
		// client (pulsar.client.*) or proxy is not taken for a broker.
		//
		// Backlog age reads -1 until the broker can date the oldest unread
		// message; preciseTimeBasedBacklogQuotaCheck=true makes it exact. The
		// eviction counters are typed gauge on /metrics/ but only ever rise,
		// so the delta is still the number of evictions.
		Kind: "pulsar", Label: "Apache Pulsar", System: true,
		DetectPrefixes: []string{"pulsar_broker_"},
		Checks: []systemCheck{
			{Name: "Pulsar backlog", Description: "Unread messages are building up on a topic: its subscriptions are consuming slower than producers publish, or not at all.", Metric: "pulsar_msg_backlog", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 10000, SplitBy: "topic", Severity: alerting.SeverityWarning, Unit: "msgs", Display: true},
			{Name: "Pulsar backlog age", Description: "The oldest unread message on a topic is more than 10 minutes old, so something downstream has stopped consuming. Reads -1 (never fires) until the broker can date it: set preciseTimeBasedBacklogQuotaCheck=true.", Metric: "pulsar_storage_backlog_age_seconds", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 600, SplitBy: "topic", Severity: alerting.SeverityWarning, Unit: "s", Display: true},
			{Name: "Pulsar consumer blocked", Description: "A subscription's consumer hit its unacknowledged-message limit, so the broker stopped delivering to it until it acknowledges.", Metric: "pulsar_subscription_blocked_on_unacked_messages", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, SplitBy: "subscription", Severity: alerting.SeverityWarning},
			{Name: "Pulsar backlog evicted", Description: "A topic exceeded its backlog quota and the consumer_backlog_eviction policy deleted messages no subscription had read.", Metric: "pulsar_storage_backlog_quota_exceeded_evictions_total", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, SplitBy: "topic", Severity: alerting.SeverityCritical, Unit: "evictions"},
		},
	},
	{
		// The same four failures under the broker's OpenTelemetry names (see
		// "pulsar" above). There is no per-topic message backlog in this
		// scheme; the managed ledger is the topic's storage and carries it.
		Kind: "pulsar-otel", Label: "Apache Pulsar (OpenTelemetry)", System: true,
		DetectPrefixes: []string{"pulsar.broker."},
		Checks: []systemCheck{
			{Name: "Pulsar backlog", Description: "Unread messages are building up on a topic: its subscriptions are consuming slower than producers publish, or not at all.", Metric: "pulsar.broker.managed_ledger.backlog.count", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 10000, SplitBy: "pulsar.managed_ledger.name", Severity: alerting.SeverityWarning, Unit: "msgs", Display: true},
			{Name: "Pulsar backlog age", Description: "The oldest unread message on a topic is more than 10 minutes old, so something downstream has stopped consuming. Reads -1 (never fires) until the broker can date it: set preciseTimeBasedBacklogQuotaCheck=true.", Metric: "pulsar.broker.topic.storage.backlog.age", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 600, SplitBy: "pulsar.topic", Severity: alerting.SeverityWarning, Unit: "s", Display: true},
			{Name: "Pulsar consumer blocked", Description: "A subscription's consumer hit its unacknowledged-message limit, so the broker stopped delivering to it until it acknowledges.", Metric: "pulsar.broker.consumer.blocked", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, SplitBy: "pulsar.subscription.name", Severity: alerting.SeverityWarning},
			{Name: "Pulsar backlog evicted", Description: "A topic exceeded its backlog quota and the consumer_backlog_eviction policy deleted messages no subscription had read.", Metric: "pulsar.broker.topic.storage.backlog.quota.eviction.count", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, SplitBy: "pulsar.topic", Severity: alerting.SeverityCritical, Unit: "evictions"},
		},
	},
	{
		// Grounded in a live PostgreSQL 18 with a streaming standby, read by
		// the Collector's postgresql receiver (contrib 0.157); see
		// testdata/postgresql-18.txt. postgresql.deadlocks is optional in the
		// receiver and has to be switched on.
		//
		// "Not responding" reads connection.max because the receiver asks the
		// server for it. postgresql.database.count and table.count keep being
		// sent for a server that is down, when its databases are listed in the
		// receiver's configuration. A standby that disconnects leaves
		// pg_stat_replication, so its lag stops being reported instead of
		// growing: the lag check fires on silence too.
		Kind: "postgresql", Label: "PostgreSQL", System: true,
		DetectPrefixes: []string{"postgresql."},
		Checks: []systemCheck{
			{Name: "PostgreSQL not responding", Description: "The collector can no longer read the server: it is down, refuses the monitoring user, or is out of connections. Fires on the absence of the metric.", Metric: "postgresql.connection.max", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, FireOnNoData: true, Severity: alerting.SeverityCritical},
			{Name: "PostgreSQL connections", Description: "A database has more than 80 open connections. The server's default limit is 100 for all databases together, and past it new clients are refused: set this to about 80% of your max_connections.", Metric: "postgresql.backends", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 80, SplitBy: "postgresql.database.name", Severity: alerting.SeverityWarning, Unit: "connections", Display: true},
			{Name: "PostgreSQL deadlocks", Description: "Transactions waited for each other and the server cancelled one of them. The cancelled transaction did nothing, and its application has to retry it. Needs postgresql.deadlocks enabled in the receiver.", Metric: "postgresql.deadlocks", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, SplitBy: "postgresql.database.name", Severity: alerting.SeverityWarning, Unit: "deadlocks"},
			{Name: "PostgreSQL standby behind or gone", Description: "A standby has more than 100 MB of changes left to apply, or no standby is connected any more. Failing over to it now would lose or delay those changes.", Metric: "postgresql.replication.data_delay", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 100000000, SplitBy: "replication_client", FireOnNoData: true, Severity: alerting.SeverityCritical, Unit: "bytes", Display: true},
		},
	},
	{
		// Grounded in a live MySQL 8.4 source and replica, read by the
		// Collector's mysql receiver (contrib 0.157); see
		// testdata/mysql-8.4.txt. connection.errors, query.slow.count and
		// replica.time_behind_source are optional in the receiver and have to
		// be switched on.
		//
		// A replica whose SQL thread stopped reports its delay as NULL, and the
		// receiver then sends nothing: broken replication looks like a missing
		// metric, never like a large one. sql_delay keeps being sent as 0.
		// "Not responding" does not read mysql.uptime, which is 0 in the first
		// second after a restart and would report a server that just came back.
		Kind: "mysql", Label: "MySQL", System: true,
		DetectPrefixes: []string{"mysql."},
		Checks: []systemCheck{
			{Name: "MySQL not responding", Description: "The collector can no longer read the server: it is down, refuses the monitoring user, or is out of connections. Fires on the absence of the metric.", Metric: "mysql.buffer_pool.limit", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, FireOnNoData: true, Severity: alerting.SeverityCritical},
			{Name: "MySQL refused connections", Description: "The server turned clients away because max_connections was reached. Needs mysql.connection.errors enabled in the receiver.", Metric: "mysql.connection.errors", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "error", Op: "eq", Value: "max_connections"}}, Severity: alerting.SeverityCritical, Unit: "refused"},
			{Name: "MySQL connections", Description: "More than 120 clients are connected. The server's default limit is 151: set this to about 80% of your max_connections.", Metric: "mysql.threads", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 120, Attrs: []alerting.AttrFilter{{Key: "kind", Op: "eq", Value: "connected"}}, Severity: alerting.SeverityWarning, Unit: "connections", Display: true},
			{Name: "MySQL replica behind or stopped", Description: "The replica is more than 5 minutes behind its source, or replication has stopped: a stopped replica reports no delay at all, so this fires on the absence of the metric too. Needs mysql.replica.time_behind_source enabled in the receiver.", Metric: "mysql.replica.time_behind_source", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 300, FireOnNoData: true, Severity: alerting.SeverityCritical, Unit: "s", Display: true},
			{Name: "MySQL row lock waits", Description: "Statements spent more than a minute in total waiting for rows another transaction holds. Usually one long transaction blocking many short ones.", Metric: "mysql.row_locks", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 60000, Attrs: []alerting.AttrFilter{{Key: "kind", Op: "eq", Value: "time"}}, Severity: alerting.SeverityWarning, Unit: "ms"},
			{Name: "MySQL slow queries", Description: "More than 10 statements ran longer than long_query_time, which is 10 seconds unless you changed it. Needs mysql.query.slow.count enabled in the receiver.", Metric: "mysql.query.slow.count", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 10, Severity: alerting.SeverityWarning, Unit: "queries"},
		},
	},
	{
		// Grounded in a live Cassandra 5.0 cluster whose second node was
		// killed; see testdata/cassandra-5.0.txt. Read two ways that name the
		// metrics alike: OpenTelemetry's Java agent inside the node, and its
		// JMX scraper beside it. The scraper's "legacy" source has other names
		// (cassandra.client.request.error.count) that the request checks do
		// not read.
		//
		// A node never reports its own absence, but the others do: they keep
		// the writes it missed as hints.
		Kind: "cassandra", Label: "Apache Cassandra", System: true,
		DetectPrefixes: []string{"cassandra."},
		Checks: []systemCheck{
			{Name: "Cassandra not responding", Description: "No node reports any more under this service. Fires on the absence of the metric. With several nodes in one service, a single lost node shows up as missed writes instead.", Metric: "cassandra.storage.load", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, FireOnNoData: true, Severity: alerting.SeverityCritical},
			{Name: "Cassandra unavailable", Description: "Requests were refused because too few replicas are up for the consistency level they asked for. Those reads and writes did not happen.", Metric: "cassandra.client.request.error", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "cassandra.status", Op: "eq", Value: "unavailable"}}, SplitBy: "cassandra.operation", Severity: alerting.SeverityCritical, Unit: "requests"},
			{Name: "Cassandra request failures", Description: "A replica gave up on a request, most often a read that passed too many deleted rows (tombstones).", Metric: "cassandra.client.request.error", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "cassandra.status", Op: "eq", Value: "failure"}}, SplitBy: "cassandra.operation", Severity: alerting.SeverityWarning, Unit: "requests"},
			{Name: "Cassandra request timeouts", Description: "More than 10 requests got no answer from enough replicas in time. A write that timed out may still have been saved.", Metric: "cassandra.client.request.error", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 10, Attrs: []alerting.AttrFilter{{Key: "cassandra.status", Op: "eq", Value: "timeout"}}, SplitBy: "cassandra.operation", Severity: alerting.SeverityWarning, Unit: "requests"},
			{Name: "Cassandra node missing writes", Description: "Another node in the cluster did not take its writes, so this one is keeping them as hints. Hints are kept for 3 hours by default; a node away longer than that needs a repair.", Metric: "cassandra.storage.hints.count", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, Severity: alerting.SeverityWarning, Unit: "hints"},
			{Name: "Cassandra compactions behind", Description: "More than 100 compactions are waiting. Reads get slower and the disk fills while they do.", Metric: "cassandra.compaction.tasks.pending", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 100, Severity: alerting.SeverityWarning, Unit: "tasks", Display: true},
			{Name: "Cassandra slow requests", Description: "The slowest 1% of requests take more than a second.", Metric: "cassandra.client.request.latency.p99", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 1, SplitBy: "cassandra.operation", Severity: alerting.SeverityWarning, Unit: "s"},
		},
	},
	{
		// Best-effort — Debezium exposes these via JMX (OTel jmx receiver or
		// prometheus jmx_exporter with Debezium's documented config); exported
		// names vary by setup, so verify against what your pipeline emits.
		// Connected is 0/1 per connector; MilliSecondsBehindSource is CDC lag.
		Kind: "debezium", Label: "Debezium", System: true,
		DetectPrefixes: []string{"debezium"},
		Checks: []systemCheck{
			{Name: "Debezium disconnected", Description: "A connector lost its database connection — change capture has stopped.", Metric: "debezium_metrics_Connected", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, Severity: alerting.SeverityCritical},
			{Name: "Debezium replication lag", Description: "Change capture is running more than 60s behind the source database.", Metric: "debezium_metrics_MilliSecondsBehindSource", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 60000, Severity: alerting.SeverityWarning, Unit: "ms", Display: true},
			{Name: "Debezium queue nearly full", Description: "The connector's internal event queue is nearly out of capacity — events aren't reaching Kafka fast enough.", Metric: "debezium_metrics_QueueRemainingCapacity", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 100, Severity: alerting.SeverityWarning, Unit: "events"},
		},
	},
	{
		// Grounded in a live paperless-ngx 3.0.4: traces from OpenTelemetry
		// auto-instrumentation, metrics scraped from
		// hansmi/prometheus-paperless-exporter. Both verified end to end
		// against this cell.
		//
		// Detection needs the exporter. Auto-instrumentation alone emits only
		// process.*/system.*/flower.*, which are far too generic to claim a
		// kind from; paperless_ is unambiguous.
		//
		// Two collector-side prerequisites, or half these checks are dead:
		//   1. paperless_task_status must have its `id` label aggregated away
		//      (metricstransform, aggregate_labels [status], sum). Raw, it is
		//      one series per task id - unbounded, and not a count of
		//      anything. Do NOT use paperless_task_status_info instead: it is
		//      a label registry the exporter Set(1)s per status string it has
		//      seen, so every series reads 1 forever.
		//   2. The Celery worker must not recycle its pool children.
		//      Paperless hardcodes worker_max_tasks_per_child = 1, so every
		//      child is killed the moment its task returns - while
		//      BatchSpanProcessor still holds that task's spans. They die
		//      with the child, silently, and every trace check below goes
		//      permanently quiet while ingest looks fine. Paperless does not
		//      expose the setting, so run the worker with --pool solo (no
		//      children to recycle) until it is fixed upstream in
		//      opentelemetry-python. The metric checks are unaffected -
		//      which is why both kinds are here.
		Kind: "paperless-ngx", Label: "Paperless-ngx", System: true,
		DetectPrefixes: []string{"paperless_"},
		Checks: []systemCheck{
			// Ingest outcomes. The trace check names the failing document;
			// the metric check survives when traces don't.
			{Name: "Document ingest failed", Description: "A document failed to consume - parser error, unreadable file, or a plugin raising. The trace names the document and the stage.", Signal: "trace_error", TraceThreshold: 1, WindowSeconds: 900, Severity: alerting.SeverityWarning},
			{Name: "New ingest failures", Description: "Failed consume tasks recorded by paperless in the window. Overlaps the trace check on purpose: this one still fires if the worker's telemetry pipeline is down.", Metric: "paperless_task_status", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "status", Op: "eq", Value: "failure"}}, Severity: alerting.SeverityWarning, Unit: "tasks"},
			{Name: "Slow document ingest", Description: "p95 consume time is high. OCR dominates this - raise the threshold if you routinely ingest large scanned PDFs.", Signal: "trace_latency", ThresholdMs: 60000, WindowSeconds: 900, Severity: alerting.SeverityWarning, Unit: "ms"},

			// Backlog. Neither traces nor the SDK can see these: a document
			// waiting in the queue has produced no span yet.
			{Name: "Ingest backlog", Description: "Consume tasks are queued and not draining - the worker is wedged, or intake is outrunning OCR.", Metric: "paperless_task_status", Agg: alerting.AggLast, Op: alerting.OpGT, Threshold: 25, Attrs: []alerting.AttrFilter{{Key: "status", Op: "eq", Value: "pending"}}, Severity: alerting.SeverityWarning, Unit: "tasks", Display: true},
			{Name: "Documents unfiled", Description: "Documents consumed successfully but still sitting in the inbox. A business backlog, not a fault - tune to your filing habits or disable.", Metric: "paperless_statistics_documents_inbox_count", Agg: alerting.AggLast, Op: alerting.OpGT, Threshold: 100, Severity: alerting.SeverityWarning, Unit: "documents", Display: true},

			// Component liveness. 1 = healthy; the exporter reports these
			// from paperless' own status endpoint.
			{Name: "Celery worker unhealthy", Description: "Paperless reports its task worker as down - nothing will consume, and no trace will be emitted to tell you so.", Metric: "paperless_status_celery_status", Agg: alerting.AggLast, Op: alerting.OpLT, Threshold: 1, Severity: alerting.SeverityCritical},
			{Name: "Redis unhealthy", Description: "The broker paperless queues through is unreachable.", Metric: "paperless_status_redis_status", Agg: alerting.AggLast, Op: alerting.OpLT, Threshold: 1, Severity: alerting.SeverityCritical},
			{Name: "Database unhealthy", Description: "Paperless cannot reach its database.", Metric: "paperless_status_database_status", Agg: alerting.AggLast, Op: alerting.OpLT, Threshold: 1, Severity: alerting.SeverityCritical},
			{Name: "Unapplied migrations", Description: "The image was upgraded but migrations have not run - a half-upgraded instance.", Metric: "paperless_status_database_unapplied_migrations", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Severity: alerting.SeverityWarning},

			// Capacity and quality decay.
			{Name: "Low document storage", Description: "Less than 2 GiB free where documents are stored. Paperless fails ingest hard when this runs out.", Metric: "paperless_status_storage_available_bytes", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 2147483648, Severity: alerting.SeverityWarning, Unit: "bytes", Display: true},
			{Name: "Classifier stale", Description: "The document classifier has not retrained in over a week - auto-tagging quality drifts silently, with no failure anywhere.", Metric: "paperless_status_classifier_last_trained_timestamp_seconds", Agg: alerting.AggAge, Op: alerting.OpGT, Threshold: 604800, Severity: alerting.SeverityWarning, Unit: "seconds"},
		},
	},
	{
		// Grounded in the OTel Collector's k8s_cluster receiver (cluster
		// objects, from the Kubernetes API) and kubelet_stats receiver (node
		// and volume resource usage, from the kubelet). Metric names and
		// their enabled-by-default state verified against both receivers'
		// documentation.
		//
		// # One type for every distribution
		//
		// k0s, k3s, RKE2, MicroK8s, vanilla kubeadm, EKS, AKS, GKE and
		// OpenShift are all conformant Kubernetes, and every check below
		// reads the Kubernetes API or the kubelet - interfaces the
		// conformance tests guarantee. So they need no separate types, and
		// adding one per distribution would be a dozen identical templates
		// to keep in step.
		//
		// What DOES differ between them is the control plane, which is
		// exactly why nothing here touches it. etcd, apiserver and scheduler
		// metrics are absent on a managed cluster (the provider runs the
		// control plane and does not expose them) and absent again on k3s
		// backed by kine, which replaces etcd with SQLite or a SQL database.
		// A check on etcd_* would be permanently silent on most clusters
		// while looking armed, which is the worst way for a check to be
		// wrong.
		//
		// # Detection
		//
		// Only the dotted k8s.* namespace, which is what the two receivers
		// above emit. kube-state-metrics scraped through the prometheus
		// receiver arrives as kube_* with entirely different metric names,
		// so detecting it here would name the kind correctly and then apply
		// a set of checks that can never fire. That path has its own type,
		// kube-state-metrics, below.
		//
		// Note k8s.node.condition is disabled by default, but the receiver
		// still emits k8s.node.condition_ready: node_conditions_to_report
		// defaults to ["Ready"] and each reported condition becomes its own
		// metric. Values are 1 true, 0 false, -1 unknown, so "< 1" catches a
		// node that is NotReady and one the control plane has lost track of.
		Kind: "kubernetes", Label: "Kubernetes", System: true,
		DetectPrefixes: []string{"k8s."},
		Checks: []systemCheck{
			{Name: "Node not ready", Description: "A node is NotReady or unreachable - its pods are being evicted or are already gone. Needs the k8s_cluster receiver.", Metric: "k8s.node.condition_ready", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, SplitBy: "k8s.node.name", Severity: alerting.SeverityCritical},
			{Name: "Deployment has no available replicas", Description: "Every replica of a deployment is unavailable - that workload is down, not degraded. Raise the threshold to your replica count to catch partial loss too.", Metric: "k8s.deployment.available", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, SplitBy: "k8s.deployment.name", Severity: alerting.SeverityCritical, Unit: "replicas"},
			{Name: "Container restart loop", Description: "Containers restarted repeatedly in the window - CrashLoopBackOff, an OOM kill, or a failing probe. Counts restarts that happened, not the lifetime total.", Metric: "k8s.container.restarts", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 3, SplitBy: "k8s.container.name", Severity: alerting.SeverityWarning, Unit: "restarts", Display: true},
			{Name: "Pod failed", Description: "A pod is in Failed or Unknown phase. Phase is an enum (1 Pending, 2 Running, 3 Succeeded, 4 Failed, 5 Unknown), so the threshold is the enum value, not a count.", Metric: "k8s.pod.phase", Agg: alerting.AggMax, Op: alerting.OpGTE, Threshold: 4, SplitBy: "k8s.pod.name", Severity: alerting.SeverityWarning},
			{Name: "Job failing", Description: "A Job has failed pods. Worth watching on a cluster that runs scheduled integration work - a nightly export that dies leaves nothing else behind to notice it.", Metric: "k8s.job.failed_pods", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, SplitBy: "k8s.job.name", Severity: alerting.SeverityWarning, Unit: "pods", Display: true},
			{Name: "DaemonSet not running anywhere", Description: "A DaemonSet is ready on no node at all. Often the log or metric agent itself, which is how a cluster goes quiet without anything reporting that it did.", Metric: "k8s.daemonset.ready_nodes", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, SplitBy: "k8s.daemonset.name", Severity: alerting.SeverityWarning, Unit: "nodes"},
			{Name: "Node disk nearly full", Description: "Less than 2 GiB free on a node filesystem - the kubelet starts evicting pods under disk pressure. Tune to your node size. Needs the kubelet_stats receiver.", Metric: "k8s.node.filesystem.available", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 2147483648, SplitBy: "k8s.node.name", Severity: alerting.SeverityWarning, Unit: "bytes", Display: true},
		},
	},
	{
		// kube-state-metrics: the same cluster as the type above, seen through the
		// other common pipeline. The Grafana k8s-monitoring chart and every
		// Prometheus-style setup deliver kube_* names, which share nothing with
		// the receivers' k8s.* names, so it is its own type rather than a second
		// half that could never fire. Grounded in what k8s-monitoring 4.6.3 sent
		// over OTLP (testdata/k8s-monitoring-4.6.3.txt).
		//
		// # Why the checks read the failing state, not "healthy < 1"
		//
		// A check splits by one attribute, and object names repeat across
		// namespaces: "web" in test and in production are one split value. Their
		// series are pooled, so a minimum over the healthy state and a maximum
		// over the failing state both catch one broken "web" among many, but a
		// "failing for the whole window" minimum would be hidden by the other.
		//
		// # Why availability is the condition and not the replica count
		//
		// A Deployment scaled to zero on purpose has zero available replicas and
		// is Available. Counting replicas would page for every workload somebody
		// switched off.
		Kind: "kube-state-metrics", Label: "Kubernetes (kube-state-metrics)", System: true,
		DetectPrefixes: []string{"kube_"},
		Checks: []systemCheck{
			{Name: "Node not ready", Description: "A node is NotReady, or the control plane has lost contact with it. Its pods are being evicted or are already gone.", Metric: "kube_node_status_condition", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, Attrs: []alerting.AttrFilter{{Key: "condition", Op: "eq", Value: "Ready"}, {Key: "status", Op: "eq", Value: "true"}}, SplitBy: "node", Severity: alerting.SeverityCritical},
			{Name: "Deployment not available", Description: "A Deployment has fewer available replicas than its rollout strategy allows. One scaled to zero on purpose does not count.", Metric: "kube_deployment_status_condition", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "condition", Op: "eq", Value: "Available"}, {Key: "status", Op: "eq", Value: "false"}}, SplitBy: "deployment", Severity: alerting.SeverityCritical},
			{Name: "Container cannot start", Description: "A container is waiting in CrashLoopBackOff, on an image it cannot pull, or on configuration that does not resolve. It will not recover on its own.", Metric: "kube_pod_container_status_waiting_reason", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "reason", Op: "matches", Value: "^(CrashLoopBackOff|ImagePullBackOff|ErrImagePull|InvalidImageName|CreateContainerConfigError|CreateContainerError)$"}}, SplitBy: "pod", Severity: alerting.SeverityWarning},
			{Name: "Container restart loop", Description: "Containers of a pod restarted repeatedly in the window: an OOM kill, a failing probe or a crash. Counts restarts that happened, not the lifetime total.", Metric: "kube_pod_container_status_restarts_total", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 3, SplitBy: "pod", Severity: alerting.SeverityWarning, Unit: "restarts", Display: true},
			{Name: "Job failed", Description: "A Job gave up. Fires until the failed Job is deleted or cleaned up, which is also how long the evidence exists.", Metric: "kube_job_failed", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "condition", Op: "eq", Value: "true"}}, SplitBy: "job_name", Severity: alerting.SeverityWarning},
			{Name: "DaemonSet missing pods", Description: "A DaemonSet is not available on every node it should run on. Often the log or metric agent itself, which is how a node goes quiet without anything reporting it.", Metric: "kube_daemonset_status_number_unavailable", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, SplitBy: "daemonset", Severity: alerting.SeverityWarning, Unit: "nodes"},
			{Name: "Cluster metrics stopped", Description: "No node is reported any more: kube-state-metrics or the collector scraping it has stopped, so every other check here is blind.", Metric: "kube_node_info", Agg: alerting.AggMax, Op: alerting.OpLT, Threshold: 1, FireOnNoData: true, Severity: alerting.SeverityCritical},
		},
	},
	{
		// Argo CD, read from the application controller. It is the one component
		// that knows the state of every application: argocd_app_info carries
		// health, sync status and the phase of the last sync as labels, with the
		// value always 1, so a check selects a state and asks whether any
		// application is in it. Grounded in Argo CD 3.6.7
		// (testdata/argocd-3.6.7.txt).
		//
		// # Health alone misses the quiet failures
		//
		// An application whose repository is unreachable, or whose path is gone,
		// keeps reporting Healthy: what is deployed still runs, Argo CD just
		// cannot compare it with anything. Only sync status Unknown says so.
		//
		// # No check on OutOfSync
		//
		// With auto-sync every ordinary deployment passes through OutOfSync, and
		// without it the state means "waiting for a person". Neither is a fault.
		// A sync that does not get there is, and that is the failed-sync check.
		Kind: "argocd", Label: "Argo CD", System: true,
		DetectPrefixes: []string{"argocd_app_", "argocd_cluster_"},
		Checks: []systemCheck{
			{Name: "Argo CD application degraded", Description: "The application is deployed but not healthy: a rollout that does not finish, pods that do not start, a resource that reports an error.", Metric: "argocd_app_info", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "health_status", Op: "eq", Value: "Degraded"}}, SplitBy: "name", Severity: alerting.SeverityWarning, Unit: "apps", Display: true},
			{Name: "Argo CD cannot compare application", Description: "Sync status is Unknown: the repository does not answer, the path or revision does not exist, or the manifests do not render. New commits are not deployed, while health keeps saying Healthy.", Metric: "argocd_app_info", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "sync_status", Op: "eq", Value: "Unknown"}}, SplitBy: "name", Severity: alerting.SeverityWarning, Unit: "apps", Display: true},
			{Name: "Argo CD sync failed", Description: "The last sync gave up, after its retries. What is running is not what is in Git. Clears on the next sync that succeeds.", Metric: "argocd_app_info", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "phase", Op: "matches", Value: "^(Failed|Error)$"}}, SplitBy: "name", Severity: alerting.SeverityWarning, Unit: "apps", Display: true},
			{Name: "Argo CD lost a cluster", Description: "The controller cannot reach a cluster it deploys to, so nothing there is synced or watched.", Metric: "argocd_cluster_connection_status", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, SplitBy: "server", Severity: alerting.SeverityCritical},
			{Name: "Argo CD controller stopped", Description: "The application controller no longer reports. Nothing is synced in any application. Fires on the absence of the metric, because a stopped controller emits nothing left to threshold.", Metric: "argocd_cluster_info", Agg: alerting.AggMax, Op: alerting.OpLT, Threshold: 1, FireOnNoData: true, Severity: alerting.SeverityCritical},
		},
	},
	{
		// Harbor, read from its exporter, which asks every component how it is
		// doing. Grounded in Harbor 2.16.0 (testdata/harbor-2.16.0.txt).
		//
		// # Silence is a state here
		//
		// The exporter gets its health from core. With core down it keeps
		// answering scrapes and simply leaves harbor_up and harbor_health out, so
		// the worst outage is the one without a zero anywhere. That is why the
		// health check also fires on no data.
		//
		// # No quota check
		//
		// Usage and limit are two metrics, and a check reads one. A fixed number
		// of bytes would be wrong for every project but one.
		Kind: "harbor", Label: "Harbor", System: true,
		DetectPrefixes: []string{"harbor_up", "harbor_health"},
		Checks: []systemCheck{
			{Name: "Harbor unhealthy", Description: "Harbor reports itself unhealthy, or its core does not answer at all. Pushes and pulls are failing or about to.", Metric: "harbor_health", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, FireOnNoData: true, Severity: alerting.SeverityCritical, Display: true},
			{Name: "Harbor component down", Description: "One component does not answer its health check. The firing names it: without the registry no image can be pulled, without the portal only the web page is gone.", Metric: "harbor_up", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, SplitBy: "component", Severity: alerting.SeverityCritical},
			{Name: "Harbor jobs waiting", Description: "The next job of a type has waited more than 10 minutes to start, so replication, scanning or garbage collection is falling behind.", Metric: "harbor_task_queue_latency", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 600, SplitBy: "type", Severity: alerting.SeverityWarning, Unit: "s", Display: true},
		},
	},
	{
		// Harbor's job service, a separate process with separate metrics, so a
		// separate type. The exporter knows how long jobs wait; only this process
		// knows that they fail. A replication that fails leaves Harbor healthy
		// and the other registry without the image.
		//
		// harbor_jobservice_task_total has a series per type and status, created
		// by the first task that ends that way. A counter that appears at 1 has
		// not risen yet, so the very first failure of a type after a restart is
		// not seen. A failed replication is retried, and the retry is.
		Kind: "harbor-jobservice", Label: "Harbor job service", System: true,
		DetectPrefixes: []string{"harbor_jobservice_"},
		Checks: []systemCheck{
			{Name: "Harbor jobs failing", Description: "Background jobs are failing: replication, vulnerability scans, garbage collection or retention. Harbor itself stays healthy while they do.", Metric: "harbor_jobservice_task_total", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "status", Op: "eq", Value: "fail"}}, SplitBy: "type", Severity: alerting.SeverityWarning, Unit: "jobs", Display: true},
		},
	},
	{
		// cert-manager, read from the controller. Grounded in cert-manager 1.21.3
		// (testdata/cert-manager-1.21.3.txt).
		//
		// # Renewal overdue, not "expires in N days"
		//
		// A fixed number of days is wrong for most certificates: 30 days is half
		// the life of one and longer than the whole life of another. The
		// controller publishes when it intends to renew each certificate, so the
		// question is whether that moment passed without a renewal. A certificate
		// that was never issued has the timestamp 0 and is overdue as well.
		Kind: "cert-manager", Label: "cert-manager", System: true,
		DetectPrefixes: []string{"certmanager_"},
		Checks: []systemCheck{
			{Name: "Certificate not ready", Description: "A certificate is not issued, has expired, or no longer matches its request. A new one can fire for the minute it takes to issue.", Metric: "certmanager_certificate_ready_status", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "condition", Op: "eq", Value: "False"}}, SplitBy: "name", Severity: alerting.SeverityWarning},
			{Name: "Certificate renewal overdue", Description: "cert-manager should have renewed this certificate more than an hour ago and has not. It still works until it expires, which is the time left to fix it.", Metric: "certmanager_certificate_renewal_timestamp_seconds", Agg: alerting.AggAge, Op: alerting.OpGT, Threshold: 3600, SplitBy: "name", Severity: alerting.SeverityCritical, Unit: "s"},
			{Name: "Cluster issuer not ready", Description: "A ClusterIssuer cannot issue: its CA secret is missing, or the ACME account could not be registered. Every certificate that uses it will fail to renew.", Metric: "certmanager_clusterissuer_ready_status", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "condition", Op: "eq", Value: "False"}}, SplitBy: "name", Severity: alerting.SeverityCritical},
			{Name: "Issuer not ready", Description: "A namespaced Issuer cannot issue, so the certificates in its namespace that use it will fail to renew.", Metric: "certmanager_issuer_ready_status", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "condition", Op: "eq", Value: "False"}}, SplitBy: "name", Severity: alerting.SeverityWarning},
			{Name: "cert-manager stopped", Description: "The controller no longer reports. Certificates keep working and nobody renews them, so this is silent until the first one expires.", Metric: "certmanager_clock_time_seconds_gauge", Agg: alerting.AggMax, Op: alerting.OpLT, Threshold: 1, FireOnNoData: true, Severity: alerting.SeverityCritical},
		},
	},
	{
		// Kargo, read from its controller (controller.metrics.enabled=true; off by
		// default). Grounded in Kargo 1.12.7 (testdata/kargo-1.12.7.txt) and, for
		// the reasons that capture could not provoke, its source.
		//
		// kargo_stages_by_ready_reason counts the stages of a project by the
		// reason on their Ready condition, each stage exactly once, so the checks
		// name the project. Kargo does not put the stage on the metric.
		//
		// A promotion somebody aborted is left out: that was a decision.
		//
		// The management controller carries no kargo_* metric and is not
		// recognised as this type.
		Kind: "kargo", Label: "Kargo", System: true,
		DetectPrefixes: []string{"kargo_"},
		Checks: []systemCheck{
			{Name: "Kargo promotion failed", Description: "The last promotion of a stage failed, so that stage still runs the previous freight. Clears on the next promotion that succeeds.", Metric: "kargo_stages_by_ready_reason", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "reason", Op: "matches", Value: "^LastPromotion(Errored|Failed)$"}}, SplitBy: "project", Severity: alerting.SeverityWarning, Unit: "stages", Display: true},
			{Name: "Kargo verification failed", Description: "A promotion went through but the verification after it did not, so the freight goes no further down the pipeline.", Metric: "kargo_stages_by_ready_reason", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "reason", Op: "matches", Value: "^Verification(Failed|Error|Inconclusive)$"}}, SplitBy: "project", Severity: alerting.SeverityWarning, Unit: "stages", Display: true},
			{Name: "Kargo stage unhealthy", Description: "What a stage deployed is not healthy, usually the Argo CD application behind it.", Metric: "kargo_stages_by_ready_reason", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "reason", Op: "eq", Value: "Unhealthy"}}, SplitBy: "project", Severity: alerting.SeverityWarning, Unit: "stages", Display: true},
			{Name: "Kargo warehouse cannot find freight", Description: "A warehouse fails to read its repository or registry. New versions are not discovered, and nothing fails further down: the pipeline just has nothing new to promote.", Metric: "controller_runtime_reconcile_errors_total", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "controller", Op: "eq", Value: "warehouse"}}, Severity: alerting.SeverityWarning, Unit: "errors"},
			{Name: "Kargo controller stopped", Description: "The controller no longer reports, so no promotion starts or finishes. Fires on the absence of the metric.", Metric: "controller_runtime_max_concurrent_reconciles", Agg: alerting.AggMax, Op: alerting.OpLT, Threshold: 1, FireOnNoData: true, Severity: alerting.SeverityCritical},
		},
	},
	{
		// Best-effort — nothing was emitting otelcol_* yet. Tune thresholds
		// after applying. Gauges use max (peak); dropped/failed spans use the
		// counter delta (increase).
		//
		// Detected on the process metrics, which every Collector reports and
		// nothing that merely embeds Collector components does. The bare
		// otelcol prefix also matched Grafana Alloy, whose counters have
		// other names.
		Kind: "otel-collector", Label: "OpenTelemetry Collector", System: false,
		DetectPrefixes: []string{"otelcol_process_"},
		Checks: []systemCheck{
			{Name: "Collector exporter queue backlog", Description: "Export queue is filling — the collector can't ship telemetry fast enough.", Metric: "otelcol_exporter_queue_size", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 5000, Severity: alerting.SeverityWarning, Unit: "items", Display: true},
			{Name: "Collector memory high", Description: "Collector resident memory is high.", Metric: "otelcol_process_memory_rss", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 1073741824, Severity: alerting.SeverityWarning, Unit: "bytes", Display: true},
			{Name: "Collector failing to export", Description: "Spans are failing to export — telemetry is being lost.", Metric: "otelcol_exporter_send_failed_spans", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, Severity: alerting.SeverityWarning, Unit: "spans", Display: true},
			{Name: "Collector dropping spans", Description: "The pipeline is dropping spans.", Metric: "otelcol_processor_dropped_spans", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, Severity: alerting.SeverityWarning, Unit: "spans"},
			{Name: "Collector enqueue failing", Description: "Items couldn't be enqueued for export (queue full / backpressure).", Metric: "otelcol_exporter_enqueue_failed_spans", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, Severity: alerting.SeverityWarning, Unit: "spans"},
			{Name: "Collector refusing spans", Description: "A receiver is refusing incoming spans (overload / bad data).", Metric: "otelcol_receiver_refused_spans", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, Severity: alerting.SeverityWarning, Unit: "spans"},
			// Log check — catches export/config/permission failures the collector
			// logs but that don't move a watched counter.
			{Name: "Collector errors logged", Description: "The collector logged error-level messages (config, auth, permanent-error failures).", Signal: alerting.SignalLog, MinSeverity: 17, LogThreshold: 1, Severity: alerting.SeverityWarning},
		},
	},
	{
		// Grafana Alloy. It embeds Collector components, so it emits otelcol_*
		// too, but not the Collector's names: counters end in _total and there is
		// no otelcol_process_*. The Collector type above would be half dead on
		// it. Grounded in Alloy 1.11.3 (testdata/alloy-1.11.3.txt).
		//
		// # Two checks for a bad configuration, because it fails two ways
		//
		// A file that does not parse is refused, and the config check sees it. A
		// file that parses but holds a component that cannot be built is reported
		// as loaded, with the component unhealthy. Either way Alloy goes on with
		// what it had, so nothing else changes until the next restart, when it
		// does not start at all.
		//
		// # Failed and retried are different failures
		//
		// An endpoint that rejects samples moves the failed counter. One that does
		// not answer moves only the retry counter, for as long as it is gone, and
		// the data is still lost once the log on disk is truncated.
		//
		// The remote_write and Loki checks have data only where those components
		// are used.
		Kind: "alloy", Label: "Grafana Alloy", System: false,
		DetectPrefixes: []string{"alloy_"},
		Checks: []systemCheck{
			{Name: "Alloy component unhealthy", Description: "A component of the configuration is not working: a source that does not answer, or one that could not be built after a reload. The rest of Alloy goes on without it.", Metric: "alloy_component_controller_running_components", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Attrs: []alerting.AttrFilter{{Key: "health_type", Op: "matches", Value: "^(unhealthy|exited)$"}}, Severity: alerting.SeverityWarning, Unit: "components", Display: true},
			{Name: "Alloy configuration rejected", Description: "The last configuration did not load and Alloy runs on the previous one. The next restart will not start at all.", Metric: "alloy_config_last_load_successful", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, Severity: alerting.SeverityWarning},
			{Name: "Alloy stopped", Description: "Alloy no longer reports, so everything it collects is missing as well.", Metric: "alloy_build_info", Agg: alerting.AggMax, Op: alerting.OpLT, Threshold: 1, FireOnNoData: true, Severity: alerting.SeverityCritical},
			{Name: "Alloy export queue filling", Description: "An OTLP exporter is queueing faster than it sends, for any signal. The default queue holds 1 000 requests and drops what comes after.", Metric: "otelcol_exporter_queue_size", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 500, SplitBy: "component_id", Severity: alerting.SeverityWarning, Unit: "requests", Display: true},
			{Name: "Alloy failing to export traces", Description: "Spans were given up on after the retries: they are lost.", Metric: "otelcol_exporter_send_failed_spans_total", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, SplitBy: "component_id", Severity: alerting.SeverityWarning, Unit: "spans", Display: true},
			{Name: "Alloy refusing traces", Description: "An OTLP receiver is answering senders with an error, because what comes after it does not accept the spans.", Metric: "otelcol_receiver_refused_spans_total", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, SplitBy: "component_id", Severity: alerting.SeverityWarning, Unit: "spans"},
			{Name: "Alloy metrics rejected", Description: "The remote_write endpoint refuses samples for good: wrong credentials, wrong address, or samples it does not accept. They are lost.", Metric: "prometheus_remote_storage_samples_failed_total", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, SplitBy: "url", Severity: alerting.SeverityWarning, Unit: "samples"},
			{Name: "Alloy metrics not getting through", Description: "Samples are retried over and over: the remote_write endpoint does not answer. The failed counter stays at zero during this.", Metric: "prometheus_remote_storage_samples_retried_total", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 2000, SplitBy: "url", Severity: alerting.SeverityWarning, Unit: "samples"},
			{Name: "Alloy logs dropped", Description: "Log lines were dropped on the way to Loki. The firing names why: rejected, rate limited, or a line too long.", Metric: "loki_write_dropped_entries_total", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, SplitBy: "reason", Severity: alerting.SeverityWarning, Unit: "lines"},
		},
	},
	{
		// Renovate, and the second type recognised by span attributes: it exports
		// traces and nothing else. Grounded in Renovate 45.41.4
		// (testdata/renovate-45.41.4.txt).
		//
		// # No failed-trace check
		//
		// Every successful run has failed spans. Renovate probes for things that
		// may not exist, and its HTTP client marks each 404 as an error. A failed-
		// trace check would fire on every run.
		//
		// # Where a failure does show
		//
		// A run that cannot start marks the "config" span failed, not the root
		// "run". A repository Renovate gives up on marks nothing failed at all,
		// but it goes through a handleError span that no good run has. A lookup
		// that finds no package leaves no trace: it is in the Dependency
		// Dashboard and the log.
		//
		// Renovate is a job that comes and goes, so "stopped" is a run that did
		// not happen. 25 hours fits the daily schedule; a weekly one needs more.
		Kind: "renovate", Label: "Renovate", System: false,
		DetectSpanAttrs: []string{"renovate."},
		Checks: []systemCheck{
			{Name: "Renovate could not start", Description: "The run ended before any repository was looked at: the token was refused, the platform did not answer, or the configuration is invalid.", Signal: "trace_error", TraceThreshold: 1, WindowSeconds: 3600, Attrs: []alerting.AttrFilter{{Key: "span.name", Op: "eq", Value: "config"}}, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityCritical},
			{Name: "Renovate gave up on a repository", Description: "A repository was abandoned: an invalid renovate.json, a repository that is missing, archived or forbidden, or an unexpected error. The run itself still counts as successful.", Signal: "trace_attribute", TraceThreshold: 1, WindowSeconds: 3600, Attrs: []alerting.AttrFilter{{Key: "span.name", Op: "eq", Value: "handleError"}}, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityWarning},
			{Name: "Renovate rate limited", Description: "A platform or registry answered 429, so lookups are skipped and updates are missed until the limit resets.", Signal: "trace_attribute", TraceThreshold: 1, WindowSeconds: 3600, Attrs: []alerting.AttrFilter{{Key: "http.response.status_code", Op: "eq", Value: "429"}}, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityWarning},
			{Name: "Renovate did not run", Description: "No run in the last 25 hours. Dependencies go stale without anything failing. Raise the window for a schedule that is not daily.", Signal: "trace_volume", TraceThreshold: 1, WindowSeconds: 90000, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityWarning},
		},
	},
	{
		// Grounded in what an Airflow 3 deployment actually emits, read
		// off a cell rather than recalled: every metric name, type and
		// attribute below was measured against a running scheduler.
		//
		// # It detects the SCHEDULER, not "Airflow"
		//
		// Airflow is four processes, and they emit disjoint metrics:
		//
		//	scheduler      airflow.dagrun.*  airflow.executor.*
		//	               airflow.pool.*    airflow.scheduler*  airflow.ti*
		//	dag-processor  airflow.dag_processing.*  airflow.dagbag_size
		//	triggerer      airflow.triggers.*  airflow.triggerer*
		//	apiserver      almost nothing
		//
		// So detection names the scheduler's own families rather than the
		// bare airflow. prefix. Matching that would offer this type to
		// the triggerer and the dag-processor, whose metrics none of
		// these checks mention, and every applied check would sit armed
		// and silent. The cost is that a dag-processor problem - an
		// import error, which stops a DAG running with no failure
		// anywhere - is not covered here. That is a second type, not a
		// check that cannot fire.
		//
		// # Per DAG, and why that is not the same as per service
		//
		// One scheduler runs every DAG, so "this service is failing"
		// names the scheduler and hides which DAG broke. The modern OTel
		// path carries dag_id as a proper metric ATTRIBUTE, so the
		// per-DAG checks split on it. (Airflow also still emits the
		// StatsD-era names with the DAG baked in -
		// airflow.dagrun.orders_export.first_task_scheduling_delay - which
		// no template can enumerate; the attributed metrics are the ones
		// to use.)
		//
		// The split is load-bearing beyond naming the DAG. A check split
		// by an attribute is read as describing one flow rather than the
		// process, so it no longer drags every sibling DAG integration
		// down with it (alerting.DescribesWholeService). The two
		// process-level checks here are deliberately left UNSPLIT for the
		// same reason, so they do reach every DAG: a dead scheduler and a
		// starved pool break all of them, and naming the pool would cost
		// exactly that propagation.
		//
		// # Why no check on dag run duration
		//
		// airflow.dagrun.duration.failed and .success are histograms, and
		// a histogram lands here with Value as the bucket SUM. A
		// threshold on it reads as "the total seconds of failed runs",
		// which is not a duration and not a count. The per-DAG task
		// failure counter answers the same question exactly.
		Kind: "airflow", Label: "Apache Airflow", System: false,
		DetectPrefixes: []string{"airflow.dagrun.", "airflow.executor.", "airflow.pool.", "airflow.scheduler"},
		Checks: []systemCheck{
			{Name: "DAG task failures", Description: "Task instances failed, split by DAG so the firing names which one. This is the per-DAG failure signal; bind it to an integration per DAG to alert on one flow alone.", Metric: "airflow.ti_failures", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, SplitBy: "dag_id", Scope: alerting.CheckScopeFlow, Severity: alerting.SeverityWarning, Unit: "tasks", Display: true},
			{Name: "Operator failures", Description: "Failures counted per operator as well as per DAG - the same events as above seen by the kind of task that raised them, which is what tells a flaky sensor from a broken load step.", Metric: "airflow.operator_failures", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, SplitBy: "dag_id", Scope: alerting.CheckScopeFlow, Severity: alerting.SeverityWarning, Unit: "tasks"},
			{Name: "Scheduler not running", Description: "The scheduler heartbeat stopped. Fires on the ABSENCE of the metric, because a scheduler that dies emits nothing left to threshold - which is why nothing else here would notice. Every DAG is stopped while this holds.", Metric: "airflow.scheduler_heartbeat", Agg: alerting.AggIncrease, Op: alerting.OpLT, Threshold: 1, FireOnNoData: true, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityCritical, Display: true},
			{Name: "Tasks starving for a pool slot", Description: "Tasks are runnable but have no slot, so they wait without failing - a queue nobody is told about. Left unsplit on purpose: it affects every DAG drawing on that pool, and splitting by pool_name would stop it saying so.", Metric: "airflow.pool.starving_tasks", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityWarning, Unit: "tasks", Display: true},
			{Name: "Executor out of slots", Description: "No open executor slots, so nothing new starts however much is queued. Raise the threshold above zero to fire before saturation rather than at it.", Metric: "airflow.executor.open_slots", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityWarning, Unit: "slots", Display: true},
			{Name: "Tasks queued and not starting", Description: "The queue is deep. Normal during a burst, and a stuck executor otherwise - tune to what your executor clears in five minutes.", Metric: "airflow.executor.queued_tasks", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 50, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityWarning, Unit: "tasks"},
		},
	},
	{
		// Airflow's DAG processor: the second of the three Airflow types,
		// and the reason there are three.
		//
		// One type per process, because a type is applied to a SERVICE and
		// the four Airflow processes emit almost disjoint metrics. A
		// single "Airflow" type detecting the bare airflow. prefix is
		// offered to all four and then carries checks that can only fire
		// on one of them - measured on a live cell, four of seven such
		// checks were dead wherever the type was applied.
		//
		// This one earns its place on the import-error check alone. A DAG
		// file that stops parsing stops running, and nothing fails: no
		// task errors, no failed run, no alert on the scheduler. The DAG
		// simply is not there any more. It is the quietest way for
		// scheduled work to disappear, and only this process sees it.
		Kind: "airflow-dag-processor", Label: "Airflow DAG processor", System: false,
		DetectPrefixes: []string{"airflow.dag_processing.", "airflow.dagbag_size", "airflow.dag_processor_heartbeat"},
		Checks: []systemCheck{
			{Name: "DAG processor not running", Description: "The heartbeat stopped, so no DAG file is being reparsed: edits never take effect and a new DAG never appears. Fires on the absence of the metric, because a dead process emits nothing left to threshold.", Metric: "airflow.dag_processor_heartbeat", Agg: alerting.AggIncrease, Op: alerting.OpLT, Threshold: 1, FireOnNoData: true, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityCritical, Display: true},
			{Name: "DAG import errors", Description: "A DAG file fails to import. That DAG is not scheduled at all, and it fails nowhere: no task errors, no failed run, nothing on the scheduler. Scheduled work vanishes quietly.", Metric: "airflow.dag_processing.import_errors", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 0, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityCritical, Unit: "files", Display: true},
			{Name: "No DAGs loaded", Description: "The DAG bag is empty - a bundle that failed to sync, or a path that moved. Raise the threshold to your DAG count to catch losing SOME of them rather than all.", Metric: "airflow.dagbag_size", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityCritical, Unit: "dags"},
			{Name: "DAG file not reparsed", Description: "A file has not been reparsed recently, so edits to it are not live. The value is seconds since its last parse, split by file so the firing names it.", Metric: "airflow.dag_processing.last_run.seconds_ago", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 600, SplitBy: "file_name", Scope: alerting.CheckScopeFlow, Severity: alerting.SeverityWarning, Unit: "seconds"},
			{Name: "DAG parsing slow", Description: "Total parse time is high, which delays every schedule. Usually one file doing real work at import time - an API call or a database query at module level. Tune to your DAG count.", Metric: "airflow.dag_processing.total_parse_time", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 30, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityWarning, Unit: "seconds", Display: true},
		},
	},
	{
		// Airflow's triggerer: the third type, for deferrable operators.
		//
		// Nothing on the scheduler notices this process failing. A
		// deferred task is not running and not failing - it is waiting,
		// which looks identical to waiting correctly. Sensors in deferred
		// mode are the common case, so a dead triggerer is a fleet of
		// tasks that never resume and never complain.
		Kind: "airflow-triggerer", Label: "Airflow triggerer", System: false,
		DetectPrefixes: []string{"airflow.triggers.", "airflow.triggerer"},
		Checks: []systemCheck{
			{Name: "Triggerer not running", Description: "The heartbeat stopped. Every deferred task stays deferred: not running, not failing, indistinguishable from waiting correctly. Fires on the absence of the metric.", Metric: "airflow.triggerer_heartbeat", Agg: alerting.AggIncrease, Op: alerting.OpLT, Threshold: 1, FireOnNoData: true, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityCritical, Display: true},
			{Name: "Trigger blocking the main thread", Description: "A trigger blocked the async loop. One badly written trigger doing synchronous work starves every other deferred task on this process, so the symptom is unrelated tasks hanging.", Metric: "airflow.triggers.blocked_main_thread", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityWarning, Unit: "triggers", Display: true},
			{Name: "Triggerer at capacity", Description: "No capacity left for new deferred tasks, so they queue behind the ones running. Scale the triggerer or raise its capacity.", Metric: "airflow.triggerer.capacity_left", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityWarning, Unit: "slots", Display: true},
		},
	},
	{
		// Node-RED, and the reason DetectSpanAttrs exists.
		//
		// # It has no metrics to be recognised by
		//
		// node-red-contrib-opentelemetry is a TRACING integration. The
		// only metrics it exports are HTTP request metrics from http in
		// nodes, under generic semantic-convention names that every HTTP
		// service in the estate emits - useless as an identity. So this
		// type is detected from the node_red.* span attributes instead,
		// which every span it produces carries.
		//
		// # Why the checks are runtime-level, unlike Camel's
		//
		// A Node-RED runtime hosts many flows, exactly as a Camel JVM
		// hosts many routes, and the flow is what somebody wants alerted
		// on. Trace-signal rules take attribute FILTERS but no split, so
		// a per-flow trace check is not expressible here.
		//
		// That is the right outcome rather than a gap, because Sluicio
		// already has a better answer: make each flow an INTEGRATION,
		// matched on node_red.flow.id, and its checks are per flow by
		// construction. The candidate machinery proposes exactly that
		// grouping. What belongs at the service level is what is true of
		// the RUNTIME and cannot be attributed to one flow, which is
		// what these four are.
		//
		// # The incomplete-span check earns its place
		//
		// msg.error() alone never marks a trace as failed: it routes to
		// a catch node without firing onComplete, so the failed-trace
		// check under-reports by design. A span left incomplete is the
		// evidence that survives that, and node_red.span.incomplete is
		// set for exactly this case. Confirmed against the Node-RED
		// source while working on the instrumentation upstream.
		Kind: "node-red", Label: "Node-RED", System: false,
		DetectSpanAttrs: []string{"node_red."},
		Checks: []systemCheck{
			{Name: "Flow failed", Description: "A flow execution failed. Alert per flow by making each flow an integration matched on node_red.flow.id - this one covers the runtime as a whole.", Signal: "trace_error", TraceThreshold: 1, WindowSeconds: 900, Scope: alerting.CheckScopeFlow, Severity: alerting.SeverityWarning},
			{Name: "Flow execution did not complete", Description: "A span was left open: the run neither finished nor raised. Calling msg.error() routes to a catch node WITHOUT marking the trace failed, so the failed-flow check above cannot see it and this is the only evidence there is.", Signal: "trace_attribute", TraceThreshold: 1, WindowSeconds: 900, Attrs: []alerting.AttrFilter{{Key: "node_red.span.incomplete", Op: "eq", Value: "true"}}, Scope: alerting.CheckScopeFlow, Severity: alerting.SeverityWarning},
			{Name: "Slow flows", Description: "p95 flow duration is high across the runtime. Tune per flow by scoping it to an integration - a file poll and an HTTP call do not share a threshold.", Signal: "trace_latency", ThresholdMs: 30000, WindowSeconds: 900, Scope: alerting.CheckScopeFlow, Severity: alerting.SeverityWarning, Unit: "ms"},
			{Name: "Runtime went quiet", Description: "The runtime produced fewer than one flow execution in an hour. Node-RED fails silently well - the editor stays green while nothing runs. Disable this on a runtime that only runs on a schedule, where quiet is the normal state.", Signal: "trace_volume", TraceThreshold: 1, WindowSeconds: 3600, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityWarning},
		},
	},
	{
		// Grounded in camel-micrometer's meter and tag names, taken from
		// MicrometerConstants in the Camel source rather than recalled.
		//
		// # Why every check splits by routeId
		//
		// A Camel application is the archetypal shared runtime: one JVM
		// hosting many routes, which are many integrations as far as
		// anyone watching is concerned. A check that says "this service
		// is failing" names the JVM and hides which of its twenty routes
		// broke, so each check below splits on routeId and the firing
		// enumerates the routes that breached.
		//
		// # Metric names depend on how the metrics leave Camel
		//
		// Micrometer keeps the dotted names below when it exports over
		// OTLP, and converts them for Prometheus: dots become
		// underscores and counters gain a _total suffix, so
		// camel.exchanges.failed arrives as camel_exchanges_failed_total.
		// Sluicio stores metric names verbatim and matches them exactly,
		// so one set of checks cannot serve both.
		//
		// These are written for the dotted form, which is what the OTLP
		// path this product asks for produces. Detection covers the
		// underscored prefix too, deliberately: a Prometheus-scraped
		// Camel is still Camel and should be recognised as such, and
		// somebody who has to retune metric names is better off than
		// somebody whose runtime went unrecognised. The docs page says
		// which names to substitute. Same trade as the NATS type.
		//
		// # Traces beside metrics
		//
		// camel-opentelemetry emits a span per exchange, so the trace
		// checks name the failing exchange and its endpoint, which no
		// counter can. The metric checks stay because they survive when
		// the tracing pipeline is the thing that broke - the same
		// reasoning as the Paperless-ngx type.
		Kind: "camel", Label: "Apache Camel", System: false,
		DetectPrefixes: []string{"camel.", "camel_"},
		Checks: []systemCheck{
			{Name: "Route failing", Description: "Exchanges failed on a route without being handled by an error handler. The split names which route, not just which JVM.", Metric: "camel.exchanges.failed", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, SplitBy: "routeId", Scope: alerting.CheckScopeFlow, Severity: alerting.SeverityWarning, Unit: "exchanges", Display: true},
			{Name: "Route dead-lettering", Description: "Failures are being caught and handled - a dead-letter channel doing its job, which is a silent failure if nobody reads that queue. Raise or disable this if dead-lettering is your designed path.", Metric: "camel.exchanges.failures.handled", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 10, SplitBy: "routeId", Scope: alerting.CheckScopeFlow, Severity: alerting.SeverityWarning, Unit: "exchanges"},
			{Name: "Route backlog", Description: "Exchanges are piling up in flight on a route - it is wedged, or intake is outrunning it. Tune to the concurrency the route is built for.", Metric: "camel.exchanges.inflight", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 100, SplitBy: "routeId", Scope: alerting.CheckScopeFlow, Severity: alerting.SeverityWarning, Unit: "exchanges", Display: true},
			{Name: "Routes stopped", Description: "Running routes dropped to zero. Raise the threshold to your route count so losing ONE route fires, rather than only the context going down entirely.", Metric: "camel.routes.running", Agg: alerting.AggMin, Op: alerting.OpLT, Threshold: 1, Scope: alerting.CheckScopeProcess, Severity: alerting.SeverityCritical, Unit: "routes", Display: true},
			{Name: "Broker redelivering to a route", Description: "An external broker is redelivering messages to this route - the consumer keeps rejecting them, which ends in a dead-letter queue rather than a visible error.", Metric: "camel.exchanges.external.redeliveries", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 0, SplitBy: "routeId", Scope: alerting.CheckScopeFlow, Severity: alerting.SeverityWarning, Unit: "redeliveries"},
			{Name: "Exchange failed", Description: "A failed exchange, from the trace rather than the counter: it names the endpoint and the step, which the metric cannot. Needs camel-opentelemetry.", Signal: "trace_error", TraceThreshold: 1, WindowSeconds: 900, Scope: alerting.CheckScopeFlow, Severity: alerting.SeverityWarning},
			{Name: "Slow exchanges", Description: "p95 exchange duration is high. Tune to the route's own shape - a file poll and an HTTP call do not belong to the same threshold.", Signal: "trace_latency", ThresholdMs: 30000, WindowSeconds: 900, Scope: alerting.CheckScopeFlow, Severity: alerting.SeverityWarning, Unit: "ms"},
		},
	},
	{
		// Grounded in the .NET OTel metrics this stack emits. Thread-pool /
		// Kestrel queues are UpDownCounters (max = peak); exceptions is a
		// monotonic counter (increase = thrown in the window).
		Kind: "dotnet-service", Label: ".NET service", System: false,
		DetectPrefixes: []string{"process.runtime.dotnet", "kestrel.", "aspnetcore."},
		Checks: []systemCheck{
			{Name: ".NET thread-pool backlog", Description: "Work is queuing on the thread pool — the app can't keep up.", Metric: "process.runtime.dotnet.thread_pool.queue.length", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 200, Severity: alerting.SeverityWarning, Unit: "items", Display: true},
			{Name: "Kestrel connections queued", Description: "Incoming connections are queuing — the web host is saturated.", Metric: "kestrel.queued_connections", Agg: alerting.AggMax, Op: alerting.OpGT, Threshold: 50, Severity: alerting.SeverityWarning, Unit: "connections", Display: true},
			{Name: ".NET exception rate", Description: "Exceptions thrown are spiking (includes handled) — tune to your baseline.", Metric: "process.runtime.dotnet.exceptions.count", Agg: alerting.AggIncrease, Op: alerting.OpGT, Threshold: 100, Severity: alerting.SeverityWarning, Unit: "exceptions", Display: true},
			// Log check — error-level logs spiking (catches failures that don't
			// surface as exceptions, e.g. logged errors from middleware/jobs).
			{Name: ".NET error logs spiking", Description: "Error-level logs are spiking — tune the threshold to your baseline.", Signal: alerting.SignalLog, MinSeverity: 17, LogThreshold: 25, Severity: alerting.SeverityWarning},
		},
	},
}

func parseChannelIDList(ids []string) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(ids))
	for _, s := range ids {
		if id, err := uuid.Parse(strings.TrimSpace(s)); err == nil {
			out = append(out, id)
		}
	}
	return out
}

// createTemplateChecks applies a template's checks to a service: creates the
// missing ones, re-routes channels onto existing same-named checks (when any
// channels were given), and leaves the rest. Idempotent by check name.
func (h *Handlers) createTemplateChecks(r *http.Request, orgID uuid.UUID, service string, checks []systemCheck, channels []uuid.UUID) (created, updated, skipped int, err error) {
	existing, lerr := h.Alerts.ListRules(r.Context(), orgID)
	if lerr != nil {
		h.Logger.Warn("apply template: list rules failed", "err", lerr)
	}
	existingByName := make(map[string]alerting.AlertRule)
	for _, e := range existing {
		if e.ServiceName == service {
			existingByName[e.Name] = e
		}
	}
	for _, c := range checks {
		if ex, ok := existingByName[c.Name]; ok {
			if len(channels) > 0 {
				ex.ChannelIDs = channels
				if _, uerr := h.Alerts.UpdateRule(r.Context(), orgID, ex); uerr != nil {
					return created, updated, skipped, uerr
				}
				updated++
			} else {
				skipped++
			}
			continue
		}
		rule := alerting.AlertRule{
			OrganizationID: orgID,
			ServiceName:    service,
			Name:           c.Name,
			Description:    c.Description,
			Severity:       c.Severity,
			EvalSeconds:    60,
			Enabled:        true,
			Source:         alerting.SourceTelemetry,
			Unit:           c.Unit,
			ResolveMode:    alerting.ResolveAuto,
			ChannelIDs:     channels,
		}
		rule.CheckScope = c.Scope
		traceWindow := c.WindowSeconds
		if traceWindow < 60 {
			traceWindow = 300
		}
		traceThreshold := c.TraceThreshold
		if traceThreshold < 1 {
			traceThreshold = 1
		}
		switch c.Signal {
		case alerting.SignalLog:
			th := c.LogThreshold
			if th < 1 {
				th = 1
			}
			rule.Signal = alerting.SignalLog
			rule.LogSpec = &alerting.LogRuleSpec{
				MinSeverity:   c.MinSeverity,
				BodyContains:  c.BodyContains,
				Threshold:     th,
				WindowSeconds: 300,
				Comparison:    alerting.LogComparisonAtLeast,
			}
		case "trace_error":
			rule.Signal = alerting.SignalTraceError
			rule.TraceErrorSpec = &alerting.TraceErrorRuleSpec{
				Kind:          alerting.TraceErrorSpecKind,
				Threshold:     traceThreshold,
				WindowSeconds: traceWindow,
				Attrs:         c.Attrs,
			}
		case "trace_latency":
			rule.Signal = alerting.SignalTraceError
			rule.TraceLatencySpec = &alerting.TraceLatencyRuleSpec{
				Kind:          alerting.TraceLatencySpecKind,
				ThresholdMs:   c.ThresholdMs,
				WindowSeconds: traceWindow,
				Aggregation:   "p95",
			}
		case "trace_volume":
			rule.Signal = alerting.SignalTraceError
			rule.TraceVolumeSpec = &alerting.TraceVolumeRuleSpec{
				Kind:          alerting.TraceVolumeSpecKind,
				Threshold:     traceThreshold,
				WindowSeconds: traceWindow,
			}
		case "trace_attribute":
			rule.Signal = alerting.SignalTraceError
			rule.TraceAttributeSpec = &alerting.TraceAttributeRuleSpec{
				Kind:          alerting.TraceAttributeSpecKind,
				Threshold:     traceThreshold,
				WindowSeconds: traceWindow,
				Attrs:         c.Attrs,
			}
		default:
			rule.Signal = alerting.SignalMetric
			rule.DisplayOnService = c.Display
			rule.Spec = alerting.MetricRuleSpec{
				MetricName:   c.Metric,
				Aggregation:  c.Agg,
				Operator:     c.Op,
				Threshold:    c.Threshold,
				ForWindow:    "5m",
				Attrs:        c.Attrs,
				SplitBy:      c.SplitBy,
				FireOnNoData: c.FireOnNoData,
			}
		}
		if _, cerr := h.Alerts.CreateRule(r.Context(), rule); cerr != nil {
			return created, updated, skipped, cerr
		}
		created++
	}
	return created, updated, skipped, nil
}

// applySystemTemplate: POST /api/v1/services/{name}/system/apply-template  (writer+)
// Applies the template for the service's flagged system_kind.
func (h *Handlers) applySystemTemplate(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "service name is required")
		return
	}
	var body struct {
		ChannelIDs []string `json:"channel_ids"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	channels := parseChannelIDList(body.ChannelIDs)

	orgID := middleware.OrgID(r)
	cat, ok, err := h.Catalog.GetService(r.Context(), orgID, name)
	if err != nil {
		h.Logger.Error("apply template: get service failed", "err", err, "service", name)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	if !ok || !cat.IsSystem {
		httpserver.WriteError(w, http.StatusBadRequest, "service is not flagged as a system")
		return
	}
	tmpl, has, terr := h.templateByKind(r.Context(), orgID, cat.SystemKind)
	if terr != nil {
		h.Logger.Error("apply template: catalog failed", "err", terr, "kind", cat.SystemKind)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	if !has || len(tmpl.Checks) == 0 {
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{
			"kind": cat.SystemKind, "created": 0, "updated": 0, "skipped": 0,
			"message": "no template for this system kind",
		})
		return
	}
	created, updated, skipped, err := h.createTemplateChecks(r, orgID, name, tmpl.Checks, channels)
	if err != nil {
		h.Logger.Error("apply template: failed", "err", err, "service", name, "kind", cat.SystemKind)
		httpserver.WriteError(w, http.StatusInternalServerError, "failed to apply template")
		return
	}
	h.recordAudit(r, "service_template.applied", "service", name, map[string]any{"kind": cat.SystemKind})
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"kind": cat.SystemKind, "created": created, "updated": updated, "skipped": skipped,
	})
}

// applyTemplate: POST /api/v1/services/{name}/apply-template  (writer+)
// Applies a built-in kind OR a custom template (template_id) to a service —
// not limited to flagged systems. Body: { kind?, template_id?, channel_ids? }.
func (h *Handlers) applyTemplate(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "service name is required")
		return
	}
	var body struct {
		Kind       string   `json:"kind"`
		TemplateID string   `json:"template_id"`
		ChannelIDs []string `json:"channel_ids"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	orgID := middleware.OrgID(r)

	var checks []systemCheck
	var label string
	if id := strings.TrimSpace(body.TemplateID); id != "" {
		tid, err := uuid.Parse(id)
		if err != nil {
			httpserver.WriteError(w, http.StatusBadRequest, "invalid template_id")
			return
		}
		t, ok, err := h.Templates.Get(r.Context(), orgID, tid)
		if err != nil {
			h.Logger.Error("apply template: get custom failed", "err", err)
			httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
			return
		}
		if !ok {
			httpserver.WriteError(w, http.StatusNotFound, "template not found")
			return
		}
		for _, c := range t.Checks {
			checks = append(checks, customCheckToSystemCheck(c))
		}
		label = t.Name
	} else {
		kind := strings.ToLower(strings.TrimSpace(body.Kind))
		tmpl, has, terr := h.templateByKind(r.Context(), orgID, kind)
		if terr != nil {
			h.Logger.Error("apply template: catalog failed", "err", terr, "kind", kind)
			httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
			return
		}
		if !has || len(tmpl.Checks) == 0 {
			httpserver.WriteError(w, http.StatusBadRequest, "unknown template kind")
			return
		}
		checks = tmpl.Checks
		label = kind
	}
	if len(checks) == 0 {
		httpserver.WriteError(w, http.StatusBadRequest, "template has no checks")
		return
	}

	channels := parseChannelIDList(body.ChannelIDs)
	created, updated, skipped, err := h.createTemplateChecks(r, orgID, name, checks, channels)
	if err != nil {
		h.Logger.Error("apply template: failed", "err", err, "service", name, "template", label)
		httpserver.WriteError(w, http.StatusInternalServerError, "failed to apply template")
		return
	}
	h.recordAudit(r, "service_template.applied", "service", name, map[string]any{"template": label})
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{
		"kind": label, "created": created, "updated": updated, "skipped": skipped,
	})
}

// templateSuggestions: GET /api/v1/services/{name}/template-suggestions  (read)
// Auto-detects likely template kinds from the service's emitted metric names.
func (h *Handlers) templateSuggestions(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "service name is required")
		return
	}
	tr := ParseRange(r, 24*time.Hour)
	matched, err := h.detectTemplates(r.Context(), middleware.OrgID(r), name, tr.From, tr.To)
	if err != nil {
		h.Logger.Error("template suggestions: metric names failed", "err", err, "service", name)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	// Load the service's existing checks once to flag templates already applied
	// (all their checks present) — the UI offers Remove rather than a no-op
	// re-apply.
	haveNames := map[string]bool{}
	if rules, rerr := h.Alerts.ListRules(r.Context(), middleware.OrgID(r)); rerr == nil {
		for _, rl := range rules {
			if rl.ServiceName == name {
				haveNames[rl.Name] = true
			}
		}
	}
	type suggestion struct {
		Kind       string `json:"kind"`
		Label      string `json:"label"`
		System     bool   `json:"system"`
		CheckCount int    `json:"check_count"`
		Applied    bool   `json:"applied"`
	}
	out := []suggestion{}
	for _, t := range matched {
		applied := len(t.Checks) > 0
		for _, c := range t.Checks {
			if !haveNames[c.Name] {
				applied = false
				break
			}
		}
		out = append(out, suggestion{Kind: t.Kind, Label: t.Label, System: t.System, CheckCount: len(t.Checks), Applied: applied})
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"suggestions": out})
}

// detectTemplates returns the org's effective templates (built-ins + custom)
// whose detection prefixes match the service's emitted metric names in
// [from,to]. Shared by the per-service suggestions endpoint and the digest.
func (h *Handlers) detectTemplates(ctx context.Context, orgID uuid.UUID, serviceName string, from, to time.Time) ([]monitoringTemplate, error) {
	rows, err := h.Store.MetricNames(ctx, serviceName, nil, from, to)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(rows))
	for _, m := range rows {
		names = append(names, m.MetricName)
	}
	tmpls, err := h.effectiveTemplates(ctx, orgID)
	if err != nil {
		return nil, err
	}
	// Span attribute keys, fetched only when some template actually asks
	// for them. A cell whose types all detect on metric names pays
	// nothing, which keeps this endpoint at the one query it was.
	var attrKeys []string
	wantAttrs := false
	for _, t := range tmpls {
		if len(t.DetectSpanAttrs) > 0 && len(t.Checks) > 0 {
			wantAttrs = true
			break
		}
	}
	if wantAttrs {
		rows, aerr := h.Store.DistinctAttributeKeysScoped(ctx, []string{serviceName}, from, to, 0, nil)
		if aerr != nil {
			// Degraded, not fatal: metric-detected kinds are still worth
			// suggesting, and a failure here must not empty the list.
			h.Logger.Warn("template suggestions: span attribute keys failed", "err", aerr, "service", serviceName)
		} else {
			attrKeys = make([]string, 0, len(rows))
			for _, r := range rows {
				attrKeys = append(attrKeys, r.Key)
			}
		}
	}
	var out []monitoringTemplate
	for _, t := range tmpls {
		if len(t.Checks) == 0 {
			continue
		}
		if len(t.DetectPrefixes) == 0 && len(t.DetectSpanAttrs) == 0 {
			continue
		}
		if metricsMatchPrefixes(names, t.DetectPrefixes) ||
			metricsMatchPrefixes(attrKeys, t.DetectSpanAttrs) {
			out = append(out, t)
		}
	}
	return out, nil
}

// templateChecksFor resolves a built-in kind OR a custom template id to its
// checks (in the built-in systemCheck shape). ok=false means unknown.
func (h *Handlers) templateChecksFor(ctx context.Context, orgID uuid.UUID, kind, templateID string) ([]systemCheck, bool, error) {
	if id := strings.TrimSpace(templateID); id != "" {
		tid, err := uuid.Parse(id)
		if err != nil {
			return nil, false, err
		}
		t, ok, err := h.Templates.Get(ctx, orgID, tid)
		if err != nil || !ok {
			return nil, false, err
		}
		cs := make([]systemCheck, 0, len(t.Checks))
		for _, c := range t.Checks {
			cs = append(cs, customCheckToSystemCheck(c))
		}
		return cs, true, nil
	}
	tmpl, has, err := h.templateByKind(ctx, orgID, strings.ToLower(strings.TrimSpace(kind)))
	if err != nil {
		return nil, false, err
	}
	if !has {
		return nil, false, nil
	}
	return tmpl.Checks, true, nil
}

// removeTemplate: POST /api/v1/services/{name}/remove-template  (writer+)
// Deletes a template's checks from the service (matched by check name) — so a
// user can remove an applied template or switch to a different one rather than
// re-applying (which would just no-op on the already-present checks).
func (h *Handlers) removeTemplate(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if name == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "service name is required")
		return
	}
	var body struct {
		Kind       string `json:"kind"`
		TemplateID string `json:"template_id"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	orgID := middleware.OrgID(r)
	checks, ok, err := h.templateChecksFor(r.Context(), orgID, body.Kind, body.TemplateID)
	if err != nil {
		h.Logger.Error("remove template: resolve failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	if !ok || len(checks) == 0 {
		httpserver.WriteError(w, http.StatusBadRequest, "unknown template")
		return
	}
	names := make(map[string]bool, len(checks))
	for _, c := range checks {
		names[c.Name] = true
	}
	rules, err := h.Alerts.ListRules(r.Context(), orgID)
	if err != nil {
		h.Logger.Error("remove template: list rules failed", "err", err)
		httpserver.WriteError(w, http.StatusInternalServerError, "query failed")
		return
	}
	removed := 0
	for _, rule := range rules {
		if rule.ServiceName == name && names[rule.Name] {
			if derr := h.Alerts.DeleteRule(r.Context(), orgID, rule.ID); derr != nil {
				h.Logger.Error("remove template: delete rule failed", "err", derr, "rule", rule.ID)
				continue
			}
			removed++
		}
	}
	if removed > 0 {
		h.recordAudit(r, "service_template.removed", "service", name,
			map[string]any{"kind": body.Kind, "template_id": body.TemplateID, "removed": removed})
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"removed": removed})
}

func metricsMatchPrefixes(names, prefixes []string) bool {
	for _, n := range names {
		for _, p := range prefixes {
			if strings.HasPrefix(n, p) {
				return true
			}
		}
	}
	return false
}
