//go:build liveprobe

// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// A manual probe against a live ClickHouse with migration 0013 applied:
// the register's SQL, its fill from retained telemetry and its merge.
//
//	ADVISOR_PROBE_CH=localhost:9000 go test -tags liveprobe \
//	  ./services/cell-api/internal/advisor/ -run TestFirstSeenRegisterLive -v

package advisor

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
)

func TestFirstSeenRegisterLive(t *testing.T) {
	chAddr := os.Getenv("ADVISOR_PROBE_CH")
	if chAddr == "" {
		t.Skip("set ADVISOR_PROBE_CH")
	}
	ctx := context.Background()
	conn, err := clickhouse.Open(&clickhouse.Options{
		Addr: []string{chAddr},
		Auth: clickhouse.Auth{Database: "telemetry", Username: os.Getenv("ADVISOR_PROBE_CH_USER"), Password: os.Getenv("ADVISOR_PROBE_CH_PASS")},
	})
	if err != nil {
		t.Fatal(err)
	}
	// An org of its own, so the probe neither reads nor leaves entries
	// in a real org's register.
	org := uuid.New()
	defer func() {
		_ = conn.Exec(ctx, `ALTER TABLE telemetry_first_seen DELETE WHERE OrganizationId = ?`, org.String())
	}()
	now := time.Now().UTC()
	old := now.Add(-45 * 24 * time.Hour)

	// The fill on an org with no telemetry adds nothing, and loading it
	// twice is harmless.
	set, err := loadFirstSeenFilled(ctx, conn, org, now)
	if err != nil {
		t.Fatalf("fill an empty org: %v", err)
	}
	if len(set.at) != 0 {
		t.Fatalf("an org without telemetry has %d entries", len(set.at))
	}

	key := seenKey{seenAttribute, "probe-svc", "debug.blob"}
	if err := recordFirstSeen(ctx, conn, org, []seenRow{{key, now.Add(-time.Hour)}}, now); err != nil {
		t.Fatalf("record: %v", err)
	}
	if err := recordFirstSeen(ctx, conn, org, []seenRow{{key, old}}, now); err != nil {
		t.Fatalf("record: %v", err)
	}
	set, err = LoadFirstSeen(ctx, conn, org)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	got, ok := set.at[key]
	if !ok || got.Sub(old).Abs() > time.Millisecond {
		t.Fatalf("register holds %v (present %v), want the earlier %v", got, ok, old)
	}

	// With the default org's telemetry, the fill reads every signal the
	// cell holds. Only checked when there is some.
	def := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	for signal, q := range backfillFirstSeen {
		probe := `SELECT count() FROM (` + strings.TrimPrefix(strings.TrimSpace(q), "INSERT INTO telemetry_first_seen") + `)`
		var n uint64
		if err := conn.QueryRow(ctx, probe, def.String(), def.String(), now).Scan(&n); err != nil {
			t.Fatalf("fill query for %s: %v", signal, err)
		}
		t.Logf("fill for %s would record %d entries", signal, n)
	}
}
