// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

// One account per email address. 0066 meant to enforce it and was a
// no-op (0017 already held the index name), so concurrent adds of one
// address minted twins: a team attached to one twin while sign-in
// resolved the address to another, and the person saw nothing. 0119
// merges the twins an upgraded cell already has and makes the index
// unique.
//
// Run with:
//
//	go test -tags integration ./services/cell-api/internal/identity/...
package identity_test

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	impostgres "github.com/sluicio/sluicio-app/pkg/postgres"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/identity"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/migrations"
)

// The e2e shape: several requests add the same person at once, a team
// is attached to the account one of them created, and the person signs
// in. Whatever account sign-in finds must be the one the team holds.
func TestConcurrentCreatesOfOneEmailMakeOneAccount(t *testing.T) {
	f := newAuthzFixture(t)

	const racers = 8
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		created []uuid.UUID
		exists  int
		other   []error
	)
	start := make(chan struct{})
	for i := range racers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			// Case differs between racers: the address is one address.
			email := "pat@acme.test"
			if i%2 == 1 {
				email = "Pat@Acme.test"
			}
			u, err := f.store.CreateUser(f.ctx, email, "Pat")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				created = append(created, u.ID)
			case errors.Is(err, identity.ErrUserExists):
				exists++
			default:
				other = append(other, err)
			}
		}()
	}
	close(start)
	wg.Wait()

	if len(other) > 0 {
		t.Fatalf("unexpected create errors: %v", other)
	}
	if len(created) != 1 || exists != racers-1 {
		t.Fatalf("%d racers created an account and %d were told it exists; want 1 and %d", len(created), exists, racers-1)
	}

	team := f.group("pat-team", created[0], identity.RoleViewer)
	integ := f.integration("pre-telemetry")
	if err := f.store.SetIntegrationGroups(f.ctx, f.org, integ, []uuid.UUID{team}, true); err != nil {
		t.Fatalf("attach team: %v", err)
	}

	signedIn, err := f.store.GetUserByEmail(f.ctx, "PAT@acme.test")
	if err != nil {
		t.Fatalf("sign-in lookup: %v", err)
	}
	granted, wildcard, err := f.store.ResolveVisibleIntegrationsMember(f.ctx, identity.UserRef(signedIn.ID), f.org, nil, nil)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if _, ok := granted[integ]; !ok || wildcard {
		t.Fatalf("the account sign-in finds is not granted the team's integration: granted=%v wildcard=%v", granted, wildcard)
	}
}

