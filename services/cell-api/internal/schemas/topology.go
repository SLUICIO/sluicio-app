// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package schemas

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// States of a dependency between a service that sends a schema and one that
// receives it.
const (
	// DependencyObserved: a trace joins the two.
	DependencyObserved = "observed"
	// DependencyAssumed: no trace does, and the evidence says they belong
	// together.
	DependencyAssumed = "assumed"
	// DependencyConfirmed: assumed, and a person said it is right.
	DependencyConfirmed = "confirmed"
	// DependencyDismissed: assumed, and a person said it is not.
	DependencyDismissed = "dismissed"
)

// Evidence for an assumed dependency, beyond the same schema in the same
// environment in the right order.
const (
	EvidenceDestination = "same_destination"
	EvidenceID          = "same_id"
	EvidenceOnlyPair    = "only_pair"
	EvidenceVolume      = "volume"
)

// Topology is how schemas lead to each other.
type Topology struct {
	Schemas      []TopologySchema `json:"schemas"`
	Steps        []Step           `json:"steps"`
	Dependencies []Dependency     `json:"dependencies"`
	// Dismissed are the assumptions a person turned down, so one can be
	// brought back.
	Dismissed []Dependency `json:"dismissed"`
	// Environments are all it was seen in, whichever were asked for.
	Environments []string `json:"environments"`
}

// TopologySchema is one schema and the services it was seen on.
type TopologySchema struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Version   string    `json:"version,omitempty"`
	Senders   []string  `json:"senders"`
	Receivers []string  `json:"receivers"`
	Handlers  []string  `json:"handlers,omitempty"`
	// Unresolved: several services send it and several receive it, and
	// nothing tells which of them belong together.
	Unresolved bool `json:"unresolved,omitempty"`
}

// Step is a service that sent To while handling From.
type Step struct {
	From       uuid.UUID `json:"from_schema_id"`
	To         uuid.UUID `json:"to_schema_id"`
	Service    string    `json:"service"`
	Count      uint64    `json:"count"`
	LastSeenAt time.Time `json:"last_seen_at"`
}

// Dependency is a service that receives what another sends.
type Dependency struct {
	SchemaID uuid.UUID `json:"schema_id"`
	Source   string    `json:"source"`
	Target   string    `json:"target"`
	State    string    `json:"state"`
	// Joined is how many messages a trace followed across.
	Joined uint64 `json:"joined"`
	// Sent and Received count the schema on each side.
	Sent         uint64     `json:"sent"`
	Received     uint64     `json:"received"`
	Environments []string   `json:"environments,omitempty"`
	Evidence     []string   `json:"evidence,omitempty"`
	Reason       string     `json:"reason"`
	LastSeenAt   *time.Time `json:"last_seen_at,omitempty"`
	DecidedBy    string     `json:"decided_by,omitempty"`
	DecidedAt    *time.Time `json:"decided_at,omitempty"`
}

// seenHour is one hour of one schema on one service, in one direction,
// environment (canonical) and destination.
type seenHour struct {
	schema      uuid.UUID
	service     string
	direction   Direction
	environment string
	destination string
	hour        time.Time
	spans       uint64
	first, last time.Time
}

// seenPair is what the spans connected over the period.
type seenPair struct {
	relation               string
	fromSchema, toSchema   uuid.UUID
	fromService, toService string
	fromEnv, toEnv         string
	spans                  uint64
	last                   time.Time
}

type decision struct {
	schema         uuid.UUID
	source, target string
	decision, by   string
	at             time.Time
}

type topologyInput struct {
	names     map[uuid.UUID]TopologySchema // ID, Name and Version
	seen      []seenHour
	handlers  map[uuid.UUID][]string
	pairs     []seenPair
	decisions []decision
	// ever says in which environments a service was ever seen sending or
	// receiving a schema: what a confirmed dependency without traffic is
	// placed by.
	ever map[everKey][]string
	// window is how long after it was sent a schema may be received.
	window time.Duration
	period time.Duration
	// inEnvironment is nil for all.
	inEnvironment func(string) bool
	canSee        func(string) bool
}

type everKey struct {
	schema    uuid.UUID
	service   string
	direction Direction
}

// side is one service sending or receiving one schema in one environment.
type side struct {
	spans        uint64
	destinations map[string]bool
	hours        map[int64]*seenHour // by unix hour, over destinations
}

type depKey struct {
	schema         uuid.UUID
	source, target string
}

