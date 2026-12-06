// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

// The rollup coverage against a real Postgres: what the job saves is what
// it loads, the minutes and the hours carrying errors per service included,
// and a row saved before either was set loads with them zero.
package rollup

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	impostgres "github.com/sluicio/sluicio-app/pkg/postgres"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/migrations"
)

func TestPGState(t *testing.T) {
	ctx := context.Background()
	pg, err := tcpostgres.Run(ctx, "postgres:16-alpine",
		tcpostgres.WithDatabase("controlplane"), tcpostgres.WithUsername("controlplane"), tcpostgres.WithPassword("controlplane"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(90*time.Second)),
	)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(pg) })
	dsn, err := pg.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := impostgres.Pool(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := impostgres.Migrate(ctx, pool, migrations.FS, migrations.Dir); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var org, a, b uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM orgs ORDER BY created_at LIMIT 1`).Scan(&org); err != nil {
		t.Fatal(err)
	}
	for slug, id := range map[string]*uuid.UUID{"orders": &a, "billing": &b} {
		if err := pool.QueryRow(ctx, `INSERT INTO integrations (organization_id, slug, name) VALUES ($1, $2, $2) RETURNING id`, org, slug).Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	hour := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	full := State{Definition: "d1", From: hour.Add(-72 * time.Hour), Until: hour,
		MinutesFrom: hour.Add(-24 * time.Hour), MinutesUntil: hour.Add(17 * time.Minute), CompleteFrom: hour.Add(-24 * time.Hour), Shape: RowShape}
	bare := State{Definition: "d2", From: hour, Until: hour}
	store := PGState{Pool: pool}
	if err := store.Save(ctx, a, full); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(ctx, b, bare); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load(ctx, org)
	if err != nil {
		t.Fatal(err)
	}
	if got[a] != full {
		t.Errorf("loaded %+v, saved %+v", got[a], full)
	}
	if got[b] != bare {
		t.Errorf("loaded %+v, saved %+v", got[b], bare)
	}
	// Saving again replaces the row.
	full.CompleteFrom = full.From
	if err := store.Save(ctx, a, full); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.Load(ctx, org); got[a] != full {
		t.Errorf("after a second save: %+v, want %+v", got[a], full)
	}
}
