// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package schemas

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

var flowHour = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

// sp is a span of service, "id<parent kind value"; kind and value are left
// out for a span that carries no message type.
func sp(service, spec string) store.SchemaSpan {
	head, rest, _ := strings.Cut(spec, " ")
	s := store.SchemaSpan{ServiceName: service, SpanKind: "internal", Timestamp: flowHour.Add(time.Minute)}
	fmt.Sscanf(head, "%d<%d", &s.Span, &s.Parent)
	if kind, value, ok := strings.Cut(rest, " "); ok {
		s.SpanKind, s.Value, s.Attribute, s.Environment = kind, value, "type", "prod"
	}
	return s
}

func linked(s store.SchemaSpan, refs ...string) store.SchemaSpan {
	for _, r := range refs {
		trace, span, _ := strings.Cut(r, "/")
		s.LinkTraces, s.LinkSpans = append(s.LinkTraces, trace), append(s.LinkSpans, span)
	}
	return s
}

// said renders the pairs as "relation service:A > service:B xN".
func (f *Flow) said() []string {
	out := []string{}
	for k, t := range f.pairs {
		out = append(out, fmt.Sprintf("%s %s:%s > %s:%s x%d", k.relation, k.from.service, k.from.value, k.to.service, k.to.value, t.spans))
	}
	slices.Sort(out)
	return out
}

func TestFlowFollowsTheSpans(t *testing.T) {
	names := Discovery{Aliases: map[string]string{"ordercreated": "order.created"}}
	for name, c := range map[string]struct {
		traces [][]store.SchemaSpan
		links  []store.LinkedSchemaSpan
		want   []string
	}{
		"received A, sent B and E": {
			traces: [][]store.SchemaSpan{{sp("a", "1<0 consumer A"), sp("a", "2<1"), sp("a", "3<2 producer B"), sp("a", "4<1 client E")}},
			want:   []string{"step a:A > a:B x1", "step a:A > a:E x1"},
		},
		"two messages in one trace stay apart": {
			traces: [][]store.SchemaSpan{{
				sp("a", "9<0"),
				sp("a", "1<9 consumer A"), sp("a", "2<1 producer B"),
				sp("a", "3<9 consumer C"), sp("a", "4<3 producer D"),
			}},
			want: []string{"step a:A > a:B x1", "step a:C > a:D x1"},
		},
		"both in the trace and neither above the other": {
			traces: [][]store.SchemaSpan{{sp("a", "9<0"), sp("a", "1<9 consumer A"), sp("a", "2<9 producer B")}},
			want:   []string{},
		},
		"the nearest one received counts": {
			traces: [][]store.SchemaSpan{{sp("a", "1<0 consumer A"), sp("a", "2<1 server C"), sp("a", "3<2 producer B")}},
			want:   []string{"step a:C > a:B x1"},
		},
		"what another service did in between is its own": {
			traces: [][]store.SchemaSpan{{sp("a", "1<0 consumer A"), sp("b", "2<1"), sp("a", "3<2 producer B")}},
			want:   []string{},
		},
		"a trace joins the sender and the receiver": {
			traces: [][]store.SchemaSpan{{sp("a", "1<0 producer OrderCreated"), sp("broker", "2<1"), sp("c", "3<2 consumer order.created"), sp("c", "4<3 consumer order.created")}},
			want:   []string{"handoff a:OrderCreated > c:order.created x2"},
		},
		"the context of the span around the send": {
			traces: [][]store.SchemaSpan{{sp("a", "9<0"), sp("a", "1<9 producer B"), sp("c", "2<9 consumer B")}},
			want:   []string{"handoff a:B > c:B x1"},
		},
		"and not when two services sent it": {
			traces: [][]store.SchemaSpan{{sp("a", "9<0"), sp("a", "1<9 producer B"), sp("d", "3<9 producer B"), sp("c", "2<9 consumer B")}},
			want:   []string{},
		},
		"a batch that links to what it received": {
			traces: [][]store.SchemaSpan{{linked(sp("a", "5<0"), "t1/s1", "t2/s1"), sp("a", "6<5 producer B")}},
			links: []store.LinkedSchemaSpan{
				{TraceID: "t1", SpanID: "s1", ServiceName: "a", SpanKind: "consumer", Attribute: "type", Value: "A"},
				{TraceID: "t2", SpanID: "s1", ServiceName: "a", SpanKind: "consumer", Attribute: "type", Value: "C"},
				{TraceID: "t2", SpanID: "s2", ServiceName: "a", SpanKind: "consumer", Attribute: "type", Value: "D"},
			},
			want: []string{"step a:A > a:B x1", "step a:C > a:B x1"},
		},
		"a receiver that links to the sender": {
			traces: [][]store.SchemaSpan{{linked(sp("c", "1<0 consumer B"), "t1/s1")}},
			links: []store.LinkedSchemaSpan{
				{TraceID: "t1", SpanID: "s1", ServiceName: "a", SpanKind: "producer", Attribute: "type", Value: "B"},
				{TraceID: "t1", SpanID: "s2", ServiceName: "d", SpanKind: "producer", Attribute: "type", Value: "B"},
			},
			want: []string{"handoff a:B > c:B x1"},
		},
		"a link that leads nowhere": {
			traces: [][]store.SchemaSpan{{linked(sp("c", "1<0 consumer B"), "t1/s9")}},
			want:   []string{},
		},
		"spans that are each other's parent": {
			traces: [][]store.SchemaSpan{{sp("a", "1<2 producer B"), sp("a", "2<1")}},
			want:   []string{},
		},
		"handles is not a direction": {
			traces: [][]store.SchemaSpan{{sp("a", "1<0 internal A"), sp("a", "2<1 producer B")}},
			want:   []string{},
		},
	} {
		f := NewFlow(flowHour, flowHour.Add(time.Hour), names.NameFor)
		for _, tr := range c.traces {
			f.AddTrace(tr)
		}
		f.ResolveLinks(c.links)
		if got := f.said(); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
	}
}

