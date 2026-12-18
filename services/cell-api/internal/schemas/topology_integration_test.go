// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

// The schema topology against a real Postgres: what the job stores for an
// hour replaces what it had, the assumption follows from the stored rows, a
// decision survives an alias change and a trace, and travels in a bundle.
package schemas_test

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/configtransfer"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/schemas"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// span is a span with a message type; parent 0 is none.
func (e *env) span(id, parent uint64, service, kind, value, environment, queue string) store.SchemaSpan {
	return store.SchemaSpan{Trace: 1, Span: id, Parent: parent, ServiceName: service, SpanKind: kind, Attribute: "type", Value: value,
		Environment: environment, Destination: queue, Timestamp: e.now}
}

// flow records the sightings and the flow of the traces for the hour of now.
func (e *env) flow(traces ...[]store.SchemaSpan) {
	e.t.Helper()
	st, err := e.s.GetDiscovery(e.ctx, e.org)
	e.must(err)
	hour := e.now.Truncate(time.Hour)
	f := schemas.NewFlow(hour, hour.Add(time.Hour), st.Config.NameFor)
	for _, tr := range traces {
		for _, s := range tr {
			e.record(e.seen(s.Value, s.ServiceName, s.SpanKind, s.Environment, 0))
		}
		f.AddTrace(tr)
	}
	e.must(e.s.RecordFlow(e.ctx, e.org, st, f, e.now))
}

func (e *env) topology() string {
	e.t.Helper()
	topo, err := e.s.Topology(e.ctx, e.org, schemas.TopologyQuery{From: e.now.Add(-24 * time.Hour), To: e.now.Add(time.Minute), CanSee: func(string) bool { return true }})
	e.must(err)
	names := map[uuid.UUID]string{}
	for _, s := range topo.Schemas {
		names[s.ID] = s.Name
	}
	var lines []string
	for _, s := range topo.Steps {
		lines = append(lines, fmt.Sprintf("%s: %s > %s x%d", s.Service, names[s.From], names[s.To], s.Count))
	}
	for _, d := range topo.Dependencies {
		lines = append(lines, fmt.Sprintf("%s %s > %s %s %d/%d", d.State, d.Source, d.Target, names[d.SchemaID], d.Sent, d.Received))
	}
	for range topo.Dismissed {
		lines = append(lines, "1 dismissed")
	}
	return strings.Join(lines, "\n")
}

func (e *env) wantTopology(what, want string) {
	e.t.Helper()
	if got := e.topology(); got != strings.TrimSpace(want) {
		e.t.Errorf("%s:\n got\n%s\nwant\n%s", what, got, strings.TrimSpace(want))
	}
}

func TestSchemaTopology(t *testing.T) {
	e := newEnv(t)
	e.save(nil, anyKind)
	shop := []store.SchemaSpan{e.span(1, 0, "shop", "consumer", "order.placed", "prod", ""), e.span(2, 1, "shop", "producer", "order.created", "prod", "orders")}
	erp := []store.SchemaSpan{e.span(3, 0, "erp", "consumer", "OrderCreated", "prod", "orders")}

	e.flow(shop, erp)
	e.wantTopology("spelled two ways, the two sides are two schemas", "shop: order.placed > order.created x1")

	// The alias joins them from what is stored, without reading spans again.
	e.save(map[string]string{"ordercreated": "order.created"}, anyKind)
	e.wantTopology("joined by an alias", `
shop: order.placed > order.created x1
assumed shop > erp order.created 1/1`)

	e.flow(shop, shop, erp)
	e.flow(shop, shop, erp)
	e.wantTopology("the same hour read twice is counted once", `
shop: order.placed > order.created x2
assumed shop > erp order.created 2/1`)

	created := e.id("order.created")
	if _, err := e.s.DecideDependency(e.ctx, e.org, created, "erp", "shop", schemas.DependencyConfirmed, "Ada"); !errors.Is(err, schemas.ErrNotFound) {
		t.Errorf("the other way round does not exist: %v", err)
	}
	if _, err := e.s.DecideDependency(e.ctx, e.org, created, "shop", "erp", "maybe", "Ada"); !errors.Is(err, schemas.ErrValidation) {
		t.Errorf("an unknown decision: %v", err)
	}
	decide := func(decision string) {
		t.Helper()
		name, err := e.s.DecideDependency(e.ctx, e.org, created, "shop", "erp", decision, "Ada")
		e.must(err)
		if name != "order.created" {
			t.Errorf("decided on %q", name)
		}
	}
	decide(schemas.DependencyDismissed)
	e.wantTopology("dismissed", "shop: order.placed > order.created x2\n1 dismissed")
	decide("")
	e.wantTopology("taken back", "shop: order.placed > order.created x2\nassumed shop > erp order.created 2/1")
	decide(schemas.DependencyConfirmed)
	e.wantTopology("confirmed", "shop: order.placed > order.created x2\nconfirmed shop > erp order.created 2/1")

	confirmed, err := e.s.ConfirmedDependencies(e.ctx, e.org, nil)
	e.must(err)
	if want := []schemas.ConfirmedDependency{{Source: "shop", Target: "erp", Schemas: []string{"order.created"}}}; !reflect.DeepEqual(confirmed, want) {
		t.Errorf("confirmed %+v", confirmed)
	}
	if got, err := e.s.ConfirmedDependencies(e.ctx, e.org, func(env string) bool { return env == "test" }); err != nil || len(got) != 0 {
		t.Errorf("confirmed in test: %+v, %v", got, err)
	}

	// Renamed by an alias, the schema becomes another one; what was said
	// about it goes along.
	e.save(map[string]string{"ordercreated": "orders.new", "order.created": "orders.new"}, anyKind)
	e.wantTopology("the answer follows the schema", "shop: order.placed > orders.new x2\nconfirmed shop > erp orders.new 2/1")

	// Quiet: the hour is read again and is empty.
	e.flow()
	e.wantTopology("confirmed and quiet", "confirmed shop > erp orders.new 0/0")

	// A trace joins them after all.
	e.flow([]store.SchemaSpan{shop[0], shop[1], e.span(3, 2, "erp", "consumer", "OrderCreated", "prod", "orders")})
	e.wantTopology("observed", "shop: order.placed > orders.new x1\nobserved shop > erp orders.new 0/0")
	if got, err := e.s.UnjoinedServices(e.ctx, e.org); err != nil || len(got) != 0 {
		t.Errorf("nothing is left to compare ids for: %v, %v", got, err)
	}
}

