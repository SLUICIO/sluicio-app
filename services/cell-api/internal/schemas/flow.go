// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package schemas

import (
	"cmp"
	"slices"
	"time"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// Which schema led to which (#53), read from the spans of one hour at a
// time. A trace can hold several messages, so "in the same trace" says
// little: the pairing follows the spans from each message back to what
// caused it.

// What connects two sightings, as in schema_pairs.
const (
	relationStep    = "step"
	relationHandoff = "handoff"
	relationSameID  = "same_id"
)

// maxDestinations is how many queue names one sighting keeps per hour. A
// broker that makes up a name per message would otherwise fill the table.
const maxDestinations = 20

// sighting is the key of a schema_sightings row within an organization.
type sighting struct{ attribute, value, service, kind, environment string }

type trafficKey struct {
	sighting
	destination string
}

type pairKey struct {
	relation string
	from, to sighting
}

type tally struct {
	spans       uint64
	first, last time.Time
}

func (t *tally) add(at time.Time) {
	t.spans++
	if t.first.IsZero() || at.Before(t.first) {
		t.first = at
	}
	if at.After(t.last) {
		t.last = at
	}
}

// Flow is what the spans of one hour say: how often each sighting was
// seen, and which of them the spans connect.
type Flow struct {
	from, to time.Time
	nameFor  func(string) string
	traffic  map[trafficKey]*tally
	pairs    map[pairKey]*tally
	pending  []pendingLink
}

// pendingLink is a message whose cause is not above it in its own trace but
// may be what it, or a span above it in the same service, links to.
type pendingLink struct {
	relation string
	key      sighting
	at       time.Time
	// levels are the links to try, nearest span first.
	levels [][]linkRef
	// fallback is used when no link leads anywhere.
	fallback *sighting
}

type linkRef struct{ trace, span string }

// NewFlow collects the messages in [from, to). nameFor is the setting's
// Discovery.NameFor: two spellings of one schema are one schema.
func NewFlow(from, to time.Time, nameFor func(string) string) *Flow {
	return &Flow{from: from, to: to, nameFor: nameFor, traffic: map[trafficKey]*tally{}, pairs: map[pairKey]*tally{}}
}

func keyOf(s *store.SchemaSpan) sighting {
	return sighting{s.Attribute, s.Value, s.ServiceName, s.SpanKind, s.Environment}
}

func (f *Flow) pair(relation string, from, to sighting, at time.Time) {
	k := pairKey{relation, from, to}
	if f.pairs[k] == nil {
		f.pairs[k] = &tally{}
	}
	f.pairs[k].add(at)
}

// AddTrace adds one trace's spans.
func (f *Flow) AddTrace(spans []store.SchemaSpan) {
	index := make(map[uint64]int, len(spans))
	for i := range spans {
		index[spans[i].Span] = i
	}
	for i := range spans {
		s := &spans[i]
		if s.Attribute == "" || s.Timestamp.Before(f.from) || !s.Timestamp.Before(f.to) {
			continue
		}
		dir := DirectionOf(s.SpanKind)
		if dir == DirectionHandles {
			continue
		}
		k := trafficKey{keyOf(s), s.Destination}
		if f.traffic[k] == nil {
			f.traffic[k] = &tally{}
		}
		f.traffic[k].add(s.Timestamp)

		// Up from the span to the first one that answers. A step stays in
		// the service: what came in through another one is that service's.
		relation := relationStep
		if dir == DirectionIn {
			relation = relationHandoff
		}
		var links [][]linkRef
		cause, inService := -1, true
		for j, n := i, 0; n < len(spans); n++ { // n ends a loop of parents
			if j != i {
				up := &spans[j]
				if up.ServiceName != s.ServiceName {
					inService = false
					if relation == relationStep {
						break
					}
				}
				if f.causes(relation, s, up) {
					cause = j
					break
				}
			}
			if inService && len(spans[j].LinkTraces) > 0 {
				links = append(links, linkRefs(&spans[j]))
			}
			p, ok := index[spans[j].Parent]
			if !ok || spans[j].Parent == 0 {
				break
			}
			j = p
		}
		if cause >= 0 {
			f.pair(relation, keyOf(&spans[cause]), keyOf(s), s.Timestamp)
			continue
		}
		var fallback *sighting
		if relation == relationHandoff {
			fallback = f.onlySender(s, spans)
		}
		switch {
		case len(links) > 0:
			f.pending = append(f.pending, pendingLink{relation, keyOf(s), s.Timestamp, links, fallback})
		case fallback != nil:
			f.pair(relation, *fallback, keyOf(s), s.Timestamp)
		}
	}
}

// causes reports whether up, a span above s, is the message s came from: for
// a step one the service received, for a handoff the same schema sent by
// another service.
func (f *Flow) causes(relation string, s, up *store.SchemaSpan) bool {
	if up.Attribute == "" {
		return false
	}
	if relation == relationStep {
		return DirectionOf(up.SpanKind) == DirectionIn
	}
	return up.ServiceName != s.ServiceName && DirectionOf(up.SpanKind) == DirectionOut && f.nameFor(up.Value) == f.nameFor(s.Value)
}

// onlySender finds who sent what s received when the sending span is in the
// trace but not above it: some clients pass on the context of the span
// around the send. Only when a single service did, so it is not a guess.
func (f *Flow) onlySender(s *store.SchemaSpan, spans []store.SchemaSpan) *sighting {
	var found *sighting
	for i := range spans {
		o := &spans[i]
		if !f.causes(relationHandoff, s, o) || o.Timestamp.After(s.Timestamp.Add(time.Second)) {
			continue
		}
		if found != nil && found.service != o.ServiceName {
			return nil
		}
		k := keyOf(o)
		found = &k
	}
	return found
}

func linkRefs(s *store.SchemaSpan) []linkRef {
	out := make([]linkRef, 0, len(s.LinkTraces))
	for i := range min(len(s.LinkTraces), len(s.LinkSpans)) {
		out = append(out, linkRef{s.LinkTraces[i], s.LinkSpans[i]})
	}
	return out
}

// LinkedTraces are the traces ResolveLinks needs the spans of.
func (f *Flow) LinkedTraces() []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range f.pending {
		for _, level := range p.levels {
			for _, l := range level {
				if !seen[l.trace] {
					seen[l.trace] = true
					out = append(out, l.trace)
				}
			}
		}
	}
	return out
}

