// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// A flow whose trace stops (#53), in the full estate:
//
//	shipping-planner ──shipments.booked──┄┄▶ carrier-gateway ──HTTP──▶ carrier
//	      trace 1: shipment.planned in,         trace 2: shipment.booked in,
//	               shipment.booked out                   CarrierLabel out
//
// The queue between them is an older one that drops the trace context, so
// only the message type, the queue and the message id are on both sides:
// what the schema topology assumes a dependency from.

package main

import (
	"fmt"
	mrand "math/rand"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

func brokenTraceScenario(rng *mrand.Rand) []serviceSpans {
	const queue = "shipments.booked"
	env := demoEnvironment(rng)
	planTrace, carrierTrace := randomID(16), randomID(16)
	shipment := fmt.Sprintf("SHP-%06d", rng.Intn(999999))
	messageID := fmt.Sprintf("%x", randomID(16))
	receiveID, consumeID := randomID(8), randomID(8)

	callEnd := time.Now().UTC()
	callStart := callEnd.Add(-ms(rng, 60, 240))
	consumeStart := callStart.Add(-ms(rng, 2, 8))
	publishEnd := consumeStart.Add(-ms(rng, 5, 60))
	publishStart := publishEnd.Add(-ms(rng, 2, 10))
	receiveStart := publishStart.Add(-ms(rng, 10, 40))

	message := func(destination, operation, messageType string, more ...*commonpb.KeyValue) []*commonpb.KeyValue {
		return append([]*commonpb.KeyValue{
			stringAttr("messaging.system", "jms"),
			stringAttr("messaging.destination.name", destination),
			stringAttr("messaging.operation.type", operation),
			stringAttr(messageTypeKey, messageType),
			stringAttr("shipment.id", shipment),
		}, more...)
	}
	return []serviceSpans{
		{serviceName: "shipping-planner", serviceNamespace: "production", environment: env, spans: []*tracepb.Span{
			spanAt(planTrace, receiveID, nil, "shipments.planned process", tracepb.Span_SPAN_KIND_CONSUMER, receiveStart, publishEnd.Add(time.Millisecond),
				message("shipments.planned", "process", "shipment.planned", ioAttrs("input", "queue", "jms", "shipments.planned")...)),
			spanAt(planTrace, randomID(8), receiveID, queue+" publish", tracepb.Span_SPAN_KIND_PRODUCER, publishStart, publishEnd,
				message(queue, "publish", "shipment.booked", append(ioAttrs("output", "queue", "jms", queue), stringAttr("messaging.message.id", messageID))...)),
		}},
		{serviceName: "carrier-gateway", serviceNamespace: "production", environment: env, spans: []*tracepb.Span{
			spanAt(carrierTrace, consumeID, nil, queue+" process", tracepb.Span_SPAN_KIND_CONSUMER, consumeStart, callEnd.Add(time.Millisecond),
				message(queue, "process", "shipment.booked", append(ioAttrs("input", "queue", "jms", queue), stringAttr("messaging.message.id", messageID))...)),
			spanAt(carrierTrace, randomID(8), consumeID, "POST /labels", tracepb.Span_SPAN_KIND_CLIENT, callStart, callEnd,
				append([]*commonpb.KeyValue{
					stringAttr("http.request.method", "POST"),
					stringAttr("url.full", "https://api.carrier.example.com/labels"),
					intAttr("http.response.status_code", 201),
					stringAttr(messageTypeKey, "CarrierLabel"),
					stringAttr("shipment.id", shipment),
				}, ioAttrs("output", "http", "https", "api.carrier.example.com/labels")...)),
		}},
	}
}
