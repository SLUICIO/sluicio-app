// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package messageviews

import (
	"fmt"
	"strings"
)

// SQL is the result of translating a UI filter list into the bits a
// ClickHouse query needs: clause fragments to AND inside the matching
// CTE, scalar hints for the surrounding driver (time preset,
// integration name to resolve), and the post-aggregation status
// filter. Service-name literals and the integration name are kept
// separate so the caller can resolve the integration to service names
// and intersect with the literal allowlist itself — the messageviews
// package has no Postgres / matcher dependency.
type SQL struct {
	// Clauses are ANDed inside the matching CTE.
	Clauses []string
	Args    []any
	// OnlyFailed and StatusOK control the post-aggregation filter on
	// the summary CTE. Exactly one may be true.
	OnlyFailed bool
	StatusOK   bool
	// ServiceNameLiterals lists the service names mentioned by
	// service filters; the caller intersects this with whatever
	// the integration filter resolves to.
	ServiceNameLiterals []string
	// TimePreset, when non-empty, is the relative-duration token
	// ("1h", "24h", etc.) the time filter requests. Empty means
	// the global window from the request URL stands.
	TimePreset string
	// IntegrationName, when non-empty, is the literal integration
	// name selected by the user (the FilterEditor stores names, not
	// IDs). The caller resolves this to a service-name allowlist.
	IntegrationName string
	// Schemas are the schema rows, each the names one row accepts. The
	// caller turns a name into what the telemetry calls it, which only the
	// catalogue knows, and ANDs the clause.
	Schemas [][]string
	// ExcludeClauses are the positive forms of negated rows. The caller
	// turns them into an anti-join, which is what makes a negation mean
	// "no step in this message" rather than "some step does not".
	ExcludeClauses []string
	ExcludeArgs    []any
	// Descendants is set when a positive payload row asked for the steps
	// below its matches. It applies to the query as a whole, not to that
	// row: the caller ANDs every clause into one anchor condition and
	// replaces them with "is an anchor step or below one". The other
	// rows therefore choose the anchor, and the children follow whether
	// or not they satisfy them - which is the point of asking.
	Descendants bool
}

