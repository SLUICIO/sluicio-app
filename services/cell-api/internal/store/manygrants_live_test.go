//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// A reader who sees part of the estate carries one condition per granted
// integration in every pass of the message search. With 150 grants that
// include child spans the statement is about 470 KB, past the 256 KB
// ClickHouse parses by default, and the search answered 500 however
// little telemetry there was. Read only.
//
//	SUBTREE_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/store/ -run TestMessageSearchWithManyGrantsLive -v

package store

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	ch "github.com/sluicio/sluicio-app/pkg/clickhouse"
)

func TestMessageSearchWithManyGrantsLive(t *testing.T) {
	addr := os.Getenv("SUBTREE_PROBE_CH")
	if addr == "" {
		t.Skip("set SUBTREE_PROBE_CH")
	}
	// ch.Open, not clickhouse.Open: the limits it sets are what is tested.
	conn, err := ch.Open(context.Background(), ch.Config{Endpoint: addr})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	to := time.Now().UTC()
	from := to.Add(-time.Hour)
	var parts []string
	var args []any
	for i := 0; i < 150; i++ {
		clause, cargs := SpanAttrGroupsClause([][]LogAttrFilter{{
			{Key: "service.name", Op: AttrOpEq, Value: "many-grants-probe", Descendants: true},
			{Key: "http.request.method", Op: AttrOpEq, Value: "POST", Descendants: true},
		}}, from, to)
		parts = append(parts, "(ServiceName IN (?) AND "+clause+")")
		args = append(append(args, "many-grants-probe"), cargs...)
	}
	access := "(" + strings.Join(parts, " OR ") + ")"
	p := MessagesSearchParams{
		From: from, To: to, Limit: 10, ServiceFilter: []string{"many-grants-probe"},
		Clauses: []string{access}, Args: args,
		SliceSummary: true, SliceClauses: []string{access}, SliceArgs: args,
	}
	if sql, _ := buildMessageDetailsSQL(p, []messageCandidate{{TraceID: "a", First: to}}); len(sql) < 262144 {
		t.Fatalf("the statement is %d bytes, too short to test the limit", len(sql))
	}
	if _, err := (&Store{conn: conn}).SearchMessages(context.Background(), p); err != nil {
		t.Fatalf("%.300s", err)
	}
}
