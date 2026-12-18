// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Filter → ClickHouse translation, pinned where the UI depends on the
// exact behaviour: id-fragment matching, the incomplete-payload no-op,
// and the error-type clause shapes.
package messageviews

import (
	"reflect"
	"strings"
	"testing"
)

func TestTraceAndSpanIDOperators(t *testing.T) {
	// Exact (is/equals) — case-normalised comparison.
	sql, err := Build([]Filter{{Field: FieldTraceID, Op: OpIs, Value: "ABCDEF012345"}})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(sql.Clauses) != 1 || sql.Clauses[0] != "lower(TraceId) = ?" {
		t.Fatalf("exact trace clause = %v", sql.Clauses)
	}
	if sql.Args[0] != "abcdef012345" {
		t.Fatalf("trace id not lowercased: %v", sql.Args)
	}

	// Fragment (contains) — for partial ids out of log lines.
	sql, err = Build([]Filter{{Field: FieldTraceID, Op: OpContains, Value: "CDEF01"}})
	if err != nil {
		t.Fatalf("build contains: %v", err)
	}
	if len(sql.Clauses) != 1 || !strings.Contains(sql.Clauses[0], "positionCaseInsensitive(TraceId") {
		t.Fatalf("contains trace clause = %v", sql.Clauses)
	}

	sql, err = Build([]Filter{{Field: FieldSpanID, Op: OpContains, Value: "beef"}})
	if err != nil {
		t.Fatalf("build span contains: %v", err)
	}
	if len(sql.Clauses) != 1 || !strings.Contains(sql.Clauses[0], "positionCaseInsensitive(SpanId") {
		t.Fatalf("contains span clause = %v", sql.Clauses)
	}
}

func TestIncompletePayloadRowIsANoOp(t *testing.T) {
	// The FilterEditor's freshly added row: field=payload, no fieldPath.
	// It must neither fail validation nor contribute a clause — adding
	// a filter row must never 400 the search before the user finishes it.
	f := Filter{Field: FieldPayload, Op: OpEquals, Value: ""}
	if err := f.Validate(); err != nil {
		t.Fatalf("incomplete payload row must validate, got %v", err)
	}
	sql, err := Build([]Filter{f, {Field: FieldService, Op: OpIs, Value: "order-api"}})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(sql.Clauses) != 0 {
		t.Fatalf("incomplete payload row leaked a clause: %v", sql.Clauses)
	}
	if len(sql.ServiceNameLiterals) != 1 {
		t.Fatalf("sibling filters must still apply: %+v", sql)
	}

	// A COMPLETE payload row still validates its key and builds.
	sql, err = Build([]Filter{{Field: FieldPayload, FieldPath: "http.route", Op: OpEquals, Value: "/x"}})
	if err != nil || len(sql.Clauses) != 1 {
		t.Fatalf("complete payload row: clauses=%v err=%v", sql.Clauses, err)
	}
	if _, err := Build([]Filter{{Field: FieldPayload, FieldPath: "bad'key", Op: OpEquals, Value: "x"}}); err == nil {
		t.Fatal("unsafe payload key must still be rejected")
	}
}

func TestErrorTypeClauses(t *testing.T) {
	for _, op := range []Operator{OpEquals, OpContains, OpMatches, OpIn} {
		sql, err := Build([]Filter{{Field: FieldErrorType, Op: op, Value: "TimeoutException"}})
		if err != nil {
			t.Fatalf("op %s: %v", op, err)
		}
		if len(sql.Clauses) != 1 || !strings.Contains(sql.Clauses[0], "exception.type") {
			t.Fatalf("op %s clause = %v", op, sql.Clauses)
		}
	}
}

// The status picker offers four fixed labels. Build has to agree with
// every one of them, and the labels are the contract — the UI sends the
// literal string the user clicked.
//
// This is pinned by label rather than by intent because the bug it
// exists for was purely lexical: "any (ok, warn, err)" enumerates the
// statuses it admits, so a substring test for "warn" matched the ONE
// option that means "do not filter" and turned it into errors-only.
// Testing normStatus with tidy inputs like "any" would have passed
// while the shipped label failed, so the exact strings are the fixture.
//
// Keep this list identical to `choices` in FilterEditor.tsx.
func TestStatusPickerLabelsMapToTheRightFilter(t *testing.T) {
	cases := []struct {
		label      string
		onlyFailed bool
		statusOK   bool
	}{
		{"any (ok, warn, err)", false, false},
		{"ok only", false, true},
		{"err only", true, false},
		// Warn is not modelled yet and deliberately narrows to errors,
		// so the user sees the strongest signal rather than nothing.
		{"warn or err", true, false},
	}
	for _, c := range cases {
		sql, err := Build([]Filter{{Field: FieldStatus, Op: OpIs, Value: c.label}})
		if err != nil {
			t.Fatalf("%q: build: %v", c.label, err)
		}
		if sql.OnlyFailed != c.onlyFailed || sql.StatusOK != c.statusOK {
			t.Errorf("%q → OnlyFailed=%v StatusOK=%v; want OnlyFailed=%v StatusOK=%v",
				c.label, sql.OnlyFailed, sql.StatusOK, c.onlyFailed, c.statusOK)
		}
	}
}

