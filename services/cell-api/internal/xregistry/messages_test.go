// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package xregistry

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func messageSummary(ms []Message) string {
	var out []string
	for _, m := range ms {
		out = append(out, fmt.Sprintf("%s/%s [%s] %s/%s@%s %v", m.Group, m.ID, m.Type, m.SchemaGroup, m.Schema, m.Version, m.Destinations))
	}
	return strings.Join(out, "\n")
}

// The definitions of a document: the type is the envelope's, or the id when
// the envelope is CloudEvents and gives none; a schema is named by xid or by
// an address; what a definition leaves out is its base's; and an endpoint
// says where the messages of its groups go.
func TestMessageDefinitions(t *testing.T) {
	doc := `{"specversion":"1.0-rc4","schemagroups":{},
	"messagegroups":{
	  "orders":{"envelope":"CloudEvents/1.0","messages":{
	    "created":{"name":"Order created","envelopemetadata":{"type":{"value":"com.example.order.created","required":true}},"dataschemaxid":"/schemagroups/shop/schemas/Order"},
	    "com.example.order.cancelled":{"dataschemauri":"https://inside.internal/reg/schemagroups/shop/schemas/Order/versions/2$details"},
	    "templated":{"envelopemetadata":{"type":{"value":"com.example.{kind}"}},"dataschemaxid":"/schemagroups/shop/schemas/Order"},
	    "elsewhere":{"dataschemauri":"https://other.example/order.json"},
	    "no-schema":{}}},
	  "kafka":{"protocol":"KAFKA","messages":{
	    "created":{"basemessage":"/messagegroups/orders/messages/created","protocoloptions":{"topic":"orders-direct"}},
	    "plain":{"dataschemaxid":"/schemagroups/shop/schemas/Parcel"},
	    "loop":{"basemessage":"/messagegroups/kafka/messages/loop2"},
	    "loop2":{"basemessage":"/messagegroups/kafka/messages/loop"},
	    "odd":{"envelopemetadata":4}}}},
	"endpoints":{
	  "parcels":{"usage":["producer"],"protocol":"KAFKA","protocoloptions":{"topic":"parcels"},"messagegroups":["/messagegroups/kafka"]},
	  "subscriptions":{"usage":["subscriber"],"protocol":"KAFKA","protocoloptions":{"topic":"never"},"messagegroups":["/messagegroups/kafka"]},
	  "bus":{"usage":["consumer"],"protocol":"AMQP/1.0","protocoloptions":{"endpoints":[{"uri":"amqps://bus.example/invoices"}]},
	    "messages":{"invoice":{"dataschemaxid":"/schemagroups/shop/schemas/Invoice/versions/1"}}},
	  "odd":7}}`
	got, err := NewClient(false).ReadDocument(context.Background(), []byte(doc), Source{})
	if err != nil {
		t.Fatal(err)
	}
	const want = `bus/invoice [] shop/Invoice@1 [invoices]
kafka/created [com.example.order.created] shop/Order@ [orders-direct parcels]
kafka/plain [] shop/Parcel@ [parcels]
orders/com.example.order.cancelled [com.example.order.cancelled] shop/Order@2 []
orders/created [com.example.order.created] shop/Order@ []`
	if g := messageSummary(got.Messages); g != want {
		t.Errorf("got\n%s\nwant\n%s", g, want)
	}
	if p := strings.Join(got.Problems, "; "); p != "1 message groups and endpoints are not what the specification says; 1 message definitions are not what the specification says" {
		t.Errorf("problems: %s", p)
	}
}

// From the API: read group by group, none when the registry has no message
// model, and a failure there leaves the schemas as they were read.
func TestMessageDefinitionsFromAPI(t *testing.T) {
	for name, c := range map[string]struct {
		messages, want, problem string
		known                   bool
	}{
		"no model": {"", "", "", true},
		"broken":   {"broken", "", "message definitions could not be read", false},
		"read":     {`{"a.b":{"envelope":"CloudEvents/1.0","dataschemaxid":"/schemagroups/shop/schemas/Order"}}`, "shop/a.b [a.b] shop/Order@ []", "", true},
	} {
		for _, plain := range []bool{false, true} {
			s := newStub(t)
			s.messages, s.plain = c.messages, plain
			got, err := NewClient(false).Read(context.Background(), Source{URL: s.URL + "/reg"}, changed)
			if err != nil || len(got.Versions) != 4 {
				t.Fatalf("%s: %d versions, %v", name, len(got.Versions), err)
			}
			if g := messageSummary(got.Messages); g != c.want || (got.Messages != nil) != c.known {
				t.Errorf("%s: %q known %v", name, g, got.Messages != nil)
			}
			if p := strings.Join(got.Problems, "; "); (c.problem == "") != (p == "") || !strings.Contains(p, c.problem) {
				t.Errorf("%s: problems %q", name, p)
			}
		}
	}
}
