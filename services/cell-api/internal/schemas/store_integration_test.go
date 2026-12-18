// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

// Schemas from telemetry against a real Postgres: values become schemas
// with the services in the right direction, nothing a person set is
// replaced, aliases join and separate without reading the spans again, a
// deleted one stays away, the limit holds, and configuration transfer
// carries the setting.
package schemas_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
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
	"github.com/sluicio/sluicio-app/services/cell-api/internal/identity"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/integrations"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/migrations"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/schemas"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

type env struct {
	t    *testing.T
	ctx  context.Context
	pool *pgxpool.Pool
	org  uuid.UUID
	s    *schemas.Store
	now  time.Time
}

func newEnv(t *testing.T) *env {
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
	e := &env{t: t, ctx: ctx, pool: pool, org: orgs[0].Org.ID, s: schemas.NewStore(pool), now: time.Now().UTC().Truncate(time.Microsecond)}
	e.services("shop", "erp", "billing")
	return e
}

func (e *env) must(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) services(names ...string) {
	e.t.Helper()
	var ds []catalog.Discovery
	for _, n := range names {
		ds = append(ds, catalog.Discovery{ServiceName: n, FirstSeen: e.now, LastSeen: e.now})
	}
	_, err := catalog.NewStore(e.pool).UpsertServices(e.ctx, e.org, ds)
	e.must(err)
}

func (e *env) save(aliases map[string]string, attrs ...schemas.DiscoveryAttribute) schemas.DiscoveryChange {
	e.t.Helper()
	d, err := schemas.Discovery{Attributes: attrs, Aliases: aliases}.Normalize()
	e.must(err)
	c, err := e.s.SaveDiscovery(e.ctx, e.org, d)
	e.must(err)
	return c
}

func (e *env) record(rows ...store.SchemaValue) []string {
	e.t.Helper()
	st, err := e.s.GetDiscovery(e.ctx, e.org)
	e.must(err)
	created, err := e.s.RecordSightings(e.ctx, e.org, st, rows, e.now)
	e.must(err)
	slices.Sort(created)
	return created
}

func (e *env) seen(value, service, kind, environment string, ago time.Duration) store.SchemaValue {
	at := e.now.Add(-ago)
	return store.SchemaValue{Attribute: "type", Value: value, ServiceName: service, SpanKind: kind, Environment: environment, Spans: 1, FirstSeenAt: at, LastSeenAt: at}
}

// catalogue renders the list as "name[origin]: direction service(how)".
func (e *env) catalogue() string {
	e.t.Helper()
	rows, err := e.s.List(e.ctx, e.org, nil)
	e.must(err)
	var lines []string
	for _, s := range rows {
		var us []string
		for _, u := range s.Usage {
			how := ""
			if u.Manual {
				how += "m"
			}
			if u.Observed {
				how += "o"
			}
			us = append(us, fmt.Sprintf("%s %s(%s)", u.Direction, u.ServiceName, how))
		}
		lines = append(lines, strings.TrimSpace(fmt.Sprintf("%s[%s]: %s", s.Name, s.Origin, strings.Join(us, ", "))))
	}
	return strings.Join(lines, "\n")
}

func (e *env) want(what, want string) {
	e.t.Helper()
	if got := e.catalogue(); got != strings.TrimSpace(want) {
		e.t.Errorf("%s:\n%s\nwant:\n%s", what, got, strings.TrimSpace(want))
	}
}

func (e *env) id(name string) uuid.UUID {
	e.t.Helper()
	rows, err := e.s.List(e.ctx, e.org, nil)
	e.must(err)
	for _, s := range rows {
		if s.Name == name {
			return s.ID
		}
	}
	e.t.Fatalf("no schema %q", name)
	return uuid.Nil
}

var anyKind = schemas.DiscoveryAttribute{Key: "type", Kinds: store.SchemaSpanKinds}

