//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The message search reads its window backwards in slices of time. Paged
// from the first message to the last it must give what one aggregation of
// the whole window gives: the same messages, once each, in the same order,
// with the same status. Over traffic that is dense, sparse and silent by
// turns, with messages that take hours, for every kind of condition.
// Creates and drops its own database.
//
//	MSGSEARCH_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestMessageSearchPagesLive -v

package store

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
)

func TestMessageSearchPagesLive(t *testing.T) {
	addr := os.Getenv("MSGSEARCH_PROBE_CH")
	if addr == "" {
		t.Skip("set MSGSEARCH_PROBE_CH")
	}
	ctx := context.Background()
	admin, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}})
	if err != nil {
		t.Fatal(err)
	}
	db := "msgsearch_probe_" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	if err := admin.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Exec(context.Background(), "DROP DATABASE "+db) })
	conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{addr}, Auth: clickhouse.Auth{Database: db}})
	if err != nil {
		t.Fatal(err)
	}
	if err := imclickhouse.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	to := time.Now().UTC().Truncate(time.Second)
	from := to.Add(-7 * 24 * time.Hour)
	batch, err := conn.PrepareBatch(ctx, `INSERT INTO traces (Timestamp, TraceId, SpanId, ParentSpanId, SpanName, ServiceName, SpanAttributes, StatusCode, DurationNs, OrganizationId)`)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	message := func(at time.Time, gaps ...time.Duration) {
		i := n
		n++
		id := fmt.Sprintf("%016x", uint64(i+1)*0x9E3779B97F4A7C15)
		gap := time.Second
		switch {
		case i%11 == 0:
			gap = 3 * time.Hour // across several slices
		case i%7 == 0:
			gap = 20 * time.Minute
		}
		if len(gaps) > 0 {
			gap = gaps[0]
		}
		flow := map[string]string{"flow": fmt.Sprint("f", i%3)}
		for k, svc := range []string{"in", "work", "out"}[:2+i%2] {
			status, attrs, parent := "Ok", map[string]string{}, fmt.Sprint(id, k-1)
			if k == 0 {
				attrs, parent = flow, ""
			}
			if i%13 == 0 && (k == i%2 || i%2 == 1 && k == 2) {
				status = "Error"
			}
			if i%5 == 0 && k == 1 {
				attrs = map[string]string{"skip": "yes"}
			}
			// A child whose clock runs half a second ahead.
			ts := at.Add(time.Duration(k) * gap)
			if i%17 == 0 && k == 1 {
				ts = at.Add(-500 * time.Millisecond)
			}
			if err := batch.Append(ts, id, fmt.Sprint(id, k), parent, "step", svc, attrs, status, uint64(1000), "o"); err != nil {
				t.Fatal(err)
			}
		}
	}
	// A busy last hour, several messages to a second; then thinner, then
	// nothing for two days, then a burst.
	for k := 0; k < 900; k++ {
		message(to.Add(-time.Duration(k/3) * 12 * time.Second))
	}
	for k := 0; k < 300; k++ {
		message(to.Add(-time.Hour - time.Duration(k)*11*time.Minute - 333*time.Millisecond))
	}
	for k := 0; k < 400; k++ {
		message(to.Add(-5*24*time.Hour - time.Duration(k)*7*time.Second))
	}
	// Across the window's edges.
	for k := 0; k < 60; k++ {
		message(from.Add(time.Duration(k-40)*time.Minute), 15*time.Minute)
		message(to.Add(-time.Duration(k)*time.Minute), 15*time.Minute)
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}

	all := []string{"in", "work", "out"}
	below := [][]LogAttrFilter{{{Key: "flow", Op: AttrOpEq, Value: "f1", Descendants: true}}}
	every := [][]LogAttrFilter{
		{{Key: serviceNameAttrKey, Op: AttrOpEq, Value: "in", RequireAllGroups: true, Member: new(int)}},
		{{Key: serviceNameAttrKey, Op: AttrOpEq, Value: "out", RequireAllGroups: true}},
	}
	with := func(groups [][]LogAttrFilter) MessagesSearchParams {
		sql, args := SpanAttrGroupsClause(groups, from, to)
		return MessagesSearchParams{ServiceFilter: all, Clauses: []string{sql}, Args: args, SliceSummary: true, SliceClauses: []string{sql}, SliceArgs: args}
	}
	s := New(conn)
	for name, p := range map[string]MessagesSearchParams{
		"everything":       {},
		"one service":      {ServiceFilter: []string{"work"}},
		"a condition":      with([][]LogAttrFilter{{{Key: "flow", Op: AttrOpEq, Value: "f1"}}}),
		"and what's below": with(below),
		"all members":      with(every),
		"without a step":   {ServiceFilter: all, ExcludeClauses: []string{"SpanAttributes['skip'] = ?"}, ExcludeArgs: []any{"yes"}},
		"nothing":          {ServiceFilter: []string{"elsewhere"}},
	} {
		for _, status := range []string{"", "failed", "ok"} {
			p := p
			p.From, p.To, p.Limit = from, to, 70
			p.OnlyFailed, p.StatusOK = status == "failed", status == "ok"
			want := wholeWindow(t, s, p)
			var got []string
			for pages := 0; ; pages++ {
				rows, err := s.SearchMessages(ctx, p)
				if err != nil {
					t.Fatalf("%s %s: %v", name, status, err)
				}
				for _, r := range rows {
					got = append(got, fmt.Sprint(r.TraceID, " ", r.FirstMatch.UnixNano(), " ", r.HasError))
				}
				if len(rows) < p.Limit {
					break
				}
				last := rows[len(rows)-1]
				p.Before = &MessageCursor{FirstMatchNano: last.FirstMatch.UnixNano(), TraceID: last.TraceID}
				if pages > 100 {
					t.Fatal("the pages do not end")
				}
			}
			if name != "nothing" && len(want) == 0 {
				t.Fatalf("%s %s: nothing to compare", name, status)
			}
			if len(got) != len(want) {
				t.Errorf("%s %s: %d messages paged, %d in the window", name, status, len(got), len(want))
			}
			for i := range min(len(got), len(want)) {
				if got[i] != want[i] {
					t.Errorf("%s %s: message %d is %s, want %s", name, status, i, got[i], want[i])
					break
				}
			}
		}
	}
}

// wholeWindow is the list as one aggregation of the window.
func wholeWindow(t *testing.T, s *Store, p MessagesSearchParams) []string {
	t.Helper()
	where, args := p.scope(p.From, p.To)
	for _, c := range p.Clauses {
		where += " AND " + c
	}
	args = append(args, p.within(p.Args, p.From.Add(-messageContext), p.To.Add(messageContext))...)
	if len(p.ExcludeClauses) > 0 {
		scope, scopeArgs := p.scope(p.From, p.To)
		where += " AND TraceId NOT IN (SELECT TraceId FROM traces WHERE " + scope + " AND " + p.ExcludeClauses[0] + ")"
		args = append(append(args, scopeArgs...), p.ExcludeArgs...)
	}
	having := "1"
	if p.OnlyFailed {
		having = "failed"
	} else if p.StatusOK {
		having = "NOT failed"
	}
	rows, err := s.conn.Query(context.Background(), `
		SELECT TraceId, min(Timestamp) AS first, countIf(StatusCode = 'Error') > 0 AS failed
		FROM traces WHERE `+where+` GROUP BY TraceId HAVING `+having+` ORDER BY first DESC, TraceId DESC`, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		var first time.Time
		var failed bool
		if err := rows.Scan(&id, &first, &failed); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprint(id, " ", first.UnixNano(), " ", failed))
	}
	return out
}