// buildTopology works out the view. Who depends on whom is settled on
// everything that was seen, so the answer does not change with the reader;
// what a reader may not see is left out at the end.
func buildTopology(in topologyInput) Topology {
	inEnv := in.inEnvironment
	if inEnv == nil {
		inEnv = func(string) bool { return true }
	}
	out := Topology{Schemas: []TopologySchema{}, Steps: []Step{}, Dependencies: []Dependency{}, Dismissed: []Dependency{}, Environments: []string{}}

	type scope struct {
		schema uuid.UUID
		env    string
	}
	sent, received := map[scope]map[string]*side{}, map[scope]map[string]*side{}
	for i := range in.seen {
		h := &in.seen[i]
		if in.canSee(h.service) && !slices.Contains(out.Environments, h.environment) {
			out.Environments = append(out.Environments, h.environment)
		}
		if !inEnv(h.environment) {
			continue
		}
		m := sent
		if h.direction == DirectionIn {
			m = received
		}
		sc := scope{h.schema, h.environment}
		if m[sc] == nil {
			m[sc] = map[string]*side{}
		}
		s := m[sc][h.service]
		if s == nil {
			s = &side{destinations: map[string]bool{}, hours: map[int64]*seenHour{}}
			m[sc][h.service] = s
		}
		s.spans += h.spans
		if h.destination != "" {
			s.destinations[h.destination] = true
		}
		if at := s.hours[h.hour.Unix()]; at == nil {
			c := *h
			s.hours[h.hour.Unix()] = &c
		} else {
			at.spans += h.spans
			if h.first.Before(at.first) {
				at.first = h.first
			}
			if h.last.After(at.last) {
				at.last = h.last
			}
		}
	}
	slices.Sort(out.Environments)

	deps := map[depKey]*Dependency{}
	dep := func(k depKey, state string, env string) *Dependency {
		d := deps[k]
		if d == nil {
			d = &Dependency{SchemaID: k.schema, Source: k.source, Target: k.target, State: state}
			deps[k] = d
		}
		if state == DependencyObserved {
			d.State, d.Evidence = state, nil
		}
		if !slices.Contains(d.Environments, env) {
			d.Environments = append(d.Environments, env)
		}
		return d
	}
	seenAt := func(d *Dependency, at time.Time) {
		if d.LastSeenAt == nil || at.After(*d.LastSeenAt) {
			d.LastSeenAt = &at
		}
	}

	type envPair struct {
		depKey
		env string
	}
	joined, sameID := map[envPair]bool{}, map[envPair]bool{}
	steps := map[Step]*Step{} // keyed without its figures
	for _, p := range in.pairs {
		if p.fromEnv != p.toEnv || !inEnv(p.toEnv) {
			// Test and production are never joined, whatever a trace says.
			continue
		}
		k := depKey{p.toSchema, p.fromService, p.toService}
		switch p.relation {
		case relationStep:
			sk := Step{From: p.fromSchema, To: p.toSchema, Service: p.toService}
			st := steps[sk]
			if st == nil {
				c := sk
				st = &c
				steps[sk] = st
			}
			st.Count += p.spans
			if p.last.After(st.LastSeenAt) {
				st.LastSeenAt = p.last
			}
		case relationHandoff:
			if p.fromSchema != p.toSchema || p.fromService == p.toService {
				continue // named apart since
			}
			joined[envPair{k, p.toEnv}] = true
			d := dep(k, DependencyObserved, p.toEnv)
			d.Joined += p.spans
			seenAt(d, p.last)
		case relationSameID:
			if p.fromSchema == p.toSchema && p.fromService != p.toService {
				sameID[envPair{k, p.toEnv}] = true
			}
		}
	}

	unresolved := map[uuid.UUID]bool{}
	for sc, producers := range sent {
		consumers := received[sc]
		if len(consumers) == 0 {
			continue
		}
		// Who shares each queue. One that several send to and several read
		// from does not tell them apart.
		telling := map[string]bool{}
		for d := range destinationsOf(producers, consumers) {
			telling[d] = min(countWith(producers, d), countWith(consumers, d)) == 1
		}
		matched := func(source, target string) (byQueue, byID bool) {
			for d := range producers[source].destinations {
				if telling[d] && consumers[target].destinations[d] {
					byQueue = true
				}
			}
			return byQueue, sameID[envPair{depKey{sc.schema, source, target}, sc.env}]
		}
		several := len(producers) > 1 && len(consumers) > 1
		for target, c := range consumers {
			settled, anyMatch := false, false
			for source := range producers {
				q, id := matched(source, target)
				anyMatch = anyMatch || (source != target && (q || id))
				settled = settled || joined[envPair{depKey{sc.schema, source, target}, sc.env}]
			}
			for source, p := range producers {
				k := depKey{sc.schema, source, target}
				if source == target || joined[envPair{k, sc.env}] {
					continue
				}
				byQueue, byID := matched(source, target)
				// With several on both sides only a match is drawn. With one
				// receiver, a match for some senders says who the others are
				// not for.
				if (several || (len(producers) > 1 && anyMatch)) && !byQueue && !byID {
					continue
				}
				if !byID && !receivedAfter(p, c, in.window) {
					continue
				}
				settled = true
				d := dep(k, DependencyAssumed, sc.env)
				if d.State != DependencyAssumed {
					continue
				}
				d.Sent += p.spans
				d.Received += c.spans
				for _, h := range c.hours {
					seenAt(d, h.last)
				}
				shared := false
				for q := range p.destinations {
					shared = shared || c.destinations[q]
				}
				for ev, ok := range map[string]bool{
					EvidenceDestination: shared, EvidenceID: byID,
					EvidenceOnlyPair: len(producers) == 1 && len(consumers) == 1, EvidenceVolume: volumesFollow(p, c),
				} {
					if ok && !slices.Contains(d.Evidence, ev) {
						d.Evidence = append(d.Evidence, ev)
					}
				}
			}
			if several && !settled && countSeen(producers, in.canSee) > 1 && countSeen(consumers, in.canSee) > 1 {
				unresolved[sc.schema] = true
			}
		}
	}

	dismissed := map[depKey]bool{}
	for _, dc := range in.decisions {
		k := depKey{dc.schema, dc.source, dc.target}
		d := deps[k]
		if d != nil && d.State == DependencyObserved {
			continue // a trace settles it
		}
		if d == nil {
			envs := shared(in.ever[everKey{k.schema, k.source, DirectionOut}], in.ever[everKey{k.schema, k.target, DirectionIn}])
			if in.inEnvironment != nil && !slices.ContainsFunc(envs, inEnv) {
				continue
			}
			d = &Dependency{SchemaID: k.schema, Source: k.source, Target: k.target, Environments: envs}
			for sc, producers := range sent {
				p, c := producers[k.source], received[sc][k.target]
				if sc.schema == k.schema && p != nil && c != nil {
					d.Sent += p.spans
					d.Received += c.spans
				}
			}
			deps[k] = d
		}
		at := dc.at
		d.State, d.DecidedBy, d.DecidedAt = dc.decision, dc.by, &at
		dismissed[k] = dc.decision == DependencyDismissed
	}

	nodes := map[uuid.UUID]*TopologySchema{}
	node := func(id uuid.UUID) *TopologySchema {
		n := nodes[id]
		if n == nil {
			c := in.names[id]
			c.Senders, c.Receivers, c.Unresolved = []string{}, []string{}, unresolved[id]
			n = &c
			nodes[id] = n
		}
		return n
	}
	add := func(list *[]string, service string) {
		if !slices.Contains(*list, service) {
			*list = append(*list, service)
		}
	}
	for sc, m := range sent {
		for service := range m {
			if in.canSee(service) {
				add(&node(sc.schema).Senders, service)
			}
		}
	}
	for sc, m := range received {
		for service := range m {
			if in.canSee(service) {
				add(&node(sc.schema).Receivers, service)
			}
		}
	}
	for _, st := range steps {
		if in.canSee(st.Service) {
			out.Steps = append(out.Steps, *st)
			node(st.From)
			node(st.To)
		}
	}
	for k, d := range deps {
		if !in.canSee(d.Source) || !in.canSee(d.Target) {
			continue
		}
		slices.Sort(d.Environments)
		slices.Sort(d.Evidence)
		d.Reason = d.reason(in.names[k.schema].Name, in.period)
		if dismissed[k] {
			out.Dismissed = append(out.Dismissed, *d)
			continue
		}
		n := node(k.schema)
		add(&n.Senders, d.Source)
		add(&n.Receivers, d.Target)
		out.Dependencies = append(out.Dependencies, *d)
	}
	for id, n := range nodes {
		for _, service := range in.handlers[id] {
			if in.canSee(service) {
				add(&n.Handlers, service)
			}
		}
		slices.Sort(n.Senders)
		slices.Sort(n.Receivers)
		slices.Sort(n.Handlers)
		out.Schemas = append(out.Schemas, *n)
	}

	name := func(id uuid.UUID) string { return in.names[id].Name }
	slices.SortFunc(out.Schemas, func(a, b TopologySchema) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.Version, b.Version), strings.Compare(a.ID.String(), b.ID.String()))
	})
	slices.SortFunc(out.Steps, func(a, b Step) int {
		return cmp.Or(strings.Compare(a.Service, b.Service), strings.Compare(name(a.From), name(b.From)), strings.Compare(name(a.To), name(b.To)))
	})
	byName := func(a, b Dependency) int {
		return cmp.Or(strings.Compare(name(a.SchemaID), name(b.SchemaID)), strings.Compare(a.Source, b.Source), strings.Compare(a.Target, b.Target))
	}
	slices.SortFunc(out.Dependencies, byName)
	slices.SortFunc(out.Dismissed, byName)
	return out
}