// Build translates the UI filter list into ClickHouse predicates and
// per-request hints (time range override, integration name, etc.).
//
// The translation is intentionally loose where the UI is loose: pickers
// like "err only" or "last 24 hours" produce friendly English strings,
// and Build accepts the patterns the picker can produce.
func Build(filters []Filter) (SQL, error) {
	out := SQL{}
	for _, f := range filters {
		// Optional rows are UI-only "reminders" — the user has muted
		// them but kept them visible. The search engine treats them
		// as a no-op.
		if f.Optional {
			continue
		}
		switch f.Field {
		case FieldTime:
			out.TimePreset = parseTimePreset(f.Value)

		case FieldStatus:
			switch normStatus(f.Value) {
			case "err":
				out.OnlyFailed = true
			case "ok":
				out.StatusOK = true
			case "warn-or-err":
				// We don't model "warn" yet; treat as error-only so
				// the user sees the strongest signal rather than
				// nothing.
				out.OnlyFailed = true
			case "any", "":
				// no filter
			default:
				// Unknown status string is non-fatal; leave open.
			}

		case FieldService:
			vals := splitList(f.Value)
			if len(vals) > 0 && !(len(vals) == 1 && strings.EqualFold(vals[0], "any")) {
				out.ServiceNameLiterals = append(out.ServiceNameLiterals, vals...)
			}

		case FieldIntegration:
			v := strings.TrimSpace(f.Value)
			if v != "" && !strings.EqualFold(v, "any") {
				out.IntegrationName = v
			}

		case FieldSchema:
			var names []string
			switch f.Op {
			case OpIs, OpEquals:
				// The whole value: a schema's name may hold a comma.
				if v := strings.TrimSpace(f.Value); v != "" {
					names = []string{v}
				}
			case OpIn:
				names = splitList(f.Value)
			default:
				return SQL{}, fmt.Errorf("unsupported operator %q for schema", f.Op)
			}
			if len(names) > 0 {
				out.Schemas = append(out.Schemas, names)
			}

		case FieldTraceID:
			// Ids are hex; compare case-insensitively so a pasted
			// upper/lower id still hits. `contains` matches a fragment —
			// handy when only part of an id survived a log line or a
			// truncated copy-paste.
			if v := strings.ToLower(strings.TrimSpace(f.Value)); v != "" {
				if f.Op == OpContains {
					out.Clauses = append(out.Clauses, "positionCaseInsensitive(TraceId, ?) > 0")
				} else {
					out.Clauses = append(out.Clauses, "lower(TraceId) = ?")
				}
				out.Args = append(out.Args, v)
			}

		case FieldSpanID:
			// Same semantics as trace id — the message is grouped by
			// trace, so a span match surfaces its containing trace.
			if v := strings.ToLower(strings.TrimSpace(f.Value)); v != "" {
				if f.Op == OpContains {
					out.Clauses = append(out.Clauses, "positionCaseInsensitive(SpanId, ?) > 0")
				} else {
					out.Clauses = append(out.Clauses, "lower(SpanId) = ?")
				}
				out.Args = append(out.Args, v)
			}

		case FieldErrorType:
			// Same rule: no value, no restriction.
			if strings.TrimSpace(f.Value) == "" {
				continue
			}
			// Match against StatusMessage, the recorded exception's
			// type (#42) and an exception.type attribute on the span.
			c, args, err := errorTypeClause(f.Op, f.Value)
			if err != nil {
				return SQL{}, err
			}
			if c != "" {
				out.Clauses = append(out.Clauses, c)
				out.Args = append(out.Args, args...)
			}

		case FieldPayload:
			// An incomplete row — no attribute key picked yet. The
			// FilterEditor's freshly added row is exactly this shape;
			// treat it as a no-op instead of failing the whole search.
			if strings.TrimSpace(f.FieldPath) == "" {
				continue
			}
			// A row with a key and no value is incomplete in the same
			// way, and it was NOT inert: equals compiled to
			// `attribute = ''`, and a ClickHouse Map answers the empty
			// string for a key it does not hold - so a half-filled row
			// quietly searched for the messages LACKING the attribute.
			//
			// The exception is the pair that asks about the key itself.
			// "is absent" is how you address those rows deliberately.
			if !f.Op.Valueless() && strings.TrimSpace(f.Value) == "" {
				continue
			}
			if !SafeAttributeKey(f.FieldPath) {
				return SQL{}, fmt.Errorf("invalid payload field path: %q", f.FieldPath)
			}
			// A negated row compiles to its POSITIVE form and goes to
			// the exclusion list: the caller anti-joins it, so the row
			// means "no step in this message satisfies it" rather than
			// "some step does not". See MessagesSearchParams.
			c, args, err := payloadClause(f.FieldPath, f.Op.positiveForm(), f.Value)
			if err != nil {
				return SQL{}, err
			}
			if f.Op.Negated() {
				out.ExcludeClauses = append(out.ExcludeClauses, c)
				out.ExcludeArgs = append(out.ExcludeArgs, args...)
			} else {
				out.Clauses = append(out.Clauses, c)
				out.Args = append(out.Args, args...)
				// A negated row is an anti-join over whole messages, so
				// there is nothing below it to include.
				out.Descendants = out.Descendants || f.IncludeDescendants
			}
		}
	}
	return out, nil
}

// payloadClause builds a predicate that checks the named attribute key
// against the given value, looking at both SpanAttributes and
// ResourceAttributes so users don't have to know which one carried it
// (the OTel model treats both as "attributes on the span").
//
// The map key is interpolated as a literal because the ClickHouse Go
// driver can't bind a map index expression. We validate the key first.
func payloadClause(key string, op Operator, value string) (string, []any, error) {
	// Two lookups: span-level and resource-level. Either match wins.
	keyExpr := fmt.Sprintf("SpanAttributes['%s']", key)
	resExpr := fmt.Sprintf("ResourceAttributes['%s']", key)

	switch op {
	case OpEquals, OpIs:
		// IS is treated as exact-equal for payload — the UI's "is"
		// picker is only offered for closed-set fields, but accept
		// it for symmetry.
		clause := fmt.Sprintf("(%s = ? OR %s = ?)", keyExpr, resExpr)
		return clause, []any{value, value}, nil
	case OpContains:
		clause := fmt.Sprintf("(positionCaseInsensitive(%s, ?) > 0 OR positionCaseInsensitive(%s, ?) > 0)", keyExpr, resExpr)
		return clause, []any{value, value}, nil
	case OpMatches:
		// ClickHouse regex match — anchored if the user supplied
		// anchors. We sanity-cap the pattern length in Validate.
		clause := fmt.Sprintf("(match(%s, ?) OR match(%s, ?))", keyExpr, resExpr)
		return clause, []any{value, value}, nil
	case OpExists:
		// mapContains, not `!= ''`: a Map returns the empty string for a
		// key it does not hold, so no value comparison can tell an
		// absent attribute from one set to "".
		clause := fmt.Sprintf("(mapContains(SpanAttributes, '%s') OR mapContains(ResourceAttributes, '%s'))", key, key)
		return clause, nil, nil
	case OpIn:
		vals := splitList(value)
		if len(vals) == 0 {
			return "1 = 1", nil, nil
		}
		placeholders := strings.Repeat("?,", len(vals))
		placeholders = placeholders[:len(placeholders)-1] // strip trailing comma
		clause := fmt.Sprintf("(%s IN (%s) OR %s IN (%s))", keyExpr, placeholders, resExpr, placeholders)
		args := make([]any, 0, len(vals)*2)
		for _, v := range vals {
			args = append(args, v)
		}
		for _, v := range vals {
			args = append(args, v)
		}
		return clause, args, nil
	}
	return "", nil, fmt.Errorf("unsupported operator %q for payload", op)
}

