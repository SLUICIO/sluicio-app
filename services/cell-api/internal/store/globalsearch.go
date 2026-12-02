// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Reads behind the top-bar search. They run while somebody types, over a
// wide window, for a handful of rows of which only a name is shown, so
// they read the columns that takes and no more. SearchTraces and
// MetricCatalog answer their own pages: full trace summaries and
// attribute maps, and values with sparklines.

package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// spanTextMatch is free text over a span: its names, its error and its
// attributes. Nine binds, all the needle.
const spanTextMatch = `(
		        positionCaseInsensitive(ServiceName, ?) > 0
		        OR positionCaseInsensitive(SpanName, ?) > 0
		        OR positionCaseInsensitive(StatusMessage, ?) > 0
		        OR positionCaseInsensitive(ExceptionType, ?) > 0
		        OR positionCaseInsensitive(ExceptionMessage, ?) > 0
		        OR arrayExists(x -> positionCaseInsensitive(x, ?) > 0, mapKeys(SpanAttributes))
		        OR arrayExists(x -> positionCaseInsensitive(x, ?) > 0, mapValues(SpanAttributes))
		        OR arrayExists(x -> positionCaseInsensitive(x, ?) > 0, mapKeys(ResourceAttributes))
		        OR arrayExists(x -> positionCaseInsensitive(x, ?) > 0, mapValues(ResourceAttributes))
		    )`

// MessageHit is one message found by free text: its latest matching span.
type MessageHit struct {
	TraceID  string
	Service  string
	SpanName string
	At       time.Time
}

// FindMessages returns the messages with a span matching q, latest first.
// serviceIn, accessClause and accessArgs bound the read as in SearchTraces.
func (s *Store) FindMessages(ctx context.Context, q string, from, to time.Time, limit int, serviceIn []string, accessClause string, accessArgs []any) ([]MessageHit, error) {
	where := []string{"Timestamp >= ?", "Timestamp <= ?"}
	args := []any{from, to}
	if len(serviceIn) > 0 {
		clause, cargs := inClause("ServiceName", serviceIn)
		where = append(where, clause)
		args = append(args, cargs...)
	}
	if strings.TrimSpace(accessClause) != "" {
		where = append(where, accessClause)
		args = append(args, accessArgs...)
	}
	where = append(where, spanTextMatch)
	for i := 0; i < strings.Count(spanTextMatch, "?"); i++ {
		args = append(args, q)
	}
	args = append(args, limit)
	rows, err := s.conn.Query(ctx, `
		SELECT TraceId,
		       argMax(ServiceName, (Timestamp, SpanId)),
		       argMax(SpanName, (Timestamp, SpanId)),
		       max(Timestamp) AS latest
		FROM traces
		WHERE `+strings.Join(where, " AND ")+`
		GROUP BY TraceId
		ORDER BY latest DESC, TraceId DESC
		LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("find messages: %w", err)
	}
	defer rows.Close()
	var out []MessageHit
	for rows.Next() {
		var m MessageHit
		if err := rows.Scan(&m.TraceID, &m.Service, &m.SpanName, &m.At); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MetricNameHit is one metric found by name.
type MetricNameHit struct {
	Name string
	Type string
}

// FindMetricNames returns the metrics whose name contains q, those that
// begin with it first.
func (s *Store) FindMetricNames(ctx context.Context, q string, from, to time.Time, limit int, serviceIn []string) ([]MetricNameHit, error) {
	where, args := metricPredicates(MetricCatalogParams{ServiceIn: serviceIn, NameQuery: q, From: from, To: to})
	args = append(args, q, limit)
	rows, err := s.conn.Query(ctx, `
		SELECT MetricName, any(MetricType)
		FROM metrics
		WHERE `+strings.Join(where, " AND ")+`
		GROUP BY MetricName
		ORDER BY positionCaseInsensitive(MetricName, ?) = 1 DESC, MetricName
		LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("find metric names: %w", err)
	}
	defer rows.Close()
	var out []MetricNameHit
	for rows.Next() {
		var m MetricNameHit
		if err := rows.Scan(&m.Name, &m.Type); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
