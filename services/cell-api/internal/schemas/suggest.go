// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package schemas

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// Suggestions (#44, step two): a registry's message definitions say which
// schema a message carries, and spans carry the same names. Where the two
// meet, a person is asked whether they belong together; nothing is changed
// before somebody has said yes.

const (
	// eventTypeKey is where the semantic conventions put a CloudEvents
	// type. The attributes the organization chose for discovery are read
	// too, since it says those name a message type.
	eventTypeKey = "cloudevents.event_type"

	suggestInterval = time.Hour
	// suggestMark is the job's row in background_watermarks, named after
	// what it compares so that a change reads the backfill window again.
	suggestMark = "schema_suggestions:"
)

// destinationKeys are where a span names its queue or topic.
var destinationKeys = []string{"messaging.destination.name", "messaging.destination"}

// Definition is a message definition whose schema is in the catalogue.
type Definition struct {
	Registry string
	// Message is how the registry shows it.
	Message      string
	Type         string
	Destinations []string
	SchemaID     uuid.UUID
	Schema       string
	Version      string
	// Family is the schema in its registry, whatever the version. Pinned
	// says the definition names this version rather than the default one.
	Family string
	Pinned bool
	// ByName says the schema's name alone leads to this version, so that
	// an alias onto the name does.
	ByName bool
}

// key is what a person's answer is remembered by. Without a version in the
// definition it does not change when the registry makes another default.
func (d Definition) key() string {
	if d.Pinned {
		return d.Family + "@" + d.Version
	}
	return d.Family
}

// Suggestion is one thing to ask a person.
type Suggestion struct {
	// Alias: telemetry already makes a schema of the name, so the name
	// should be read as this schema, for every service at once. Otherwise
	// the schema should be set on Service.
	Alias bool
	// Key tells a question apart from others, across runs.
	Key string

	Registry, Message string
	// Attribute and Value are what the spans carried.
	Attribute, Value string
	SchemaID         uuid.UUID
	Schema, Version  string
	Service          string
	Direction        Direction
	// Services are those the value was seen on.
	Services []string
	Spans    uint64
	LastSeen time.Time
}

// known is what the catalogue already says, for Suggest to leave alone.
type known struct {
	// named is the schema each message type leads to now. A name that is
	// absent was deleted by somebody.
	named map[string]namedSchema
	// family is the registry schema an id belongs to.
	family   map[uuid.UUID]string
	links    map[string][]SchemaLink
	services map[string]bool
}

type namedSchema struct {
	id uuid.UUID
	// blank is a schema telemetry made and nobody has added anything to.
	blank bool
}

// onlyOne keeps the names that lead to a single schema. Two definitions
// that share a queue, or a type, say nothing about which one a span carried.
func onlyOne(defs []Definition, names func(Definition) []string) map[string]Definition {
	out := map[string]Definition{}
	several := map[string]bool{}
	for _, d := range defs {
		for _, n := range names(d) {
			if n == "" || len(n) > store.MaxSchemaValueLen {
				continue
			}
			if have, ok := out[n]; ok && have.SchemaID != d.SchemaID {
				several[n] = true
			} else if !ok {
				out[n] = d
			}
		}
	}
	for n := range several {
		delete(out, n)
	}
	return out
}

func byType(defs []Definition) map[string]Definition {
	return onlyOne(defs, func(d Definition) []string { return []string{d.Type} })
}

func byDestination(defs []Definition) map[string]Definition {
	return onlyOne(defs, func(d Definition) []string { return d.Destinations })
}

// suggestAttributes is what to read: the message types first, and the
// destination only on a span that names no type, because a type nobody
// defined still says the message is another one.
func (d Discovery) suggestAttributes(defs []Definition) []store.SchemaAttribute {
	names := func(m map[string]Definition) []string {
		out := make([]string, 0, len(m))
		for n := range m {
			out = append(out, n)
		}
		slices.Sort(out)
		return out
	}
	types, destinations := names(byType(defs)), names(byDestination(defs))
	var out []store.SchemaAttribute
	typeKeys := []string{eventTypeKey}
	for _, a := range d.Attributes {
		out = append(out, store.SchemaAttribute{Key: a.Key, Services: a.Services, Kinds: a.Kinds, OnlyValues: types})
		if a.Key != eventTypeKey {
			typeKeys = append(typeKeys, a.Key)
		}
	}
	if !slices.ContainsFunc(d.Attributes, func(a DiscoveryAttribute) bool { return a.Key == eventTypeKey }) {
		out = append(out, store.SchemaAttribute{Key: eventTypeKey, Kinds: defaultKinds, OnlyValues: types})
	}
	if len(types) == 0 {
		out = nil
	}
	if len(destinations) > 0 {
		for _, k := range destinationKeys {
			out = append(out, store.SchemaAttribute{Key: k, Kinds: defaultKinds, OnlyValues: destinations, Without: typeKeys})
		}
	}
	return out
}

