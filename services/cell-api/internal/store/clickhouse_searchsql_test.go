// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The message search is compiled, not written, and the thing that broke
// in production was its SHAPE: a single aggregation pass carried both
// attribute maps in the state of every trace in the window and only then
// applied the LIMIT. On a busy service that is millions of groups each
// holding a copy of two maps, which ClickHouse answers with "Memory
// limit (for query) exceeded" rather than a slow page.
//
// These tests pin the two-pass shape and the bind order, because both are
// invisible at the call site and expensive to get wrong. What the passes
// find is compared with the plain statement in messages_search_live_test.go.

package store

import (
	"strings"
	"testing"
	"time"
)

func baseParams() MessagesSearchParams {
	return MessagesSearchParams{
		From:  time.Unix(1000, 0).UTC(),
		To:    time.Unix(2000, 0).UTC(),
		Limit: 25,
	}
}

// candidatesSQL is the candidate pass over the search's whole window.
func candidatesSQL(p MessagesSearchParams) (string, []any) {
	end := MessageCursor{FirstMatchNano: p.To.UnixNano()}
	if p.Before != nil {
		end = *p.Before
	}
	return buildMessageCandidatesSQL(p, p.From, end, p.Limit)
}

func detailsSQL(p MessagesSearchParams) (string, []any) {
	return buildMessageDetailsSQL(p, []messageCandidate{
		{TraceID: "newer", First: time.Unix(1900, 0)},
		{TraceID: "older", First: time.Unix(1800, 0)},
	})
}

func wantBinds(t *testing.T, sql string, got, want []any) {
	t.Helper()
	if n := strings.Count(sql, "?"); n != len(got) {
		t.Fatalf("%d placeholders, %d binds", n, len(got))
	}
	if len(got) < len(want) {
		t.Fatalf("got %d binds %v, want at least %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("bind %d = %v, want %v (full: %v)", i, got[i], want[i], got)
		}
	}
}

// The candidate pass must aggregate only what the ordering and filters
// need. An attribute map in here is the defect that caused the outage.
func TestCandidatePassCarriesNoAttributeMaps(t *testing.T) {
	cand, _ := candidatesSQL(baseParams())
	for _, forbidden := range []string{"ResourceAttributes", "SpanAttributes", "groupArray"} {
		if strings.Contains(cand, forbidden) {
			t.Errorf("the candidate pass aggregates %s; that state is held for every trace in the slice", forbidden)
		}
	}
	// min, not max: the message's time is when it started in this slice
	// (see TestMessagesAreOrderedByTheTimeTheyShow).
	for _, want := range []string{"min(Timestamp)", "countIf(StatusCode = 'Error')", "LIMIT ?"} {
		if !strings.Contains(cand, want) {
			t.Errorf("candidate pass is missing %q:\n%s", want, cand)
		}
	}
}

// ...and the expensive pass must be restricted to the survivors, named one
// by one: as a subquery the candidates were found again at every mention.
func TestAttributesAreReadOnlyForCandidates(t *testing.T) {
	sql, args := detailsSQL(baseParams())
	for _, part := range []string{between(t, sql, "matching AS (", "summary AS ("), between(t, sql, "summary AS (", "SELECT\n\t\t    s.TraceId")} {
		if !strings.Contains(part, "TraceId IN (?,?)") || strings.Contains(part, "IN (SELECT") {
			t.Errorf("the pass is not restricted to the candidates:\n%s", part)
		}
	}
	for _, want := range []string{"argMax(ResourceAttributes", "argMax(SpanAttributes"} {
		if !strings.Contains(sql, want) {
			t.Errorf("attribute pass lost %q", want)
		}
	}
	p := baseParams()
	wantBinds(t, sql, args, []any{"newer", "older", p.From, p.To, "newer", "older"})
}

// matched_* must describe the spans that MATCHED, not every span in the
// trace, so the predicates have to be applied in both passes. Dropping
// them from the second is a silent correctness change: a search for one
// span name would start reporting some other span's attributes.
func TestPredicatesApplyToBothPasses(t *testing.T) {
	p := baseParams()
	p.ServiceFilter = []string{"checkout-api", "orders"}
	p.Clauses = []string{"SpanName = ?"}
	p.Args = []any{"Error Detected"}
	cand, cargs := candidatesSQL(p)
	wantBinds(t, cand, cargs, []any{p.From, p.To, "checkout-api", "orders", "Error Detected"})
	det, dargs := detailsSQL(p)
	wantBinds(t, det, dargs, []any{"newer", "older", p.From, p.To, "checkout-api", "orders", "Error Detected"})
	for _, sql := range []string{cand, det} {
		if strings.Count(sql, "SpanName = ?") != 1 || strings.Count(sql, "ServiceName IN (?,?)") != 1 {
			t.Errorf("the predicates are not applied once:\n%s", sql)
		}
	}
}

