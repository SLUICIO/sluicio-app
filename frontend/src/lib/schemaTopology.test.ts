// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { describe, expect, it } from "vitest";
import type { FlowEdge, FlowSchemaRef, SchemaDependency, SchemaDirection, SchemaTopology } from "../api/types";
import { buildSchemaGraph, chains, integrationSchemaGraph, nearby, related } from "./schemaTopology";

const at = "2026-12-18T12:00:00Z";
const schema = (id: string, senders: string[], receivers: string[]) => ({ id, name: id, senders, receivers });
const step = (from: string, to: string, service: string, count = 5) => ({
  from_schema_id: from,
  to_schema_id: to,
  service,
  count,
  last_seen_at: at,
});
const dep = (schema_id: string, source: string, target: string, state: SchemaDependency["state"], joined = 0): SchemaDependency => ({
  schema_id,
  source,
  target,
  state,
  joined,
  sent: 5,
  received: 5,
  reason: `${source} to ${target}`,
});
const topology = (t: Partial<SchemaTopology>): SchemaTopology => ({
  enabled: true,
  schemas: [],
  steps: [],
  dependencies: [],
  dismissed: [],
  environments: [],
  integrations: {},
  ...t,
});
const lines = (t: SchemaTopology, assumed = true) =>
  buildSchemaGraph(t, assumed).edges.map((e) => `${e.source} ${e.state} ${e.target}`).sort();

describe("the schema graph", () => {
  // The issue's own case: A became B in svc-a, the trace stops, and B turns
  // up in svc-c.
  const stopped = topology({
    schemas: [schema("A", [], ["svc-a"]), schema("B", ["svc-a"], ["svc-c"])],
    steps: [step("A", "B", "svc-a", 1240)],
    dependencies: [dep("B", "svc-a", "svc-c", "assumed")],
  });

  it("carries on past the end of the trace, marked as assumed", () => {
    expect(lines(stopped)).toEqual([
      "schema:A unknown service:svc-a|B",
      "schema:B assumed service:svc-c|",
      "service:svc-a|B step schema:B",
    ]);
    const edge = buildSchemaGraph(stopped).edges.find((e) => e.state === "assumed")!;
    expect(edge).toMatchObject({ label: "Assumed", title: "svc-a to svc-c" });
  });

  it("shows only that it was received when assumptions are hidden", () => {
    expect(lines(stopped, false)).toContain("schema:B unknown service:svc-c|");
    const edge = buildSchemaGraph(stopped, false).edges.find((e) => e.source === "schema:B")!;
    expect(edge.label).toBe("Sender unknown");
  });

  it("draws a service once per pairing, so it never claims one it did not see", () => {
    const g = buildSchemaGraph(
      topology({
        schemas: [schema("A", [], ["s"]), schema("B", ["s"], []), schema("C", [], ["s"]), schema("D", ["s"], [])],
        steps: [step("A", "B", "s"), step("C", "D", "s")],
      }),
    );
    expect(g.nodes.filter((n) => n.kind === "service")).toHaveLength(2);
    expect(related(g, "schema:A").has("schema:B")).toBe(true);
    expect(related(g, "schema:A").has("schema:D")).toBe(false);
  });

  it("shares the box when two schemas lead to the same one", () => {
    const g = buildSchemaGraph(
      topology({
        schemas: [schema("A", [], ["s"]), schema("C", [], ["s"]), schema("B", ["s"], [])],
        steps: [step("A", "B", "s", 3), step("C", "B", "s", 4)],
      }),
    );
    expect(g.nodes.filter((n) => n.kind === "service")).toHaveLength(1);
    expect(g.edges.find((e) => e.state === "step")).toMatchObject({ count: 7, label: "7" });
  });

  it("is solid where a trace shows one sender, and says others are without one", () => {
    const g = buildSchemaGraph(
      topology({
        schemas: [schema("A", ["x", "y"], ["s"])],
        dependencies: [dep("A", "x", "s", "observed", 9), dep("A", "y", "s", "assumed")],
      }),
    );
    expect(g.edges.find((e) => e.target === "service:s|")).toMatchObject({ state: "observed", label: "9 + 1 without a trace" });
  });

  it("ends in a loop without hanging", () => {
    const g = buildSchemaGraph(
      topology({ schemas: [schema("A", ["s"], ["s"])], steps: [step("A", "A", "s")], dependencies: [] }),
    );
    expect([...related(g, "schema:A")].sort()).toEqual(["schema:A", "service:s|A"]);
  });

  it("keeps a service in one box when it also sends something on its own", () => {
    const g = buildSchemaGraph(
      topology({
        schemas: [schema("Order", [], ["s"]), schema("Shipment", ["s"], []), schema("Stock", ["s"], ["plan"])],
        steps: [step("Order", "Shipment", "s")],
      }),
    );
    expect(g.nodes.filter((n) => n.label === "s")).toHaveLength(1);
    expect(g.edges.find((e) => e.target === "schema:Stock")).toMatchObject({ state: "alone", label: "Sent on its own" });
    expect(chains(g)).toHaveLength(1);
    // An order never becomes a stock report.
    const about = (id: string) => [...related(g, id)].map((x) => g.nodes.find((n) => n.id === x)!.label).sort();
    expect(about("schema:Order")).toEqual(["Order", "Shipment", "s"]);
    expect(about("schema:Stock")).toEqual(["Stock", "plan", "s"]);
    expect(about(g.nodes.find((n) => n.label === "plan")!.id)).toEqual(["Stock", "plan", "s"]);
    expect(about(g.nodes.find((n) => n.label === "s")!.id)).toEqual(["Order", "Shipment", "Stock", "plan", "s"]);
  });

  it("keeps it apart when the service has several boxes to choose from", () => {
    const g = buildSchemaGraph(
      topology({
        schemas: [schema("A", [], ["s"]), schema("B", ["s"], []), schema("C", [], ["s"]), schema("D", ["s"], []), schema("E", ["s"], [])],
        steps: [step("A", "B", "s"), step("C", "D", "s")],
      }),
    );
    expect(g.nodes.filter((n) => n.label === "s")).toHaveLength(3);
    expect(g.edges.some((e) => e.state === "alone")).toBe(false);
  });

  it("finds what is one line away from a node, in both directions", () => {
    const g = buildSchemaGraph(
      topology({
        schemas: [schema("A", ["from"], ["s"]), schema("B", ["s"], ["t"])],
        steps: [step("A", "B", "s")],
      }),
    );
    const labels = (ids: string[]) => g.nodes.filter((n) => nearby(g, ids).has(n.id)).map((n) => n.label).sort();
    expect(labels(["schema:A"])).toEqual(["A", "from", "s"]);
    expect(labels(["schema:A", "schema:B"])).toEqual(["A", "B", "from", "s", "t"]);
    expect(labels([])).toEqual([]);
  });

  it("keeps chains that have nothing in common apart, the largest first", () => {
    const g = buildSchemaGraph(
      topology({
        schemas: [schema("X", ["x"], []), schema("B", ["s"], ["t"]), schema("A", [], ["s"])],
        steps: [step("A", "B", "s")],
      }),
    );
    expect(chains(g).map((c) => c.nodes.map((n) => n.label))).toEqual([
      ["A", "s", "B", "t"],
      ["x", "X"],
    ]);
    expect(chains(g).flatMap((c) => c.edges)).toHaveLength(g.edges.length);
  });
});

