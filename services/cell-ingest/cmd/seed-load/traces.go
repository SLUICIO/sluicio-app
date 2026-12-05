// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// One trace of a flow as the rows cell-ingest would store for it: the
// entry span of each hop, its steps, and the hand-off to the next hop
// (a PRODUCER span the next hop's CONSUMER is a child of, or a CLIENT
// span for a synchronous call), so parent and child cross services the
// way they do in a real estate.

package main

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"github.com/sluicio/sluicio-app/services/cell-ingest/internal/ingest"
)

// envChoice is an environment a trace runs in and how often.
type envChoice struct {
	Value string
	Share float64
}

// gen writes one estate's telemetry. It is not safe for concurrent use;
// each worker has its own, seeded from the day it writes.
type gen struct {
	rng    *rand.Rand
	est    estate
	org    string
	envKey string
	envs   []envChoice
	// resources is each service's resource attributes per environment,
	// built once: a service's resource is the same on every span.
	resources map[string]map[string]string
	// lean leaves out the attributes common() adds, for an estate whose
	// spans are small (a cell like Maxbo's stores ~70 B a span on disk,
	// one like Voice's well over twice that).
	lean bool
}

func newGen(est estate, seed uint64, org, envKey string, envs []envChoice) *gen {
	return &gen{
		rng: rand.New(rand.NewPCG(seed, 0x7ace)), est: est, org: org,
		envKey: envKey, envs: envs, resources: map[string]map[string]string{},
	}
}

func (g *gen) resource(service, env string) map[string]string {
	k := service + "\x00" + env
	if r, ok := g.resources[k]; ok {
		return r
	}
	ns := "integration"
	if len(service) > 9 && service[:9] == "platform-" {
		ns = "platform"
	}
	r := map[string]string{
		"service.name":           service,
		"service.namespace":      ns,
		"service.version":        fmt.Sprintf("1.%d.%d", len(service)%7, len(service)%13),
		"service.instance.id":    fmt.Sprintf("%s-%s-0", service, env),
		g.envKey:                 env,
		"host.name":              fmt.Sprintf("node-%02d", len(service)%9),
		"telemetry.sdk.language": "java",
		"telemetry.sdk.name":     "opentelemetry",
		"telemetry.sdk.version":  "1.44.1",
	}
	g.resources[k] = r
	return r
}

func (g *gen) env() string {
	x := g.rng.Float64()
	for _, e := range g.envs {
		x -= e.Share
		if x < 0 {
			return e.Value
		}
	}
	return g.envs[len(g.envs)-1].Value
}

func (g *gen) hex(n int) string {
	const digits = "0123456789abcdef"
	b := make([]byte, n)
	for i := 0; i < n; i += 16 {
		v := g.rng.Uint64()
		for j := i; j < n && j < i+16; j++ {
			b[j] = digits[v&0xf]
			v >>= 4
		}
	}
	return string(b)
}

// dur is a log-normal duration around median.
func (g *gen) dur(median time.Duration) time.Duration {
	return time.Duration(float64(median) * math.Exp(g.rng.NormFloat64()*0.6))
}

// outcome is how one trace of a flow ends.
type outcome struct {
	failAt  int // hop that fails, -1 for none
	lostAt  int // hop after which the message is lost, -1 for none
	delayAt int // hand-off that waits in a queue, -1 for none
}

func (g *gen) outcome(f flow) outcome {
	o := outcome{failAt: -1, lostAt: -1, delayAt: -1}
	n := len(f.Hops)
	x := g.rng.Float64()
	switch {
	case x < f.ErrorRate:
		o.failAt = g.rng.IntN(n)
	case x < f.ErrorRate+f.LostRate && n > 1:
		o.lostAt = g.rng.IntN(n - 1)
	}
	if n > 1 && g.rng.Float64() < f.DelayRate {
		o.delayAt = g.rng.IntN(n - 1)
	}
	return o
}

var failures = []struct{ typ, msg string }{
	{"java.net.ConnectException", "Connection refused: erp.internal:443"},
	{"com.fasterxml.jackson.databind.exc.MismatchedInputException", "missing required field 'documentNumber'"},
	{"org.springframework.web.client.HttpServerErrorException", "503 Service Unavailable from target"},
	{"java.util.concurrent.TimeoutException", "no reply within 30000 ms"},
	{"javax.xml.bind.UnmarshalException", "unexpected element (uri:\"\", local:\"Invoice\")"},
}