func TestSchemaIDMatches(t *testing.T) {
	e := newEnv(t)
	e.services("web")
	e.save(nil, anyKind)
	one := func(id uint64, service, kind string) []store.SchemaSpan {
		return []store.SchemaSpan{e.span(id, 0, service, kind, "order.created", "prod", "")}
	}
	e.flow(one(1, "shop", "producer"), one(2, "web", "producer"), one(3, "erp", "consumer"), one(4, "billing", "consumer"))
	e.wantTopology("two and two", "")
	got, err := e.s.UnjoinedServices(e.ctx, e.org)
	e.must(err)
	if strings.Join(got, " ") != "billing erp shop web" {
		t.Errorf("unjoined %v", got)
	}

	st, err := e.s.GetDiscovery(e.ctx, e.org)
	e.must(err)
	hour := e.now.Truncate(time.Hour)
	match := store.SchemaIDMatch{Sent: e.seen("order.created", "shop", "producer", "prod", 0), Received: e.seen("order.created", "billing", "consumer", "prod", 0), Hour: hour, Matches: 1, LastSeenAt: e.now}
	for range 2 {
		e.must(e.s.RecordIDMatches(e.ctx, e.org, st, hour, hour.Add(time.Hour), []store.SchemaIDMatch{match}))
	}
	e.wantTopology("the id tells them apart", "assumed shop > billing order.created 1/1")
	// The flow of the same hour leaves them be.
	e.flow(one(1, "shop", "producer"), one(2, "web", "producer"), one(3, "erp", "consumer"), one(4, "billing", "consumer"))
	e.wantTopology("after the hour was read again", "assumed shop > billing order.created 1/1")
}

func TestDependenciesTravel(t *testing.T) {
	src := newEnv(t)
	src.save(nil, anyKind)
	src.flow([]store.SchemaSpan{src.span(1, 0, "shop", "producer", "order.created", "", "")}, []store.SchemaSpan{src.span(2, 0, "erp", "consumer", "order.created", "", "")})
	_, err := src.s.DecideDependency(src.ctx, src.org, src.id("order.created"), "shop", "erp", schemas.DependencyDismissed, "Ada")
	src.must(err)
	tx, err := src.pool.Begin(src.ctx)
	src.must(err)
	bundle, err := configtransfer.Export(src.ctx, tx, src.org.String(), "test")
	src.must(err)
	_ = tx.Rollback(src.ctx)
	bundle.Sections = configtransfer.Sections{Schemas: bundle.Sections.Schemas, SchemaDiscovery: bundle.Sections.SchemaDiscovery}

	dst := newEnv(t)
	tx, err = dst.pool.Begin(dst.ctx)
	dst.must(err)
	var rep configtransfer.Report
	if err := configtransfer.Import(dst.ctx, tx, dst.org.String(), bundle, configtransfer.Options{Mode: configtransfer.ModeReplace, IsOperator: true}, &rep); err != nil {
		_ = tx.Rollback(dst.ctx)
		t.Fatal(err)
	}
	dst.must(tx.Commit(dst.ctx))
	dst.must(dst.s.ReapplyDiscovery(dst.ctx, dst.org))
	dst.flow([]store.SchemaSpan{dst.span(1, 0, "shop", "producer", "order.created", "", "")}, []store.SchemaSpan{dst.span(2, 0, "erp", "consumer", "order.created", "", "")})
	dst.wantTopology("dismissed in the target too", "1 dismissed")
}
