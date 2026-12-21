// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// How a page of messages is found.
//
// The list is ordered by when each message started within the searched
// slice, newest first, and a page is a hundred of them. Asked as one
// statement that means aggregating every message of the window to sort them
// and keep a hundred, again for each page; and since ClickHouse evaluates a
// WITH subquery wherever it is named, five times per page. Over a week of a
// busy integration a page took 0.4 to 5.6 s on a fast machine.
//
// So the window is read backwards from its end (or from the previous page)
// a slice of time at a time, until the page is full:
//
//   - the candidate pass finds the messages with a matching span in the
//     slice. It aggregates a timestamp and an error flag, nothing else: a
//     version that carried the attribute maps in the state of every trace
//     ended in "Memory limit (for query) exceeded".
//   - the detail pass reads the attributes, the summary and the true start
//     of those messages alone, around their own times.
//
// A message found in a slice may have started before it. The detail pass
// sees that and it is left for the slice it started in, so the order, and
// with it the cursor, is the one the single statement gave. It looks a day
// back for the start and a day on for the end: a message with more than a
// day between its spans is placed by what that shows.
const (
	// messageSliceMin is the narrowest first slice, messageSliceShare its
	// share of a longer window. Each next slice is widened by what the last
	// ones held, up to messageSliceGrowth times.
	messageSliceMin    = 15 * time.Minute
	messageSliceShare  = 96
	messageSliceGrowth = 8
	// messageReach is how far around a message its other spans are read.
	messageReach = 24 * time.Hour
	// messageContext is how far around a slice, and around the window, the
	// conditions about a whole trace are evaluated. Around the window as
	// the stored counts do it: a message across its edge belongs by what
	// the whole of it holds, or the list and the card differ by it.
	messageContext = time.Hour
)

// messageCandidate is a message with a matching span in a slice: its first
// one there, and whether any span read failed.
type messageCandidate struct {
	TraceID  string
	First    time.Time
	HasError bool
}

func (c messageCandidate) cursor() MessageCursor {
	return MessageCursor{FirstMatchNano: c.First.UnixNano(), TraceID: c.TraceID}
}

// before reports whether a sorts after b in the list: it started earlier,
// the trace id breaking a tie.
func (a MessageCursor) before(b MessageCursor) bool {
	if a.FirstMatchNano != b.FirstMatchNano {
		return a.FirstMatchNano < b.FirstMatchNano
	}
	return a.TraceID < b.TraceID
}

// SearchMessages is the structured-filter trace search. Behaves like
// SearchTraces but instead of one free-text needle it takes a list of
// already-built ClickHouse predicate fragments plus their arguments.
// Returns the same SearchTraceRow shape so the API layer is uniform.
//
// When the filter list is empty the result set is "every trace in the
// window" capped at limit, ordered most-recent-first — the UI uses
// this for the empty Messages view.
func (s *Store) SearchMessages(ctx context.Context, p MessagesSearchParams) ([]SearchTraceRow, error) {
	if p.Limit <= 0 {
		return nil, nil
	}
	// Binds and comparisons are in whole seconds; a slice never cuts one.
	from := p.From.UTC().Truncate(time.Second)
	end := MessageCursor{FirstMatchNano: p.To.UTC().Truncate(time.Second).Add(time.Second).UnixNano()}
	if p.Before != nil && p.Before.before(end) {
		end = *p.Before
	}
	// Some more than the page, for those that turn out to start earlier.
	perSlice := p.Limit + p.Limit/4 + 10
	width := max(p.To.Sub(p.From)/messageSliceShare, messageSliceMin)
	searched := time.Duration(0)
	var out []SearchTraceRow
	seen := map[string]bool{}
	for {
		at := time.Unix(0, end.FirstMatchNano).UTC()
		low := at.Add(-width).Truncate(time.Second)
		if low.Before(from) {
			low = from
		}
		found, err := s.messageCandidates(ctx, p, low, end, perSlice)
		if err != nil {
			return nil, err
		}
		// Everything that starts at or after next is now known.
		next := MessageCursor{FirstMatchNano: low.UnixNano()}
		full := len(found) == perSlice
		if full {
			next = found[len(found)-1].cursor()
		}
		if len(found) > 0 {
			rows, err := s.messageDetails(ctx, p, found)
			if err != nil {
				return nil, err
			}
			for _, r := range rows {
				start := MessageCursor{FirstMatchNano: r.FirstMatch.UnixNano(), TraceID: r.TraceID}
				if seen[r.TraceID] || start.before(next) {
					continue
				}
				seen[r.TraceID] = true
				out = append(out, r)
			}
			if len(out) >= p.Limit {
				return out[:p.Limit], nil
			}
		}
		if !full && !low.After(from) {
			return out, nil
		}
		end = next
		if full {
			continue
		}
		searched += at.Sub(low)
		width = min(max(nextMessageSlice(searched, len(out), p.Limit), 2*width), messageSliceGrowth*width)
	}
}