// storedKind is how cell-ingest writes an OTLP span kind (convert.go).
var storedKind = map[string]string{
	"INTERNAL": "Internal", "SERVER": "Server", "CLIENT": "Client",
	"PRODUCER": "Producer", "CONSUMER": "Consumer",
}

var messagingSystems = []string{"kafka", "rabbitmq", "servicebus"}

// trace appends one trace of flow f starting at start to out.
func (g *gen) trace(f flow, start time.Time, out []ingest.SpanRow) []ingest.SpanRow {
	traceID := g.hex(32)
	env := g.env()
	o := g.outcome(f)
	messageID := g.hex(16)
	document := strconv.Itoa(100000 + g.rng.IntN(900000))
	system := messagingSystems[f.Index%len(messagingSystems)]
	correlation := g.uuid()
	tenant := fmt.Sprintf("tenant-%04d", 1+f.Index%37)

	parent := ""
	at := start
	for i, h := range f.Hops {
		res := g.resource(h.Service, env)
		entryID := g.hex(16)
		entryStart := at
		var steps time.Duration
		failed := o.failAt == i
		fail := failures[g.rng.IntN(len(failures))]

		attrs := map[string]string{"message.id": messageID, "document.number": document}
		switch h.EntryKind {
		case "SERVER":
			attrs["http.request.method"] = "POST"
			attrs["url.path"] = "/" + f.Domain
			attrs["http.response.status_code"] = "202"
			attrs["client.address"] = fmt.Sprintf("10.20.%d.%d", f.Index%250, 10+g.rng.IntN(200))
			attrs["url.full"] = fmt.Sprintf("https://api.example.internal/%s/v2/inbound?document=%s&tenant=%s&trace=%s", f.Domain, document, tenant, correlation)
			attrs["user_agent.original"] = userAgents[f.Index%len(userAgents)]
			attrs["http.request.body.size"] = strconv.Itoa(2000 + g.rng.IntN(60000))
			if failed {
				attrs["http.response.status_code"] = "500"
			}
		case "CONSUMER":
			attrs["messaging.system"] = system
			attrs["messaging.operation.type"] = "process"
			attrs["messaging.destination.name"] = f.Hops[i-1].Messaging
			attrs["messaging.message.id"] = messageID
			attrs["messaging.message.body.size"] = strconv.Itoa(800 + g.rng.IntN(40000))
		}
		switch h.Service {
		case esbGateway, esbRouter:
			attrs["integration.flow"] = f.FlowKey
		case b2bHub:
			// The anchor an include-descendants integration selects on,
			// as on a customer cell: the service and the route.
			attrs["http.route"] = f.FlowKey
			attrs["partner.id"] = fmt.Sprintf("P-%04d", 1000+f.Index)
			attrs["edi.message_type"] = "INVOIC"
		}
		g.common(attrs, h.Service, f.Domain, correlation, tenant, true)

		// Steps under the entry span.
		cursor := entryStart.Add(g.dur(2 * time.Millisecond))
		for si, step := range h.Steps {
			d := g.dur(15 * time.Millisecond)
			row := g.span(traceID, entryID, step, "INTERNAL", h.Service, res, cursor, d)
			row.SpanAttributes = map[string]string{"step": step, "message.id": messageID, "record.count": strconv.Itoa(1 + g.rng.IntN(50))}
			g.common(row.SpanAttributes, h.Service, f.Domain, correlation, tenant, false)
			if failed && si == len(h.Steps)-1 {
				g.fail(&row, fail.typ, fail.msg)
			}
			out = append(out, row)
			cursor = cursor.Add(d)
			steps += d
		}

		// The hand-off: a message to the next hop or the call out.
		var handoff *ingest.SpanRow
		if !failed {
			d := g.dur(8 * time.Millisecond)
			var row ingest.SpanRow
			if i < len(f.Hops)-1 && h.Messaging != "" {
				row = g.span(traceID, entryID, "publish "+h.Messaging, "PRODUCER", h.Service, res, cursor, d)
				row.SpanAttributes = map[string]string{
					"messaging.system": system, "messaging.operation.type": "publish",
					"messaging.destination.name": h.Messaging, "messaging.message.id": messageID,
				}
			} else {
				target := "erp.internal"
				if i < len(f.Hops)-1 {
					target = f.Hops[i+1].Service
				}
				row = g.span(traceID, entryID, "POST", "CLIENT", h.Service, res, cursor, d)
				row.SpanAttributes = map[string]string{
					"http.request.method": "POST", "server.address": target,
					"url.full": "https://" + target + "/api/" + f.Domain, "http.response.status_code": "200",
				}
			}
			g.common(row.SpanAttributes, h.Service, f.Domain, correlation, tenant, true)
			handoff = &row
			cursor = cursor.Add(d)
			steps += d
		}

		entry := g.span(traceID, parent, h.EntryName, h.EntryKind, h.Service, res, entryStart, steps+g.dur(3*time.Millisecond))
		entry.SpanID = entryID
		entry.SpanAttributes = attrs
		if failed {
			g.fail(&entry, fail.typ, fail.msg)
		}
		out = append(out, entry)
		if handoff != nil {
			out = append(out, *handoff)
		}

		if failed || o.lostAt == i || handoff == nil {
			break
		}
		parent = handoff.SpanID
		at = handoff.Timestamp.Add(g.dur(20 * time.Millisecond))
		if h.Messaging != "" {
			at = at.Add(g.dur(150 * time.Millisecond))
		}
		if o.delayAt == i {
			at = at.Add(time.Duration(5+g.rng.IntN(85)) * time.Minute)
		}
	}
	return out
}

