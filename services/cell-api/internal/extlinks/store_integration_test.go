// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

// External links against a real Postgres: a save replaces the list and
// keeps its order, a subject from another organization is not found, a
// service made into a system brings its links to the system and takes
// them back when it leaves, and configuration transfer carries all three
// kinds of links to another organization.
//
//	go test -tags integration ./services/cell-api/internal/extlinks/...
package extlinks_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	impostgres "github.com/sluicio/sluicio-app/pkg/postgres"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/catalog"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/configtransfer"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/extlinks"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/identity"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/integrations"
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

func newOrg(t *testing.T, pool *pgxpool.Pool, ctx context.Context, slug string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO orgs (id, slug, name) VALUES ($1, $2, $2)`, id, slug); err != nil {
		t.Fatal(err)
	}
	return id
}

func same(a, b []extlinks.Link) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestReplaceKeepsOrderAndStaysInTheOrganization(t *testing.T) {
	pool, org, ctx := newDB(t)
	s := extlinks.NewStore(pool)
	integ, err := integrations.NewStore(pool).Create(ctx, integrations.IntegrationWithMatchers{Integration: integrations.Integration{OrganizationID: org, Slug: "orders", Name: "Orders"}})
	if err != nil {
		t.Fatal(err)
	}

	want := []extlinks.Link{
		{Label: "Runbook", URL: "https://wiki.example.com/orders"},
		{URL: "https://console.example.com"},
		{Label: "Repository", URL: "https://git.example.com/orders"},
	}
	if err := s.ReplaceForIntegration(ctx, org, integ.ID, want); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ListForIntegration(ctx, org, integ.ID); !same(got, want) {
		t.Fatalf("saved %+v, read %+v", want, got)
	}
	// Reordered and shortened: the list is replaced, not merged.
	want = []extlinks.Link{want[2], want[0]}
	if err := s.ReplaceForIntegration(ctx, org, integ.ID, want); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ListForIntegration(ctx, org, integ.ID); !same(got, want) {
		t.Fatalf("after reorder %+v, read %+v", want, got)
	}

	// Another organization can neither write nor read this integration's
	// links.
	other := newOrg(t, pool, ctx, "other")
	if err := s.ReplaceForIntegration(ctx, other, integ.ID, want); !errors.Is(err, extlinks.ErrNotFound) {
		t.Errorf("another organization wrote the links: %v", err)
	}
	if got, _ := s.ListForIntegration(ctx, other, integ.ID); len(got) != 0 {
		t.Errorf("another organization read %+v", got)
	}

	// The database refuses what Normalize would, for a writer that skips it.
	if _, err := pool.Exec(ctx, `INSERT INTO external_links (organization_id, integration_id, url) VALUES ($1, $2, 'javascript:alert(1)')`, org, integ.ID); err == nil {
		t.Error("the table took a javascript: URL")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO external_links (organization_id, integration_id, service_name, url) VALUES ($1, $2, 'orders-api', 'https://example.com')`, org, integ.ID); err == nil {
		t.Error("the table took a link with two subjects")
	}

	// Deleting the integration takes its links.
	if _, err := pool.Exec(ctx, `DELETE FROM integrations WHERE id = $1`, integ.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM external_links WHERE integration_id = $1`, integ.ID).Scan(&n)
	if n != 0 {
		t.Errorf("%d links outlived their integration", n)
	}
}

func TestAServiceMadeIntoASystemBringsItsLinks(t *testing.T) {
	pool, org, ctx := newDB(t)
	s := extlinks.NewStore(pool)
	cat := catalog.NewStore(pool)
	if _, err := pool.Exec(ctx, `INSERT INTO services (organization_id, service_name) VALUES ($1, 'sap-erp'), ($1, 'orders-api')`, org); err != nil {
		t.Fatal(err)
	}
	sapLinks := []extlinks.Link{{Label: "SAP console", URL: "https://sap.example.com"}, {URL: "https://wiki.example.com/sap"}}
	if err := s.ReplaceForService(ctx, org, "sap-erp", sapLinks); err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceForService(ctx, org, "orders-api", []extlinks.Link{{URL: "https://git.example.com/orders"}}); err != nil {
		t.Fatal(err)
	}

	if err := cat.SetServiceSystem(ctx, org, "sap-erp", true, "sap"); err != nil {
		t.Fatal(err)
	}
	var sysID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT system_id FROM services WHERE organization_id = $1 AND service_name = 'sap-erp'`, org).Scan(&sysID); err != nil {
		t.Fatal(err)
	}
	own := []extlinks.Link{{Label: "Vendor support", URL: "https://support.example.com"}}
	if err := s.ReplaceForSystem(ctx, org, sysID, own); err != nil {
		t.Fatal(err)
	}

	members, err := s.ListForSystemMembers(ctx, org, sysID)
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 2 || members[0].Service != "sap-erp" || members[0].URL != sapLinks[0].URL || members[1].URL != sapLinks[1].URL {
		t.Fatalf("the system shows its member's links as %+v", members)
	}
	if got, _ := s.ListForSystem(ctx, org, sysID); !same(got, own) {
		t.Fatalf("the system's own links: %+v", got)
	}
	// The service keeps its links; they are read, not moved.
	if got, _ := s.ListForService(ctx, org, "sap-erp"); !same(got, sapLinks) {
		t.Fatalf("the service lost its links: %+v", got)
	}

	if err := cat.SetServiceSystem(ctx, org, "sap-erp", false, ""); err != nil {
		t.Fatal(err)
	}
	if members, _ = s.ListForSystemMembers(ctx, org, sysID); len(members) != 0 {
		t.Errorf("a service no longer in the system still shows its links there: %+v", members)
	}
}

