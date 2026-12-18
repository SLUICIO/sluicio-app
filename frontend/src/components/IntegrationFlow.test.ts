// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Two services in one flow usually share a long prefix -
// product-consolidation-aggregator-service beside
// product-consolidation-extractor-service - and a node that cuts the
// name at its edge renders both as "product-consolidati…". The graph
// then stops distinguishing the things it exists to distinguish, which
// is how this was reported.

import { afterEach, describe, expect, it, vi } from "vitest";
import { edgeDash, edgeLabel, edgeTitle, flowOrder, isBackEdge, layout, maxNameLines, runsBehindBox, schemaChips, schemaSpace } from "./IntegrationFlow";
import type { FlowEdge, FlowNode } from "../api/types";

describe("maxNameLines", () => {
  it("keeps short names on one line, so a simple flow stays compact", () => {
    expect(maxNameLines(["checkout-api", "erp-adapter"])).toBe(1);
  });

  it("gives the reported names a second line", () => {
    expect(
      maxNameLines([
        "product-consolidation-aggregator-service",
        "product-consolidation-extractor-service",
      ]),
    ).toBe(2);
  });

  it("is decided by the longest name, since every node is the same height", () => {
    expect(maxNameLines(["a", "product-consolidation-aggregator-service"])).toBe(2);
  });

  it("stops at two lines: a node has to stay a node", () => {
    expect(maxNameLines(["x".repeat(400)])).toBe(2);
  });

  it("handles an empty flow without asking for half a line", () => {
    expect(maxNameLines([])).toBe(1);
  });

  // 8px a character is about 14px semibold in the app's font; the node
  // has 152px for the name.
  const measured = (t: string) => t.length * 8;

  it("breaks after a hyphen the way the browser does", () => {
    // 20 characters, 160px: the browser breaks after "part-", which a
    // count of 24 characters a line missed and the trace count spilled
    // out of the node.
    expect(maxNameLines(["wms-loader-part-sync"], measured)).toBe(2);
    expect(maxNameLines(["erp-loader-sync"], measured)).toBe(1);
  });

  it("breaks a part wider than a line anywhere", () => {
    expect(maxNameLines(["a-" + "x".repeat(25)], measured)).toBe(2);
  });
});

// Two services calling each other drew the return leg along the same row
// as the forward one: on top of it and behind the boxes, so the flow
// showed an arrow from nowhere and a line running off into the canvas.
describe("isBackEdge", () => {
  const node = (service_name: string): FlowNode => ({ service_name, trace_count: 1, error_trace_count: 0 });
  const edge = (source: string, target: string, call_count = 1): FlowEdge => ({ source, target, call_count, error_count: 0 });

  it("marks the return leg of two services calling each other, and only that", () => {
    const nodes = [node("idle"), node("a"), node("b")];
    const edges = [edge("a", "b"), edge("b", "a")];
    const pos = layout(nodes, edges, 76);
    expect(edges.filter((e) => isBackEdge(pos, e))).toHaveLength(1);
  });

  it("draws the busier direction forward, whatever order the services come in", () => {
    const edges = [edge("api", "sync", 311), edge("sync", "api", 42)];
    for (const nodes of [
      [node("api"), node("sync")],
      [node("sync"), node("api")],
    ]) {
      const pos = layout(nodes, edges, 76);
      expect(pos.get("api")!.x).toBeLessThan(pos.get("sync")!.x);
      expect(edges.filter((e) => isBackEdge(pos, e)).map((e) => e.call_count)).toEqual([42]);
    }
  });

  it("leaves a chain without cycles drawn forward", () => {
    const nodes = [node("a"), node("b"), node("c")];
    const edges = [edge("a", "b"), edge("b", "c"), edge("a", "c")];
    const pos = layout(nodes, edges, 76);
    expect(edges.some((e) => isBackEdge(pos, e))).toBe(false);
  });

  it("marks one hop of a longer loop, wherever the layout breaks it", () => {
    const nodes = [node("a"), node("b"), node("c")];
    const edges = [edge("a", "b"), edge("b", "c"), edge("c", "a")];
    const pos = layout(nodes, edges, 76);
    expect(edges.filter((e) => isBackEdge(pos, e))).toHaveLength(1);
  });
});

describe("edgeLabel", () => {
  afterEach(() => vi.useRealTimers());
  const call = (over: Partial<FlowEdge>): FlowEdge => ({ source: "a", target: "b", call_count: 0, error_count: 0, ...over });

  it("counts the calls in the window", () => {
    expect(edgeLabel(call({ call_count: 1200 }))).toBe((1200).toLocaleString());
    expect(edgeLabel(call({ call_count: 1 }))).toBeUndefined();
  });

  it("says when a remembered call was last made, since the window holds none", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-12-08T12:00:00Z"));
    expect(edgeLabel(call({ remembered: true, last_seen_at: "2026-12-06T12:00:00Z" }))).toBe("2 d ago");
  });

  it("gives a remembered call's label the full time in a tooltip", () => {
    const title = edgeTitle(call({ remembered: true, last_seen_at: "2026-12-06T12:00:00Z" }));
    expect(title).toMatch(/^Last seen .+\. Nothing crossed it in the time range shown\.$/);
    expect(edgeTitle(call({ call_count: 5 }))).toBeUndefined();
  });

  it("puts the bridging map first", () => {
    expect(edgeLabel(call({ remembered: true, last_seen_at: "2026-12-06T12:00:00Z" }), "orders-to-erp")).toBe("⇄ orders-to-erp");
  });
});