var userAgents = []string{
	"Apache-HttpClient/4.5.14 (Java/17.0.9) integration-gateway/3.12.1 (+https://example.internal/gateway)",
	"Mozilla/5.0 (compatible; PartnerConnector/2.4; +https://partners.example.com/connector) Java/11.0.21",
	"okhttp/4.12.0 b2b-edge/1.9.4 (linux; amd64; region=eu-north-1)",
}

// common adds what instrumented integration code records on every span:
// where in the code it ran, on which thread, for which tenant and
// correlation id, and for entry and hand-off spans the payload's hash and
// a request id. Customer cells carry maps of around 650 bytes a row, and
// a read that opens the map pays for every byte of it, so an estate with
// small maps hides that cost.
func (g *gen) common(m map[string]string, service, domain, correlation, tenant string, payload bool) {
	if g.lean {
		return
	}
	m["correlation.id"] = correlation
	m["tenant.id"] = tenant
	m["thread.name"] = fmt.Sprintf("integration-worker-pool-%d-thread-%d", 1+g.rng.IntN(4), 1+g.rng.IntN(32))
	m["code.namespace"] = "com.example.integration." + domain + ".inbound." + strings.ReplaceAll(service, "-", "")
	m["code.function"] = "handle" + title(domain) + "Document"
	m["app.flow.version"] = "2024.11." + strconv.Itoa(len(service)%9)
	m["app.node"] = fmt.Sprintf("%s-%d", service, g.rng.IntN(3))
	m["app.session.id"] = g.uuid()
	m["baggage"] = "tenant=" + tenant + ",correlation=" + correlation + ",origin=" + domain + "-gateway,priority=normal"
	m["app.checkpoint.store"] = "jdbc:postgresql://db-" + domain + ".example.internal:5432/" + domain + "_integration"
	if !payload {
		m["app.mapping.profile"] = domain + "-inbound-to-canonical-v3/" + service + "/rules.xslt"
		m["app.input.digest"] = g.hex(40)
	}
	if payload {
		m["app.request.id"] = g.hex(32)
		m["app.payload.sha256"] = g.hex(64)
		m["app.payload.content_type"] = "application/vnd.example." + domain + "+json; version=3; charset=utf-8"
	}
}

func (g *gen) uuid() string {
	h := g.hex(32)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func (g *gen) span(traceID, parent, name, kind, service string, res map[string]string, at time.Time, d time.Duration) ingest.SpanRow {
	return ingest.SpanRow{
		Timestamp:          at,
		TraceID:            traceID,
		SpanID:             g.hex(16),
		ParentSpanID:       parent,
		SpanName:           name,
		SpanKind:           storedKind[kind],
		ServiceName:        service,
		ServiceNamespace:   res["service.namespace"],
		OrganizationID:     g.org,
		ResourceAttributes: res,
		DurationNs:         uint64(d),
		StatusCode:         "Unset",
	}
}

func (g *gen) fail(row *ingest.SpanRow, typ, msg string) {
	row.StatusCode = "Error"
	row.StatusMessage = msg
	end := row.Timestamp.Add(time.Duration(row.DurationNs))
	row.EventsTimestamp = []time.Time{end}
	row.EventsName = []string{"exception"}
	row.EventsAttributes = []map[string]string{{
		"exception.type":       typ,
		"exception.message":    msg,
		"exception.stacktrace": typ + ": " + msg + "\n\tat com.example.integration.Handler.handle(Handler.java:88)\n\tat com.example.integration.Worker.run(Worker.java:41)",
	}}
	row.EventsTotal = 1
}
