// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

// The background passes' watermarks against a real Postgres: what is saved
// is what loads, and saving again moves the mark.
package catalog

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

func TestWatermarksPG(t *testing.T) {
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
	var org uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM orgs ORDER BY created_at LIMIT 1`).Scan(&org); err != nil {
		t.Fatal(err)
	}
	s := NewStore(pool)
	at := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	for _, pass := range []string{markDiscovery, markFacets} {
		if err := s.SaveWatermark(ctx, org, pass, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SaveWatermark(ctx, org, markFacets, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadWatermarks(ctx, org)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !got[markDiscovery].Equal(at) || !got[markFacets].Equal(at.Add(time.Minute)) {
		t.Fatalf("loaded %v", got)
	}
}