func TestTransferCarriesLinks(t *testing.T) {
	pool, org, ctx := newDB(t)
	s := extlinks.NewStore(pool)
	integ, err := integrations.NewStore(pool).Create(ctx, integrations.IntegrationWithMatchers{Integration: integrations.Integration{OrganizationID: org, Slug: "orders", Name: "Orders"}})
	if err != nil {
		t.Fatal(err)
	}
	sys, err := catalog.NewStore(pool).CreateSystem(ctx, org, "SAP", "sap", "")
	if err != nil {
		t.Fatal(err)
	}
	integLinks := []extlinks.Link{{Label: "Runbook", URL: "https://wiki.example.com/orders"}, {URL: "https://console.example.com"}}
	sysLinks := []extlinks.Link{{Label: "Vendor support", URL: "https://support.example.com"}}
	svcLinks := []extlinks.Link{{URL: "https://git.example.com/a"}, {Label: "Dashboard", URL: "https://grafana.example.com/a"}}
	for _, err := range []error{
		s.ReplaceForIntegration(ctx, org, integ.ID, integLinks),
		s.ReplaceForSystem(ctx, org, sys.ID, sysLinks),
		s.ReplaceForService(ctx, org, "orders-api", svcLinks),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, err := configtransfer.Export(ctx, tx, org.String(), "test")
	_ = tx.Rollback(ctx)
	if err != nil {
		t.Fatal(err)
	}
	only := &configtransfer.Bundle{FormatVersion: configtransfer.FormatVersion}
	only.Sections.Integrations = b.Sections.Integrations
	only.Sections.Systems = b.Sections.Systems
	only.Sections.ServiceLinks = b.Sections.ServiceLinks
	if len(only.Sections.ServiceLinks) != 1 || len(only.Sections.ServiceLinks[0].Links) != 2 {
		t.Fatalf("exported service links: %+v", only.Sections.ServiceLinks)
	}

	other := newOrg(t, pool, ctx, "other")
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := configtransfer.Import(ctx, tx, other.String(), only, configtransfer.Options{Mode: configtransfer.ModeStrict}, &configtransfer.Report{}); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var integID, sysID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM integrations WHERE organization_id = $1 AND slug = 'orders'`, other).Scan(&integID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM systems WHERE org_id = $1 AND name = 'SAP'`, other).Scan(&sysID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ListForIntegration(ctx, other, integID); !same(got, integLinks) {
		t.Errorf("imported integration links %+v", got)
	}
	if got, _ := s.ListForSystem(ctx, other, sysID); !same(got, sysLinks) {
		t.Errorf("imported system links %+v", got)
	}
	if got, _ := s.ListForService(ctx, other, "orders-api"); !same(got, svcLinks) {
		t.Errorf("imported service links %+v", got)
	}

	// A hand-edited bundle cannot plant a script behind a link.
	bad := &configtransfer.Bundle{FormatVersion: configtransfer.FormatVersion}
	bad.Sections.ServiceLinks = []configtransfer.ServiceLinks{{ServiceName: "x", Links: []configtransfer.Link{{URL: "javascript:alert(1)"}}}}
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := configtransfer.Import(ctx, tx, other.String(), bad, configtransfer.Options{Mode: configtransfer.ModeStrict}, &configtransfer.Report{}); err == nil {
		t.Fatal("a javascript: link was imported")
	}
}