func errorTypeClause(op Operator, value string) (string, []any, error) {
	switch op {
	case OpEquals, OpIs:
		clause := "(StatusMessage = ? OR ExceptionType = ? OR SpanAttributes['exception.type'] = ?)"
		return clause, []any{value, value, value}, nil
	case OpContains:
		clause := "(positionCaseInsensitive(StatusMessage, ?) > 0 OR positionCaseInsensitive(ExceptionType, ?) > 0 OR positionCaseInsensitive(SpanAttributes['exception.type'], ?) > 0)"
		return clause, []any{value, value, value}, nil
	case OpMatches:
		clause := "(match(StatusMessage, ?) OR match(ExceptionType, ?) OR match(SpanAttributes['exception.type'], ?))"
		return clause, []any{value, value, value}, nil
	case OpIn:
		vals := splitList(value)
		if len(vals) == 0 {
			return "", nil, nil
		}
		placeholders := strings.Repeat("?,", len(vals))
		placeholders = placeholders[:len(placeholders)-1]
		clause := fmt.Sprintf("(StatusMessage IN (%s) OR ExceptionType IN (%s) OR SpanAttributes['exception.type'] IN (%s))", placeholders, placeholders, placeholders)
		args := make([]any, 0, len(vals)*3)
		for _, v := range vals {
			args = append(args, v)
		}
		for _, v := range vals {
			args = append(args, v)
		}
		for _, v := range vals {
			args = append(args, v)
		}
		return clause, args, nil
	}
	return "", nil, fmt.Errorf("unsupported operator %q for errorType", op)
}

// parseTimePreset accepts the friendly strings the time picker
// produces ("last 15 minutes", "last 24 hours", …) and returns the
// equivalent Go duration token ("15m", "24h", …) that the existing
// ParseRange handles. Unknown values fall through as empty so the
// global window wins.
func parseTimePreset(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	v = strings.TrimPrefix(v, "last ")
	switch v {
	case "15 minutes", "15m":
		return "15m"
	case "1 hour", "1h":
		return "1h"
	case "24 hours", "24h", "1 day", "1d":
		return "24h"
	case "7 days", "7d", "1 week":
		return "168h"
	}
	return ""
}

func normStatus(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	switch {
	// "any" is tested FIRST, and this ordering is load-bearing. The
	// picker's label for it is "any (ok, warn, err)" — it enumerates the
	// statuses it lets through. That label CONTAINS "warn", so while the
	// substring test below came first, choosing the broadest option
	// resolved to "warn-or-err" and therefore to errors-only: the one
	// choice that means "filter nothing" quietly became the narrowest
	// filter available, and a user picking it saw only failures.
	//
	// Substring evidence is weaker than prefix evidence, so anything
	// that decides on a substring has to run after every prefix test.
	case strings.HasPrefix(v, "any"):
		return "any"
	case strings.HasPrefix(v, "err"):
		return "err"
	case strings.HasPrefix(v, "ok"):
		return "ok"
	case strings.Contains(v, "warn"):
		return "warn-or-err"
	}
	return ""
}

// splitList parses a CSV-ish value into trimmed tokens. The FilterEditor
// pictures users typing "1323, 1419, 0991" for an `in` filter; this
// turns that into individual literals. Empty tokens are dropped.
func splitList(v string) []string {
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		out = append(out, p)
	}
	return out
}
