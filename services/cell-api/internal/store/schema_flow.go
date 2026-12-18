// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// SchemaSpan is one span of a trace that carries a message type somewhere
// (#53), with what is needed to follow it up to the spans that caused it.
// Ids are hashes except in the links: they are only compared within a read.
type SchemaSpan struct {
	Trace, Span, Parent uint64
	ServiceName         string
	// SpanKind is in SchemaSpanKinds' words.
	SpanKind  string
	Timestamp time.Time
	// Attribute is the message-type attribute it carries, empty for a span
	// that carries none and only stands between two that do.
	Attribute, Value string
	// Environment is as sent, before the aliases. Only with an Attribute.
	Environment string
	Destination string
	// LinkTraces and LinkSpans are what it links to, pairwise.
	LinkTraces, LinkSpans []string
}

// schemaLookback is how long before the hour read a span that caused one in
// it may have started, and schemaSkew how far a clock may be ahead.
const (
	schemaLookback = time.Hour
	schemaSkew     = time.Minute
)

// schemaDestinationExpr is the queue or topic of a span. A temporary or
// anonymous one has a name made up for the occasion, which says nothing.
const schemaDestinationExpr = `if(SpanAttributes['messaging.destination.temporary'] = 'true' OR SpanAttributes['messaging.destination.anonymous'] = 'true', '',
		               substring(coalesce(nullIf(SpanAttributes['messaging.destination.name'], ''), SpanAttributes['messaging.destination']), 1, 200))`

// SchemaSpans hands every span of the traces that carry a message type on a
// span in [from, to) to each, one trace at a time and whole, including the
// hour before: a span's causes start before it. Spans outside [from, to) are
// there to be followed, not counted.
func (s *Store) SchemaSpans(ctx context.Context, attrs []SchemaAttribute, from, to time.Time, each func([]SchemaSpan) error) error {
	if len(attrs) == 0 {
		return nil
	}
	pick := pickSchema(attrs, "kind")
	q := `
		SELECT cityHash64(TraceId) AS trace, cityHash64(SpanId), if(ParentSpanId = '', 0, cityHash64(ParentSpanId)),
		       toString(ServiceName), toString(kind), Timestamp, attr, value,
		       if(attr > 0, toString(env), ''), if(attr > 0, destination, ''), LinkTraceIds, LinkSpanIds
		FROM (
		    SELECT TraceId, SpanId, ParentSpanId, ServiceName, Timestamp, LinkTraceIds, LinkSpanIds,
		           ` + schemaSpanKindExpr + ` AS kind,
		           ` + environmentRawExprIn(SpansPrimaryMap) + ` AS env,
		           ` + pick.attr + ` AS attr,
		           ` + pick.value + ` AS value,
		           ` + schemaDestinationExpr + ` AS destination
		    FROM traces
		    WHERE Timestamp >= ? AND Timestamp < ?
		      AND TraceId IN (
		          SELECT TraceId FROM (
		              SELECT TraceId, ServiceName, SpanAttributes, ` + schemaSpanKindExpr + ` AS kind
		              FROM traces
		              WHERE ` + pick.has + ` AND Timestamp >= ? AND Timestamp < ?
		          ) WHERE kind != 'internal' AND ` + pick.attr + ` > 0
		      )
		)
		ORDER BY trace, Timestamp`
	rows, err := s.conn.Query(ctx, q, from.Add(-schemaLookback), to.Add(schemaSkew), from, to)
	if err != nil {
		return fmt.Errorf("schema spans: %w", err)
	}
	defer rows.Close()
	var trace []SchemaSpan
	for rows.Next() {
		var sp SchemaSpan
		var attr uint8
		if err := rows.Scan(&sp.Trace, &sp.Span, &sp.Parent, &sp.ServiceName, &sp.SpanKind, &sp.Timestamp, &attr, &sp.Value,
			&sp.Environment, &sp.Destination, &sp.LinkTraces, &sp.LinkSpans); err != nil {
			return fmt.Errorf("schema spans: scan: %w", err)
		}
		if attr > 0 && len(sp.Value) <= MaxSchemaValueLen {
			sp.Attribute = attrs[attr-1].Key
		}
		if len(trace) > 0 && trace[0].Trace != sp.Trace {
			if err := each(trace); err != nil {
				return err
			}
			trace = trace[:0]
		}
		trace = append(trace, sp)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("schema spans: %w", err)
	}
	if len(trace) > 0 {
		return each(trace)
	}
	return nil
}

// LinkedSchemaSpan is a span that carries a message type in a trace another
// span links to, with its ids as sent.
type LinkedSchemaSpan struct {
	TraceID, SpanID                                      string
	ServiceName, SpanKind, Attribute, Value, Environment string
}

// linkedTraces bounds one LinkedSchemaSpans read.
const linkedTraces = 2000