// nextMessageSlice is how much further back the rest of a page probably
// lies, half as much again for traffic that thins out.
func nextMessageSlice(searched time.Duration, found, limit int) time.Duration {
	if found == 0 {
		return 1 << 62 // as wide as the growth allows
	}
	return time.Duration(float64(searched) * float64(limit-found) / float64(found) * 1.5)
}

// within rebinds a predicate compiled for the search's whole window to
// [from, to]. The conditions about a whole trace (a match's children, all
// members of an integration) bind the window in lookups of their own, as
// exactly p.From and p.To; nothing else in a predicate is a time.
func (p MessagesSearchParams) within(args []any, from, to time.Time) []any {
	out := make([]any, len(args))
	for i, a := range args {
		out[i] = a
		if t, ok := a.(time.Time); ok {
			switch {
			case t.Equal(p.From):
				out[i] = from
			case t.Equal(p.To):
				out[i] = to
			}
		}
	}
	return out
}

// clip keeps t inside the search's window.
func (p MessagesSearchParams) clip(t time.Time) time.Time {
	if t.Before(p.From) {
		return p.From
	}
	if t.After(p.To) {
		return p.To
	}
	return t
}

// needsWholeTraces reports a condition that holds only once every member
// took part, which may be long after the message's first span.
func (p MessagesSearchParams) needsWholeTraces() bool {
	return slices.ContainsFunc(p.Clauses, func(c string) bool { return strings.Contains(c, "HAVING") })
}

// scope is the window and service allow-list, kept apart from the row
// predicates because the exclusion needs it without them. It is also what
// keeps a message's absence explicable: the anti-join looks only at spans
// the reader could have seen on this page, so nothing disappears because of
// a step outside it.
func (p MessagesSearchParams) scope(from, to time.Time) (string, []any) {
	sql := "Timestamp >= ? AND Timestamp <= ?"
	args := []any{from, to}
	if len(p.ServiceFilter) > 0 {
		sql += " AND ServiceName IN (" + strings.TrimSuffix(strings.Repeat("?,", len(p.ServiceFilter)), ",") + ")"
		args = append(args, anyStrings(p.ServiceFilter)...)
	}
	return sql, args
}

// buildMessageCandidatesSQL compiles the candidate pass: the messages with
// a matching span from low on and before end, newest first.
func buildMessageCandidatesSQL(p MessagesSearchParams, low time.Time, end MessageCursor, limit int) (string, []any) {
	// Spans after end belong to messages already listed, or to later ones
	// of a message that starts here. The latter matter only when the pass
	// filters on whether a message failed, or on all its members.
	high := p.clip(time.Unix(0, end.FirstMatchNano).UTC().Add(time.Second))
	if p.OnlyFailed || p.StatusOK {
		high = p.To
	}
	trace := high.Add(messageContext)
	if p.needsWholeTraces() {
		trace = p.To.Add(messageContext)
	}
	where, args := p.scope(low, high)
	for _, c := range p.Clauses {
		where += " AND " + c
	}
	args = append(args, p.within(p.Args, low.Add(-messageContext), trace)...)

	// One anti-join covers every negated row: excluding traces that have
	// a span matching A OR B is exactly "no span has A" AND "no span has
	// B", at one pass instead of one per row. A message that starts here
	// has no span before low, but may have them up to the window's end.
	if len(p.ExcludeClauses) > 0 {
		scope, scopeArgs := p.scope(low, p.To)
		where += fmt.Sprintf(" AND TraceId NOT IN (SELECT TraceId FROM traces WHERE %s AND (%s))",
			scope, strings.Join(p.ExcludeClauses, " OR "))
		args = append(args, scopeArgs...)
		args = append(args, p.ExcludeArgs...)
	}

	// The start span is looked for from a day before the slice, also
	// before the window, to an hour after the window (StartSpanBefore, the
	// rule the counts apply): a message that started before the window is
	// listed where the card counts it. Within the window it may lie up to a
	// day after the slice, for rows that ask for a later span than the
	// first.
	if len(p.StartSpans) > 0 {
		start := p
		start.ServiceFilter = p.StartServices
		until := high.Add(messageReach)
		if last := p.To.Add(StartSpanAfter); until.After(last) {
			until = last
		}
		scope, scopeArgs := start.scope(low.Add(-StartSpanBefore), until)
		where += " AND TraceId IN (SELECT TraceId FROM traces WHERE " + scope + " AND SpanName IN (" + marks(len(p.StartSpans)) + "))"
		args = append(args, scopeArgs...)
		args = append(args, anyStrings(p.StartSpans)...)
	}

	// The status filter and the cursor go in the HAVING so they apply
	// before the LIMIT: after it they would hide matches beyond the first
	// candidates and end the paging early.
	having := "(toUnixTimestamp64Nano(first_match) < ? OR (toUnixTimestamp64Nano(first_match) = ? AND TraceId < ?))"
	args = append(args, end.FirstMatchNano, end.FirstMatchNano, end.TraceID)
	switch {
	case p.OnlyFailed:
		having += " AND has_error = 1"
	case p.StatusOK:
		having += " AND has_error = 0"
	}
	args = append(args, limit)
	return fmt.Sprintf(`
		SELECT TraceId,
		       min(Timestamp)                    AS first_match,
		       countIf(StatusCode = 'Error') > 0 AS has_error
		FROM traces
		WHERE %s
		GROUP BY TraceId
		HAVING %s
		ORDER BY first_match DESC, TraceId DESC
		LIMIT ?`, where, having), args
}