describe("integrationSchemaGraph", () => {
  const ref = (schema_id: string, direction: SchemaDirection, manual = false): FlowSchemaRef => ({
    schema_id, name: schema_id, direction, manual, observed: !manual,
  });
  const call = (source: string, target: string, kind?: FlowEdge["kind"]): FlowEdge => ({ source, target, call_count: 3, error_count: 0, kind });
  const draw = (by: Record<string, FlowSchemaRef[]>, calls: FlowEdge[], steps: SchemaTopology["steps"] = [], dependencies: SchemaDependency[] = []) => {
    const g = integrationSchemaGraph(by, calls, { steps, dependencies });
    const label = new Map(g.nodes.map((n) => [n.id, n.label]));
    return { g, lines: g.edges.map((e) => `${label.get(e.source)} -${e.state}-> ${label.get(e.target)}`).sort() };
  };

  it("draws the integration's own schemas and steps, without the services' counts", () => {
    const { g, lines } = draw(
      { shop: [ref("A", "out")], hub: [ref("A", "in"), ref("B", "out")] },
      [],
      // hub also turns X into Y, for another integration.
      [step("A", "B", "hub", 40), step("X", "Y", "hub", 90)],
      [dep("A", "shop", "hub", "observed", 40), dep("X", "other", "hub", "observed", 90)],
    );
    expect(lines).toEqual(["A -observed-> hub", "hub -step-> B", "shop -step-> A"]);
    expect(g.edges.every((e) => !e.label && e.count === 0)).toBe(true);
  });

  it("says how sure a dependency is", () => {
    const by = { shop: [ref("A", "out")], hub: [ref("A", "in")] };
    expect(draw(by, [], [], [dep("A", "shop", "hub", "assumed")]).lines).toContain("A -assumed-> hub");
    expect(draw(by, []).lines).toContain("A -unknown-> hub");
    expect(draw(by, [call("shop", "hub")]).lines).toContain("A -observed-> hub");
    expect(draw(by, [call("shop", "hub", "confirmed")]).lines).toContain("A -confirmed-> hub");
    // Sent by a service outside the integration: known all the same.
    expect(draw({ hub: [ref("A", "in")] }, [], [], [dep("A", "outside", "hub", "observed", 2)]).lines).toEqual(["A -observed-> hub"]);
  });

  it("joins what is set by hand only when there is one way to", () => {
    expect(draw({ hub: [ref("A", "in", true), ref("B", "out", true)] }, []).lines).toEqual(["A -unknown-> hub", "hub -step-> B"]);
    expect(draw({ hub: [ref("A", "in", true), ref("C", "in", true), ref("B", "out", true)] }, []).lines).toEqual([
      "A -unknown-> hub",
      "C -unknown-> hub",
      "hub -alone-> B",
    ]);
  });

  it("leaves out a schema that is only handled", () => {
    expect(draw({ hub: [ref("A", "handles")] }, []).g.nodes).toEqual([]);
  });
});