// For is the part of the topology one service takes part in.
func (t Topology) For(service string) Topology {
	out := Topology{Steps: []Step{}, Dependencies: []Dependency{}, Dismissed: []Dependency{}, Schemas: []TopologySchema{}, Environments: t.Environments}
	for _, s := range t.Schemas {
		if slices.Contains(s.Senders, service) || slices.Contains(s.Receivers, service) || slices.Contains(s.Handlers, service) {
			out.Schemas = append(out.Schemas, s)
		}
	}
	for _, s := range t.Steps {
		if s.Service == service {
			out.Steps = append(out.Steps, s)
		}
	}
	of := func(deps []Dependency) []Dependency {
		kept := []Dependency{}
		for _, d := range deps {
			if d.Source == service || d.Target == service {
				kept = append(kept, d)
			}
		}
		return kept
	}
	out.Dependencies, out.Dismissed = of(t.Dependencies), of(t.Dismissed)
	return out
}

func destinationsOf(sides ...map[string]*side) map[string]bool {
	out := map[string]bool{}
	for _, m := range sides {
		for _, s := range m {
			for d := range s.destinations {
				out[d] = true
			}
		}
	}
	return out
}

func countWith(m map[string]*side, destination string) int {
	n := 0
	for _, s := range m {
		if s.destinations[destination] {
			n++
		}
	}
	return n
}

