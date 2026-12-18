// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The schema catalogue is filled from the attribute that names a message's
// type, so which service sends and receives which type is asserted.

package main

import (
	"bytes"
	mrand "math/rand"
	"reflect"
	"testing"

	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

// messageTypes returns every type the traces of a scenario name under key,
// as "service out type" and "service in type".
func messageTypes(scenario func(*mrand.Rand) []serviceSpans, key string) map[string]bool {
	out := map[string]bool{}
	rng := mrand.New(mrand.NewSource(3))
	for range 300 {
		for _, ss := range scenario(rng) {
			for _, sp := range ss.spans {
				v := attr(sp.Attributes, key)
				if v == "" {
					continue
				}
				switch sp.Kind {
				case tracepb.Span_SPAN_KIND_PRODUCER, tracepb.Span_SPAN_KIND_CLIENT:
					out[ss.serviceName+" out "+v] = true
				case tracepb.Span_SPAN_KIND_CONSUMER:
					out[ss.serviceName+" in "+v] = true
				}
			}
		}
	}
	return out
}

func TestMessageTypes(t *testing.T) {
	set := func(ss ...string) map[string]bool {
		m := map[string]bool{}
		for _, s := range ss {
			m[s] = true
		}
		return m
	}
	for _, c := range []struct {
		name     string
		scenario func(*mrand.Rand) []serviceSpans
		key      string
		want     map[string]bool
	}{
		{"demo orders", orderSyncScenario, messageTypeKey, set(
			"webshop-orders out order.created", "erp-order-sync in order.created", "erp-order-sync out SalesOrder")},
		{"demo invoices", invoiceDistributionScenario, messageTypeKey, set(
			"invoice-intake out invoice.received", "invoice-router in invoice.received", "invoice-router out invoice.validated",
			"erp-invoice-adapter in invoice.validated", "erp-invoice-adapter out SupplierInvoice", "invoice-archiver in invoice.validated")},
		// The same type under two names, which an alias joins.
		{"orders", orderFlowScenario, messageTypeKey, set(
			"order-intake out OrderCreated", "order-fulfillment in order.created", "order-fulfillment out SalesOrder")},
		{"a trace that stops", brokenTraceScenario, messageTypeKey, set(
			"shipping-planner in shipment.planned", "shipping-planner out shipment.booked",
			"carrier-gateway in shipment.booked", "carrier-gateway out CarrierLabel")},
		// Another attribute, one gateway that sends several types.
		{"edi", ediGatewayScenario, "edi.message_type", set(
			"b2b-gateway out ORDERS", "b2b-gateway out INVOIC", "b2b-gateway out DESADV",
			"order-validator in ORDERS", "invoice-matcher in INVOIC", "despatch-notifier in DESADV",
			"order-validator out ORDERS", "invoice-matcher out INVOIC", "despatch-notifier out DESADV")},
	} {
		if got := messageTypes(c.scenario, c.key); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %v\nwant %v", c.name, got, c.want)
		}
	}
}

// The schema topology has a dependency to assume only where no trace joins
// the two services, with the queue and the message id to say why.
func TestBrokenTraceIsBroken(t *testing.T) {
	rng := mrand.New(mrand.NewSource(3))
	for range 50 {
		got := brokenTraceScenario(rng)
		if len(got) != 2 || got[0].environment != got[1].environment {
			t.Fatalf("two services in one environment: %+v", got)
		}
		sent, received := got[0].spans[1], got[1].spans[0]
		if bytes.Equal(sent.TraceId, received.TraceId) || len(received.ParentSpanId) != 0 || len(received.Links) != 0 {
			t.Fatal("a trace or a link joins the two")
		}
		for _, key := range []string{messageTypeKey, "messaging.destination.name", "messaging.message.id"} {
			if v := attr(sent.Attributes, key); v == "" || v != attr(received.Attributes, key) {
				t.Errorf("%s: %q and %q", key, v, attr(received.Attributes, key))
			}
		}
		if received.StartTimeUnixNano <= sent.EndTimeUnixNano {
			t.Error("received before it was sent")
		}
	}
}
