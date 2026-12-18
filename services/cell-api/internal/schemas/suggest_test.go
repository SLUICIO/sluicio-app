// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package schemas

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

func TestSuggest(t *testing.T) {
	order, order1, parcel, invoice, blank, mine := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	def := func(typ string, id uuid.UUID, name, version string, change ...func(*Definition)) Definition {
		d := Definition{Registry: "contracts", Message: typ, Type: typ, SchemaID: id, Schema: name, Version: version, Family: "shop/" + name, ByName: true}
		for _, c := range change {
			c(&d)
		}
		return d
	}
	through := func(q ...string) func(*Definition) { return func(d *Definition) { d.Destinations = q } }
	pinned := func(d *Definition) { d.Pinned, d.ByName = true, false }
	defs := []Definition{
		def("order.created", order, "Order", "2", through("orders")),
		def("order.old", order1, "Order", "1", pinned),
		def("parcel.sent", parcel, "Parcel", "1", through("shared")),
		def("invoice.sent", invoice, "Invoice", "1", through("shared")),
		def("twice", parcel, "Parcel", "1"), def("twice", invoice, "Invoice", "1"),
		def("", parcel, "Parcel", "1", through("parcels")),
	}
	k := known{
		named: map[string]namedSchema{
			"order.created": {id: blank, blank: true}, "parcel.sent": {}, "invoice.sent": {id: mine}, "order.old": {id: order},
			// "deleted" is absent: somebody deleted it.
		},
		family:   map[uuid.UUID]string{order: "shop/Order", order1: "shop/Order", parcel: "shop/Parcel", invoice: "shop/Invoice"},
		links:    map[string][]SchemaLink{},
		services: map[string]bool{"shop": true, "erp": true},
	}
	link := func(svc string, id uuid.UUID, dir Direction) {
		k.links[svc] = append(k.links[svc], SchemaLink{SchemaID: id, Link: Link{Direction: dir}})
	}
	row := func(attr, value, svc, kind string) store.SchemaValue {
		return store.SchemaValue{Attribute: attr, Value: value, ServiceName: svc, SpanKind: kind, Spans: 2}
	}
	const ev, dest = eventTypeKey, "messaging.destination.name"
	reads := Discovery{Attributes: []DiscoveryAttribute{{Key: ev, Kinds: defaultKinds}}}
	aliased := reads
	aliased.Aliases = map[string]string{"order.created": "Purchase"}
	check := func(what string, d Discovery, rows []store.SchemaValue, want ...string) {
		t.Helper()
		got := []string{}
		for _, s := range d.suggest(defs, k, rows) {
			if s.Alias {
				got = append(got, fmt.Sprintf("%s is %s on %s %d", s.Value, s.Schema, strings.Join(s.Services, "+"), s.Spans))
			} else {
				got = append(got, fmt.Sprintf("%s %s %s %s", s.Service, s.Direction, s.Schema, s.Version))
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", what, got, want)
		}
	}
	both := []store.SchemaValue{row(ev, "order.created", "shop", "producer"), row(ev, "order.created", "erp", "consumer"), row(ev, "order.created", "erp", "consumer")}
	check("a type discovery reads is one question for every service", reads, both, "order.created is Order on erp+shop 6")
	check("one somebody has an alias for is settled", aliased, both)
	check("without discovery it is one per service", Discovery{}, both, "erp in Order 2", "shop out Order 2")
	check("a name with a schema of somebody's own, or the registry's already", reads,
		[]store.SchemaValue{row(ev, "invoice.sent", "shop", "producer"), row(ev, "order.old", "shop", "producer")})
	check("a name not seen before", reads, []store.SchemaValue{row(ev, "parcel.sent", "shop", "producer")}, "parcel.sent is Parcel on shop 2")
	delete(k.named, "parcel.sent")
	check("a name somebody deleted", reads, []store.SchemaValue{row(ev, "parcel.sent", "shop", "producer")})
	check("two definitions of one type, or one queue, tell nothing", Discovery{},
		[]store.SchemaValue{row(ev, "twice", "shop", "producer"), row(dest, "shared", "shop", "producer")})
	check("a queue with one kind of message", reads, []store.SchemaValue{row(dest, "parcels", "erp", "consumer")}, "erp in Parcel 1")
	check("a service the catalogue does not have, and a span that does neither", Discovery{Attributes: []DiscoveryAttribute{{Key: "t", Kinds: []string{"internal"}}}},
		[]store.SchemaValue{row(ev, "order.created", "new", "producer")})

	link("shop", order1, DirectionOut)
	link("erp", order, DirectionOut)
	check("another version is enough when the definition names none, the other direction is not", Discovery{}, both, "erp in Order 2")
	check("a definition that names a version means that one", Discovery{},
		[]store.SchemaValue{row(ev, "order.old", "shop", "producer"), row(ev, "order.old", "erp", "producer")}, "erp out Order 1")
}

// The read asks for what the registry defines and nothing else, and for the
// queue only where a span names no type.
func TestSuggestReads(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	defs := []Definition{{Type: "x", SchemaID: a, Destinations: []string{"q"}}, {SchemaID: b, Destinations: []string{"shared"}}, {Type: "y", SchemaID: a, Destinations: []string{"shared"}}}
	show := func(attrs []store.SchemaAttribute) string {
		var out []string
		for _, a := range attrs {
			out = append(out, fmt.Sprintf("%s%v%v-%v", a.Key, a.Kinds, a.OnlyValues, a.Without))
		}
		return strings.Join(out, " ")
	}
	d := Discovery{Attributes: []DiscoveryAttribute{{Key: "type", Kinds: []string{"server"}}}}
	if got := show(d.suggestAttributes(defs)); got != "type[server][x y]-[] cloudevents.event_type[consumer producer][x y]-[] "+
		"messaging.destination.name[consumer producer][q]-[cloudevents.event_type type] messaging.destination[consumer producer][q]-[cloudevents.event_type type]" {
		t.Error(got)
	}
	if got := (Discovery{}).suggestAttributes(nil); got != nil {
		t.Errorf("nothing defined: %v", got)
	}
	if fingerprint(defs, d) == fingerprint(defs[:2], d) || fingerprint(defs, d) == fingerprint(defs, Discovery{}) || fingerprint(defs, d) != fingerprint(defs, d) {
		t.Error("the fingerprint follows what is compared")
	}
}