// The cursor and status filters must be evaluated before the LIMIT, or a
// page comes back short and pagination stops early.
func TestCursorAndStatusFilterTheCandidatePass(t *testing.T) {
	p := baseParams()
	p.OnlyFailed = true
	p.Before = &MessageCursor{FirstMatchNano: time.Unix(1500, 0).UnixNano(), TraceID: "abc"}
	cand, args := candidatesSQL(p)
	if !strings.Contains(cand, "AND has_error = 1") {
		t.Errorf("status filter is not in the candidate HAVING:\n%s", cand)
	}
	// A message before the cursor may fail after it, so the pass reads to
	// the end of the window.
	n := p.Before.FirstMatchNano
	wantBinds(t, cand, args, []any{p.From, p.To, n, n, "abc", 25})

	// Without the status it stops at the cursor.
	p.OnlyFailed = false
	cand, args = candidatesSQL(p)
	wantBinds(t, cand, args, []any{p.From, time.Unix(1501, 0).UTC(), n, n, "abc", 25})
}

// A condition about a whole trace binds the window in a lookup of its own.
// Left at the whole window it read a week to find a page of a quarter of an
// hour; a condition every member must meet needs the time after the slice.
func TestTraceConditionsFollowTheSlice(t *testing.T) {
	p := baseParams()
	p.From, p.To = time.Unix(0, 0).UTC(), time.Unix(1_000_000, 0).UTC()
	groups := [][]LogAttrFilter{
		{{Key: "flow", Op: AttrOpEq, Value: "a", Descendants: true}},
		{{Key: "flow", Op: AttrOpEq, Value: "b"}},
	}
	low, end := time.Unix(500_000, 0).UTC(), MessageCursor{FirstMatchNano: time.Unix(501_000, 0).UnixNano()}
	times := func(args []any) (lo, hi time.Time) {
		for _, a := range args {
			if x, ok := a.(time.Time); ok {
				if lo.IsZero() || x.Before(lo) {
					lo = x
				}
				if x.After(hi) {
					hi = x
				}
			}
		}
		return lo, hi
	}
	clause, args := SpanAttrGroupsClause(groups, p.From, p.To)
	p.Clauses, p.Args = []string{clause}, args
	_, bound := buildMessageCandidatesSQL(p, low, end, 25)
	if lo, hi := times(bound); !lo.Equal(low.Add(-messageContext)) || !hi.Equal(time.Unix(501_001, 0).Add(messageContext)) {
		t.Errorf("the walk below a match reads %s to %s", lo, hi)
	}
	groups[0][0].RequireAllGroups = true
	p.Clauses[0], p.Args = SpanAttrGroupsClause(groups, p.From, p.To)
	_, bound = buildMessageCandidatesSQL(p, low, end, 25)
	if _, hi := times(bound); !hi.Equal(p.To.Add(messageContext)) {
		t.Errorf("all members are looked for up to %s, want the window's end and around it", hi)
	}
}

// An integration that names a start span lists only what it counts, and
// looks for it in its members whatever services the reader filtered on,
// from a day before the slice to an hour after the window, as the counts
// do (StartSpanBefore).
func TestStartSpanGate(t *testing.T) {
	p := baseParams()
	p.ServiceFilter = []string{"billing"}
	p.StartSpans, p.StartServices = []string{"receive"}, []string{"orders", "billing"}
	sql, args := candidatesSQL(p)
	if !strings.Contains(sql, "TraceId IN (SELECT TraceId FROM traces WHERE Timestamp >= ? AND Timestamp <= ? AND ServiceName IN (?,?) AND SpanName IN (?))") {
		t.Errorf("no gate:\n%s", sql)
	}
	wantBinds(t, sql, args, []any{p.From, p.To, "billing", p.From.Add(-StartSpanBefore), p.To.Add(StartSpanAfter), "orders", "billing", "receive"})
}

