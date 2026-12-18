// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

// Schemas from a registry (#44) against a real Postgres: versions are added,
// changed and marked removed, nothing a person made is overwritten, pins
// stay through all of it, what telemetry named and the registry describes is
// one schema, and configuration transfer carries the connection without its
// credential.
package schemas_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/configtransfer"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/schemas"
	"github.com/sluicio/sluicio-app/services/cell-api/internal/xregistry"
)

func (e *env) registry(name string, groups ...string) schemas.Registry {
	e.t.Helper()
	secret := "s3cret"
	in, err := schemas.RegistryInput{Name: name, URL: "https://registry.example/reg", Auth: schemas.RegistryAuthBearer, Secret: &secret, Groups: groups}.Normalize(nil)
	e.must(err)
	reg, err := e.s.CreateRegistry(e.ctx, e.org, in)
	e.must(err)
	return reg
}

// ver is one version, as "group/Schema@1=content"; a * after the version
// makes it the default.
func ver(s string) xregistry.Version {
	key, content, _ := strings.Cut(s, "=")
	group, rest, _ := strings.Cut(key, "/")
	schema, version, _ := strings.Cut(rest, "@")
	v := xregistry.Version{Group: group, Schema: schema, Version: strings.TrimSuffix(version, "*"), Default: strings.HasSuffix(version, "*"),
		Format: "JsonSchema/draft-07", Epoch: int64(len(content)) + 1, ModifiedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	if content != "" {
		v.Content = &content
	}
	return v
}

func (e *env) sync(reg schemas.Registry, want string, versions ...string) schemas.SyncResult {
	e.t.Helper()
	var read xregistry.Read
	for _, v := range versions {
		read.Versions = append(read.Versions, ver(v))
	}
	res, err := e.s.ApplyRegistry(e.ctx, e.org, reg, read, e.now)
	e.must(err)
	if got := fmt.Sprintf("%d +%d ~%d -%d !%d", res.Schemas, res.Added, res.Changed, res.Removed, res.CollisionCount); got != want {
		e.t.Errorf("sync: %s, want %s", got, want)
	}
	return res
}

func (e *env) at(name, version string) schemas.Schema {
	e.t.Helper()
	rows, err := e.s.List(e.ctx, e.org, nil)
	e.must(err)
	for _, s := range rows {
		if s.Name == name && s.Version == version {
			return s
		}
	}
	e.t.Fatalf("no schema %s %s", name, version)
	return schemas.Schema{}
}

func TestRegistrySync(t *testing.T) {
	e := newEnv(t)
	byHand, err := e.s.Create(e.ctx, e.org, schemas.Input{Name: "Invoice", Version: "1", Content: "mine"})
	e.must(err)
	reg := e.registry("contracts")
	res := e.sync(reg, "3 +3 ~0 -0 !1", "shop/Order@1=a", "shop/Order@2*=b", "shop/Parcel@1*=c", "shop/Invoice@1*=theirs")
	if c := res.Collisions[0]; c.Name != "Invoice" || c.Version != "1" || c.With != "" {
		t.Errorf("collision: %+v", c)
	}
	if got := e.at("Invoice", "1"); got.ID != byHand.ID || got.Content != "mine" {
		t.Errorf("the one added by hand became %+v", got)
	}
	order := e.at("Order", "2")
	if order.Origin != schemas.OriginRegistry || order.Registry == nil || order.Registry.Name != "contracts" || order.Registry.Group != "shop" || !order.Registry.Default || order.Format != "json" {
		t.Errorf("the registry's: %+v %+v", order, order.Registry)
	}
	e.sync(reg, "3 +0 ~0 -0 !1", "shop/Order@1=a", "shop/Order@2*=b", "shop/Parcel@1*=c", "shop/Invoice@1*=theirs")

	// What is in the registry is changed there.
	if _, err := e.s.Update(e.ctx, e.org, order.ID, schemas.Input{Name: "Mine"}); !errors.Is(err, schemas.ErrReadOnly) {
		t.Errorf("update: %v", err)
	}
	if _, err := e.s.Delete(e.ctx, e.org, order.ID); !errors.Is(err, schemas.ErrReadOnly) {
		t.Errorf("delete: %v", err)
	}

	// Only what changed is read again, and what was not read keeps its body.
	unchanged, err := e.s.UnchangedVersions(e.ctx, reg.ID)
	e.must(err)
	if !unchanged(ver("shop/Order@2*=b")) || unchanged(ver("shop/Order@2*=longer")) || unchanged(ver("shop/New@1*=b")) {
		t.Error("what counts as unchanged")
	}

	// A version that goes stays in the catalogue with its pins, until
	// somebody deletes it; one that comes back is the same one.
	e.must(e.s.SetServiceSchemas(e.ctx, e.org, "erp", []uuid.UUID{order.ID}, nil))
	e.sync(reg, "1 +0 ~1 -2 !0", "shop/Order@1*=a")
	gone := e.at("Order", "2")
	if gone.RemovedAt == nil || len(gone.Usage) != 1 || gone.Content != "b" {
		t.Errorf("removed: %+v", gone)
	}
	e.sync(reg, "2 +1 ~1 -0 !0", "shop/Order@1=a", "shop/Order@2*=b")
	if back := e.at("Order", "2"); back.ID != order.ID || back.RemovedAt != nil {
		t.Errorf("back: %+v", back)
	}
	_, err = e.s.Delete(e.ctx, e.org, e.at("Parcel", "1").ID)
	e.must(err)

	// Moved to another group it is still the same schema.
	e.sync(reg, "2 +0 ~2 -0 !0", "sales/Order@1=a", "sales/Order@2*=b")
	if moved := e.at("Order", "2"); moved.ID != order.ID || moved.Registry.Group != "sales" || len(moved.Usage) != 1 {
		t.Errorf("moved: %+v", moved)
	}

	// A registry that does not answer has not removed anything.
	e.must(e.s.FailRegistrySync(e.ctx, e.org, reg.ID, e.now, "no answer"))
	reg, err = e.s.GetRegistry(e.ctx, e.org, reg.ID)
	e.must(err)
	if reg.LastError != "no answer" || reg.Schemas != 2 || reg.Removed != 0 || reg.LastResult == nil || reg.LastSuccessAt == nil {
		t.Errorf("after a failure: %+v", reg)
	}

	// One that was saved while it was read is read again.
	in, err := schemas.RegistryInput{Name: "contracts", URL: reg.URL, Auth: reg.Auth}.Normalize(&reg)
	e.must(err)
	_, err = e.s.UpdateRegistry(e.ctx, e.org, reg.ID, in)
	e.must(err)
	if _, err := e.s.ApplyRegistry(e.ctx, e.org, reg, xregistry.Read{}, e.now); !errors.Is(err, schemas.ErrRegistryChanged) {
		t.Errorf("a stale read: %v", err)
	}

	// Deleting the connection keeps what is used, and a new one finds it.
	kept, err := e.s.DeleteRegistry(e.ctx, e.org, reg.ID)
	e.must(err)
	if kept != 1 {
		t.Errorf("kept %d", kept)
	}
	if left := e.at("Order", "2"); left.RemovedAt == nil || left.Registry == nil || left.Registry.ID != nil {
		t.Errorf("left: %+v", left)
	}
	e.sync(e.registry("again"), "2 +2 ~0 -0 !0", "sales/Order@1=a", "sales/Order@2*=b")
	if found := e.at("Order", "2"); found.ID != order.ID || found.RemovedAt != nil || found.Registry.Name != "again" {
		t.Errorf("found again: %+v", found)
	}
}

func TestRegistryGroupsNarrowed(t *testing.T) {
	e := newEnv(t)
	reg := e.registry("contracts")
	e.sync(reg, "3 +3 ~0 -0 !0", "a/A@1*=1", "b/B@1*=1", "b/C@1*=1")
	e.must(e.s.SetServiceSchemas(e.ctx, e.org, "erp", []uuid.UUID{e.at("C", "1").ID}, nil))
	in, err := schemas.RegistryInput{Name: "contracts", URL: reg.URL, Auth: reg.Auth, Groups: []string{"a"}}.Normalize(&reg)
	e.must(err)
	reg, err = e.s.UpdateRegistry(e.ctx, e.org, reg.ID, in)
	e.must(err)
	if reg.Schemas != 1 || reg.Removed != 1 || e.at("C", "1").RemovedAt == nil {
		t.Errorf("after narrowing: %+v", reg)
	}
}

// The message type telemetry named and the registry's schema are one,
// whichever came first.
func TestRegistryAndTelemetry(t *testing.T) {
	e := newEnv(t)
	e.save(nil, anyKind)
	e.record(e.seen("Order", "shop", "producer", "", time.Hour), e.seen("Parcel", "shop", "producer", "", time.Hour), e.seen("Noted", "shop", "producer", "", time.Hour))
	noted := e.at("Noted", "")
	_, err := e.s.Update(e.ctx, e.org, noted.ID, schemas.Input{Name: "Noted", Description: "ours"})
	e.must(err)
	e.must(e.s.SetServiceSchemas(e.ctx, e.org, "erp", []uuid.UUID{e.at("Order", "").ID}, nil))

	reg := e.registry("contracts")
	e.sync(reg, "3 +3 ~0 -0 !0", "shop/Order@1=a", "shop/Order@2*=b", "shop/Noted@1*=c")
	order := e.at("Order", "2")
	if order.ObservedName != "Order" || order.LastSeenAt == nil || len(order.Usage) != 2 {
		t.Errorf("the registry's schema did not take over: %+v", order)
	}
	if e.at("Parcel", "").Origin != schemas.OriginDiscovered || e.at("Noted", "").ObservedName != "Noted" {
		t.Error("the others were touched")
	}
	if created := e.record(e.seen("Order", "billing", "consumer", "", 0)); len(created) != 0 {
		t.Errorf("seen again it became %v", created)
	}
	if got := e.at("Order", "2"); len(got.Usage) != 3 {
		t.Errorf("seen again: %+v", got.Usage)
	}

	// A new default version is what the telemetry now means; the pin stays.
	e.sync(reg, "4 +1 ~1 -0 !0", "shop/Order@1=a", "shop/Order@2=b", "shop/Order@3*=c", "shop/Noted@1*=c")
	old, now := e.at("Order", "2"), e.at("Order", "3")
	if now.ObservedName != "Order" || len(now.Usage) != 2 || old.ObservedName != "" || len(old.Usage) != 1 || !old.Usage[0].Manual {
		t.Errorf("new default: %+v and %+v", old.Usage, now.Usage)
	}

	// And the registry first: the default version, by its id there.
	e.sync(reg, "5 +1 ~0 -0 !0", "shop/Order@1=a", "shop/Order@2=b", "shop/Order@3*=c", "shop/Noted@1*=c", "shop/Later@7*=d")
	if created := e.record(e.seen("Later", "shop", "producer", "", 0)); len(created) != 0 || e.at("Later", "7").ObservedName != "Later" {
		t.Errorf("a type the registry has became %v", created)
	}
}

func TestRegistryTransfer(t *testing.T) {
	src := newEnv(t)
	src.sync(src.registry("contracts", "shop"), "2 +2 ~0 -0 !0", "shop/Order@1=a", "shop/Order@2*=b")
	src.must(src.s.SetServiceSchemas(src.ctx, src.org, "erp", []uuid.UUID{src.at("Order", "2").ID}, nil))
	tx, err := src.pool.Begin(src.ctx)
	src.must(err)
	bundle, err := configtransfer.Export(src.ctx, tx, src.org.String(), "test")
	src.must(err)
	_ = tx.Rollback(src.ctx)
	if s := fmt.Sprintf("%+v", bundle); strings.Contains(s, "s3cret") {
		t.Fatal("the credential is in the bundle")
	}
	bundle.Sections = configtransfer.Sections{Schemas: bundle.Sections.Schemas, ServiceSchemas: bundle.Sections.ServiceSchemas, SchemaRegistries: bundle.Sections.SchemaRegistries}

	dst := newEnv(t)
	load := func(mode configtransfer.Mode) configtransfer.Report {
		t.Helper()
		tx, err := dst.pool.Begin(dst.ctx)
		dst.must(err)
		var rep configtransfer.Report
		if err := configtransfer.Import(dst.ctx, tx, dst.org.String(), bundle, configtransfer.Options{Mode: mode, IsOperator: true}, &rep); err != nil {
			_ = tx.Rollback(dst.ctx)
			t.Fatalf("%s import: %v", mode, err)
		}
		dst.must(tx.Commit(dst.ctx))
		return rep
	}
	if rep := load(configtransfer.ModeStrict); len(rep.NeedsCredentials) != 1 {
		t.Errorf("needs credentials: %v", rep.NeedsCredentials)
	}
	regs, err := dst.s.ListRegistries(dst.ctx, dst.org)
	dst.must(err)
	if len(regs) != 1 || regs[0].SecretSet || regs[0].Schemas != 2 || regs[0].Groups[0] != "shop" {
		t.Fatalf("the connection: %+v", regs)
	}
	if s := dst.at("Order", "2"); s.Registry == nil || s.Registry.Name != "contracts" || len(s.Usage) != 1 {
		t.Errorf("the schema: %+v", s)
	}
	// Once the target has its credential and has synced, another import
	// takes neither away.
	secret := "theirs"
	in, err := schemas.RegistryInput{Name: "contracts", URL: regs[0].URL, Auth: regs[0].Auth, Groups: regs[0].Groups, Secret: &secret}.Normalize(&regs[0])
	dst.must(err)
	reg, err := dst.s.UpdateRegistry(dst.ctx, dst.org, regs[0].ID, in)
	dst.must(err)
	dst.sync(reg, "2 +0 ~1 -0 !0", "shop/Order@1=a", "shop/Order@2*=newer")
	if rep := load(configtransfer.ModeReplace); len(rep.NeedsCredentials) != 0 {
		t.Errorf("asked for the credential it has: %v", rep.NeedsCredentials)
	}
	if got := dst.at("Order", "2").Content; got != "newer" {
		t.Errorf("the import put back %q", got)
	}
}
