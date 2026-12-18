// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package schemas

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// topo builds the input of a topology in words.
type topo struct {
	in  topologyInput
	ids map[string]uuid.UUID
}

func newTopo() *topo {
	return &topo{ids: map[string]uuid.UUID{}, in: topologyInput{
		names: map[uuid.UUID]TopologySchema{}, handlers: map[uuid.UUID][]string{}, ever: map[everKey][]string{},
		window: 24 * time.Hour, period: 7 * 24 * time.Hour, canSee: func(string) bool { return true },
	}}
}

func (b *topo) id(name string) uuid.UUID {
	if _, ok := b.ids[name]; !ok {
		id := uuid.New()
		b.ids[name] = id
		b.in.names[id] = TopologySchema{ID: id, Name: name}
	}
	return b.ids[name]
}

// seen adds "service sends|receives schema env queue" at an hour, n times.
func (b *topo) seen(what string, hour int, n uint64) *topo {
	w := strings.Fields(what + " -")
	dir := DirectionOut
	if w[1] == "receives" {
		dir = DirectionIn
	}
	queue := strings.TrimPrefix(w[4], "-")
	at := flowHour.Add(time.Duration(hour) * time.Hour)
	b.in.seen = append(b.in.seen, seenHour{schema: b.id(w[2]), service: w[0], direction: dir, environment: w[3], destination: queue,
		hour: at, spans: n, first: at.Add(time.Minute), last: at.Add(2 * time.Minute)})
	k := everKey{b.id(w[2]), w[0], dir}
	b.in.ever[k] = append(b.in.ever[k], w[3])
	return b
}

func (b *topo) pair(relation, from, fromSchema, to, toSchema, env string, n uint64) *topo {
	b.in.pairs = append(b.in.pairs, seenPair{relation: relation, fromSchema: b.id(fromSchema), toSchema: b.id(toSchema),
		fromService: from, toService: to, fromEnv: env, toEnv: env, spans: n, last: flowHour})
	return b
}

func (b *topo) decide(schema, source, target, what string) *topo {
	b.in.decisions = append(b.in.decisions, decision{schema: b.id(schema), source: source, target: target, decision: what, by: "Ada", at: flowHour})
	return b
}

// lines renders the dependencies as "state source > target schema".
func (b *topo) lines(deps []Dependency) []string {
	out := []string{}
	for _, d := range deps {
		out = append(out, fmt.Sprintf("%s %s > %s %s", d.State, d.Source, d.Target, b.in.names[d.SchemaID].Name))
	}
	return out
}

// The trace stops after service a, and b turns up in service c.
func stops() *topo {
	return newTopo().
		seen("a receives A prod", 0, 1240).seen("a sends B prod orders", 0, 1240).
		seen("c receives B prod orders", 1, 1238).seen("c sends C prod", 1, 1238).
		pair(relationStep, "a", "A", "a", "B", "prod", 1240).
		pair(relationStep, "c", "B", "c", "C", "prod", 1238)
}

func TestTopologyAssumesWhereTheTraceStops(t *testing.T) {
	b := stops()
	got := buildTopology(b.in)
	var steps []string
	for _, s := range got.Steps {
		steps = append(steps, fmt.Sprintf("%s: %s > %s x%d", s.Service, b.in.names[s.From].Name, b.in.names[s.To].Name, s.Count))
	}
	if want := []string{"a: A > B x1240", "c: B > C x1238"}; !reflect.DeepEqual(steps, want) {
		t.Errorf("steps %q, want %q", steps, want)
	}
	if got := b.lines(got.Dependencies); !reflect.DeepEqual(got, []string{"assumed a > c B"}) {
		t.Fatalf("dependencies %q", got)
	}
	want := "B was sent by a 1,240 times and received by c 1,238 times in the last 7 days, through the same queue or topic. No trace joins them. No other service sends or receives it. The volumes follow each other."
	if got := got.Dependencies[0].Reason; got != want {
		t.Errorf("reason\n got %s\nwant %s", got, want)
	}
}