// ResolveLinks settles the messages whose cause is behind a link, given the
// spans with a message type in LinkedTraces.
func (f *Flow) ResolveLinks(spans []store.LinkedSchemaSpan) {
	bySpan := map[linkRef]store.SchemaSpan{}
	byTrace := map[string][]store.SchemaSpan{}
	for _, l := range spans {
		s := store.SchemaSpan{ServiceName: l.ServiceName, SpanKind: l.SpanKind, Attribute: l.Attribute, Value: l.Value, Environment: l.Environment}
		bySpan[linkRef{l.TraceID, l.SpanID}] = s
		byTrace[l.TraceID] = append(byTrace[l.TraceID], s)
	}
	for _, p := range f.pending {
		self := store.SchemaSpan{Attribute: p.key.attribute, Value: p.key.value, ServiceName: p.key.service, SpanKind: p.key.kind, Environment: p.key.environment}
		causes := map[sighting]bool{}
		for _, level := range p.levels {
			for _, l := range level {
				if s, ok := bySpan[l]; ok && f.causes(p.relation, &self, &s) && (p.relation == relationHandoff || s.ServiceName == self.ServiceName) {
					causes[keyOf(&s)] = true
				} else if p.relation == relationHandoff {
					if only := f.onlySender(&self, byTrace[l.trace]); only != nil {
						causes[*only] = true
					}
				}
			}
			if len(causes) > 0 {
				break
			}
		}
		if len(causes) == 0 && p.fallback != nil {
			causes[*p.fallback] = true
		}
		for c := range causes {
			f.pair(p.relation, c, p.key, p.at)
		}
	}
	f.pending = nil
}

// foldDestinations keeps the most used queue names of each sighting and
// counts the rest without one.
func (f *Flow) foldDestinations() {
	by := map[sighting][]trafficKey{}
	for k := range f.traffic {
		if k.destination != "" {
			by[k.sighting] = append(by[k.sighting], k)
		}
	}
	for s, keys := range by {
		if len(keys) <= maxDestinations {
			continue
		}
		slices.SortFunc(keys, func(a, b trafficKey) int {
			return cmp.Or(cmp.Compare(f.traffic[b].spans, f.traffic[a].spans), cmp.Compare(a.destination, b.destination))
		})
		none := trafficKey{sighting: s}
		if f.traffic[none] == nil {
			f.traffic[none] = &tally{}
		}
		rest := f.traffic[none]
		for _, k := range keys[maxDestinations:] {
			t := f.traffic[k]
			if rest.first.IsZero() || t.first.Before(rest.first) {
				rest.first = t.first
			}
			if t.last.After(rest.last) {
				rest.last = t.last
			}
			rest.spans += t.spans
			delete(f.traffic, k)
		}
	}
}
