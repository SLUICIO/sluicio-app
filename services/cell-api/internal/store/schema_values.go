// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// SchemaAttribute is one attribute that names a message type (#52), with
// the spans it is read on.
type SchemaAttribute struct {
	Key string
	// Services limits it to these; empty is every service.
	Services []string
	// Kinds are the span kinds it is read on, in SchemaSpanKinds' words.
	Kinds []string
	// OnlyValues, when not nil, reads only these values: an attribute that
	// hit the limit on new schemas is still followed for the ones it has.
	OnlyValues []string
	// Without skips a span that has any of these attributes.
	Without []string
}

// SchemaSpanKinds are the span kinds as the schema setting names them.
// "internal" also covers a span whose kind was never set.
var SchemaSpanKinds = []string{"consumer", "producer", "server", "client", "internal"}

// SchemaValue is one value of a message-type attribute on one service, in
// one role and one environment.
type SchemaValue struct {
	Attribute   string
	Value       string
	ServiceName string
	SpanKind    string
	// Environment is as sent, before the aliases (CanonicalEnvironment).
	Environment string
	Spans       uint64
	FirstSeenAt time.Time
	LastSeenAt  time.Time
}

// MaxSchemaValueLen bounds a value that can name a schema. Anything longer
// is a payload or an error text, not a type.
const MaxSchemaValueLen = 200

// schemaValueGroups bounds the groups one read keeps. An attribute that
// turns out to hold an id has a value per span, and the read must not need
// memory in proportion to them to find that out.
const schemaValueGroups = 50000

// schemaSpanKindExpr folds SpanKind into SchemaSpanKinds' words.
const schemaSpanKindExpr = "if(lower(SpanKind) IN ('consumer', 'producer', 'server', 'client'), lower(SpanKind), 'internal')"

// SchemaValues reads the values of the message-type attributes on the spans
// in [from, to): for each value the service, span kind and environment it
// was seen with, most spans first. A span counts once, under the first
// attribute in attrs that applies to it.
//
// slice narrows the read to one integration's spans; nil reads them all.
func (s *Store) SchemaValues(ctx context.Context, attrs []SchemaAttribute, slice *IntegrationSlice, from, to time.Time) ([]SchemaValue, error) {
	q, args := schemaValuesSQL(attrs, slice, from, to)
	if q == "" {
		return nil, nil
	}
	rows, err := s.conn.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("schema values: %w", err)
	}
	defer rows.Close()
	var out []SchemaValue
	for rows.Next() {
		var idx uint8
		var v SchemaValue
		if err := rows.Scan(&idx, &v.Value, &v.ServiceName, &v.SpanKind, &v.Environment, &v.Spans, &v.FirstSeenAt, &v.LastSeenAt); err != nil {
			return nil, fmt.Errorf("schema values: scan: %w", err)
		}
		v.Attribute = attrs[idx-1].Key
		out = append(out, v)
	}
	return out, rows.Err()
}

// schemaPick is the SQL that reads a span's message type: which of the
// attributes applies to it (1-based, 0 for none), its value, and the
// condition that skips spans with none of them. value reads the column
// "attr"; direct is the same value for a place with no such column, empty
// for a span without one.
type schemaPick struct{ attr, value, direct, has string }

// pickSchema builds it; kind is where the span's kind is read, a column or
// schemaSpanKindExpr.
func pickSchema(attrs []SchemaAttribute, kind string) schemaPick {
	literals := func(vals []string) string {
		out := make([]string, len(vals))
		for i, v := range vals {
			out[i] = sqlString(v)
		}
		return "(" + strings.Join(out, ", ") + ")"
	}
	var pick, value, direct, keys []string
	for i, a := range attrs {
		v := "trimBoth(SpanAttributes[" + sqlString(a.Key) + "])"
		cond := []string{v + " != ''"}
		if a.OnlyValues != nil {
			if len(a.OnlyValues) == 0 {
				cond = append(cond, "0")
			} else {
				cond = append(cond, v+" IN "+literals(a.OnlyValues))
			}
		}
		if len(a.Kinds) > 0 {
			cond = append(cond, kind+" IN "+literals(a.Kinds))
		}
		if len(a.Services) > 0 {
			cond = append(cond, "ServiceName IN "+literals(a.Services))
		}
		for _, k := range a.Without {
			cond = append(cond, "trimBoth(SpanAttributes["+sqlString(k)+"]) = ''")
		}
		pick = append(pick, strings.Join(cond, " AND "), fmt.Sprint(i+1))
		value = append(value, fmt.Sprintf("attr = %d", i+1), v)
		direct = append(direct, strings.Join(cond, " AND "), v)
		keys = append(keys, sqlString(a.Key))
	}
	return schemaPick{
		attr:   "toUInt8(multiIf(" + strings.Join(pick, ", ") + ", 0))",
		value:  "multiIf(" + strings.Join(value, ", ") + ", '')",
		direct: "multiIf(" + strings.Join(direct, ", ") + ", '')",
		has:    "hasAny(mapKeys(SpanAttributes), [" + strings.Join(keys, ", ") + "])",
	}
}

func schemaValuesSQL(attrs []SchemaAttribute, slice *IntegrationSlice, from, to time.Time) (string, []any) {
	if len(attrs) == 0 || (slice != nil && len(slice.Services) == 0) {
		return "", nil
	}
	pick := pickSchema(attrs, "kind")
	args := []any{from, to}
	narrow := ""
	if slice != nil {
		ph := make([]string, len(slice.Services))
		for i, n := range slice.Services {
			ph[i] = "?"
			args = append(args, n)
		}
		narrow = " AND ServiceName IN (" + strings.Join(ph, ", ") + ")"
		if clause, cargs := attrGroupsClause(SpansPrimaryMap, slice.Groups, from, to); clause != "" {
			narrow += " AND " + clause
			args = append(args, cargs...)
		}
	}
	// hasAny(mapKeys(...)) is what the bloom filter on the map's keys
	// prunes by, so the spans of services that never send a type are
	// skipped without reading their attributes.
	return `
		SELECT attr, value, toString(ServiceName), toString(kind), toString(env),
		       toUInt64(count()) AS spans, min(Timestamp), max(Timestamp)
		FROM (
		    SELECT ServiceName, Timestamp,
		           ` + schemaSpanKindExpr + ` AS kind,
		           ` + environmentRawExprIn(SpansPrimaryMap) + ` AS env,
		           ` + pick.attr + ` AS attr,
		           ` + pick.value + ` AS value
		    FROM traces
		    WHERE ` + pick.has + `
		      AND Timestamp >= ? AND Timestamp < ?` + narrow + `
		)
		WHERE attr > 0 AND length(value) <= ` + fmt.Sprint(MaxSchemaValueLen) + `
		GROUP BY attr, value, ServiceName, kind, env
		ORDER BY spans DESC, value
		SETTINGS max_rows_to_group_by = ` + fmt.Sprint(schemaValueGroups) + `, group_by_overflow_mode = 'any'`, args
}