func TestTopologyDependencies(t *testing.T) {
	for name, c := range map[string]struct {
		b          *topo
		want       []string
		unresolved bool
	}{
		"a trace joins them": {
			b:    stops().pair(relationHandoff, "a", "B", "c", "B", "prod", 3),
			want: []string{"observed a > c B"},
		},
		"two and two, nothing to tell them apart": {
			b: newTopo().seen("p1 sends B prod", 0, 5).seen("p2 sends B prod", 0, 5).
				seen("c1 receives B prod", 0, 5).seen("c2 receives B prod", 0, 5),
			want: []string{}, unresolved: true,
		},
		"two and two on one queue": {
			b: newTopo().seen("p1 sends B prod q", 0, 5).seen("p2 sends B prod q", 0, 5).
				seen("c1 receives B prod q", 0, 5).seen("c2 receives B prod q", 0, 5),
			want: []string{}, unresolved: true,
		},
		"two and two, each on its own queue": {
			b: newTopo().seen("p1 sends B prod q1", 0, 5).seen("p2 sends B prod q2", 0, 5).
				seen("c1 receives B prod q1", 0, 5).seen("c2 receives B prod q2", 0, 5),
			want: []string{"assumed p1 > c1 B", "assumed p2 > c2 B"},
		},
		"two and two, told apart by a message id": {
			b: newTopo().seen("p1 sends B prod", 0, 5).seen("p2 sends B prod", 0, 5).
				seen("c1 receives B prod", 0, 5).seen("c2 receives B prod", 0, 5).
				pair(relationSameID, "p1", "B", "c2", "B", "prod", 1),
			want: []string{"assumed p1 > c2 B"}, unresolved: true,
		},
		"one sender, two receivers": {
			b: newTopo().seen("p sends B prod topic", 0, 5).
				seen("c1 receives B prod sub1", 0, 5).seen("c2 receives B prod sub2", 0, 5),
			want: []string{"assumed p > c1 B", "assumed p > c2 B"},
		},
		"two senders, and the receiver reads the queue of one": {
			b: newTopo().seen("p1 sends B prod q1", 0, 5).seen("p2 sends B prod q2", 0, 5).
				seen("c receives B prod q1", 0, 5),
			want: []string{"assumed p1 > c B"},
		},
		"test and production": {
			b:    newTopo().seen("p sends B test", 0, 5).seen("c receives B prod", 0, 5),
			want: []string{},
		},
		"received before it was sent": {
			b:    newTopo().seen("c receives B prod", 0, 5).seen("p sends B prod", 3, 5),
			want: []string{},
		},
		"received too long after": {
			b:    newTopo().seen("p sends B prod", 0, 5).seen("c receives B prod", 30, 5),
			want: []string{},
		},
		"a service that reads what it sent": {
			b:    newTopo().seen("p sends B prod", 0, 5).seen("p receives B prod", 0, 5),
			want: []string{},
		},
	} {
		got := buildTopology(c.b.in)
		if lines := c.b.lines(got.Dependencies); !reflect.DeepEqual(lines, c.want) {
			t.Errorf("%s: %q, want %q", name, lines, c.want)
		}
		unresolved := false
		for _, s := range got.Schemas {
			unresolved = unresolved || s.Unresolved
		}
		if unresolved != c.unresolved {
			t.Errorf("%s: unresolved %v", name, unresolved)
		}
	}
}

// A trace can lead from one environment into another by mistake; the view
// does not repeat it.
func TestTopologyIgnoresATraceAcrossEnvironments(t *testing.T) {
	b := newTopo().seen("p sends B test", 0, 5).seen("c receives B prod", 0, 5).pair(relationHandoff, "p", "B", "c", "B", "prod", 5)
	b.in.pairs[0].fromEnv = "test"
	if got := buildTopology(b.in).Dependencies; len(got) != 0 {
		t.Errorf("%+v", got)
	}
}

