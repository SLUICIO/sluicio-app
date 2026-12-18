// SPDX-License-Identifier: FSL-1.1-Apache-2.0
import { describe, expect, it } from "vitest";
import type { Schema } from "../api/types";
import { aliasProblem, aliasRows, describeLink, discoveryWire, filterSchemas, windowChoices, windowLabel, type OriginFilter } from "./schemaLinks";

const schema = (name: string, extra: Partial<Schema> = {}): Schema => ({
  id: name, name, kind: "schema", version: "", description: "", format: "", content: "", ...extra,
});

describe("describeLink", () => {
  const seen = new Date(Date.now() - 5 * 60_000).toISOString();
  it("says who set the link and where it was seen", () => {
    expect(describeLink({ direction: "in", manual: true, observed: false })).toBe("Set by hand");
    expect(describeLink({ direction: "in", manual: false, observed: true, environments: ["production", "test"], last_seen_at: seen })).toBe(
      "Seen in production, test 5 min ago",
    );
    expect(describeLink({ direction: "in", manual: true, observed: true, environments: ["", "test"], last_seen_at: seen })).toBe(
      "Set by hand, seen in test 5 min ago",
    );
  });
  it("names no environment when the telemetry has none", () => {
    expect(describeLink({ direction: "out", manual: false, observed: true, environments: [""] })).toBe("Seen in telemetry");
  });
});

describe("filterSchemas", () => {
  const rows = [
    schema("order.created", { origin: "discovered", usage: [{ service_name: "webshop", direction: "out", manual: false, observed: true }] }),
    schema("Invoice", { origin: "discovered", observed_name: "INVOIC" }),
    schema("CreateOrderRequest", { description: "what the webshop posts" }),
    schema("Parcel", { origin: "registry", registry: { name: "Contracts", group: "shipping", schema: "parcel" } }),
    schema("Crate", { origin: "registry", registry: { group: "shipping", schema: "crate" }, removed_at: "2026-01-01T00:00:00Z" }),
  ];
  const names = (q: string, o: OriginFilter = "all") => filterSchemas(rows, q, o).map((s) => s.name);
  it("finds by name, the telemetry's name, description and service", () => {
    expect(names(" ORDER")).toEqual(["order.created", "CreateOrderRequest"]);
    expect(names("invoic")).toEqual(["Invoice"]);
    expect(names("webshop")).toEqual(["order.created", "CreateOrderRequest"]);
  });
  it("finds a registry's by the registry and the group, and the ones it no longer has", () => {
    expect(names("contracts")).toEqual(["Parcel"]);
    expect(names("shipping", "registry")).toEqual(["Parcel", "Crate"]);
    expect(names("", "removed")).toEqual(["Crate"]);
  });
  it("counts a schema without an origin as added by hand", () => {
    expect(names("", "manual")).toEqual(["CreateOrderRequest"]);
    expect(names("", "discovered")).toEqual(["order.created", "Invoice"]);
  });
});

describe("the discovery setting", () => {
  it("is sent the way the server keeps it, so an unchanged form is not dirty", () => {
    const config = { attributes: [{ key: "type", kinds: ["consumer" as const] }], aliases: { b: "X", ordercreated: "order.created" }, assume_within_hours: 24 };
    expect(discoveryWire(config.attributes, aliasRows(config.aliases), 24)).toEqual(config);
    expect(discoveryWire([{ key: " type ", services: [], kinds: ["producer"] }], [{ value: " OrderCreated ", name: " order.created " }], 6)).toEqual({
      attributes: [{ key: "type", kinds: ["producer"] }],
      aliases: { ordercreated: "order.created" },
      assume_within_hours: 6,
    });
  });
  it("offers a time set through the API that is not one of the choices", () => {
    expect(windowChoices(48)).toEqual([1, 6, 24, 48, 72, 168]);
    expect([1, 24, 48, 168].map(windowLabel)).toEqual(["1 hour", "24 hours", "2 days", "7 days"]);
  });
  it("refuses half a name and the same value twice", () => {
    const rows = [{ value: "OrderCreated", name: "order.created" }, { value: "ordercreated ", name: "x" }, { value: "a", name: "" }];
    expect(aliasProblem(rows, 0)).toBeNull();
    expect(aliasProblem(rows, 1)).toMatch(/twice/);
    expect(aliasProblem(rows, 2)).toMatch(/both/);
  });
});