// "any" must stay inert no matter how the label is written, since its
// whole job is to impose no filter at all. A filter that silently
// narrows is worse than one that errors: the result set looks like an
// answer.
func TestAnyStatusNeverNarrows(t *testing.T) {
	for _, v := range []string{
		"any (ok, warn, err)",
		"Any (OK, WARN, ERR)",
		"  any (ok, warn, err)  ",
		"any",
		"",
	} {
		sql, err := Build([]Filter{{Field: FieldStatus, Op: OpIs, Value: v}})
		if err != nil {
			t.Fatalf("%q: build: %v", v, err)
		}
		if sql.OnlyFailed || sql.StatusOK {
			t.Errorf("%q narrowed the result set (OnlyFailed=%v StatusOK=%v); "+
				"an 'any' status must impose no filter", v, sql.OnlyFailed, sql.StatusOK)
		}
	}
}

// Asking for the steps below a match is a property of the query: the
// caller folds every clause into one anchor. A negated row is an anti-join
// over whole messages and has nothing below it, so it cannot ask.
func TestIncludeDescendantsComesFromPositivePayloadRows(t *testing.T) {
	pos, err := Build([]Filter{{Field: FieldPayload, FieldPath: "abc", Op: OpEquals, Value: "123", IncludeDescendants: true}})
	if err != nil {
		t.Fatal(err)
	}
	if !pos.Descendants {
		t.Error("a positive payload row asking for descendants was dropped")
	}
	neg, err := Build([]Filter{{Field: FieldPayload, FieldPath: "abc", Op: OpNotEquals, Value: "123", IncludeDescendants: true}})
	if err != nil {
		t.Fatal(err)
	}
	if neg.Descendants {
		t.Error("a negated row turned the query into a subtree search")
	}
	muted, err := Build([]Filter{{Field: FieldPayload, FieldPath: "abc", Op: OpEquals, Value: "123", IncludeDescendants: true, Optional: true}})
	if err != nil {
		t.Fatal(err)
	}
	if muted.Descendants {
		t.Error("a muted row still widened the search")
	}
}

// A row with an attribute picked and no value yet is incomplete, and it
// used to filter: equals compiled to `attribute = ''`, which a ClickHouse
// Map answers for every row that does not carry the key at all. The
// Messages tab seeds exactly this shape from an integration's configured
// filter fields, so the page quietly showed the messages LACKING the
// attribute until somebody typed a value.
func TestAnUnfilledRowDoesNotRestrict(t *testing.T) {
	for _, op := range []Operator{OpEquals, OpContains, OpMatches, OpIs, OpIn} {
		out, err := Build([]Filter{{Field: FieldPayload, FieldPath: "edi.message_type", Op: op, Value: ""}})
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		if len(out.Clauses) != 0 || len(out.ExcludeClauses) != 0 {
			t.Errorf("%s with no value compiled to %v / %v", op, out.Clauses, out.ExcludeClauses)
		}
	}
	// The negations are no different: "never equals nothing" is not a
	// question, and as an anti-join it would exclude every message
	// carrying no such attribute.
	for _, op := range []Operator{OpNotEquals, OpNotContains} {
		out, err := Build([]Filter{{Field: FieldPayload, FieldPath: "edi.message_type", Op: op, Value: ""}})
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		if len(out.ExcludeClauses) != 0 {
			t.Errorf("%s with no value compiled to %v", op, out.ExcludeClauses)
		}
	}
}

// The two that ask whether the attribute is carried are complete without
// a value, and must survive the rule above.
func TestExistenceRowsSurviveWithoutAValue(t *testing.T) {
	for _, op := range []Operator{OpExists, OpNotExists} {
		out, err := Build([]Filter{{Field: FieldPayload, FieldPath: "edi.message_type", Op: op}})
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		if len(out.Clauses)+len(out.ExcludeClauses) == 0 {
			t.Errorf("%s was dropped for want of a value it does not take", op)
		}
	}
}

// A schema's name is the catalogue's, so the caller turns it into what the
// telemetry sends.
func TestSchemaRowsAreLeftToTheCaller(t *testing.T) {
	sql, err := Build([]Filter{
		{Field: FieldSchema, Op: OpIs, Value: " Order, created "},
		{Field: FieldSchema, Op: OpIn, Value: "Order, Invoice"},
		{Field: FieldSchema, Op: OpIs, Value: ""},
		{Field: FieldSchema, Op: OpIs, Value: "muted", Optional: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]string{{"Order, created"}, {"Order", "Invoice"}}; !reflect.DeepEqual(sql.Schemas, want) || len(sql.Clauses) != 0 {
		t.Fatalf("schemas %v, clauses %v", sql.Schemas, sql.Clauses)
	}
	if _, err := Build([]Filter{{Field: FieldSchema, Op: OpContains, Value: "x"}}); err == nil {
		t.Fatal("contains is refused rather than ignored")
	}
}
