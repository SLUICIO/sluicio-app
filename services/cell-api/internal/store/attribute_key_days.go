// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// AttributeKeyDay is one attribute key on one service's spans, in one
// environment, on one UTC day: what the attribute-key job keeps in Postgres
// so the pickers read days of keys instead of days of spans.
type AttributeKeyDay struct {
	ServiceName string
	// Environment is as sent, before the aliases (CanonicalEnvironment).
	Environment string
	Day         time.Time
	// Source is "span" or "resource": which map carried the key.
	Source string
	Key    string
	// Spans is the spans carrying it at or after AttributeKeyRead.CountFrom
	// and before CountTo. The rows before CountFrom are read so a key is
	// seen again, not counted again.
	Spans    uint64
	LastSeen time.Time
}

// AttributeKeyRead is one read of attribute keys from the spans.
type AttributeKeyRead struct {
	// Slice narrows the read to one integration's own spans. Nil reads
	// every service's.
	Slice *IntegrationSlice
	// From and To are the spans read, [From, To).
	From, To time.Time
	// CountFrom and CountTo are the spans counted, [CountFrom, CountTo).
	// An empty range counts nothing and only says which keys were there.
	CountFrom, CountTo time.Time
	// Services narrows a read of every service to these (the services
	// that took spans late); nil is all of them.
	Services []string
	// Hours narrows the read to the spans in these hours, for re-reading
	// what arrived late; nil is the whole range.
	Hours []time.Time
}

// MaxAttributeKeyLen bounds a key worth offering. Longer is a key built
// from data (a header name with an id in it), not a field anybody picks.
const MaxAttributeKeyLen = 200

// attributeKeyGroups bounds the groups one read keeps, so a service that
// puts ids in its attribute names cannot make the read need memory in
// proportion to its spans.
const attributeKeyGroups = 100000

// AttributeKeyDays reads which attribute keys the spans carried, per
// service, environment and day.
//
// Only the maps' keys are read (the .keys subcolumns), never their values:
// resource attribute values are most of a span's bytes and nothing here
// looks at them. Both maps are read in one pass over the rows so an
// integration's conditions are evaluated once, not once per map.
func (s *Store) AttributeKeyDays(ctx context.Context, rd AttributeKeyRead) ([]AttributeKeyDay, error) {
	q, args := attributeKeyDaysSQL(rd)
	if q == "" {
		return nil, nil
	}
	rows, err := s.conn.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("attribute key days: %w", err)
	}
	defer rows.Close()
	var out []AttributeKeyDay
	for rows.Next() {
		var r AttributeKeyDay
		if err := rows.Scan(&r.ServiceName, &r.Environment, &r.Day, &r.Source, &r.Key, &r.Spans, &r.LastSeen); err != nil {
			return nil, fmt.Errorf("attribute key days: scan: %w", err)
		}
		r.Day, r.LastSeen = r.Day.UTC(), r.LastSeen.UTC()
		out = append(out, r)
	}
	return out, rows.Err()
}

func attributeKeyDaysSQL(rd AttributeKeyRead) (string, []any) {
	if !rd.From.Before(rd.To) || (rd.Slice != nil && len(rd.Slice.Services) == 0) {
		return "", nil
	}
	countTo := rd.CountTo
	if countTo.Before(rd.CountFrom) {
		countTo = rd.CountFrom
	}
	args := []any{rd.CountFrom, countTo, rd.From, rd.To}
	in := func(names []string) string {
		ph := make([]string, len(names))
		for i, n := range names {
			ph[i] = "?"
			args = append(args, n)
		}
		return " AND ServiceName IN (" + strings.Join(ph, ", ") + ")"
	}
	narrow := ""
	switch {
	case rd.Slice != nil:
		narrow = in(rd.Slice.Services)
		if clause, cargs := attrGroupsClause(SpansPrimaryMap, rd.Slice.Groups, rd.From, rd.To); clause != "" {
			narrow += " AND " + clause
			args = append(args, cargs...)
		}
	case len(rd.Services) > 0:
		narrow = in(rd.Services)
	}
	if len(rd.Hours) > 0 {
		ph := make([]string, len(rd.Hours))
		for i, h := range rd.Hours {
			ph[i] = "?"
			args = append(args, h.UTC().Truncate(time.Hour))
		}
		narrow += " AND toStartOfHour(Timestamp) IN (" + strings.Join(ph, ", ") + ")"
	}
	return `
		SELECT toString(ServiceName), toString(env), day, tupleElement(sk, 1) AS source, tupleElement(sk, 2) AS key,
		       toUInt64(countIf(Timestamp >= ? AND Timestamp < ?)) AS spans, max(Timestamp)
		FROM (
		    SELECT ServiceName, Timestamp, toDate(Timestamp) AS day,
		           ` + environmentRawExprIn(SpansPrimaryMap) + ` AS env,
		           arrayJoin(arrayConcat(
		               arrayMap(k -> tuple('span', k), SpanAttributes.keys),
		               arrayMap(k -> tuple('resource', k), ResourceAttributes.keys))) AS sk
		    FROM traces
		    WHERE Timestamp >= ? AND Timestamp < ?` + narrow + `
		)
		WHERE key != '' AND length(key) <= ` + fmt.Sprint(MaxAttributeKeyLen) + `
		GROUP BY ServiceName, env, day, sk
		SETTINGS max_rows_to_group_by = ` + fmt.Sprint(attributeKeyGroups) + `, group_by_overflow_mode = 'any'`, args
}
