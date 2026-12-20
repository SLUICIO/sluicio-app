// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The schema topology as a graph (issue #53): schemas, and between them the
// services that received one and sent the next.
//
// A service that turns A into B and C into D is drawn once for each. With one
// box for both, the picture would say that A can become D, which never
// happened. Messages that lead to the same ones share a box. What a service
// sends with no known cause goes out of the box it has, on a line that says
// so; a second box looked like a mistake.

import type { FlowEdge, FlowSchemaRef, SchemaDependency, SchemaTopology, TopologySchema } from "../api/types";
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
// show who sent it, and "alone" is sent, with nothing to show what led to it,
// by a service that also receives.
export type SchemaEdgeState = "step" | "alone" | "observed" | "confirmed" | "assumed" | "unknown";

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
  return { state: "unknown", count, label: "Sender unknown", title: "Received here. Nothing shows which service sent it." };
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
  }
  const receiving = new Map(nodes.filter((n) => n.kind === "service").map((n) => [n.label, [] as string[]]));
  for (const n of nodes) receiving.get(n.label)?.push(...(n.kind === "service" ? [n.id] : []));
  for (const s of t.schemas) {
    for (const service of s.senders) {
      // Sent, but not while handling anything we know of.
      if (t.steps.some((x) => x.service === service && x.to_schema_id === s.id)) continue;
      const own = receiving.get(service) ?? [];
      if (own.length === 1) {
        edges.set(`${own[0]}|${schemaNodeId(s.id)}`, {
          source: own[0], target: schemaNodeId(s.id), state: "alone", count: 0,
          label: "Sent on its own", title: `${service} sends it. No trace shows a received message that led to it.`,
        });
      } else {
        // It receives nothing, or different things for different purposes.
        sends(box(service, "sends"), schemaNodeId(s.id), 0);
      }
    }
  }
  return { nodes, edges: [...edges.values()] };
}

// integrationSchemaGraph is the same picture of one integration. Which
// schemas its services handle comes from its own flow, which holds its slice
// of their traffic; the topology says what leads to what. The topology
// counts whole services, so its counts are left out: a shared service would
// show another integration's messages here.
export function integrationSchemaGraph(
  by: Record<string, FlowSchemaRef[]>,
  calls: FlowEdge[],
  topo: Pick<SchemaTopology, "steps" | "dependencies">,
): SchemaGraph {
  const schemas = new Map<string, TopologySchema>();
  const steps: SchemaTopology["steps"] = [];
  const has = (service: string, direction: FlowSchemaRef["direction"], id: string) =>
    (by[service] ?? []).some((s) => s.direction === direction && s.schema_id === id);

  for (const [service, refs] of Object.entries(by)) {
    for (const r of refs) {
      const s = schemas.get(r.schema_id) ?? { id: r.schema_id, name: r.name, version: r.version, senders: [], receivers: [] };
      schemas.set(r.schema_id, s);
      if (r.direction === "in") s.receivers.push(service);
      if (r.direction === "out") s.senders.push(service);
    }
    const seen = topo.steps.filter(
      (x) => x.service === service && has(service, "in", x.from_schema_id) && has(service, "out", x.to_schema_id),
    );
    steps.push(...seen.map((x) => ({ ...x, count: 0 })));
    // Set by hand, one in: what the service sends can only come from that.
    const ins = refs.filter((r) => r.direction === "in");
    if (seen.length === 0 && ins.length === 1 && ins[0].manual) {
      for (const out of refs.filter((r) => r.direction === "out" && r.manual)) {
        steps.push({ from_schema_id: ins[0].schema_id, to_schema_id: out.schema_id, service, count: 0, last_seen_at: "" });
      }
    }
  }

  const dependencies = topo.dependencies.filter((d) => has(d.target, "in", d.schema_id));
  // A call or a hand-off between a sender and a receiver carried it.
  for (const s of schemas.values()) {
    for (const target of s.receivers) {
      for (const source of s.senders) {
        const call = calls.find((e) => e.source === source && e.target === target);
        if (!call || dependencies.some((d) => d.schema_id === s.id && d.source === source && d.target === target)) continue;
        dependencies.push({
          schema_id: s.id, source, target, joined: 0, sent: 0, received: 0,
          state: call.kind === "confirmed" ? "confirmed" : "observed",
          reason: `${source} and ${target} are joined in the flow.`,
        });
      }
    }
  }

  const g = buildSchemaGraph({
    enabled: true, schemas: [...schemas.values()], steps, dependencies, dismissed: [], environments: [], integrations: {},
  });
  // Only handled, neither received nor sent: nothing to draw a line to.
  const joined = new Set(g.edges.flatMap((e) => [e.source, e.target]));
  return {
    nodes: g.nodes.filter((n) => joined.has(n.id)),
    edges: g.edges.map((e) => (e.state === "observed" ? { ...e, count: 0, label: undefined } : e)),
  };
}

// related is everything a node can be reached from and everything it leads
// to: the part of the picture that is about it. What a service sends with no
// known cause has nothing to do with what it received.
export function related(g: SchemaGraph, id: string): Set<string> {
  const out = new Set([id]);
  const walk = (from: (e: SchemaGraphEdge) => string, to: (e: SchemaGraphEdge) => string) => {
    const seen = new Set([id]);
    const stack = [id];
    while (stack.length) {
      const cur = stack.pop()!;
      for (const e of g.edges) {
        if (from(e) !== cur || seen.has(to(e))) continue;
        if (e.state === "alone") {
          // Up to the service that sent it, not to what that received.
          if (to(e) === e.source) {
            out.add(to(e));
            continue;
          }
          // Down only from the service itself.
          if (cur !== id) continue;
        }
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
