// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package schemas

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// Discovery (#52): the span attributes an organization says name a message
// type. Every value becomes a schema, with the services it was seen on. A
// span says what a message is called, not what it looks like, so a
// discovered schema has no body until somebody adds one.

const (
	// OriginManual is a schema a person made, OriginDiscovered one the
	// telemetry did.
	OriginManual     = "manual"
	OriginDiscovered = "discovered"
	// OriginRegistry is one a schema registry keeps (#44).
	OriginRegistry = "registry"
)

// DirectionHandles is a link seen on a span that neither sends nor
// receives: the service works with the schema, and no more is known.
const DirectionHandles Direction = "handles"

// DiscoveryLimit is how many schemas one attribute may create. An
// attribute that turns out to hold an id has a value per message, and
// without a limit the catalogue would fill with them.
const DiscoveryLimit = 200

const (
	maxDiscoveryAttributes = 10
	maxDiscoveryAliases    = 500
	maxDiscoveryServices   = 200
)

// defaultKinds are the spans read when the setting does not say: a queue's
// two ends, where an attribute called "type" most likely is the message's.
var defaultKinds = []string{"consumer", "producer"}

// DiscoveryAttribute is one attribute that names a message type.
type DiscoveryAttribute struct {
	Key string `json:"key"`
	// Services limits it to these; empty is every service.
	Services []string `json:"services,omitempty"`
	// Kinds are the span kinds it is read on: consumer, producer, server,
	// client, internal (which includes spans without a kind).
	Kinds []string `json:"kinds"`
}

// Discovery is an organization's setting. Without attributes nothing is
// read and nothing is created.
type Discovery struct {
	// Attributes in order: when a span has several, the first one counts.
	Attributes []DiscoveryAttribute `json:"attributes"`
	// Aliases map a value as sent, in lower case, onto a schema's name.
	Aliases map[string]string `json:"aliases"`
	// AssumeWithinHours is how long after one service sent a schema another
	// may receive it and still be assumed to depend on it (#53). A queue
	// needs seconds and a nightly batch a day.
	AssumeWithinHours int `json:"assume_within_hours,omitempty"`
}

// DefaultAssumeWithinHours covers a nightly batch; MaxAssumeWithinHours is
// the longest the setting takes.
const (
	DefaultAssumeWithinHours = 24
	MaxAssumeWithinHours     = 7 * 24
)

// Window is AssumeWithinHours as a duration, with the default filled in.
func (d Discovery) Window() time.Duration {
	if d.AssumeWithinHours == 0 {
		return DefaultAssumeWithinHours * time.Hour
	}
	return time.Duration(d.AssumeWithinHours) * time.Hour
}

var discoveryKeyRe = regexp.MustCompile(`^[A-Za-z0-9_.\-/:]{1,128}$`)

// Normalize trims and validates the setting.
func (d Discovery) Normalize() (Discovery, error) {
	out := Discovery{Attributes: []DiscoveryAttribute{}, Aliases: map[string]string{}, AssumeWithinHours: d.AssumeWithinHours}
	if out.AssumeWithinHours == 0 {
		out.AssumeWithinHours = DefaultAssumeWithinHours
	}
	if out.AssumeWithinHours < 1 || out.AssumeWithinHours > MaxAssumeWithinHours {
		return out, fmt.Errorf("%w: the time between sending and receiving is between 1 and %d hours", ErrValidation, MaxAssumeWithinHours)
	}
	if len(d.Attributes) > maxDiscoveryAttributes {
		return out, fmt.Errorf("%w: at most %d attributes", ErrValidation, maxDiscoveryAttributes)
	}
	seen := map[string]bool{}
	for _, a := range d.Attributes {
		a.Key = strings.TrimSpace(a.Key)
		if !discoveryKeyRe.MatchString(a.Key) {
			return out, fmt.Errorf("%w: %q is not an attribute key", ErrValidation, a.Key)
		}
		if seen[a.Key] {
			return out, fmt.Errorf("%w: %s is listed twice", ErrValidation, a.Key)
		}
		seen[a.Key] = true
		clean := DiscoveryAttribute{Key: a.Key}
		for _, s := range a.Services {
			if s = strings.TrimSpace(s); s != "" && !slices.Contains(clean.Services, s) {
				clean.Services = append(clean.Services, s)
			}
		}
		if len(clean.Services) > maxDiscoveryServices {
			return out, fmt.Errorf("%w: %s is limited to more than %d services", ErrValidation, a.Key, maxDiscoveryServices)
		}
		for _, k := range a.Kinds {
			if !slices.Contains(store.SchemaSpanKinds, k) {
				return out, fmt.Errorf("%w: span kind must be one of %s", ErrValidation, strings.Join(store.SchemaSpanKinds, ", "))
			}
		}
		kinds := a.Kinds
		if len(kinds) == 0 {
			kinds = defaultKinds
		}
		// In the fixed order, so two equal choices are equal.
		for _, k := range store.SchemaSpanKinds {
			if slices.Contains(kinds, k) {
				clean.Kinds = append(clean.Kinds, k)
			}
		}
		out.Attributes = append(out.Attributes, clean)
	}
	if len(d.Aliases) > maxDiscoveryAliases {
		return out, fmt.Errorf("%w: at most %d aliases", ErrValidation, maxDiscoveryAliases)
	}
	for from, to := range d.Aliases {
		from, to = strings.ToLower(strings.TrimSpace(from)), strings.TrimSpace(to)
		if from == "" || to == "" || len(from) > store.MaxSchemaValueLen || len(to) > store.MaxSchemaValueLen {
			return out, fmt.Errorf("%w: an alias needs a value and a name, each at most %d characters", ErrValidation, store.MaxSchemaValueLen)
		}
		out.Aliases[from] = to
	}
	return out, nil
}