describe("edgeDash", () => {
  const hop = (over: Partial<FlowEdge>): FlowEdge => ({ source: "a", target: "b", call_count: 0, error_count: 0, ...over });

  it("draws a call solid and a hand-off dashed", () => {
    expect(edgeDash(hop({}))).toBeUndefined();
    expect(edgeDash(hop({ kind: "link" }))).toBe("6 4");
  });

  it("dots a remembered hop, and keeps a remembered hand-off apart from a remembered call", () => {
    const call = edgeDash(hop({ remembered: true }));
    const link = edgeDash(hop({ remembered: true, kind: "link" }));
    expect(call).toBe("2 4");
    expect(link).not.toBe(call);
    expect(link).not.toBe(edgeDash(hop({ kind: "link" })));
  });
});

describe("runsBehindBox", () => {
  // The reported integration: the extractor's sidecar calls both the
  // loader's sidecar and the loader, and the sidecar hands off to the
  // loader, so all four sit in a row.
  const names = ["extractor", "extractor-dapr", "loader-dapr", "loader"];
  const nodes: FlowNode[] = names.map((service_name) => ({ service_name, trace_count: 20, error_trace_count: 0 }));
  const e = (source: string, target: string, kind?: "link"): FlowEdge => ({ source, target, call_count: 20, error_count: 0, kind });
  const edges = [
    e("extractor", "extractor-dapr"),
    e("extractor-dapr", "loader-dapr"),
    e("extractor-dapr", "loader"),
    e("loader-dapr", "loader", "link"),
  ];
  const pos = layout(nodes, edges, 60);

  it("routes a call past the box it would run behind", () => {
    expect(runsBehindBox(pos, e("extractor-dapr", "loader"), 60)).toBe(true);
  });

  it("leaves hops to the next column straight", () => {
    expect(runsBehindBox(pos, e("extractor", "extractor-dapr"), 60)).toBe(false);
    expect(runsBehindBox(pos, e("extractor-dapr", "loader-dapr"), 60)).toBe(false);
    expect(runsBehindBox(pos, e("loader-dapr", "loader"), 60)).toBe(false);
  });
});

describe("layout: room for edge labels", () => {
  const node = (service_name: string): FlowNode => ({ service_name, trace_count: 1, error_trace_count: 0 });
  const edge = (source: string, target: string): FlowEdge => ({ source, target, call_count: 2, error_count: 0 });
  const nodes = [node("a"), node("b"), node("c")];
  const edges = [edge("a", "b"), edge("b", "c")];
  const gap = (pos: Map<string, { x: number }>, l: string, r: string) => pos.get(r)!.x - pos.get(l)!.x;

  it("keeps the usual gap where the labels fit", () => {
    const pos = layout(nodes, edges, 76, () => 30);
    expect(gap(pos, "a", "b")).toBe(gap(pos, "b", "c"));
    expect(gap(pos, "a", "b")).toBe(gap(layout(nodes, edges, 76), "a", "b"));
  });

  it("widens only the gap a wide label is in, enough for the label and the line either side", () => {
    const usual = gap(layout(nodes, edges, 76), "a", "b");
    const pos = layout(nodes, edges, 76, (e) => (e.source === "a" ? 95 : 30));
    expect(gap(pos, "a", "b")).toBeGreaterThanOrEqual(usual + 95 - 36);
    expect(gap(pos, "b", "c")).toBe(usual);
  });
});

describe("schemas in the flow", () => {
  const hop: FlowEdge = { source: "shop", target: "warehouse", call_count: 12, error_count: 0 };

  it("names what crosses a hop before the count", () => {
    expect(edgeLabel(hop, undefined, ["OrderPlaced 1.0"])).toBe("OrderPlaced 1.0 · 12");
    expect(edgeLabel({ ...hop, call_count: 1 }, undefined, ["OrderPlaced"])).toBe("OrderPlaced");
    expect(edgeLabel(hop, undefined, ["A", "B", "C"])).toBe("A +2 · 12");
    expect(edgeLabel(hop, "orders-to-erp", ["OrderPlaced"])).toBe("⇄ orders-to-erp");
    expect(edgeTitle(hop, ["A", "B"])).toBe("shop sends A, B to warehouse.");
  });

  it("cuts a long name on the line, not in the tooltip", () => {
    const long = "com.example.commerce.orders.OrderPlacedEvent";
    expect(edgeLabel(hop, undefined, [long])!.length).toBeLessThan(40);
    expect(edgeTitle(hop, [long])).toContain(long);
  });

  it("gives every chip a line of its own, up to four", () => {
    expect(schemaSpace([])).toBe(0);
    expect(schemaSpace([0, 0])).toBe(0);
    expect(schemaSpace([1, 2])).toBeGreaterThan(schemaSpace([1, 1]));
    expect(schemaSpace([9])).toBe(schemaSpace([4]));
    expect([schemaChips(2), schemaChips(4), schemaChips(5)]).toEqual([2, 4, 3]);
  });

  it("lists the services the way the flow reads", () => {
    const n = (service_name: string) => ({ service_name, trace_count: 1, error_trace_count: 0 });
    expect(flowOrder([n("warehouse"), n("shop")], [hop])).toEqual(["shop", "warehouse"]);
  });
});