func TestDiscoveredSchemas(t *testing.T) {
	e := newEnv(t)
	byHand, err := e.s.Create(e.ctx, e.org, schemas.Input{Name: "invoice.sent", Format: "json", Content: `{"type":"object"}`})
	e.must(err)
	e.must(e.s.SetServiceSchemas(e.ctx, e.org, "erp", nil, []uuid.UUID{byHand.ID}))

	e.save(nil, anyKind)
	rows := []store.SchemaValue{
		e.seen("order.created", "shop", "producer", "prod", time.Hour),
		e.seen("order.created", "shop", "producer", "test", 2*time.Hour),
		e.seen("order.created", "erp", "consumer", "prod", time.Hour),
		e.seen("OrderCreated", "billing", "server", "", time.Hour),
		e.seen("invoice.sent", "erp", "producer", "prod", time.Hour),
		e.seen("invoice.sent", "billing", "internal", "prod", time.Hour),
		e.seen("order.created", "not-catalogued", "consumer", "prod", time.Hour),
	}
	if got := e.record(rows...); !slices.Equal(got, []string{"OrderCreated", "order.created"}) {
		t.Fatalf("created %v", got)
	}
	e.want("after the first pass", `
invoice.sent[manual]: handles billing(o), out erp(mo)
order.created[discovered]: in erp(o), out shop(o)
OrderCreated[discovered]: in billing(o)`)
	if got := e.record(rows...); len(got) != 0 {
		t.Errorf("reading the same spans again created %v", got)
	}

	sch, err := e.s.Get(e.ctx, e.org, byHand.ID)
	e.must(err)
	if sch.Content == "" || sch.LastSeenAt == nil || !sch.LastSeenAt.Equal(e.now.Add(-time.Hour)) {
		t.Errorf("a hand-made schema keeps its body and gets its seen times: %+v", sch)
	}
	links, err := e.s.LinksFor(e.ctx, e.org, []string{"shop"}, uuid.Nil, nil)
	e.must(err)
	if l := links["shop"][0]; !slices.Equal(l.Environments, []string{"prod", "test"}) || !l.FirstSeenAt.Equal(e.now.Add(-2*time.Hour)) {
		t.Errorf("the link says where and since when: %+v", l)
	}
	links, err = e.s.LinksFor(e.ctx, e.org, []string{"shop", "billing"}, uuid.Nil, func(env string) bool { return env == "test" })
	e.must(err)
	if len(links["shop"]) != 1 || len(links["billing"]) != 0 {
		t.Errorf("narrowed to test: %+v", links)
	}

	// An alias joins two spellings, from what was already seen.
	c := e.save(map[string]string{"ORDERCREATED": "order.created"}, anyKind)
	if !slices.Equal(c.Removed, []string{"OrderCreated"}) {
		t.Errorf("joining removed %v", c.Removed)
	}
	e.want("joined by an alias", `
invoice.sent[manual]: handles billing(o), out erp(mo)
order.created[discovered]: in billing(o), in erp(o), out shop(o)`)
	if c = e.save(nil, anyKind); !slices.Equal(c.Created, []string{"OrderCreated"}) {
		t.Errorf("separating created %v", c.Created)
	}

	// A renamed schema keeps its link to the telemetry.
	_, err = e.s.Update(e.ctx, e.org, e.id("order.created"), schemas.Input{Name: "Order created"})
	e.must(err)
	if got := e.record(rows...); len(got) != 0 {
		t.Errorf("renaming made a second one: %v", got)
	}

	// Deleted means not this one, until it is brought back.
	ignored, err := e.s.Delete(e.ctx, e.org, e.id("OrderCreated"))
	e.must(err)
	if ignored != "OrderCreated" {
		t.Errorf("ignored %q", ignored)
	}
	if got := e.record(rows...); len(got) != 0 {
		t.Errorf("a deleted schema came back: %v", got)
	}
	e.save(nil, anyKind)
	e.want("after deleting", `
invoice.sent[manual]: handles billing(o), out erp(mo)
Order created[discovered]: in erp(o), out shop(o)`)
	e.must(e.s.Unignore(e.ctx, e.org, "OrderCreated"))
	if marks, err := e.s.DiscoveryMarks(e.ctx, e.org); err != nil || len(marks) != 0 {
		t.Errorf("bringing one back reads the backfill again: %v, %v", marks, err)
	}
	if got := e.record(rows...); !slices.Equal(got, []string{"OrderCreated"}) {
		t.Errorf("brought back: %v", got)
	}
	if err := e.s.Unignore(e.ctx, e.org, "OrderCreated"); !errors.Is(err, schemas.ErrNotFound) {
		t.Errorf("not ignored any more: %v", err)
	}

	// Narrowing to a queue's two ends drops what was seen elsewhere, and
	// what nothing points at any more. A person's link and the renamed
	// schema stay.
	c = e.save(nil, schemas.DiscoveryAttribute{Key: "type"})
	if !slices.Equal(c.Removed, []string{"OrderCreated"}) {
		t.Errorf("narrowing removed %v", c.Removed)
	}
	e.save(nil)
	e.want("turned off", `
invoice.sent[manual]: out erp(m)
Order created[discovered]:`)
}