// Enabled reports whether there is anything to discover.
func (d Discovery) Enabled() bool { return len(d.Attributes) > 0 }

// NameFor is the schema a value as sent belongs to.
func (d Discovery) NameFor(value string) string {
	value = strings.TrimSpace(value)
	if to, ok := d.Aliases[strings.ToLower(value)]; ok {
		return to
	}
	return value
}

// Covers reports whether the setting still reads this attribute on this
// service and span kind.
func (d Discovery) Covers(attribute, service, kind string) bool {
	for _, a := range d.Attributes {
		if a.Key == attribute {
			return (len(a.Services) == 0 || slices.Contains(a.Services, service)) && slices.Contains(a.Kinds, kind)
		}
	}
	return false
}

// DirectionOf is what a span of this kind did with the schema. Server and
// client count, so services that call each other over HTTP with no queue
// between them link up too.
func DirectionOf(kind string) Direction {
	switch kind {
	case "consumer", "server":
		return DirectionIn
	case "producer", "client":
		return DirectionOut
	}
	return DirectionHandles
}

// StoppedAttribute is an attribute that reached DiscoveryLimit.
type StoppedAttribute struct {
	// Over is how many values had no room the last time they were read.
	Over int `json:"over"`
	// Examples are some of them, to show what the attribute holds.
	Examples []string `json:"examples"`
}

// DiscoveryState is the setting with what the job last reported.
type DiscoveryState struct {
	Config Discovery
	// Stopped is keyed by attribute.
	Stopped   map[string]StoppedAttribute
	LastRunAt *time.Time
	UpdatedAt time.Time
}

// PreviewValue is one schema a setting would create or link.
type PreviewValue struct {
	Name      string `json:"name"`
	Attribute string `json:"attribute"`
	// Values are the values as sent, when they differ from the name.
	Values     []string    `json:"values,omitempty"`
	Spans      uint64      `json:"spans"`
	Services   []string    `json:"services"`
	Directions []Direction `json:"directions"`
}

// Preview groups what was read into the schemas the setting gives, most
// spans first.
func (d Discovery) Preview(rows []store.SchemaValue) []PreviewValue {
	index := map[string]int{}
	out := []PreviewValue{}
	for _, r := range rows {
		name := d.NameFor(r.Value)
		i, ok := index[name]
		if !ok {
			i = len(out)
			index[name] = i
			out = append(out, PreviewValue{Name: name, Attribute: r.Attribute})
		}
		p := &out[i]
		p.Spans += r.Spans
		if r.Value != name && !slices.Contains(p.Values, r.Value) {
			p.Values = append(p.Values, r.Value)
		}
		if !slices.Contains(p.Services, r.ServiceName) {
			p.Services = append(p.Services, r.ServiceName)
		}
		if dir := DirectionOf(r.SpanKind); !slices.Contains(p.Directions, dir) {
			p.Directions = append(p.Directions, dir)
		}
	}
	for i := range out {
		slices.Sort(out[i].Values)
		slices.Sort(out[i].Services)
		slices.SortFunc(out[i].Directions, compareDirections)
	}
	slices.SortStableFunc(out, func(a, b PreviewValue) int {
		if a.Spans != b.Spans {
			if a.Spans > b.Spans {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

var directionOrder = map[Direction]int{DirectionIn: 0, DirectionOut: 1, DirectionHandles: 2}

func compareDirections(a, b Direction) int { return directionOrder[a] - directionOrder[b] }

// readAttributes is the setting as the telemetry read takes it. known
// holds the values already followed, per attribute that has stopped.
func (d Discovery) readAttributes(known map[string][]string) []store.SchemaAttribute {
	out := make([]store.SchemaAttribute, len(d.Attributes))
	for i, a := range d.Attributes {
		out[i] = store.SchemaAttribute{Key: a.Key, Services: a.Services, Kinds: a.Kinds, OnlyValues: known[a.Key]}
	}
	return out
}

// ReadAttributes is the setting as store.SchemaValues takes it.
func (d Discovery) ReadAttributes() []store.SchemaAttribute { return d.readAttributes(nil) }
