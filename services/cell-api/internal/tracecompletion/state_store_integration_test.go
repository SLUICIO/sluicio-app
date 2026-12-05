// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

// The incremental evaluator's stored state against a real Postgres: a
// tick's changes land together, completions add up per minute, the chips
// read pending and delayed messages and completed ones inside the window,
// and a rebuild replaces what was there.
package tracecompletion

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

func TestStoredCompletionState(t *testing.T) {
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
	var org, integ uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM orgs ORDER BY created_at LIMIT 1`).Scan(&org); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO integrations (organization_id, slug, name) VALUES ($1, 'orders', 'Orders') RETURNING id`, org).Scan(&integ); err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool)
	spec := RuleSpec{StartSpanName: "receive", Stages: []Stage{{Spans: []SpanMatch{{SpanName: "send"}}, TimeoutSeconds: 60}}, LookbackSeconds: 600}
	spec.Normalize()
	rule, err := store.Create(ctx, org, RuleInput{IntegrationID: integ, Name: "Send", Severity: "warning", Enabled: true, Spec: spec})
	if err != nil {
		t.Fatal(err)
	}

	if _, ok, err := store.loadProgress(ctx, rule.ID); err != nil || ok {
		t.Fatalf("progress before any tick: ok=%v err=%v", ok, err)
	}
	now := time.Date(2026, 12, 6, 10, 0, 30, 0, time.UTC)
	seen := traceProgress{StartAt: at(now.Add(-time.Minute)), TraceMin: now.Add(-time.Minute), At: [][]*time.Time{{nil}}}
	minute := now.Add(-2 * time.Minute).Truncate(time.Minute)
	if err := store.commitTick(ctx, rule.ID, tickChanges{
		Replace: true,
		Upserts: []openTrace{
			{TraceID: "p1", Baseline: now.Add(-time.Minute), State: openPending, Stage: 1, Seen: seen},
			{TraceID: "d1", Baseline: now.Add(-5 * time.Minute), Env: "production", State: openDelayed, Stage: 1, Seen: seen},
			{TraceID: "old", Baseline: now.Add(-20 * time.Minute), State: openDelayed, Stage: 1, Seen: seen},
			{TraceID: "c1", Baseline: now.Add(-30 * time.Second), State: openDone, Seen: seen},
		},
		Completed: map[countKey]int{{minute, ""}: 3, {minute.Add(-30 * time.Minute), ""}: 7},
		Progress:  progress{Definition: "d", ScannedUntil: now, ReconciledAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	// Completions add up; the old bucket and the old delayed message are
	// outside a ten-minute window.
	if err := store.commitTick(ctx, rule.ID, tickChanges{
		Completed: map[countKey]int{{minute, ""}: 2},
		Deletes:   []string{"c1"},
		Progress:  progress{Definition: "d", ScannedUntil: now.Add(30 * time.Second), ReconciledAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := store.storedCounts(ctx, rule.ID, now.Add(-10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if want := (Counts{Completed: 5, Pending: 1, Delayed: 1}); got != want {
		t.Errorf("counts %+v, want %+v", got, want)
	}
	open, err := store.loadOpen(ctx, rule.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 3 || open["d1"].Env != "production" || open["p1"].Seen.StartAt == nil || !open["p1"].Seen.StartAt.Equal(now.Add(-time.Minute)) {
		t.Errorf("open messages %+v", open)
	}
	if p, ok, _ := store.loadProgress(ctx, rule.ID); !ok || !p.ScannedUntil.Equal(now.Add(30*time.Second)) {
		t.Errorf("progress %+v", p)
	}
	// A rebuild replaces everything.
	if err := store.commitTick(ctx, rule.ID, tickChanges{Replace: true, Progress: progress{Definition: "e", ScannedUntil: now, ReconciledAt: now}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.storedCounts(ctx, rule.ID, now.Add(-time.Hour)); got != (Counts{}) {
		t.Errorf("after a rebuild with nothing: %+v", got)
	}
	// Deleting the rule takes its state with it.
	if err := store.Delete(ctx, org, rule.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := store.loadProgress(ctx, rule.ID); ok {
		t.Error("progress outlived its rule")
	}
}