// LinkedSchemaSpans reads the spans that carry a message type in the given
// traces, started in [from, to).
func (s *Store) LinkedSchemaSpans(ctx context.Context, attrs []SchemaAttribute, traceIDs []string, from, to time.Time) ([]LinkedSchemaSpan, error) {
	var out []LinkedSchemaSpan
	if len(attrs) == 0 {
		return out, nil
	}
	pick := pickSchema(attrs, "kind")
	for ids := range slices.Chunk(traceIDs, linkedTraces) {
		rows, err := s.conn.Query(ctx, `
			SELECT TraceId, SpanId, toString(ServiceName), toString(kind), attr, value, toString(env)
			FROM (
			    SELECT TraceId, SpanId, ServiceName,
			           `+schemaSpanKindExpr+` AS kind,
			           `+environmentRawExprIn(SpansPrimaryMap)+` AS env,
			           `+pick.attr+` AS attr,
			           `+pick.value+` AS value
			    FROM traces
			    WHERE `+pick.has+` AND Timestamp >= ? AND Timestamp < ? AND TraceId IN (?)
			)
			WHERE attr > 0 AND kind != 'internal' AND length(value) <= `+fmt.Sprint(MaxSchemaValueLen), from, to, ids)
		if err != nil {
			return nil, fmt.Errorf("linked schema spans: %w", err)
		}
		for rows.Next() {
			var sp LinkedSchemaSpan
			var attr uint8
			if err := rows.Scan(&sp.TraceID, &sp.SpanID, &sp.ServiceName, &sp.SpanKind, &attr, &sp.Value, &sp.Environment); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("linked schema spans: scan: %w", err)
			}
			sp.Attribute = attrs[attr-1].Key
			out = append(out, sp)
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return nil, fmt.Errorf("linked schema spans: %w", err)
		}
	}
	return out, nil
}

// SchemaIDMatch is one message type sent by one service and one received by
// another, with the same message or correlation id on both.
type SchemaIDMatch struct {
	Sent, Received SchemaValue
	Hour           time.Time
	Matches        uint64
	LastSeenAt     time.Time
}

// schemaIDKeys are the attributes that identify a message or the exchange it
// is part of, in the current and the previous messaging conventions.
var schemaIDKeys = []string{
	"messaging.message.id", "messaging.message.conversation_id",
	"messaging.message_id", "messaging.conversation_id", "cloudevents.event_id",
}

// schemaIDRows bounds the sent messages one SchemaIDMatches read holds. Past
// it the read stops early: some matches are as good an answer as all.
const schemaIDRows = 2_000_000

// SchemaIDMatches finds the messages these services received in [from, to)
// whose id is also on a message another of them sent, at most window before.
func (s *Store) SchemaIDMatches(ctx context.Context, attrs []SchemaAttribute, services []string, from, to time.Time, window time.Duration) ([]SchemaIDMatch, error) {
	if len(attrs) == 0 || len(services) < 2 {
		return nil, nil
	}
	pick := pickSchema(attrs, "kind")
	ids := make([]string, len(schemaIDKeys))
	for i, k := range schemaIDKeys {
		ids[i] = "SpanAttributes[" + sqlString(k) + "]"
	}
	side := func(kinds string) string {
		return `(
			SELECT attr, value, toString(ServiceName) AS svc, toString(kind) AS kind, toString(env) AS env, Timestamp AS ts,
			       arrayJoin(arrayDistinct(arrayFilter(x -> x != '', [` + strings.Join(ids, ", ") + `]))) AS id
			FROM (
			    SELECT ServiceName, Timestamp, SpanAttributes,
			           ` + schemaSpanKindExpr + ` AS kind,
			           ` + environmentRawExprIn(SpansPrimaryMap) + ` AS env,
			           ` + pick.attr + ` AS attr,
			           ` + pick.value + ` AS value
			    FROM traces
			    WHERE ` + pick.has + ` AND ServiceName IN (?) AND Timestamp >= ? AND Timestamp < ?
			)
			WHERE attr > 0 AND kind IN (` + kinds + `) AND length(value) <= ` + fmt.Sprint(MaxSchemaValueLen) + `
		)`
	}
	rows, err := s.conn.Query(ctx, `
		SELECT p.attr, p.value, p.svc, p.kind, p.env, c.attr, c.value, c.svc, c.kind, c.env,
		       toStartOfHour(c.ts) AS hour, toUInt64(count()), max(c.ts)
		FROM `+side("'consumer', 'server'")+` AS c
		INNER JOIN `+side("'producer', 'client'")+` AS p ON p.id = c.id
		WHERE p.svc != c.svc AND p.ts <= c.ts + INTERVAL 1 MINUTE AND p.ts >= c.ts - INTERVAL ? SECOND
		GROUP BY p.attr, p.value, p.svc, p.kind, p.env, c.attr, c.value, c.svc, c.kind, c.env, hour
		SETTINGS max_rows_in_join = `+fmt.Sprint(schemaIDRows)+`, join_overflow_mode = 'break'`,
		services, from, to, services, from.Add(-window), to.Add(schemaSkew), int64(window/time.Second))
	if err != nil {
		return nil, fmt.Errorf("schema id matches: %w", err)
	}
	defer rows.Close()
	var out []SchemaIDMatch
	for rows.Next() {
		var m SchemaIDMatch
		var pa, ca uint8
		if err := rows.Scan(&pa, &m.Sent.Value, &m.Sent.ServiceName, &m.Sent.SpanKind, &m.Sent.Environment,
			&ca, &m.Received.Value, &m.Received.ServiceName, &m.Received.SpanKind, &m.Received.Environment,
			&m.Hour, &m.Matches, &m.LastSeenAt); err != nil {
			return nil, fmt.Errorf("schema id matches: scan: %w", err)
		}
		m.Sent.Attribute, m.Received.Attribute = attrs[pa-1].Key, attrs[ca-1].Key
		out = append(out, m)
	}
	return out, rows.Err()
}
