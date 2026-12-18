// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// MessageSchemaValue is one message type in one trace, on one service in
// one role.
type MessageSchemaValue struct {
	TraceID     string
	Value       string
	ServiceName string
	SpanKind    string
	FirstAt     time.Time
}

// messageSchemaRowCap bounds one read, like payloadLinkRowCap.
const messageSchemaRowCap = 50000

// SchemaSpanKind is one of SchemaSpanKinds for a span's kind as stored, as
// schemaSpanKindExpr folds it.
func SchemaSpanKind(kind string) string {
	switch k := strings.ToLower(kind); k {
	case "consumer", "producer", "server", "client":
		return k
	}
	return "internal"
}

// MessageSchemaValues reads the message types of the given traces from
// `from` on, earliest first. slice narrows it to some services and the spans
// that meet the conditions; one with no services reads them all.
func (s *Store) MessageSchemaValues(ctx context.Context, traceIDs []string, attrs []SchemaAttribute, slice IntegrationSlice, from time.Time) ([]MessageSchemaValue, error) {
	if len(traceIDs) == 0 || len(attrs) == 0 {
		return nil, nil
	}
	list := func(vals []string, args []any) (string, []any) {
		ph := make([]string, len(vals))
		for i, v := range vals {
			ph[i] = "?"
			args = append(args, v)
		}
		return "(" + strings.Join(ph, ",") + ")", args
	}
	pick := pickSchema(attrs, "kind")
	ids, args := list(traceIDs, []any{from})
	where := pick.has + " AND Timestamp >= ? AND TraceId IN " + ids
	if len(slice.Services) > 0 {
		var in string
		in, args = list(slice.Services, args)
		where += " AND ServiceName IN " + in
	}
	if clause, cargs := attrGroupsClause(SpansPrimaryMap, slice.Groups, from, time.Now()); clause != "" {
		where += " AND " + clause
		args = append(args, cargs...)
	}
	rows, err := s.conn.Query(ctx, `
		SELECT TraceId, value, toString(ServiceName), toString(kind), min(Timestamp) AS first_at
		FROM (
		    SELECT TraceId, ServiceName, Timestamp,
		           `+schemaSpanKindExpr+` AS kind,
		           `+pick.attr+` AS attr,
		           `+pick.value+` AS value
		    FROM traces
		    WHERE `+where+`
		)
		WHERE attr > 0 AND length(value) <= `+fmt.Sprint(MaxSchemaValueLen)+`
		GROUP BY TraceId, value, ServiceName, kind
		ORDER BY first_at, ServiceName, kind, value
		LIMIT `+fmt.Sprint(messageSchemaRowCap), args...)
	if err != nil {
		return nil, fmt.Errorf("message schema values: %w", err)
	}
	defer rows.Close()
	var out []MessageSchemaValue
	for rows.Next() {
		var v MessageSchemaValue
		if err := rows.Scan(&v.TraceID, &v.Value, &v.ServiceName, &v.SpanKind, &v.FirstAt); err != nil {
			return nil, fmt.Errorf("message schema values: scan: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// SchemaClause is the condition "this span's message type is one of these":
// exact as sent, or folded, which are lower case and matched whatever the
// case. With nothing to match it is false, so a filter on a schema the
// telemetry never names finds nothing rather than everything.
func SchemaClause(attrs []SchemaAttribute, exact, folded []string) (string, []any) {
	if len(attrs) == 0 || len(exact)+len(folded) == 0 {
		return "0", nil
	}
	pick := pickSchema(attrs, schemaSpanKindExpr)
	var parts []string
	var args []any
	add := func(expr string, vals []string) {
		if len(vals) == 0 {
			return
		}
		parts = append(parts, expr+" IN ("+strings.TrimSuffix(strings.Repeat("?,", len(vals)), ",")+")")
		for _, v := range vals {
			args = append(args, v)
		}
	}
	add(pick.direct, exact)
	add("lowerUTF8("+pick.direct+")", folded)
	return "(" + pick.has + " AND (" + strings.Join(parts, " OR ") + "))", args
}