// suggest compares what was read with what the catalogue says.
func (d Discovery) suggest(defs []Definition, k known, rows []store.SchemaValue) []Suggestion {
	types, destinations := byType(defs), byDestination(defs)
	index := map[string]int{}
	out := []Suggestion{}
	for _, r := range rows {
		if !k.services[r.ServiceName] {
			continue
		}
		byValue := types
		if slices.Contains(destinationKeys, r.Attribute) && !d.Covers(r.Attribute, r.ServiceName, r.SpanKind) {
			byValue = destinations
		}
		def, ok := byValue[r.Value]
		if !ok {
			continue
		}
		s := Suggestion{Registry: def.Registry, Message: def.Message, Attribute: r.Attribute, Value: r.Value, SchemaID: def.SchemaID, Schema: def.Schema, Version: def.Version}
		if d.Covers(r.Attribute, r.ServiceName, r.SpanKind) {
			// Discovery reads this: the name is a schema already, or soon.
			now, exists := k.named[r.Value]
			switch {
			case !exists, d.NameFor(r.Value) != r.Value:
				continue // somebody deleted it, or said what it is
			case now.id != uuid.Nil && (k.family[now.id] == def.Family || !now.blank):
				continue // it leads there, or to one that is somebody's own
			}
			s.Alias = def.ByName
		}
		if s.Alias {
			s.Key = "schema_alias:" + strings.ToLower(r.Value) + ":" + def.Family
		} else {
			s.Service, s.Direction = r.ServiceName, DirectionOf(r.SpanKind)
			if s.Direction == DirectionHandles || slices.ContainsFunc(k.links[r.ServiceName], func(l SchemaLink) bool {
				return l.Direction == s.Direction && (l.SchemaID == def.SchemaID || (!def.Pinned && k.family[l.SchemaID] == def.Family))
			}) {
				continue
			}
			s.Key = "service_schema:" + r.ServiceName + ":" + string(s.Direction) + ":" + def.key()
		}
		i, ok := index[s.Key]
		if !ok {
			i = len(out)
			index[s.Key] = i
			out = append(out, s)
		}
		p := &out[i]
		p.Spans += r.Spans
		if r.LastSeenAt.After(p.LastSeen) {
			p.LastSeen = r.LastSeenAt
		}
		if !slices.Contains(p.Services, r.ServiceName) {
			p.Services = append(p.Services, r.ServiceName)
		}
	}
	for i := range out {
		slices.Sort(out[i].Services)
	}
	// Those that settle most first: they are the ones that get in when
	// there is not room for all.
	slices.SortStableFunc(out, func(a, b Suggestion) int {
		if a.Alias != b.Alias {
			if a.Alias {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Key, b.Key)
	})
	return out
}

// SuggestionInbox is where suggestions wait for a person.
type SuggestionInbox interface {
	// Room is how many more may wait at once.
	Room(ctx context.Context, orgID uuid.UUID) (int, error)
	// File puts the new ones in the inbox, leaving out what somebody has
	// answered or been asked. left is how many there was no room for.
	File(ctx context.Context, orgID uuid.UUID, s []Suggestion) (left int, err error)
}

// Suggester compares the registries' message definitions with the
// telemetry. Like Discoverer it reads only what arrived since last time.
type Suggester struct {
	CH interface {
		SchemaValues(ctx context.Context, attrs []store.SchemaAttribute, slice *store.IntegrationSlice, from, to time.Time) ([]store.SchemaValue, error)
	}
	Store *Store
	Inbox SuggestionInbox
	Org   uuid.UUID
	Busy  func() bool
	Log   *slog.Logger

	once sync.Once
	kick chan struct{}
}

func (s *Suggester) init() { s.once.Do(func() { s.kick = make(chan struct{}, 1) }) }

// Kick compares now: a registry was read, or the setting saved.
func (s *Suggester) Kick() {
	if s == nil {
		return
	}
	s.init()
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Run compares until ctx ends. ctx must carry the organization's ClickHouse
// table filter.
func (s *Suggester) Run(ctx context.Context) {
	s.init()
	t := time.NewTimer(2 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.kick:
		}
		if err := s.Pass(ctx, time.Now().UTC()); err != nil && ctx.Err() == nil {
			s.Log.Warn("schema suggestions failed; tried again at the next pass", "err", err)
		}
		t.Reset(suggestInterval)
	}
}

// Pass files what is new. Without a registry that defines messages it costs
// one small query.
func (s *Suggester) Pass(ctx context.Context, now time.Time) error {
	defs, err := s.Store.Definitions(ctx, s.Org)
	if err != nil || len(defs) == 0 {
		return err
	}
	st, err := s.Store.GetDiscovery(ctx, s.Org)
	if err != nil {
		return err
	}
	attrs := st.Config.suggestAttributes(defs)
	if len(attrs) == 0 {
		return nil
	}
	// A full inbox is a person's to empty; until then nothing is read.
	if room, err := s.Inbox.Room(ctx, s.Org); err != nil || room <= 0 {
		return err
	}
	mark := suggestMark + fingerprint(defs, st.Config)
	from, err := s.Store.suggestedUntil(ctx, s.Org, mark)
	if err != nil {
		return err
	}
	from = from.Add(-discoveryOverlap)
	if oldest := now.Add(-DiscoveryBackfill); from.Before(oldest) {
		from = oldest
	}
	var rows []store.SchemaValue
	wait := &Discoverer{Busy: s.Busy}
	for at := from; at.Before(now); at = at.Add(discoveryStep) {
		to := at.Add(discoveryStep)
		if to.After(now) {
			to = now
		}
		wait.waitForPages(ctx)
		part, err := s.CH.SchemaValues(ctx, attrs, nil, at, to)
		if err != nil {
			return err
		}
		rows = append(rows, part...)
	}
	if len(rows) > 0 {
		k, err := s.Store.knownFor(ctx, s.Org, rows)
		if err != nil {
			return err
		}
		left, err := s.Inbox.File(ctx, s.Org, st.Config.suggest(defs, k, rows))
		if err != nil || left > 0 {
			// Read again from here once there is room.
			return err
		}
	}
	return s.Store.markSuggested(ctx, s.Org, mark, now)
}

// fingerprint changes with anything that could give another answer about
// spans that were already read.
func fingerprint(defs []Definition, d Discovery) string {
	raw, _ := json.Marshal(struct {
		Definitions []Definition
		Attributes  []DiscoveryAttribute
		Aliases     map[string]string
	}{defs, d.Attributes, d.Aliases})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}
