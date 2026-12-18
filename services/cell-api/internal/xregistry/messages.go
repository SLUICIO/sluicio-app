// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package xregistry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// MaxMessages bounds the message definitions of one registry. What they are
// read for is a suggestion, so past it the rest are left out and said to be.
const MaxMessages = 5000

// Message is a message definition that says which schema it carries.
type Message struct {
	// Group is the message group it is in, or the endpoint that has it
	// inline.
	Group string
	ID    string
	Name  string
	// Type is the CloudEvents type of the messages it describes; empty for
	// a definition of some other kind of message.
	Type string
	// Schema is what it carries. Version is empty when the definition names
	// none, which is the schema's default version.
	SchemaGroup, Schema, Version string
	// Destinations are the topics, queues and subjects it is sent through.
	Destinations []string
}

// message is a definition as the registry has it. The two options are read
// by hand: what is in them depends on the protocol and the envelope.
type message struct {
	Name             string                     `json:"name"`
	Envelope         string                     `json:"envelope"`
	EnvelopeMetadata map[string]json.RawMessage `json:"envelopemetadata"`
	Protocol         string                     `json:"protocol"`
	ProtocolOptions  map[string]json.RawMessage `json:"protocoloptions"`
	BaseMessage      string                     `json:"basemessage"`
	DataSchemaURI    string                     `json:"dataschemauri"`
	DataSchemaXID    string                     `json:"dataschemaxid"`
	Meta             *struct {
		XRef string `json:"xref"`
	} `json:"meta"`
}

type messageGroup struct {
	Envelope      string                     `json:"envelope"`
	Protocol      string                     `json:"protocol"`
	MessagesCount int                        `json:"messagescount"`
	Messages      map[string]json.RawMessage `json:"messages"`
}

type endpoint struct {
	messageGroup
	Usage           []string                   `json:"usage"`
	ProtocolOptions map[string]json.RawMessage `json:"protocoloptions"`
	MessageGroups   []string                   `json:"messagegroups"`
}

// definitions are a registry's message groups and endpoints.
type definitions struct {
	groups    map[string]messageGroup
	endpoints map[string]endpoint
}

// decodeEach decodes a collection one entity at a time: one that is not
// what the specification says is left out, not the rest with it.
func decodeEach[T any](raw map[string]json.RawMessage) (out map[string]T, odd int) {
	out = make(map[string]T, len(raw))
	for k, r := range raw {
		var v T
		if json.Unmarshal(r, &v) != nil {
			odd++
			continue
		}
		out[k] = v
	}
	return out, odd
}