func (s *Store) messageCandidates(ctx context.Context, p MessagesSearchParams, low time.Time, end MessageCursor, limit int) ([]messageCandidate, error) {
	sql, args := buildMessageCandidatesSQL(p, low, end, limit)
	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("search messages: %w", err)
	}
	defer rows.Close()
	var out []messageCandidate
	for rows.Next() {
		var c messageCandidate
		if err := rows.Scan(&c.TraceID, &c.First, &c.HasError); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// buildMessageDetailsSQL compiles the detail pass over the candidates,
// newest first as the candidate pass returns them.
//
// first_match is when the message started in the slice being searched: the
// earliest span that satisfied the query, inside the window and the
// services the reader may see. It is both the sort key and the time the row
// shows, because a list ordered by one number while displaying another
// reads as a broken sort, and was one.
//
// The predicates are applied here too because matched_* must describe the
// spans that MATCHED, not every span in the trace - the same distinction
// matchedSpanIDsExpr encodes.
//
// argMax orders on (Timestamp, SpanId), not Timestamp alone. Spans in one
// trace routinely share a timestamp, and argMax then picks among the tied
// rows arbitrarily - which row depends on the read order, so the same
// search could report a different span on every reload.
func buildMessageDetailsSQL(p MessagesSearchParams, found []messageCandidate) (string, []any) {
	ids := make([]any, len(found))
	for i, c := range found {
		ids[i] = c.TraceID
	}
	in := "TraceId IN (" + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + ")"
	newest, oldest := found[0].First.UTC(), found[len(found)-1].First.UTC()
	from, to := p.clip(oldest.Add(-messageReach)), p.clip(newest.Add(messageReach))
	// The same, as far as the conditions about a whole trace look.
	traceFrom, traceTo := from, to
	if from.Equal(p.From) {
		traceFrom = from.Add(-messageContext)
	}
	if to.Equal(p.To) || p.needsWholeTraces() {
		traceTo = p.To.Add(messageContext)
	}

	scope, args := p.scope(from, to)
	where := in + " AND " + scope
	args = append(slices.Clone(ids), args...)
	for _, c := range p.Clauses {
		where += " AND " + c
	}
	args = append(args, p.within(p.Args, traceFrom, traceTo)...)

	promoted, promotedArgs := promotedColumnSQL(p.PromotedKeys)
	promotedOuter := ""
	for i := range p.PromotedKeys {
		promotedOuter += fmt.Sprintf(",\n\t\t    s.promoted_%d", i)
	}
	args = append(args, promotedArgs...)

	// The summary reads the whole message, from an hour before the oldest
	// to a day after the newest, also the part outside the window. Unbounded it looked the trace ids up in
	// every stored day of the services: on a 2-CPU cell at 120M spans 22M
	// rows and up to 10 s for an hour's page.
	summaryWhere := in + " AND Timestamp >= ? AND Timestamp <= ?"
	args = append(args, ids...)
	args = append(args, oldest.Add(-time.Hour), newest.Add(messageReach))
	if p.SliceSummary {
		if len(p.ServiceFilter) > 0 {
			summaryWhere += " AND ServiceName IN (" + strings.TrimSuffix(strings.Repeat("?,", len(p.ServiceFilter)), ",") + ")"
			args = append(args, anyStrings(p.ServiceFilter)...)
		}
		for _, c := range p.SliceClauses {
			summaryWhere += " AND (" + c + ")"
		}
		args = append(args, p.within(p.SliceArgs, traceFrom, traceTo)...)
	}

	return fmt.Sprintf(`
		WITH matching AS (
		    SELECT TraceId,
		           min(Timestamp)                                  AS first_match,
		           countIf(StatusCode = 'Error') > 0               AS has_error,
		           argMax(ServiceName, (Timestamp, SpanId))        AS matched_service,
		           argMax(SpanName, (Timestamp, SpanId))           AS matched_span_name,
		           argMax(ResourceAttributes, (Timestamp, SpanId)) AS matched_resource_attrs,
		           argMax(SpanAttributes, (Timestamp, SpanId))     AS matched_span_attrs,
		           %s                                              AS matched_span_ids,
		           -- What failed (#42): the first exception an ERRORING
		           -- span recorded. The same spans has_error is computed
		           -- over (scope and predicates), so a message never names
		           -- an exception from a step the reader cannot see.
		           argMinIf(`+exceptionTypeExpr+`, Timestamp,
		                    StatusCode = 'Error' AND `+exceptionTypeExpr+` != '') AS exception_type,
		           argMinIf(`+exceptionMessageExpr+`, Timestamp,
		                    StatusCode = 'Error' AND `+exceptionTypeExpr+` != '') AS exception_message
		    FROM traces
		    WHERE %s
		    GROUP BY TraceId
		),
		summary AS (
		    SELECT TraceId,
		           min(Timestamp)                                                                                     AS span_start,
		           (max(toUnixTimestamp64Nano(Timestamp) + DurationNs) - min(toUnixTimestamp64Nano(Timestamp))) / 1000000 AS duration_ms,
		           toUInt64(count())                                                                                  AS total_spans,
		           toUInt64(length(arrayDistinct(groupArray(ServiceName))))                                           AS service_count%s
		    FROM traces
		    WHERE %s
		    GROUP BY TraceId
		)
		SELECT
		    s.TraceId,
		    m.first_match AS trace_start,
		    s.duration_ms,
		    m.has_error,
		    s.total_spans,
		    s.service_count,
		    m.matched_service,
		    m.matched_span_name,
		    m.matched_resource_attrs,
		    m.matched_span_attrs,
		    m.matched_span_ids,
		    m.exception_type,
		    m.exception_message,
		    m.first_match%s
		FROM summary AS s
		INNER JOIN matching AS m ON s.TraceId = m.TraceId
		ORDER BY m.first_match DESC, m.TraceId DESC
	`, matchedSpanIDsExpr(len(p.Clauses) > 0), where, promoted, summaryWhere, promotedOuter), args
}

func (s *Store) messageDetails(ctx context.Context, p MessagesSearchParams, found []messageCandidate) ([]SearchTraceRow, error) {
	// Whatever a filter on the status read past a day counts here too, so
	// the row's pill cannot disagree with the filter that selected it.
	failed := map[string]bool{}
	for _, c := range found {
		failed[c.TraceID] = c.HasError
	}
	sql, args := buildMessageDetailsSQL(p, found)
	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("search messages: details: %w", err)
	}
	defer rows.Close()

	var out []SearchTraceRow
	for rows.Next() {
		var r SearchTraceRow
		// The promoted values are scanned into a slice sized to the
		// request, then addressed positionally — the query built one
		// column per key in the same order, so index i is key i.
		promoted := make([]string, len(p.PromotedKeys))
		dest := []any{
			&r.TraceID, &r.TraceStart, &r.DurationMs, &r.HasError,
			&r.TotalSpans, &r.ServiceCount,
			&r.MatchedService, &r.MatchedSpanName,
			&r.MatchedResourceAttrs, &r.MatchedSpanAttrs,
			&r.MatchedSpanIDs,
			&r.ExceptionType, &r.ExceptionMessage,
			&r.FirstMatch,
		}
		for i := range promoted {
			dest = append(dest, &promoted[i])
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		r.HasError = r.HasError || failed[r.TraceID]
		r.Promoted = promoted
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool {
		a := MessageCursor{out[i].FirstMatch.UnixNano(), out[i].TraceID}
		return MessageCursor{out[j].FirstMatch.UnixNano(), out[j].TraceID}.before(a)
	})
	return out, nil
}