// The hour before is read so causes can be followed into it, and is
// counted by its own read.
func TestFlowCountsItsOwnHour(t *testing.T) {
	received, sent := sp("a", "1<0 consumer A"), sp("a", "2<1 producer B")
	received.Timestamp = flowHour.Add(-time.Minute)
	count := func(from time.Time) (traffic int, pairs []string) {
		f := NewFlow(from, from.Add(time.Hour), Discovery{}.NameFor)
		f.AddTrace([]store.SchemaSpan{received, sent})
		return len(f.traffic), f.said()
	}
	if n, pairs := count(flowHour.Add(-time.Hour)); n != 1 || len(pairs) != 0 {
		t.Errorf("the hour it was received in: %d, %v", n, pairs)
	}
	if n, pairs := count(flowHour); n != 1 || len(pairs) != 1 {
		t.Errorf("the hour it was sent in: %d, %v", n, pairs)
	}
}

func TestFlowFoldsMadeUpDestinations(t *testing.T) {
	f := NewFlow(flowHour, flowHour.Add(time.Hour), Discovery{}.NameFor)
	for i := range maxDestinations + 5 {
		s := sp("a", "1<0 producer B")
		s.Destination = fmt.Sprintf("q-%02d", i)
		f.AddTrace([]store.SchemaSpan{s})
	}
	f.foldDestinations()
	var total, unnamed uint64
	for k, v := range f.traffic {
		total += v.spans
		if k.destination == "" {
			unnamed = v.spans
		}
	}
	if len(f.traffic) != maxDestinations+1 || total != maxDestinations+5 || unnamed != 5 {
		t.Errorf("%d destinations, %d spans, %d without one", len(f.traffic), total, unnamed)
	}
}