func countSeen(m map[string]*side, canSee func(string) bool) int {
	n := 0
	for service := range m {
		if canSee(service) {
			n++
		}
	}
	return n
}

func shared(a, b []string) []string {
	var out []string
	for _, v := range a {
		if slices.Contains(b, v) {
			out = append(out, v)
		}
	}
	return out
}

// receivedAfter reports whether c was seen receiving at most window after p
// was seen sending.
func receivedAfter(p, c *side, window time.Duration) bool {
	for _, r := range c.hours {
		for _, s := range p.hours {
			if !s.first.After(r.last) && r.first.Sub(s.last) <= window {
				return true
			}
		}
	}
	return false
}

// volumesFollow reports whether the two sides rise and fall together, or
// for an even flow come to about the same number. A handful of messages
// says nothing either way.
func volumesFollow(p, c *side) bool {
	if p.spans < 20 || c.spans < 20 {
		return false
	}
	if lo, hi := float64(min(p.spans, c.spans)), float64(max(p.spans, c.spans)); lo >= 0.9*hi {
		return true
	}
	hours := map[int64]bool{}
	for h := range p.hours {
		hours[h] = true
	}
	for h := range c.hours {
		hours[h] = true
	}
	if len(hours) < 12 {
		return false
	}
	at := func(s *side, h int64) float64 {
		if x := s.hours[h]; x != nil {
			return float64(x.spans)
		}
		return 0
	}
	n := float64(len(hours))
	var sx, sy, sxx, syy, sxy float64
	for h := range hours {
		x, y := at(p, h), at(c, h)
		sx, sy, sxx, syy, sxy = sx+x, sy+y, sxx+x*x, syy+y*y, sxy+x*y
	}
	spread := math.Sqrt((n*sxx - sx*sx) * (n*syy - sy*sy))
	return spread > 0 && (n*sxy-sx*sy)/spread >= 0.8
}

// reason is the sentence that says why the dependency is there.
func (d *Dependency) reason(schema string, period time.Duration) string {
	if d.State == DependencyObserved {
		return fmt.Sprintf("Traces follow %s from %s to %s, %s in the last %s.", schema, d.Source, d.Target, times(d.Joined), periodText(period))
	}
	if d.Sent == 0 || d.Received == 0 {
		return fmt.Sprintf("%s sends %s and %s receives it. Not seen on both sides in the last %s.", d.Source, schema, d.Target, periodText(period))
	}
	has := func(e string) bool { return slices.Contains(d.Evidence, e) }
	through := ""
	if has(EvidenceDestination) {
		through = ", through the same queue or topic"
	}
	s := fmt.Sprintf("%s was sent by %s %s and received by %s %s in the last %s%s. No trace joins them.",
		schema, d.Source, times(d.Sent), d.Target, times(d.Received), periodText(period), through)
	if has(EvidenceID) {
		s += " The same message ids are on both sides."
	}
	if has(EvidenceOnlyPair) {
		s += " No other service sends or receives it."
	}
	if has(EvidenceVolume) {
		s += " The volumes follow each other."
	}
	return s
}

func times(n uint64) string {
	if n == 1 {
		return "once"
	}
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s + " times"
}

func periodText(d time.Duration) string {
	hours := int(math.Round(d.Hours()))
	switch {
	case hours <= 1:
		return "hour"
	case hours <= 24 || hours%24 != 0:
		return fmt.Sprintf("%d hours", hours)
	}
	return fmt.Sprintf("%d days", hours/24)
}
