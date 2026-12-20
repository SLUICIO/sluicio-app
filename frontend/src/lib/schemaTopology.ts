// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The schema topology as a graph (issue #53): schemas, and between them the
// services that received one and sent the next.
//
// A service that turns A into B and C into D is drawn once for each. With one
// box for both, the picture would say that A can become D, which never
// happened. Messages that lead to the same ones share a box.

import type { SchemaDependency, SchemaTopology } from "../api/types";
import { formatNumber } from "./format";

export interface SchemaGraphNode {
  id: string;
  kind: "schema" | "service";
  label: string;
  version?: string;
  schemaId?: string;
}

// How sure the line is. "step" is the service's own traffic. The others say
// how a schema reached the service: "unknown" is received, with nothing to
// show who sent it.
export type SchemaEdgeState = "step" | "observed" | "confirmed" | "assumed" | "unknown";

export interface SchemaGraphEdge {
  source: string;
  target: string;
  state: SchemaEdgeState;
  label?: string;
  title?: string;
  count: number;
}

export interface SchemaGraph {
  nodes: SchemaGraphNode[];
  edges: SchemaGraphEdge[];
}

export const schemaNodeId = (id: string) => `schema:${id}`;

// The strongest state among what a service receives a schema from, with the
// sentence behind each.
function received(deps: SchemaDependency[]): Pick<SchemaGraphEdge, "state" | "label" | "title" | "count"> {
  const of = (state: string) => deps.filter((d) => d.state === state);
  const observed = of("observed");
  const confirmed = of("confirmed");
  const assumed = of("assumed");
  const count = observed.reduce((n, d) => n + d.joined, 0);
  const title = deps.map((d) => d.reason).join("\n") || undefined;
  if (observed.length > 0) {
    const also = confirmed.length + assumed.length;
    return { state: "observed", count, title, label: formatNumber(count) + (also > 0 ? ` + ${also} without a trace` : "") };
  }
  if (confirmed.length > 0) {
    return { state: "confirmed", count, title, label: assumed.length > 0 ? `Confirmed + ${assumed.length} assumed` : "Confirmed" };
  }
  if (assumed.length > 0) return { state: "assumed", count, title, label: "Assumed" };
  return { state: "unknown", count, title: "Received here. Nothing shows which service sent it." };
}

export function buildSchemaGraph(t: SchemaTopology, showAssumed = true): SchemaGraph {
  const nodes: SchemaGraphNode[] = t.schemas.map((s) => ({
    id: schemaNodeId(s.id),
    kind: "schema",
    label: s.name,
    version: s.version,
    schemaId: s.id,
  }));
  const edges = new Map<string, SchemaGraphEdge>();
  const boxes = new Set<string>();
  const box = (service: string, outs: string) => {
    const id = `service:${service}|${outs}`;
    if (!boxes.has(id)) {
      boxes.add(id);
      nodes.push({ id, kind: "service", label: service });
    }
    return id;
  };
  const sends = (from: string, to: string, count: number) => {
    const key = `${from}|${to}`;
    const total = (edges.get(key)?.count ?? 0) + count;
    edges.set(key, { source: from, target: to, state: "step", count: total, label: total > 0 ? formatNumber(total) : undefined });
  };

  for (const s of t.schemas) {
    for (const service of s.receivers) {
      const steps = t.steps.filter((x) => x.service === service && x.from_schema_id === s.id);
      const id = box(service, steps.map((x) => x.to_schema_id).sort().join(","));
      const deps = t.dependencies.filter(
        (d) => d.schema_id === s.id && d.target === service && (showAssumed || d.state !== "assumed"),
      );
      edges.set(`${schemaNodeId(s.id)}|${id}`, { source: schemaNodeId(s.id), target: id, ...received(deps) });
      for (const x of steps) sends(id, schemaNodeId(x.to_schema_id), x.count);
    }
    for (const service of s.senders) {
      // Sent, but not while handling anything we know of.
      if (!t.steps.some((x) => x.service === service && x.to_schema_id === s.id)) {
        sends(box(service, "sends"), schemaNodeId(s.id), 0);
      }
    }
  }
  return { nodes, edges: [...edges.values()] };
}

// related is everything a node can be reached from and everything it leads
// to: the part of the picture that is about it.
export function related(g: SchemaGraph, id: string): Set<string> {
  const out = new Set([id]);
  const walk = (from: (e: SchemaGraphEdge) => string, to: (e: SchemaGraphEdge) => string) => {
    const seen = new Set([id]);
    const stack = [id];
    while (stack.length) {
      const cur = stack.pop()!;
      for (const e of g.edges) {
        if (from(e) !== cur || seen.has(to(e))) continue;
        seen.add(to(e));
        out.add(to(e));
        stack.push(to(e));
      }
    }
  };
  walk((e) => e.source, (e) => e.target);
  walk((e) => e.target, (e) => e.source);
  return out;
}

// nearby is the nodes asked for and what one line joins them to: little
// enough to be read when the picture moves to it.
export function nearby(g: SchemaGraph, ids: string[]): Set<string> {
  const out = new Set(ids);
  for (const e of g.edges) {
    if (ids.includes(e.source)) out.add(e.target);
    if (ids.includes(e.target)) out.add(e.source);
  }
  return out;
}

// chains splits the graph into the parts that have nothing to do with each
// other, the largest first, each with its nodes in the order messages pass
// them. Drawn in one grid, unrelated chains share columns and their lines
// cross for no reason.
export function chains(g: SchemaGraph): SchemaGraph[] {
  const next = new Map<string, string[]>(g.nodes.map((n) => [n.id, []]));
  const near = new Map<string, string[]>(g.nodes.map((n) => [n.id, []]));
  const entered = new Set<string>();
  for (const e of g.edges) {
    next.get(e.source)?.push(e.target);
    near.get(e.source)?.push(e.target);
    near.get(e.target)?.push(e.source);
    if (e.source !== e.target) entered.add(e.target);
  }
  const chainOf = new Map<string, number>();
  let count = 0;
  for (const n of g.nodes) {
    if (chainOf.has(n.id)) continue;
    const stack = [n.id];
    while (stack.length) {
      const cur = stack.pop()!;
      if (chainOf.has(cur)) continue;
      chainOf.set(cur, count);
      stack.push(...(near.get(cur) ?? []));
    }
    count++;
  }
  // Where nothing comes in first, then whatever is left in a loop.
  const order = new Set<string>();
  const visit = (id: string) => {
    if (order.has(id)) return;
    order.add(id);
    next.get(id)?.forEach(visit);
  };
  g.nodes.filter((n) => !entered.has(n.id)).forEach((n) => visit(n.id));
  g.nodes.forEach((n) => visit(n.id));

  const byId = new Map(g.nodes.map((n) => [n.id, n]));
  return Array.from({ length: count }, (_, i) => ({
    nodes: [...order].filter((id) => chainOf.get(id) === i).map((id) => byId.get(id)!),
    edges: g.edges.filter((e) => chainOf.get(e.source) === i),
  })).sort((a, b) => b.nodes.length - a.nodes.length);
}
