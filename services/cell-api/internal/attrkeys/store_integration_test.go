// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

// Attribute keys kept per day against a real Postgres: reads add up, a new
// definition replaces what the old one stored, a period reads the days it
// touches, environments are told apart after their aliases, and a pruned
// integration leaves nothing behind.
package attrkeys_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	impostgres "github.com/sluicio/sluicio-app/pkg/postgres"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/attrkeys"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/identity"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/integrations"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/migrations"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

func newPool(t *testing.T) (*pgxpool.Pool, uuid.UUID) {
	t.Helper()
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
	orgs, err := identity.NewStore(pool).ListOrgs(ctx)
	if err != nil || len(orgs) == 0 {
		t.Fatalf("no seeded org: %v", err)
	}
	return pool, orgs[0].Org.ID
}

func TestAttributeKeyDays(t *testing.T) {
	pool, org := newPool(t)
	ctx := context.Background()
	s := attrkeys.NewStore(pool)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	keys := func(q attrkeys.Query) map[string]uint64 {
		t.Helper()
		q.Org = org
		rows, err := s.Keys(ctx, q)
		must(err)
		out := map[string]uint64{}
		for _, k := range rows {
			out[k.Source+":"+k.Key] = k.Spans
		}
		return out
	}

	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	today, yesterday, lastWeek := now.Truncate(24*time.Hour), now.Add(-24*time.Hour).Truncate(24*time.Hour), now.Add(-8*24*time.Hour).Truncate(24*time.Hour)
	row := func(svc, env string, day time.Time, source, key string, spans uint64, seen time.Time) store.AttributeKeyDay {
		return store.AttributeKeyDay{ServiceName: svc, Environment: env, Day: day, Source: source, Key: key, Spans: spans, LastSeen: seen}
	}
	mark := attrkeys.ServicesMark()

	must(s.Record(ctx, org, uuid.Nil, mark, true, []store.AttributeKeyDay{
		row("shop", "prod", today, "span", "order.id", 10, now.Add(-time.Hour)),
		row("shop", "prod", today, "resource", "host.name", 10, now.Add(-time.Hour)),
		row("shop", "staging", today, "span", "debug.flag", 4, now.Add(-time.Hour)),
		row("shop", "prod", yesterday, "span", "order.id", 7, yesterday.Add(20*time.Hour)),
		row("shop", "prod", lastWeek, "span", "legacy.id", 3, lastWeek.Add(time.Hour)),
		row("erp", "prod", today, "span", "invoice.id", 5, now.Add(-time.Hour)),
	}, now))
	// A second read adds its spans; a presence-only one moves last seen
	// and counts nothing.
	must(s.Record(ctx, org, uuid.Nil, mark, false, []store.AttributeKeyDay{row("shop", "prod", today, "span", "order.id", 2, now)}, now.Add(time.Minute)))
	must(s.Record(ctx, org, uuid.Nil, "", false, []store.AttributeKeyDay{row("shop", "prod", today, "span", "late.key", 0, now)}, now))

	at, err := s.Mark(ctx, org, mark)
	must(err)
	if !at.Equal(now.Add(time.Minute)) {
		t.Errorf("mark %s, want %s", at, now.Add(time.Minute))
	}

	day := attrkeys.Query{Services: []string{"shop"}, From: now.Add(-24 * time.Hour), To: now}
	got := keys(day)
	want := map[string]uint64{"span:order.id": 19, "resource:host.name": 10, "span:debug.flag": 4, "span:late.key": 0}
	if len(got) != len(want) {
		t.Errorf("24h keys %v, want %v", got, want)
	}
	for k, n := range want {
		if v, ok := got[k]; !ok || v != n {
			t.Errorf("24h %s = %d (present %v), want %d; all %v", k, v, ok, n, got)
		}
	}
	if _, ok := got["span:invoice.id"]; ok {
		t.Error("another service's key was offered")
	}
	if got := keys(attrkeys.Query{Services: []string{"shop"}, From: now.Add(-10 * 24 * time.Hour), To: now}); got["span:legacy.id"] != 3 {
		t.Errorf("ten days: %v, want legacy.id from last week", got)
	}
	// A key last seen before the period started is not offered, though its
	// day is read.
	if got := keys(attrkeys.Query{Services: []string{"shop"}, From: yesterday.Add(21 * time.Hour), To: now}); got["span:order.id"] != 19 {
		t.Errorf("order.id seen today too: %v", got)
	}
	if got := keys(attrkeys.Query{Services: []string{"shop"}, From: lastWeek.Add(2 * time.Hour), To: lastWeek.Add(23 * time.Hour)}); len(got) != 0 {
		t.Errorf("a key seen before the period was offered: %v", got)
	}
	// No services is nothing, never everything.
	if got := keys(attrkeys.Query{From: day.From, To: day.To}); len(got) != 0 {
		t.Errorf("no services read %v", got)
	}
	// Environments after their aliases.
	store.SetEnvironmentConfig(store.EnvironmentConfig{Aliases: map[string]string{"prod": "production"}})
	t.Cleanup(func() { store.SetEnvironmentConfig(store.EnvironmentConfig{}) })
	q := day
	q.InEnvironment = func(env string) bool { return env == "production" }
	if got := keys(q); got["span:debug.flag"] != 0 || got["span:order.id"] != 19 {
		t.Errorf("production alone: %v", got)
	}

	// An integration's own rows, under its definition.
	integ, err := integrations.NewStore(pool).Create(ctx, integrations.IntegrationWithMatchers{Integration: integrations.Integration{OrganizationID: org, Slug: "orders", Name: "Orders"}})
	must(err)
	id := integ.ID
	oldMark := attrkeys.SliceMark(id, []string{"shop"}, nil)
	must(s.Record(ctx, org, id, oldMark, true, []store.AttributeKeyDay{row("shop", "prod", today, "span", "flow.all", 9, now)}, now))
	slice := attrkeys.Query{Integration: id, Services: []string{"shop"}, From: day.From, To: day.To}
	if got := keys(slice); got["span:flow.all"] != 9 || len(got) != 1 {
		t.Errorf("integration keys %v, want its own", got)
	}
	groups := [][]store.LogAttrFilter{{{Key: "flow", Op: store.AttrOpEq, Value: "orders"}}}
	newMark := attrkeys.SliceMark(id, []string{"shop"}, groups)
	must(s.Record(ctx, org, id, newMark, true, []store.AttributeKeyDay{row("shop", "prod", today, "span", "order.id", 6, now)}, now))
	if got := keys(slice); got["span:order.id"] != 6 || len(got) != 1 {
		t.Errorf("after the conditions changed: %v, want only the new definition's keys", got)
	}
	marks, err := s.Marks(ctx, org)
	must(err)
	if _, ok := marks[oldMark]; ok {
		t.Error("the old definition's mark was kept")
	}
	if _, ok := marks[newMark]; !ok {
		t.Error("the new definition has no mark")
	}
	// The services' rows are untouched by the integration's.
	if got := keys(day); got["span:order.id"] != 19 {
		t.Errorf("services' keys changed with the integration's: %v", got)
	}

	// A deleted integration's rows are not written.
	gone := uuid.New()
	must(s.Record(ctx, org, gone, attrkeys.SliceMark(gone, []string{"shop"}, groups), true, []store.AttributeKeyDay{row("shop", "prod", today, "span", "x", 1, now)}, now))
	if got := keys(attrkeys.Query{Integration: gone, Services: []string{"shop"}, From: day.From, To: day.To}); len(got) != 0 {
		t.Errorf("rows for an integration that does not exist: %v", got)
	}

	// Prune: old days go, and so does an integration no longer read from
	// its own spans, with its mark.
	must(s.Prune(ctx, org, yesterday, nil))
	if got := keys(attrkeys.Query{Services: []string{"shop"}, From: now.Add(-10 * 24 * time.Hour), To: now}); got["span:legacy.id"] != 0 {
		t.Errorf("last week survived the prune: %v", got)
	}
	if got := keys(slice); len(got) != 0 {
		t.Errorf("the integration's rows survived losing its conditions: %v", got)
	}
	marks, err = s.Marks(ctx, org)
	must(err)
	if _, ok := marks[newMark]; ok {
		t.Error("the integration's mark survived losing its conditions")
	}
	if _, ok := marks[mark]; !ok {
		t.Error("the services' mark was pruned")
	}
}