// documentDefinitions reads them from a whole registry.
func documentDefinitions(raw []byte) (definitions, []string) {
	var doc struct {
		MessageGroups map[string]json.RawMessage `json:"messagegroups"`
		Endpoints     map[string]json.RawMessage `json:"endpoints"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return definitions{}, []string{"the message definitions are not what the specification says"}
	}
	var d definitions
	var a, b int
	d.groups, a = decodeEach[messageGroup](doc.MessageGroups)
	d.endpoints, b = decodeEach[endpoint](doc.Endpoints)
	return d, oddProblem(a+b, "message groups and endpoints")
}

func oddProblem(n int, what string) []string {
	if n == 0 {
		return nil
	}
	return []string{fmt.Sprintf("%d %s are not what the specification says", n, what)}
}

// definitions reads them from the API. A registry has only the models it
// wants, so one without messages or endpoints answers 404 and has none.
func (r *reader) definitions(ctx context.Context) (definitions, []string, error) {
	var d definitions
	var problems []string
	groups, err := r.optional(ctx, "messagegroups")
	if err != nil {
		return d, nil, err
	}
	endpoints, err := r.optional(ctx, "endpoints")
	if err != nil {
		return d, nil, err
	}
	var a, b int
	d.groups, a = decodeEach[messageGroup](groups)
	d.endpoints, b = decodeEach[endpoint](endpoints)
	problems = oddProblem(a+b, "message groups and endpoints")
	for _, id := range sortedKeys(d.groups) {
		g := d.groups[id]
		if len(g.Messages) == 0 {
			if g.Messages, err = r.optional(ctx, "messagegroups", id, "messages"); err != nil {
				return d, nil, err
			}
			d.groups[id] = g
		}
	}
	for _, id := range sortedKeys(d.endpoints) {
		e := d.endpoints[id]
		if len(e.Messages) == 0 && e.MessagesCount > 0 {
			if e.Messages, err = r.optional(ctx, "endpoints", id, "messages"); err != nil {
				return d, nil, err
			}
			d.endpoints[id] = e
		}
	}
	return d, problems, nil
}

func (r *reader) optional(ctx context.Context, path ...string) (map[string]json.RawMessage, error) {
	out, err := collection[json.RawMessage](ctx, r, "", path...)
	var status statusError
	if errors.As(err, &status) {
		switch status.code {
		case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
			return nil, nil
		}
	}
	return out, err
}

// messages lists the definitions that name a schema in this registry, each
// with the destinations of the endpoints it goes through.
func (d definitions) messages() (out []Message, problems []string) {
	type ref struct{ collection, group, id string }
	raw := map[ref]message{}
	odd := 0
	load := func(collection, group string, g messageGroup) {
		found, n := decodeEach[message](g.Messages)
		odd += n
		for id, m := range found {
			if m.Envelope == "" {
				m.Envelope = g.Envelope
			}
			if m.Protocol == "" {
				m.Protocol = g.Protocol
			}
			raw[ref{collection, group, id}] = m
		}
	}
	// Which destinations a message group is sent through.
	through := map[string][]string{}
	inline := map[string][]string{}
	for _, id := range sortedKeys(d.groups) {
		load("messagegroups", id, d.groups[id])
	}
	for _, id := range sortedKeys(d.endpoints) {
		e := d.endpoints[id]
		load("endpoints", id, e.messageGroup)
		// One that only manages subscriptions carries no messages.
		if len(e.Usage) > 0 && !slices.Contains(e.Usage, "producer") && !slices.Contains(e.Usage, "consumer") {
			continue
		}
		at := e.destinations()
		inline[id] = at
		for _, g := range e.MessageGroups {
			if p := xidParts(g, "messagegroups"); len(p) == 2 {
				through[p[1]] = append(through[p[1]], at...)
			}
		}
	}

	// find follows a reference to another definition in this registry.
	find := func(xid string) (ref, bool) {
		for _, c := range []string{"messagegroups", "endpoints"} {
			if p := xidParts(xid, c); len(p) >= 4 && p[2] == "messages" {
				r := ref{c, p[1], p[3]}
				_, ok := raw[r]
				return r, ok
			}
		}
		return ref{}, false
	}
	refs := slices.SortedFunc(maps.Keys(raw), func(a, b ref) int {
		return strings.Compare(a.collection+"\x00"+a.group+"\x00"+a.id, b.collection+"\x00"+b.group+"\x00"+b.id)
	})
	for _, r := range refs {
		m := raw[r]
		seen := map[ref]bool{r: true}
		for {
			base := m.BaseMessage
			if m.Meta != nil && m.Meta.XRef != "" {
				base = m.Meta.XRef
			}
			next, ok := find(base)
			if !ok || seen[next] {
				break
			}
			seen[next] = true
			m = raw[next].under(m)
		}
		group, schema, version := m.schemaRef()
		if schema == "" {
			continue
		}
		x := Message{Group: clean(r.group), ID: clean(r.id), Name: clean(m.Name), Type: clean(m.eventType(r.id)), SchemaGroup: clean(group), Schema: clean(schema), Version: clean(version)}
		x.Destinations = m.destinations()
		if r.collection == "endpoints" {
			x.Destinations = append(x.Destinations, inline[r.group]...)
		} else {
			x.Destinations = append(x.Destinations, through[r.group]...)
		}
		slices.Sort(x.Destinations)
		x.Destinations = slices.Compact(x.Destinations)
		if x.Type == "" && len(x.Destinations) == 0 {
			continue
		}
		if len(out) == MaxMessages {
			problems = append(problems, fmt.Sprintf("the registry has more than %d message definitions, and the rest were left out", MaxMessages))
			break
		}
		out = append(out, x)
	}
	return out, append(problems, oddProblem(odd, "message definitions")...)
}

// under is the definition over with what it leaves out taken from its base.
func (base message) under(over message) message {
	out := over
	if out.Name == "" {
		out.Name = base.Name
	}
	if out.Envelope == "" {
		out.Envelope = base.Envelope
	}
	if out.Protocol == "" {
		out.Protocol = base.Protocol
	}
	if out.DataSchemaURI == "" && out.DataSchemaXID == "" {
		out.DataSchemaURI, out.DataSchemaXID = base.DataSchemaURI, base.DataSchemaXID
	}
	merge := func(base, over map[string]json.RawMessage) map[string]json.RawMessage {
		m := maps.Clone(base)
		if m == nil {
			return over
		}
		maps.Copy(m, over)
		return m
	}
	out.EnvelopeMetadata = merge(base.EnvelopeMetadata, over.EnvelopeMetadata)
	out.ProtocolOptions = merge(base.ProtocolOptions, over.ProtocolOptions)
	// The chain goes on from the base.
	out.BaseMessage, out.Meta = base.BaseMessage, base.Meta
	return out
}

// schemaRef is the schema in this registry the message carries.
func (m message) schemaRef() (group, schema, version string) {
	for _, at := range []string{m.DataSchemaXID, m.DataSchemaURI} {
		p := xidParts(at, "schemagroups")
		if len(p) < 4 || p[2] != "schemas" {
			continue
		}
		if len(p) >= 6 && p[4] == "versions" {
			version = p[5]
		}
		return p[1], p[3], version
	}
	return "", "", ""
}

// xidParts splits a reference to an entity of this registry: an xid, or an
// address that ends in one. A registry gives addresses with the name it
// knows itself by, so the host says nothing; whether the entity is here
// shows when it is looked up.
func xidParts(ref, collection string) []string {
	u, err := url.Parse(strings.TrimSpace(ref))
	if err != nil {
		return nil
	}
	path := strings.TrimSuffix(u.EscapedPath(), "$details")
	i := strings.Index(path, "/"+collection+"/")
	if i < 0 {
		return nil
	}
	parts := strings.Split(strings.Trim(path[i:], "/"), "/")
	for i := range parts {
		if parts[i], err = url.PathUnescape(parts[i]); err != nil {
			return nil
		}
	}
	return parts
}

// eventType is the CloudEvents type. A definition that gives none is
// matched on its id, which the specification says should be the type.
func (m message) eventType(id string) string {
	if t := fixedValue(m.EnvelopeMetadata["type"]); t != "" {
		return t
	}
	if strings.HasPrefix(strings.ToLower(m.Envelope), "cloudevents") && len(m.EnvelopeMetadata["type"]) == 0 {
		return id
	}
	return ""
}

// fixedValue is a property's value, given as {"value": …} or as it is. One
// with a placeholder in it matches no single name, and neither does a
// filter with wildcards.
func fixedValue(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		var p struct {
			Value any `json:"value"`
		}
		if json.Unmarshal(raw, &p) != nil {
			return ""
		}
		s, _ = p.Value.(string)
	}
	if s = strings.TrimSpace(s); strings.ContainsAny(s, "{}") {
		return ""
	}
	return s
}

// destinationKeys are the options that name a destination, by protocol.
func destinationKeys(protocol string) []string {
	p := strings.ToUpper(protocol)
	switch {
	case strings.HasPrefix(p, "KAFKA"):
		return []string{"topic"}
	case strings.HasPrefix(p, "MQTT"):
		return []string{"topic", "topic_name"}
	case strings.HasPrefix(p, "NATS"):
		return []string{"subject"}
	case strings.HasPrefix(p, "AMQP"):
		return []string{"node"}
	}
	return nil
}

func destinationsIn(protocol string, options map[string]json.RawMessage) []string {
	var out []string
	for _, k := range destinationKeys(protocol) {
		if v := clean(fixedValue(options[k])); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func (m message) destinations() []string { return destinationsIn(m.Protocol, m.ProtocolOptions) }

// destinations are the endpoint's. An AMQP one may name its node only in
// the path of its address.
func (e endpoint) destinations() []string {
	out := destinationsIn(e.Protocol, e.ProtocolOptions)
	if len(out) > 0 || !strings.HasPrefix(strings.ToUpper(e.Protocol), "AMQP") {
		return out
	}
	var at []struct {
		URI string `json:"uri"`
	}
	if json.Unmarshal(e.ProtocolOptions["endpoints"], &at) != nil {
		return nil
	}
	for _, a := range at {
		if u, err := url.Parse(a.URI); err == nil {
			if node := clean(strings.Trim(u.Path, "/")); node != "" && !strings.ContainsAny(node, "{}") {
				out = append(out, node)
			}
		}
	}
	return out
}
