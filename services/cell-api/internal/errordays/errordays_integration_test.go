// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

// The open-error days against a real Postgres: what is saved loads, a day
// read without errors loads as read, saving a day again replaces it, and
// another filter key sees none of it.
package errordays

import (
	"context"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	impostgres "github.com/sluicio/sluicio-app/pkg/postgres"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/migrations"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

func TestErrorDaysPG(t *testing.T) {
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
	p := PG{Pool: pool}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	d1, d2 := today.AddDate(0, 0, -3), today.AddDate(0, 0, -2)
	first := d1.Add(2 * time.Hour)
	if err := p.SaveErrorDays(ctx, "org|prod", map[time.Time][]store.ServiceErrorStat{
		d1: {{ServiceName: "orders", ErrorTraces: 4, FirstErrorAt: first, LastErrorAt: first.Add(time.Hour), SampleTraceID: "t1"}},
		d2: {},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := p.LoadErrorDays(ctx, "org|prod", d1, today)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || len(got[d2]) != 0 || len(got[d1]) != 1 {
		t.Fatalf("loaded %v", got)
	}
	if st := got[d1][0]; st.ErrorTraces != 4 || !st.FirstErrorAt.Equal(first) || st.SampleTraceID != "t1" {
		t.Errorf("loaded %+v", st)
	}
	// Saved again: replaced, not added to.
	if err := p.SaveErrorDays(ctx, "org|prod", map[time.Time][]store.ServiceErrorStat{
		d1: {{ServiceName: "billing", ErrorTraces: 1, FirstErrorAt: first, LastErrorAt: first, SampleTraceID: "t2"}},
	}); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.LoadErrorDays(ctx, "org|prod", d1, d2); len(got[d1]) != 1 || got[d1][0].ServiceName != "billing" {
		t.Errorf("after saving the day again: %v", got)
	}
	if got, _ := p.LoadErrorDays(ctx, "org|test", d1, today); len(got) != 0 {
		t.Errorf("another filter key loaded %v", got)
	}
}