func TestTopologyDecisions(t *testing.T) {
	b := stops().decide("B", "a", "c", DependencyDismissed)
	got := buildTopology(b.in)
	if len(got.Dependencies) != 0 || len(got.Dismissed) != 1 {
		t.Errorf("a dismissed one stays away: %v, %v", got.Dependencies, got.Dismissed)
	}
	b.pair(relationHandoff, "a", "B", "c", "B", "prod", 1)
	if got := buildTopology(b.in); len(got.Dismissed) != 0 || !reflect.DeepEqual(b.lines(got.Dependencies), []string{"observed a > c B"}) {
		t.Errorf("a trace settles it: %v, %v", got.Dependencies, got.Dismissed)
	}

	b = stops().decide("B", "a", "c", DependencyConfirmed)
	if got := buildTopology(b.in).Dependencies[0]; got.State != DependencyConfirmed || got.DecidedBy != "Ada" || got.Sent != 1240 {
		t.Errorf("confirmed: %+v", got)
	}
	// Quiet since: it is kept, in the environments it was seen in.
	b.in.seen, b.in.pairs = nil, nil
	got = buildTopology(b.in)
	if len(got.Dependencies) != 1 || got.Dependencies[0].Reason != "a sends B and c receives it. Not seen on both sides in the last 7 days." ||
		len(got.Schemas) != 1 || !reflect.DeepEqual(got.Schemas[0].Senders, []string{"a"}) {
		t.Errorf("a quiet confirmed one: %+v", got)
	}
	b.in.inEnvironment = func(e string) bool { return e == "test" }
	if got := buildTopology(b.in); len(got.Dependencies) != 0 || len(got.Schemas) != 0 {
		t.Errorf("not in an environment it was never seen in: %+v", got)
	}
}

// A reader who may not see a service does not learn of it from an edge, a
// step, a list or the environments, and sees no different answer about the
// rest.
func TestTopologyHidesServices(t *testing.T) {
	b := stops().seen("secret sends B lab", 0, 5)
	b.in.handlers[b.id("B")] = []string{"secret"}
	b.in.canSee = func(s string) bool { return s == "c" }
	got := buildTopology(b.in)
	if len(got.Dependencies) != 0 || len(got.Steps) != 1 || !reflect.DeepEqual(got.Environments, []string{"prod"}) {
		t.Errorf("%+v", got)
	}
	for _, s := range got.Schemas {
		if s.Name == "A" || len(s.Handlers) != 0 || strings.Contains(fmt.Sprint(s.Senders, s.Receivers), "secret") {
			t.Errorf("%+v", s)
		}
	}
}

func TestTopologyInOneEnvironment(t *testing.T) {
	b := stops().seen("a sends B test", 0, 5).seen("c receives B test", 0, 5)
	b.in.inEnvironment = func(e string) bool { return e == "test" }
	got := buildTopology(b.in)
	if len(got.Steps) != 0 || len(got.Dependencies) != 1 || got.Dependencies[0].Sent != 5 || !reflect.DeepEqual(got.Environments, []string{"prod", "test"}) {
		t.Errorf("%+v", got)
	}
}

func TestVolumesFollow(t *testing.T) {
	build := func(n func(h int) (uint64, uint64)) (*side, *side) {
		p, c := &side{hours: map[int64]*seenHour{}}, &side{hours: map[int64]*seenHour{}}
		for h := range 24 {
			a, b := n(h)
			p.hours[int64(h)], c.hours[int64(h)] = &seenHour{spans: a}, &seenHour{spans: b}
			p.spans, c.spans = p.spans+a, c.spans+b
		}
		return p, c
	}
	for name, c := range map[string]struct {
		n    func(h int) (uint64, uint64)
		want bool
	}{
		"about the same number":           {func(int) (uint64, uint64) { return 100, 98 }, true},
		"half of them, at the same hours": {func(h int) (uint64, uint64) { return uint64(h * 10), uint64(h * 5) }, true},
		"twice as many, at other hours":   {func(h int) (uint64, uint64) { return uint64(h * 10), uint64((23 - h) * 5) }, false},
		"too few to say":                  {func(h int) (uint64, uint64) { return uint64(h / 20), uint64(h / 20) }, false},
	} {
		if got := volumesFollow(build(c.n)); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