// Promoted columns are computed over the whole trace in the summary pass,
// and bind between the passes' own.
func TestPromotedBinds(t *testing.T) {
	p := baseParams()
	p.PromotedKeys = []string{"customer.id"}
	sql, args := detailsSQL(p)
	if !strings.Contains(sql, "AS promoted_0") || !strings.Contains(sql, "s.promoted_0") {
		t.Fatal("promoted column is missing from the statement or the outer select")
	}
	k := "customer.id"
	wantBinds(t, sql, args, []any{"newer", "older", p.From, p.To, k, k, k, k, k, "newer", "older"})
}

func between(t *testing.T, s, from, to string) string {
	t.Helper()
	i := strings.Index(s, from)
	if i < 0 {
		t.Fatalf("marker %q not found in:\n%s", from, s)
	}
	j := strings.Index(s[i:], to)
	if j < 0 {
		t.Fatalf("marker %q not found after %q", to, from)
	}
	return s[i : i+j]
}

// Reported: the messages list looked out of order. It was sorted by the
// LAST matching span while the column showed the FIRST span of the
// trace, so a message that started earlier and ran longer sat above one
// that started later - the list was ordered by a number it did not
// display.
func TestMessagesAreOrderedByTheTimeTheyShow(t *testing.T) {
	cand, _ := candidatesSQL(baseParams())
	if !strings.Contains(cand, "AS first_match") || !strings.Contains(cand, "ORDER BY first_match DESC, TraceId DESC") {
		t.Errorf("the candidate pass orders by something else:\n%s", cand)
	}
	sql, _ := detailsSQL(baseParams())
	if strings.Contains(sql, "latest_match") {
		t.Errorf("the last matching span is still in the query:\n%s", sql)
	}
	// The column and the order are one value, selected once.
	if !strings.Contains(sql, "m.first_match AS trace_start") || !strings.Contains(sql, "ORDER BY m.first_match DESC, m.TraceId DESC") {
		t.Errorf("the row's time is not the sort key:\n%s", sql)
	}
	// The whole-trace minimum is still needed for the duration, and must
	// not be mistaken for the message's time again.
	sum := between(t, sql, "summary AS (", "SELECT\n")
	if !strings.Contains(sum, "AS span_start") {
		t.Errorf("the summary's own minimum lost its name:\n%s", sum)
	}
}

// Inside an integration a message's summary reads only the integration's
// spans: member A calling C must not bring C's spans into the span count,
// the duration or the promoted columns. Its binds follow the promoted
// ones, in the order the summary's WHERE reads them.
func TestSliceSummaryReadsOnlyTheSlice(t *testing.T) {
	p := baseParams()
	p.ServiceFilter = []string{"a", "b"}
	p.PromotedKeys = []string{"order.id"}
	p.SliceSummary = true
	p.SliceClauses = []string{"SpanAttributes['flow'] = ?"}
	p.SliceArgs = []any{"orders"}
	sql, args := detailsSQL(p)

	summary := between(t, sql, "summary AS (", "SELECT\n\t\t    s.TraceId")
	if !strings.Contains(summary, "ServiceName IN (?,?)") || !strings.Contains(summary, "(SpanAttributes['flow'] = ?)") {
		t.Fatalf("the summary is not bounded to the slice:\n%s", summary)
	}
	if got, want := strings.Count(sql, "?"), len(args); got != want {
		t.Fatalf("%d placeholders, %d binds", got, want)
	}
	tail := args[len(args)-3:]
	if tail[0] != "a" || tail[1] != "b" || tail[2] != "orders" {
		t.Errorf("the summary's binds are out of order: %v", tail)
	}

	// Without it the summary still reads the whole trace.
	p.SliceSummary = false
	sql, _ = detailsSQL(p)
	if s := between(t, sql, "summary AS (", "SELECT\n\t\t    s.TraceId"); strings.Contains(s, "ServiceName IN") {
		t.Errorf("a search outside an integration bounds the summary:\n%s", s)
	}
}

// The summary reads the page's messages around their own times, not every
// stored day of the services: unbounded, an hour's page at 120M spans read
// 22M rows to describe a hundred messages.
func TestSummaryIsBoundedInTime(t *testing.T) {
	_, args := detailsSQL(baseParams())
	lo, hi := args[len(args)-2].(time.Time), args[len(args)-1].(time.Time)
	if !lo.Equal(time.Unix(1800, 0).Add(-time.Hour)) || !hi.Equal(time.Unix(1900, 0).Add(24*time.Hour)) {
		t.Errorf("the summary reads %s to %s", lo, hi)
	}
}