// A message's schema is the one its telemetry name leads to, and the filter
// goes the other way.
func TestSchemasByTelemetryName(t *testing.T) {
	e := newEnv(t)
	aliases := map[string]string{"OrderCreated": "order.created"}
	e.save(aliases, anyKind)
	e.record(
		e.seen("OrderCreated", "shop", "producer", "prod", time.Hour),
		e.seen("order.cancelled", "shop", "producer", "prod", time.Hour),
		e.seen("gone", "erp", "consumer", "prod", time.Hour))
	_, err := e.s.Update(e.ctx, e.org, e.id("order.created"), schemas.Input{Name: "Order"})
	e.must(err)
	_, err = e.s.Delete(e.ctx, e.org, e.id("gone"))
	e.must(err)

	got, err := e.s.Named(e.ctx, e.org, []string{"order.created", "order.created", "order.cancelled", "gone", "too.new"})
	e.must(err)
	want := map[string]schemas.Named{
		"order.created":   {ID: e.id("Order").String(), Name: "Order"},
		"order.cancelled": {ID: e.id("order.cancelled").String(), Name: "order.cancelled"},
		"too.new":         {Name: "too.new"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}

	st, err := e.s.GetDiscovery(e.ctx, e.org)
	e.must(err)
	values := func(names ...string) string {
		t.Helper()
		exact, folded, err := e.s.ValuesOf(e.ctx, e.org, st.Config, names)
		e.must(err)
		return fmt.Sprint(exact, folded)
	}
	for _, c := range []struct{ name, want string }{
		{"Order", "[Order order.created] [ordercreated]"},
		{"order.cancelled", "[order.cancelled] []"},
		{"order.created", "[] []"}, // its name is Order now
		{"gone", "[] []"},
	} {
		if got := values(c.name); got != c.want {
			t.Errorf("%s is sent as %s, want %s", c.name, got, c.want)
		}
	}

	names, err := e.s.SeenNames(e.ctx, e.org, []string{"shop", "erp"}, uuid.Nil, nil)
	e.must(err)
	if !slices.Equal(names, []string{"Order", "order.cancelled"}) {
		t.Errorf("seen %v", names)
	}
	if any, err := e.s.AnySeen(e.ctx, e.org, []string{"erp"}, uuid.Nil); err != nil || any {
		t.Errorf("erp only has the deleted one: %v, %v", any, err)
	}
}

func TestSeveralSchemasByHand(t *testing.T) {
	e := newEnv(t)
	var ids []uuid.UUID
	for _, n := range []string{"a", "b", "c"} {
		s, err := e.s.Create(e.ctx, e.org, schemas.Input{Name: n})
		e.must(err)
		ids = append(ids, s.ID)
	}
	e.must(e.s.SetServiceSchemas(e.ctx, e.org, "erp", ids[:2], ids[2:]))
	e.want("two in, one out", "a[manual]: in erp(m)\nb[manual]: in erp(m)\nc[manual]: out erp(m)")
	e.must(e.s.SetServiceSchemas(e.ctx, e.org, "erp", ids[1:], nil))
	got, err := e.s.ForService(e.ctx, e.org, "erp", nil)
	e.must(err)
	if len(got.Schemas) != 2 || got.In == nil || got.In.Name != "b" || got.Out != nil {
		t.Errorf("a save replaces the links set before: %+v", got)
	}
	if err := e.s.SetServiceSchemas(e.ctx, e.org, "never-seen", ids[:1], nil); !errors.Is(err, schemas.ErrUnknownService) {
		t.Errorf("a service nobody has seen: %v", err)
	}
	if err := e.s.SetServiceSchemas(e.ctx, e.org, "erp", []uuid.UUID{uuid.New()}, nil); !errors.Is(err, schemas.ErrNotFound) {
		t.Errorf("an unknown schema: %v", err)
	}
}

func TestDiscoveryLimit(t *testing.T) {
	e := newEnv(t)
	e.save(nil, anyKind)
	var rows []store.SchemaValue
	for i := range schemas.DiscoveryLimit + 7 {
		r := e.seen(fmt.Sprintf("id-%04d", i), "shop", "producer", "", time.Hour)
		r.Spans = uint64(1000 - i)
		rows = append(rows, r)
	}
	slices.Reverse(rows)
	if got := e.record(rows...); len(got) != schemas.DiscoveryLimit || got[0] != "id-0000" || got[len(got)-1] != "id-0199" {
		t.Fatalf("created %d, %s to %s: the most used ones get in", len(got), got[0], got[len(got)-1])
	}
	st, err := e.s.GetDiscovery(e.ctx, e.org)
	e.must(err)
	if s := st.Stopped["type"]; s.Over != 7 || len(s.Examples) != 5 {
		t.Errorf("the setting says it stopped: %+v", st.Stopped)
	}
	known, err := e.s.KnownValues(e.ctx, e.org, []string{"type"})
	e.must(err)
	if len(known["type"]) != schemas.DiscoveryLimit {
		t.Errorf("%d values followed", len(known["type"]))
	}
	// Taking the attribute away again cleans up after it.
	if c := e.save(nil); len(c.Removed) != schemas.DiscoveryLimit {
		t.Errorf("removed %d", len(c.Removed))
	}
	e.want("nothing left", "")
}

func TestSettingSavedDuringAPass(t *testing.T) {
	e := newEnv(t)
	e.save(nil, anyKind)
	before, err := e.s.GetDiscovery(e.ctx, e.org)
	e.must(err)
	e.save(nil)
	if _, err := e.s.RecordSightings(e.ctx, e.org, before, []store.SchemaValue{e.seen("x", "shop", "producer", "", 0)}, e.now); !errors.Is(err, schemas.ErrDiscoveryChanged) {
		t.Errorf("what was read under the old setting is dropped: %v", err)
	}
	e.want("nothing created", "")
}

func TestIntegrationSlices(t *testing.T) {
	e := newEnv(t)
	e.save(nil, anyKind)
	a, b := e.seen("a", "shop", "producer", "", time.Hour), e.seen("b", "shop", "producer", "", time.Hour)
	e.record(a, b)
	in, err := integrations.NewStore(e.pool).Create(e.ctx, integrations.IntegrationWithMatchers{
		Integration: integrations.Integration{OrganizationID: e.org, Slug: "flow-a", Name: "flow a"},
		Matchers:    []integrations.Matcher{{Attribute: "service.name", Operator: "equals", Value: "shop"}, {Attribute: "flow", Operator: "equals", Value: "a"}},
	})
	e.must(err)
	st, err := e.s.GetDiscovery(e.ctx, e.org)
	e.must(err)
	names := func() string {
		links, err := e.s.LinksFor(e.ctx, e.org, []string{"shop"}, in.ID, nil)
		e.must(err)
		var out []string
		for _, l := range links["shop"] {
			out = append(out, l.Name)
		}
		return strings.Join(out, ",")
	}
	if got := names(); got != "" {
		t.Errorf("before its slice was read: %q", got)
	}
	never := e.seen("never-stored", "shop", "producer", "", 0)
	e.must(e.s.RecordSliceSightings(e.ctx, e.org, in.ID, st, schemas.SliceMark(in.ID, "def1"), true, []store.SchemaValue{a, never}, e.now))
	if got := names(); got != "a" {
		t.Errorf("the integration carries %q, want only its own", got)
	}
	// Its conditions changed: the old answer goes with the old mark.
	e.must(e.s.RecordSliceSightings(e.ctx, e.org, in.ID, st, schemas.SliceMark(in.ID, "def2"), true, []store.SchemaValue{b}, e.now))
	if got := names(); got != "b" {
		t.Errorf("after the change: %q", got)
	}
	marks, err := e.s.DiscoveryMarks(e.ctx, e.org)
	e.must(err)
	if _, old := marks[schemas.SliceMark(in.ID, "def1")]; old || len(marks) != 2 {
		t.Errorf("marks: %v", marks)
	}
}

func TestTransfer(t *testing.T) {
	src := newEnv(t)
	src.save(map[string]string{"ordercreated": "order.created"}, anyKind)
	src.record(src.seen("order.created", "shop", "producer", "", time.Hour), src.seen("noise", "shop", "producer", "", time.Hour))
	_, err := src.s.Delete(src.ctx, src.org, src.id("noise"))
	src.must(err)
	extra, err := src.s.Create(src.ctx, src.org, schemas.Input{Name: "by hand"})
	src.must(err)
	src.must(src.s.SetServiceSchemas(src.ctx, src.org, "erp", []uuid.UUID{extra.ID, src.id("order.created")}, nil))

	tx, err := src.pool.Begin(src.ctx)
	src.must(err)
	bundle, err := configtransfer.Export(src.ctx, tx, src.org.String(), "test")
	src.must(err)
	_ = tx.Rollback(src.ctx)

	// The rest of the bundle is what every organization starts with, which a
	// strict import refuses to overwrite.
	bundle.Sections = configtransfer.Sections{
		Schemas: bundle.Sections.Schemas, ServiceSchemas: bundle.Sections.ServiceSchemas, SchemaDiscovery: bundle.Sections.SchemaDiscovery,
	}
	dst := newEnv(t)
	for _, mode := range []configtransfer.Mode{configtransfer.ModeStrict, configtransfer.ModeReplace} {
		tx, err := dst.pool.Begin(dst.ctx)
		dst.must(err)
		var rep configtransfer.Report
		if err := configtransfer.Import(dst.ctx, tx, dst.org.String(), bundle, configtransfer.Options{Mode: mode, IsOperator: true}, &rep); err != nil {
			_ = tx.Rollback(dst.ctx) // or closing the pool waits for it
			t.Fatalf("%s import: %v", mode, err)
		}
		dst.must(tx.Commit(dst.ctx))
		dst.want(string(mode)+" import", `
by hand[manual]: in erp(m)
order.created[discovered]: in erp(m)`)
	}
	st, err := dst.s.GetDiscovery(dst.ctx, dst.org)
	dst.must(err)
	if len(st.Config.Attributes) != 1 || st.Config.Aliases["ordercreated"] != "order.created" {
		t.Errorf("the setting did not travel: %+v", st.Config)
	}
	dst.must(dst.s.ReapplyDiscovery(dst.ctx, dst.org))
	if got := dst.record(dst.seen("OrderCreated", "billing", "consumer", "", 0), dst.seen("noise", "shop", "producer", "", 0)); len(got) != 0 {
		t.Errorf("the target's own telemetry created %v: the alias and the ignored name came along", got)
	}
}
