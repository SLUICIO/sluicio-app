// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

package configtransfer_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	impostgres "github.com/sluicio/sluicio-app/pkg/postgres"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/configtransfer"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/identity"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/migrations"
)

func newDB(t *testing.T) (*pgxpool.Pool, uuid.UUID, context.Context) {
	t.Helper()
	ctx := context.Background()
	pg, err := tcpostgres.Run(ctx, "postgres:16-alpine",
		tcpostgres.WithDatabase("controlplane"),
		tcpostgres.WithUsername("controlplane"),
		tcpostgres.WithPassword("controlplane"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(90*time.Second),
		),
	)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(pg) })
	dsn, err := pg.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("dsn: %v", err)
	}
	pool, err := impostgres.Pool(ctx, dsn)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := impostgres.Migrate(ctx, pool, migrations.FS, migrations.Dir); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	orgs, err := identity.NewStore(pool).ListOrgs(ctx)
	if err != nil || len(orgs) == 0 {
		t.Fatalf("no seeded org: %v", err)
	}
	return pool, orgs[0].Org.ID, ctx
}

// A dashboard with a pinned system used to leave without the system, and
// the whole import was refused on the empty item.
func TestPinnedSystemTravels(t *testing.T) {
	pool, org, ctx := newDB(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	other := uuid.New()
	exec(`INSERT INTO orgs (id, slug, name) VALUES ($1, 'target', 'Target')`, other)
	exec(`INSERT INTO systems (org_id, name, type_key) VALUES ($1, 'orders-broker', 'rabbitmq')`, org)
	exec(`INSERT INTO dashboards (organization_id, name, auto_include_all) VALUES ($1, 'Brokers', false)`, org)
	exec(`INSERT INTO dashboard_items (dashboard_id, widget_type, entity_kind, system_id)
		SELECT d.id, 'system_health', 'system_entity', s.id FROM dashboards d, systems s WHERE d.name='Brokers' AND s.name='orders-broker'`)

	var actor string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM users LIMIT 1`).Scan(&actor); err != nil {
		t.Fatal(err)
	}

	bundle := exportBundle(t, pool, ctx, org)
	load := func(b *configtransfer.Bundle) (pinned []string, report configtransfer.Report) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := configtransfer.Import(ctx, tx, other.String(), b, configtransfer.Options{Mode: configtransfer.ModeStrict, ActorUserID: actor}, &report); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE(array_agg(s.name), '{}') FROM dashboard_items i
			JOIN dashboards d ON d.id = i.dashboard_id JOIN systems s ON s.id = i.system_id
			WHERE d.organization_id = $1 AND s.org_id = $1`, other).Scan(&pinned); err != nil {
			t.Fatal(err)
		}
		return pinned, report
	}
	if got, _ := load(bundle); len(got) != 1 || got[0] != "orders-broker" {
		t.Fatalf("pinned in the target: %v", got)
	}

	// A file written before: the rest of it still comes in.
	for _, d := range bundle.Sections.Dashboards {
		for i := range d.Items {
			d.Items[i].System = nil
		}
	}
	got, report := load(bundle)
	if len(got) != 0 || !strings.Contains(strings.Join(report.Warnings, " "), "Brokers") {
		t.Fatalf("an older file: pinned %v, warnings %v", got, report.Warnings)
	}
}

func exportBundle(t *testing.T, pool *pgxpool.Pool, ctx context.Context, org uuid.UUID) *configtransfer.Bundle {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	b, err := configtransfer.Export(ctx, tx, org.String(), "test")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A new instance is configured before its services send anything. A schema
// set by hand on one of them used to refuse the whole import.
func TestServiceSchemasTravelBeforeTelemetry(t *testing.T) {
	pool, org, ctx := newDB(t)
	other := uuid.New()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO orgs (id, slug, name) VALUES ($1, 'target', 'Target')`, []any{other}},
		{`INSERT INTO services (organization_id, service_name) VALUES ($1, 'erp')`, []any{org}},
		{`INSERT INTO schemas (organization_id, name) VALUES ($1, 'Order')`, []any{org}},
		{`INSERT INTO service_schemas (organization_id, service_name, direction, schema_id)
			SELECT organization_id, 'erp', 'in', id FROM schemas WHERE organization_id = $1`, []any{org}},
	} {
		if _, err := pool.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	var actor string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM users LIMIT 1`).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	bundle := exportBundle(t, pool, ctx, org)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var report configtransfer.Report
	if err := configtransfer.Import(ctx, tx, other.String(), bundle, configtransfer.Options{Mode: configtransfer.ModeStrict, ActorUserID: actor}, &report); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := tx.QueryRow(ctx, `
		SELECT s.name FROM service_schemas l JOIN schemas s ON s.id = l.schema_id
		WHERE l.organization_id = $1 AND l.service_name = 'erp' AND s.organization_id = $1`, other).Scan(&name); err != nil || name != "Order" {
		t.Fatalf("the link in the target: %q, %v", name, err)
	}
}
