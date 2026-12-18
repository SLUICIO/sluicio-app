// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package schemas

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

func TestDiscoveryNormalize(t *testing.T) {
	d, err := Discovery{
		Attributes: []DiscoveryAttribute{
			{Key: " type ", Services: []string{"orders", " orders ", ""}, Kinds: []string{"client", "consumer"}},
			{Key: "cloudevents.event_type"},
		},
		Aliases: map[string]string{" OrderCreated ": "order.created"},
	}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	want := Discovery{
		Attributes: []DiscoveryAttribute{
			{Key: "type", Services: []string{"orders"}, Kinds: []string{"consumer", "client"}},
			{Key: "cloudevents.event_type", Kinds: []string{"consumer", "producer"}},
		},
		Aliases: map[string]string{"ordercreated": "order.created"},
	}
	if !reflect.DeepEqual(d, want) {
		t.Errorf("got %+v, want %+v", d, want)
	}
	for name, bad := range map[string]Discovery{
		"no key":       {Attributes: []DiscoveryAttribute{{Key: " "}}},
		"a quote":      {Attributes: []DiscoveryAttribute{{Key: "a'b"}}},
		"twice":        {Attributes: []DiscoveryAttribute{{Key: "type"}, {Key: "type"}}},
		"unknown kind": {Attributes: []DiscoveryAttribute{{Key: "type", Kinds: []string{"queue"}}}},
		"empty alias":  {Aliases: map[string]string{"x": " "}},
		"long alias":   {Aliases: map[string]string{"x": strings.Repeat("y", store.MaxSchemaValueLen+1)}},
	} {
		if _, err := bad.Normalize(); !errors.Is(err, ErrValidation) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestDiscoveryCovers(t *testing.T) {
	d := Discovery{Attributes: []DiscoveryAttribute{
		{Key: "type", Services: []string{"orders"}, Kinds: []string{"consumer"}},
		{Key: "event", Kinds: []string{"producer", "internal"}},
	}}
	for _, c := range []struct {
		attribute, service, kind string
		want                     bool
	}{
		{"type", "orders", "consumer", true},
		{"type", "orders", "producer", false},
		{"type", "billing", "consumer", false},
		{"event", "billing", "internal", true},
		{"other", "orders", "consumer", false},
	} {
		if got := d.Covers(c.attribute, c.service, c.kind); got != c.want {
			t.Errorf("Covers(%s, %s, %s) = %v", c.attribute, c.service, c.kind, got)
		}
	}
}

func TestPreviewJoinsAliases(t *testing.T) {
	d := Discovery{Aliases: map[string]string{"ordercreated": "order.created"}}
	got := d.Preview([]store.SchemaValue{
		{Attribute: "type", Value: "invoice.sent", ServiceName: "billing", SpanKind: "producer", Spans: 5},
		{Attribute: "type", Value: "OrderCreated", ServiceName: "shop", SpanKind: "client", Spans: 4},
		{Attribute: "type", Value: "order.created", ServiceName: "erp", SpanKind: "server", Spans: 3},
		{Attribute: "type", Value: "order.created", ServiceName: "erp", SpanKind: "internal", Spans: 1},
	})
	want := []PreviewValue{
		{Name: "order.created", Attribute: "type", Values: []string{"OrderCreated"}, Spans: 8,
			Services: []string{"erp", "shop"}, Directions: []Direction{DirectionIn, DirectionOut, DirectionHandles}},
		{Name: "invoice.sent", Attribute: "type", Spans: 5, Services: []string{"billing"}, Directions: []Direction{DirectionOut}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

// fakeDiscovery is the job's store and its telemetry in one.
type fakeDiscovery struct {
	state   DiscoveryState
	marks   map[string]time.Time
	known   map[string][]string
	reads   [][2]time.Time
	asked   [][]store.SchemaAttribute
	firsts  []bool
	failFor string
}

func (f *fakeDiscovery) GetDiscovery(context.Context, uuid.UUID) (DiscoveryState, error) {
	return f.state, nil
}
func (f *fakeDiscovery) DiscoveryMarks(context.Context, uuid.UUID) (map[string]time.Time, error) {
	return f.marks, nil
}
func (f *fakeDiscovery) KnownValues(context.Context, uuid.UUID, []string) (map[string][]string, error) {
	return f.known, nil
}
func (f *fakeDiscovery) RecordSightings(_ context.Context, _ uuid.UUID, _ DiscoveryState, _ []store.SchemaValue, until time.Time) ([]string, error) {
	f.marks[discoveryMark] = until
	return nil, nil
}
func (f *fakeDiscovery) RecordSliceSightings(_ context.Context, _, _ uuid.UUID, _ DiscoveryState, mark string, first bool, _ []store.SchemaValue, until time.Time) error {
	f.marks[mark] = until
	f.firsts = append(f.firsts, first)
	return nil
}
func (f *fakeDiscovery) SchemaValues(_ context.Context, attrs []store.SchemaAttribute, sl *store.IntegrationSlice, from, to time.Time) ([]store.SchemaValue, error) {
	if sl != nil && sl.Key == f.failFor {
		return nil, errors.New("too much memory")
	}
	if sl == nil {
		f.reads = append(f.reads, [2]time.Time{from, to})
		f.asked = append(f.asked, attrs)
	}
	return nil, nil
}

func TestPassReadsOnlyWhatArrived(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	f := &fakeDiscovery{marks: map[string]time.Time{}}
	sliced, broken := uuid.New(), uuid.New()
	f.failFor = broken.String()
	d := &Discoverer{CH: f, Store: f, Org: uuid.New(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		now: func() time.Time { return now },
		Slices: func(context.Context) ([]Slice, error) {
			return []Slice{{ID: broken, Services: []string{"a"}}, {ID: sliced, Services: []string{"a"}}}, nil
		}}

	if err := d.Pass(t.Context()); err != nil || len(f.reads) != 0 {
		t.Fatalf("without a setting nothing is read: %v, %v", f.reads, err)
	}

	f.state.Config.Attributes = []DiscoveryAttribute{{Key: "type", Kinds: []string{"consumer"}}}
	if err := d.Pass(t.Context()); err == nil {
		t.Error("a slice that cannot be read is reported")
	}
	if len(f.reads) != 7 || !f.reads[0][0].Equal(now.Add(-DiscoveryBackfill)) || !f.reads[6][1].Equal(now) {
		t.Fatalf("the first pass reads seven days, a day at a time: %v", f.reads)
	}
	for i := 1; i < len(f.reads); i++ {
		if !f.reads[i][0].Equal(f.reads[i-1][1]) {
			t.Errorf("a gap between %v and %v", f.reads[i-1], f.reads[i])
		}
	}
	if len(f.firsts) != 7 || !f.firsts[0] || f.firsts[1] {
		t.Errorf("the other slice was read after the broken one, and only its first step replaces: %v", f.firsts)
	}

	f.reads, f.firsts = nil, nil
	f.failFor = ""
	prev := now
	now = now.Add(5 * time.Minute)
	if err := d.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(f.reads) != 1 || !f.reads[0][0].Equal(prev.Add(-discoveryOverlap)) {
		t.Errorf("the next pass reads from the mark, with the overlap: %v", f.reads)
	}

	// At the limit, only the values already followed are read.
	f.asked = nil
	f.state.Stopped = map[string]StoppedAttribute{"type": {Over: 3}}
	f.known = map[string][]string{"type": {"order.created"}}
	if err := d.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.asked[0][0].OnlyValues; !reflect.DeepEqual(got, []string{"order.created"}) {
		t.Errorf("a stopped attribute still reads %v", got)
	}
}