// An upgraded cell may already hold twins, each carrying some of the
// person's access. The upgrade keeps the account they sign in as and
// gives it all of it.
func TestUpgradeMergesTwinAccounts(t *testing.T) {
	ctx := context.Background()
	pool := newPostgres(t, ctx)
	if err := impostgres.Migrate(ctx, pool, migrationsBefore(t, "0119_"), "sql"); err != nil {
		t.Fatalf("migrate to 0118: %v", err)
	}
	store := identity.NewStore(pool)

	var org uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO orgs (slug, name) VALUES ('acme', 'Acme') RETURNING id`).Scan(&org); err != nil {
		t.Fatalf("org: %v", err)
	}
	// Before 0119 nothing stops a second account for an address.
	twin := func(email string, age time.Duration, signedIn *time.Duration, role identity.Role) uuid.UUID {
		t.Helper()
		u, err := store.CreateUser(ctx, email, "Pat")
		if err != nil {
			t.Fatalf("create %s: %v", email, err)
		}
		var last *time.Time
		if signedIn != nil {
			at := time.Now().Add(-*signedIn)
			last = &at
		}
		if _, err := pool.Exec(ctx, `UPDATE users SET created_at = $2, last_login_at = $3 WHERE id = $1`,
			u.ID, time.Now().Add(-age), last); err != nil {
			t.Fatalf("age %s: %v", email, err)
		}
		if err := store.AddMember(ctx, u.ID, org, role); err != nil {
			t.Fatalf("member %s: %v", email, err)
		}
		return u.ID
	}
	hour := time.Hour
	oldest := twin("pat@acme.test", 72*time.Hour, nil, identity.RoleViewer)
	used := twin("pat@acme.test", 48*time.Hour, &hour, identity.RoleEditor)
	shouty := twin("PAT@ACME.TEST", 24*time.Hour, nil, identity.RoleAdmin)
	bystander := twin("sam@acme.test", 24*time.Hour, nil, identity.RoleViewer)

	group := func(slug string, user uuid.UUID, role identity.Role) uuid.UUID {
		t.Helper()
		g, err := store.CreateGroup(ctx, org, identity.GroupInput{Name: slug, Slug: slug})
		if err != nil {
			t.Fatalf("group %s: %v", slug, err)
		}
		if err := store.AddGroupMember(ctx, user, g.ID, role); err != nil {
			t.Fatalf("group member: %v", err)
		}
		return g.ID
	}
	integration := func(slug string) uuid.UUID {
		t.Helper()
		var id uuid.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO integrations (organization_id, slug, name) VALUES ($1, $2, $2) RETURNING id`, org, slug).Scan(&id); err != nil {
			t.Fatalf("integration %s: %v", slug, err)
		}
		return id
	}

	// The team grant sits on the twin nobody signs in as: the e2e failure.
	teamed := integration("team-attached")
	payments := group("payments", oldest, identity.RoleViewer)
	if err := store.SetIntegrationGroups(ctx, org, teamed, []uuid.UUID{payments}, false); err != nil {
		t.Fatalf("attach: %v", err)
	}
	// Both twins in one team, at different roles: the higher one wins.
	ops := group("ops", oldest, identity.RoleViewer)
	if err := store.AddGroupMember(ctx, shouty, ops, identity.RoleEditor); err != nil {
		t.Fatalf("second ops member: %v", err)
	}
	shared := integration("shared")
	if _, err := pool.Exec(ctx, `INSERT INTO resource_shares (org_id, resource_kind, resource_id, grantee_kind, grantee_id, created_by)
		VALUES ($1, 'integration', $2, 'user', $3, $4)`, org, shared, shouty, bystander); err != nil {
		t.Fatalf("share: %v", err)
	}
	var dash uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO dashboards (organization_id, owner_user_id, name) VALUES ($1, $2, 'mine') RETURNING id`,
		org, oldest).Scan(&dash); err != nil {
		t.Fatalf("dashboard: %v", err)
	}

	if err := impostgres.Migrate(ctx, pool, migrations.FS, migrations.Dir); err != nil {
		t.Fatalf("migrate 0119: %v", err)
	}

	var ids []uuid.UUID
	rows, err := pool.Query(ctx, `SELECT id FROM users WHERE lower(email) = 'pat@acme.test'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) != 1 || ids[0] != used {
		t.Fatalf("accounts for pat after the upgrade: %v; want only the one signed in as (%s)", ids, used)
	}

	var orgRole string
	if err := pool.QueryRow(ctx, `SELECT role FROM org_members WHERE user_id = $1 AND org_id = $2`, used, org).Scan(&orgRole); err != nil || orgRole != "admin" {
		t.Errorf("org role: got %q (%v), want the highest any twin held, admin", orgRole, err)
	}
	var opsRole string
	if err := pool.QueryRow(ctx, `SELECT role FROM group_members WHERE user_id = $1 AND group_id = $2`, used, ops).Scan(&opsRole); err != nil || opsRole != "editor" {
		t.Errorf("ops team role: got %q (%v), want editor", opsRole, err)
	}
	var owner uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT owner_user_id FROM dashboards WHERE id = $1`, dash).Scan(&owner); err != nil || owner != used {
		t.Errorf("dashboard owner: got %s (%v), want %s", owner, err, used)
	}
	var strays int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM resource_shares WHERE grantee_id IN ($1, $2)`, oldest, shouty).Scan(&strays); err != nil || strays != 0 {
		t.Errorf("shares left on removed twins: %d (%v)", strays, err)
	}
	var samRows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE id = $1`, bystander).Scan(&samRows); err != nil || samRows != 1 {
		t.Errorf("an account with no twin was touched: %d rows (%v)", samRows, err)
	}

	// The access itself, as every read resolves it: the team's
	// integration and the share both reach the account that signs in.
	granted, _, err := store.ResolveVisibleIntegrationsMember(ctx, identity.UserRef(used), org, nil, nil)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	for name, id := range map[string]uuid.UUID{"team-attached": teamed, "shared": shared} {
		if _, ok := granted[id]; !ok {
			t.Errorf("%s integration not granted to the kept account", name)
		}
	}

	// And the hole is closed.
	if _, err := store.CreateUser(ctx, "Pat@acme.test", "Pat again"); !errors.Is(err, identity.ErrUserExists) {
		t.Fatalf("a new account for an existing address: got %v, want ErrUserExists", err)
	}
}

func newPostgres(t *testing.T, ctx context.Context) *pgxpool.Pool {
	t.Helper()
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
	return pool
}

// migrationsBefore is the migration set without version and anything
// after it, for replaying an upgrade onto data an older cell wrote.
func migrationsBefore(t *testing.T, version string) fs.FS {
	t.Helper()
	sub, err := fs.Sub(migrations.FS, migrations.Dir)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := fs.ReadDir(sub, ".")
	if err != nil {
		t.Fatal(err)
	}
	out := fstest.MapFS{}
	for _, e := range entries {
		if strings.Compare(e.Name(), version) >= 0 {
			continue
		}
		b, err := fs.ReadFile(sub, e.Name())
		if err != nil {
			t.Fatal(err)
		}
		out["sql/"+e.Name()] = &fstest.MapFile{Data: b}
	}
	return out
}
