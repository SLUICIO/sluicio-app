// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// IntegrationFlow — node graph for an integration's service pipeline.
// Built on React Flow per the handoff direction (variant B: Graph +
// inspector). Selecting a node fires `onSelect(serviceName)`; the
// parent renders the right-rail inspector.
//
// Layout: longest-path-from-root depth assignment, same as the old
// ServiceFlowGraph, but rendered through React Flow so we get pan,
// zoom, fitView, and accessible node interactions out of the box.
// The graph shows service HEALTH: a node reads red iff one of its configured
// health checks is firing, with an "unhealthy" badge. Raw trace errors don't
// colour nodes or edges — they're visible on the Errors page, not here.

import { type ReactNode, useCallback, useEffect, useMemo, useRef, useState } from "react";
import ReactFlow, {
  Background,
  BackgroundVariant,
  Controls,
  Handle,
  MarkerType,
  NodeProps,
  Position,
  ReactFlowProvider,
  useReactFlow,
  type Edge,
  type Node,
} from "reactflow";
import "reactflow/dist/style.css";
import type {
  FlowEdge,
  FlowMap,
  FlowNode,
  FlowSchemaRef,
  ServiceStatus,
  TraceNodeState,
} from "../api/types";
import { formatDateTime, formatNumber, formatRelative } from "../lib/format";
import { LOOP_OFFSET, placeLabels, routeAround, routeKey } from "../lib/flowRoute";
import { DIRECTION_VERB, crossing, schemaLabel } from "../lib/schemaLinks";
import { shortName, shortNames } from "../lib/shortName";
import { traceNodeVisual } from "../lib/traceNodeVisual";
import CellMore from "./CellMore";
import { edgeTypes, labelsOnTop } from "./RoutedEdge";
import SchemaLink from "./SchemaLink";

interface Props {
  nodes: FlowNode[];
  edges: FlowEdge[];
  selected?: string | null;
  onSelect?: (serviceName: string) => void;
  highlightPath?: Set<string>; // node ids along a single message path
  highlightEdges?: Set<string>; // "source|target" edge keys
  // Data-shape overlay: schemas pinned per service (in/out) and the
  // maps transforming between them. When present, nodes show schema
  // chips and a hop is labeled with the map that bridges it.
  serviceSchemas?: Record<string, FlowSchemaRef[]>;
  maps?: FlowMap[];
  // Real health per service (firing checks + open errors), so a node reads
  // unhealthy even with no error traces in the window. Keyed by service name.
  statusByService?: Record<string, ServiceStatus>;
  // One message projected onto this graph (issue #15), keyed by service
  // name. When present the nodes report where THAT message got to
  // instead of the service's aggregate health: the two answer different
  // questions, and showing both at once on one box reads as neither.
  traceStates?: Record<string, TraceNodeState>;
  // Fit the graph to its box again when this changes: the box got another
  // size because somebody asked for it.
  fitKey?: unknown;
}

export const NODE_W = 180;
export const NODE_H = 76; // base height (no schema chips), one line of name
// What a node grows by for its schemas: one chip to a line, so a service's
// In and Out read as a list and none is cut off at the bottom edge.
const SCHEMA_LINE_H = 21;
const MAX_SCHEMA_LINES = 4;
// A second line of service name, when one is needed. 14px semibold at
// this width; the line box is 18px and the node grows by exactly that
// rather than by a guess with air in it.
export const NAME_LINE_H = 18;
// How many lines a name may take before it is cut. Two covers every
// real name we have seen; a third would push the counts out of a node
// that has to stay small enough to see the flow through.
const MAX_NAME_LINES = 2;
// Characters that fit on one line of the name at 14px semibold in a
// 180px node, on average. Only the fallback where text cannot be
// measured (see maxNameLines).
const NAME_CHARS_PER_LINE = 24;
const COL_GAP = 80;
// What an edge label needs between two columns besides its own text: the
// label's background padding and a stub of line on either side, with the
// arrowhead on one of them, so a label never runs under a box.
const LABEL_CLEARANCE = 2 * 4 + 2 * 18;
// The size of an edge label's text.
export const EDGE_LABEL_PX = 11;
const ROW_GAP = 28;

// ── Custom node ─────────────────────────────────────────────────────
interface ServiceNodeData {
  label: string;
  // The label and the schemas' names as there is room for them.
  shortLabel: string;
  shortSchemas: string[];
  errors: number;
  traces: number;
  status?: ServiceStatus;
  selected: boolean;
  highlighted: boolean;
  schemas?: FlowSchemaRef[];
  heightPx: number;
  traceState?: TraceNodeState;
}

// SchemaChip: one schema pill on a service node, with its direction in
// words: an arrow alone left the reader to work out whose point of view it
// took. A muted dot is a schema the service handles without the span
// saying which. It opens the schema; the rest of the box selects the service.
function SchemaChip({ s, name }: { s: FlowSchemaRef; name: string }) {
  const look = {
    in: { word: "incoming", mark: "In", color: "var(--primary-ink)" },
    out: { word: "outgoing", mark: "Out", color: "var(--ok-ink)" },
    handles: { word: "handled", mark: "•", color: "var(--muted)" },
  }[s.direction];
  return (
    <SchemaLink
      schema={{ id: s.schema_id, name: s.name, version: s.version }}
      title={`Open the ${look.word} schema ${schemaLabel(s)}${s.observed ? " (seen in telemetry)" : ""}`}
      className="group flex nodrag nopan nokey"
    >
      <span
        className="border-border group-hover:border-border-strong"
        style={{
          display: "inline-flex",
          alignItems: "center",
          gap: 3,
          maxWidth: "100%",
          padding: "1px 5px",
          borderRadius: 4,
          fontSize: 10,
          lineHeight: 1.5,
          borderWidth: 1,
          borderStyle: "solid",
          background: "var(--surface-3)",
          color: "var(--ink-2)",
        }}
      >
        <span style={{ color: look.color, fontWeight: 600 }}>
          {look.mark}
        </span>
        <span
          className="group-hover:underline"
          style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}
        >
          {name}
        </span>
      </span>
    </SchemaLink>
  );
}

// MoreSchemas is the "+N" where there is no room to name them all: every
// one of them, each opening.
function MoreSchemas({ schemas, count, label, withDirection }: { schemas: FlowSchemaRef[]; count: number; label: string; withDirection?: boolean }) {
  return (
    <CellMore count={count} title={`${count} more schema${count === 1 ? "" : "s"}`} label={label}>
      {(close) => (
        <ul style={{ listStyle: "none", margin: 0, padding: 0, display: "grid", gridTemplateColumns: "minmax(0, 1fr)", gap: 6 }}>
          {schemas.map((s) => (
            <li key={`${s.schema_id}-${s.direction}`} style={{ padding: "4px 6px", borderRadius: 6 }} className="hover:bg-surface-3">
              <SchemaLink schema={{ id: s.schema_id, name: s.name, version: s.version }} className="block break-words text-xs" onOpen={close}>
                {schemaLabel(s)}
              </SchemaLink>
              {withDirection && <div className="truncate text-xs text-muted">{DIRECTION_VERB[s.direction]}</div>}
            </li>
          ))}
        </ul>
      )}
    </CellMore>
  );
}

// Border and text colour per projected-message state. "next" borrows the
// warning role rather than the error one: the frontier is where to look,
// not something known to have gone wrong.
const TRACE_TONE_BORDER: Record<string, string> = {
  ok: "var(--ok)",
  err: "var(--err)",
  next: "var(--warn)",
  idle: "var(--border)",
};
const TRACE_TONE_INK: Record<string, string> = {
  ok: "var(--ok-ink)",
  err: "var(--err-ink)",
  next: "var(--warn-ink)",
  idle: "var(--muted)",
};

// schemaChips is how many of a service's schemas its node names: all of
// them, or one fewer than the lines it has, the last one counting the rest.
export const schemaChips = (n: number): number => (n > MAX_SCHEMA_LINES ? MAX_SCHEMA_LINES - 1 : n);

// schemaSpace is the height the chips add to every node.
export const schemaSpace = (perService: number[]): number => {
  const lines = Math.min(Math.max(0, ...perService), MAX_SCHEMA_LINES);
  return lines === 0 ? 0 : 8 + lines * SCHEMA_LINE_H;
};

function ServiceNode({ data, selected }: NodeProps<ServiceNodeData>) {
  // Health reflects the service's configured health checks only: a node is
  // red iff a check is firing. Raw error traces no longer redden it — the
  // graph shows health, not error counts.
  const unhealthy = data.status === "unhealthy";
  // With a message projected, the node answers "where did THIS get to"
  // and the health badge stands down. A box that is red for a firing
  // check and green for a message that sailed through it is a box
  // saying two things at once.
  const tv = traceNodeVisual(data.traceState);
  const hasErrors = unhealthy && !tv;
  const isActive = selected || data.selected;
  const schemas = data.schemas ?? [];
  return (
    <div
      style={{
        width: NODE_W,
        height: data.heightPx,
        borderRadius: 8,
        background: "var(--surface-2)",
        border: `${isActive || (tv && tv.tone !== "idle") ? 2 : 1}px solid ${
          isActive
            ? "var(--primary)"
            : tv
              ? TRACE_TONE_BORDER[tv.tone]
              : hasErrors
                ? "var(--err)"
                : "var(--border)"
        }`,
        // A not-reached node stays legible but recedes: the eye should
        // land on the frontier, not on eleven equally-weighted boxes.
        opacity: tv?.dimmed ? 0.45 : 1,
        padding: "10px 12px",
        boxShadow: isActive
          ? "0 0 0 3px color-mix(in srgb, var(--primary) 22%, transparent)"
          : data.highlighted
            ? "0 0 0 3px color-mix(in srgb, var(--ok) 22%, transparent)"
            : undefined,
        position: "relative",
        cursor: "pointer",
        fontFamily: "inherit",
        color: "var(--ink-2)",
      }}
    >
      <div
        style={{
          fontSize: 10,
          textTransform: "uppercase",
          letterSpacing: "0.04em",
          color: "var(--muted)",
        }}
      >
        service
      </div>
      <div
        // Wrapped, not cut. Services in one flow share long prefixes -
        // product-consolidation-aggregator-service beside
        // product-consolidation-extractor-service - so a name cut at
        // the box edge renders both as "product-consolidati…" and the
        // graph stops distinguishing the things it exists to
        // distinguish. Normal wrapping breaks at the hyphens these
        // names are made of; anywhere is the fallback for a name with
        // none. Past two lines its beginning goes (see shortName), and the
        // title carries the whole thing.
        title={data.label}
        style={{
          fontSize: 14,
          fontWeight: 600,
          marginTop: 2,
          lineHeight: `${NAME_LINE_H}px`,
          overflowWrap: "anywhere",
          display: "-webkit-box",
          WebkitBoxOrient: "vertical",
          WebkitLineClamp: MAX_NAME_LINES,
          overflow: "hidden",
        }}
      >
        {data.shortLabel}
      </div>
      {tv ? (
        <div
          title={tv.detail}
          style={{
            fontSize: 11,
            marginTop: 4,
            fontWeight: tv.tone === "next" || tv.tone === "err" ? 600 : 400,
            color: TRACE_TONE_INK[tv.tone],
            whiteSpace: "nowrap",
            overflow: "hidden",
            textOverflow: "ellipsis",
          }}
        >
          {tv.label}
        </div>
      ) : (
        <div style={{ fontSize: 11, color: "var(--muted)", marginTop: 4 }}>
          {formatNumber(data.traces)} traces
        </div>
      )}
      {schemas.length > 0 && (
        <div
          style={{
            display: "flex",
            flexDirection: "column",
            alignItems: "flex-start",
            gap: 3,
            marginTop: 6,
          }}
        >
          {schemas.slice(0, schemaChips(schemas.length)).map((s, i) => (
            <SchemaChip key={`${s.schema_id}-${s.direction}`} s={s} name={data.shortSchemas[i]} />
          ))}
          {schemas.length > MAX_SCHEMA_LINES && (
            <span className="nodrag nopan nokey" style={{ lineHeight: 1 }}>
              <MoreSchemas schemas={schemas} count={schemas.length - schemaChips(schemas.length)} label={`Schemas of ${data.label}`} withDirection />
            </span>
          )}
        </div>
      )}
      {hasErrors && (
        <span
          style={{
            position: "absolute",
            top: -10,
            right: -10,
            background: "var(--err)",
            color: "white",
            borderRadius: 12,
            padding: "2px 8px",
            fontSize: 11,
            fontWeight: 600,
            border: "2px solid var(--surface)",
            boxShadow: "0 1px 3px rgba(0,0,0,0.15)",
          }}
        >
          unhealthy
        </span>
      )}
      <Handle
        id="in"
        type="target"
        position={Position.Left}
        style={{ background: "var(--border)", border: "none", width: 6, height: 6 }}
      />
      <Handle
        id="out"
        type="source"
        position={Position.Right}
        style={{ background: "var(--border)", border: "none", width: 6, height: 6 }}
      />
      {/* Where a call back to an earlier column leaves and lands, so it
          loops under the row instead of running back along it. */}
      <Handle id="back-out" type="source" position={Position.Bottom} style={HIDDEN_HANDLE} />
      <Handle id="back-in" type="target" position={Position.Bottom} style={HIDDEN_HANDLE} />
    </div>
  );
}

const nodeTypes = { service: ServiceNode };

const HIDDEN_HANDLE = { opacity: 0, width: 1, height: 1, minWidth: 0, minHeight: 0, border: "none" };

// edgeDash is the stroke pattern of a hop. A hand-off is dashed: it is a
// real dependency and gets a real edge, but a queue is not a function
// call, the second service may run seconds or hours later, and a solid
// line would claim a tightness that is not there. A remembered hop is
// dotted (and fainter): the shape is real, but nothing crossed it in the
// window on screen. A remembered hand-off keeps its dashes between the
// dots, so it still reads as a hand-off. A dependency a person confirmed
// where no trace shows it is dashed too, and labelled.
export function edgeDash(e: FlowEdge): string | undefined {
  if (e.remembered) return e.kind === "link" ? "6 3 2 3" : "2 4";
  return e.kind ? "6 4" : undefined;
}

// edgeLabel prefers the bridging map name (the data transformation on
// the hop). Otherwise it names the schema that crosses, when one service
// sends what the other receives, and then the call count; a remembered
// call has no count in the window, so it says when it was last made
// instead, as briefly as the dotted line allows (edgeTitle has the rest).
export function edgeLabel(e: FlowEdge, mapName?: string, schemas: string[] = [], cut: Cut = cutAlone): string | undefined {
  if (mapName) return `⇄ ${mapName}`;
  if (e.kind === "confirmed") return "Confirmed";
  const schema = schemas.length > 0 ? cut(schemas[0]) + (schemas.length > 1 ? ` +${schemas.length - 1}` : "") : undefined;
  return [schema, edgeTraffic(e)].filter(Boolean).join(" · ") || undefined;
}

function edgeTraffic(e: FlowEdge): string | undefined {
  if (e.remembered) return e.last_seen_at ? formatRelative(e.last_seen_at) : undefined;
  return e.call_count > 1 ? formatNumber(e.call_count) : undefined;
}

// What the "+N" button on a line takes beyond its text.
const MORE_BUTTON = 22;

// EdgeSchemas is edgeLabel with the schemas to open. Only the name: a
// version before the count reads as a count too, so it is in the tooltip.
function EdgeSchemas({ edge, schemas, cut }: { edge: FlowEdge; schemas: FlowSchemaRef[]; cut: Cut }) {
  const traffic = edgeTraffic(edge);
  const title = edgeTitle(edge, schemas.map(schemaLabel));
  const [first] = schemas;
  return (
    <>
      <SchemaLink schema={{ id: first.schema_id, name: first.name, version: first.version }} title={title}>
        {cut(first.name)}
      </SchemaLink>
      {schemas.length > 1 && <MoreSchemas schemas={schemas} count={schemas.length - 1} label={`Schemas from ${edge.source} to ${edge.target}`} />}
      {traffic && <span title={title}>· {traffic}</span>}
    </>
  );
}

// A long type name would push the two services a screen apart.
const fitsOnLine = (s: string) => s.length <= 28;
type Cut = (name: string) => string;
const cutAlone: Cut = (name) => shortName(name, fitsOnLine);
const among = (names: Map<string, string>): Cut => (name) => names.get(name) ?? cutAlone(name);

// edgeTitle is the tooltip of a remembered hop's label: the time it was
// last seen in full, and why the line is dotted. For a confirmed
// dependency, what it rests on.
export function edgeTitle(e: FlowEdge, schemas: string[] = []): string | undefined {
  if (e.kind === "confirmed") {
    return `${e.source} sends ${(e.schemas ?? []).join(", ")} and ${e.target} receives it. No trace joins them; somebody confirmed the dependency in the schema topology.`;
  }
  const sends = schemas.length > 0 ? `${e.source} sends ${schemas.join(", ")} to ${e.target}.` : undefined;
  const seen =
    e.remembered && e.last_seen_at
      ? `Last seen ${formatDateTime(e.last_seen_at)}. Nothing crossed it in the time range shown.`
      : undefined;
  return [sends, seen].filter(Boolean).join(" ") || undefined;
}

// isBackEdge says whether a hop runs to a service the layout placed in
// the same or an earlier column: the return leg of two services calling
// each other, or any other cycle. Drawn like a forward hop, it ran from
// the right edge back to the left edge along the same row, on top of the
// forward line and behind the boxes, so only stubs of it showed.
export function isBackEdge(
  positions: Map<string, { x: number; y: number }>,
  e: Pick<FlowEdge, "source" | "target">,
): boolean {
  const s = positions.get(e.source);
  const t = positions.get(e.target);
  return !!s && !!t && t.x <= s.x;
}

// flowOrder is the services as the flow reads, left to right and then down,
// for a list shown beside it.
export function flowOrder(nodes: FlowNode[], edges: FlowEdge[]): string[] {
  return [...layout(nodes, edges, NODE_H)].sort(([, a], [, b]) => a.x - b.x || a.y - b.y).map(([name]) => name);
}

// ── Layout ──────────────────────────────────────────────────────────
// labelWidth, when given, is the rendered width of a hop's label; the gap
// between two columns widens to fit the widest label on a hop between
// them (LABEL_CLEARANCE), and stays COL_GAP otherwise. A fixed gap put
// "seen 59 min ago", or a long map name, under the boxes either side.
export function layout(nodes: FlowNode[], edges: FlowEdge[], nodeH: number, labelWidth?: (e: FlowEdge) => number) {
  if (nodes.length === 0) return new Map<string, { x: number; y: number }>();

  // Columns follow the calls, so a cycle has to be broken somewhere, and
  // the hop that breaks it is drawn as a loop back under the row. Taking
  // the busiest hops first and leaving out any that would close a cycle
  // keeps the main direction of traffic reading left to right; breaking
  // it wherever a depth-first walk happened to start drew 311 calls as
  // the loop and 42 as the forward line.
  const outgoing = new Map<string, string[]>();
  const incoming = new Map<string, string[]>();
  nodes.forEach((n) => {
    outgoing.set(n.service_name, []);
    incoming.set(n.service_name, []);
  });
  const reaches = (from: string, to: string): boolean => {
    const seen = new Set<string>();
    const stack = [from];
    while (stack.length) {
      const cur = stack.pop()!;
      if (cur === to) return true;
      if (seen.has(cur)) continue;
      seen.add(cur);
      stack.push(...(outgoing.get(cur) ?? []));
    }
    return false;
  };
  const byTraffic = [...edges].sort(
    (a, b) =>
      b.call_count - a.call_count ||
      `${a.source}|${a.target}`.localeCompare(`${b.source}|${b.target}`),
  );
  for (const e of byTraffic) {
    if (e.source === e.target || reaches(e.target, e.source)) continue;
    if (!outgoing.has(e.source)) outgoing.set(e.source, []);
    if (!incoming.has(e.target)) incoming.set(e.target, []);
    outgoing.get(e.source)!.push(e.target);
    incoming.get(e.target)!.push(e.source);
  }

  // Longest path from a root; what is left of the graph has no cycles.
  const depths = new Map<string, number>();
  const depth = (name: string): number => {
    if (depths.has(name)) return depths.get(name)!;
    const ins = incoming.get(name) ?? [];
    const d = ins.length === 0 ? 0 : Math.max(...ins.map(depth)) + 1;
    depths.set(name, d);
    return d;
  };
  nodes.forEach((n) => depth(n.service_name));

  const columns = new Map<number, string[]>();
  let maxDepth = 0;
  nodes.forEach((n) => {
    const d = depths.get(n.service_name) ?? 0;
    if (d > maxDepth) maxDepth = d;
    if (!columns.has(d)) columns.set(d, []);
    columns.get(d)!.push(n.service_name);
  });

  let maxCol = 0;
  columns.forEach((c) => {
    if (c.length > maxCol) maxCol = c.length;
  });
  const innerHeight = Math.max(nodeH, maxCol * nodeH + (maxCol - 1) * ROW_GAP);

  // Only hops between neighbouring columns put their label in a gap; a
  // longer hop's label sits over the columns it passes, and a loop's
  // under the row.
  const gaps: number[] = [];
  if (labelWidth) {
    for (const e of edges) {
      const ds = depths.get(e.source);
      const dt = depths.get(e.target);
      if (ds === undefined || dt !== ds + 1) continue;
      const w = labelWidth(e);
      if (w > 0) gaps[ds] = Math.max(gaps[ds] ?? COL_GAP, Math.ceil(w + LABEL_CLEARANCE));
    }
  }
  const xOf: number[] = [0];
  for (let d = 1; d <= maxDepth; d++) xOf[d] = xOf[d - 1] + NODE_W + (gaps[d - 1] ?? COL_GAP);

  const pos = new Map<string, { x: number; y: number }>();
  columns.forEach((services, d) => {
    const colH = services.length * nodeH + (services.length - 1) * ROW_GAP;
    const startY = (innerHeight - colH) / 2;
    services.forEach((s, i) => {
      pos.set(s, {
        x: xOf[d],
        y: startY + i * (nodeH + ROW_GAP),
      });
    });
  });
  return pos;
}

// ── Inner component (needs Provider for useReactFlow) ───────────────
function Inner({
  nodes: rawNodes,
  edges: rawEdges,
  selected,
  onSelect,
  highlightPath,
  highlightEdges,
  serviceSchemas,
  maps,
  statusByService,
  traceStates,
  fitKey,
}: Props) {
  const rf = useReactFlow();

  // Taller nodes only when at least one member service has schemas, so
  // the graph stays compact when there's no data-shape overlay.
  const schemaH = useMemo(
    () => schemaSpace(Object.values(serviceSchemas ?? {}).map((arr) => arr.length)),
    [serviceSchemas],
  );
  // The tallest name in the flow decides the height of every node: a
  // row of boxes at different heights reads as a hierarchy that is not
  // there. One long name costs every node 18px, which is cheaper than
  // the reader not being able to tell two services apart.
  // Measured in the real font, so again once the web font has loaded:
  // the fallback font can fit a name the real one has to wrap.
  const [fontsReady, setFontsReady] = useState(false);
  useEffect(() => {
    let active = true;
    document.fonts?.ready.then(() => active && setFontsReady(true));
    return () => {
      active = false;
    };
  }, []);
  const nameLines = useMemo(
    () => maxNameLines(rawNodes.map((n) => n.service_name), canvasMeasure()),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [rawNodes, fontsReady],
  );
  const nodeH = NODE_H + schemaH + (nameLines - 1) * NAME_LINE_H;

  // Per-service produced ("out") / consumed ("in") schema name sets, so
  // a hop A→B can be labeled with a map whose from-schema A produces and
  // to-schema B consumes — "schema 1 → map x → schema 2" on the wire.
  const { outBySvc, inBySvc } = useMemo(() => {
    const out = new Map<string, Set<string>>();
    const inn = new Map<string, Set<string>>();
    for (const [svc, list] of Object.entries(serviceSchemas ?? {})) {
      for (const s of list) {
        if (s.direction === "handles") continue; // neither end of a hop
        const m = s.direction === "out" ? out : inn;
        if (!m.has(svc)) m.set(svc, new Set());
        m.get(svc)!.add(s.name);
      }
    }
    return { outBySvc: out, inBySvc: inn };
  }, [serviceSchemas]);

  const mapForEdge = useMemo(() => {
    const byEdge = new Map<string, string>();
    if (!maps?.length) return byEdge;
    for (const e of rawEdges) {
      const srcOut = outBySvc.get(e.source);
      const tgtIn = inBySvc.get(e.target);
      if (!srcOut || !tgtIn) continue;
      const m = maps.find(
        (mp) =>
          mp.from_schema &&
          mp.to_schema &&
          srcOut.has(mp.from_schema) &&
          tgtIn.has(mp.to_schema),
      );
      if (m) byEdge.set(`${e.source}|${e.target}`, m.name);
    }
    return byEdge;
  }, [maps, rawEdges, outBySvc, inBySvc]);

  const crossingOn = useCallback(
    (e: Pick<FlowEdge, "source" | "target">) =>
      crossing(serviceSchemas ?? {}, e.source, e.target),
    [serviceSchemas],
  );

  // Cut with the other names in the flow in view, so no two read the same.
  const schemaNames = useMemo(
    () => [...new Set(Object.values(serviceSchemas ?? {}).flatMap((list) => list.map((s) => s.name)))],
    [serviceSchemas],
  );
  const cut = useMemo(() => among(shortNames(schemaNames, fitsOnLine)), [schemaNames]);

  // Labels are measured in their own font, again once the web font has
  // loaded, so the columns open exactly as wide as the labels need.
  const { positions, routes, places } = useMemo(() => {
    const regular = canvasMeasure(`400 ${EDGE_LABEL_PX}px`);
    const bold = canvasMeasure(`600 ${EDGE_LABEL_PX}px`);
    const labelWidth = (e: FlowEdge) => {
      const mapName = mapForEdge.get(`${e.source}|${e.target}`);
      const schemas = crossingOn(e);
      const text = edgeLabel(e, mapName, schemas.map((s) => s.name), cut);
      if (!text) return 0;
      const measure = mapName ? bold : regular;
      return (measure ? measure(text) : text.length * EDGE_LABEL_PX * 0.6) + (schemas.length > 1 && !mapName ? MORE_BUTTON : 0);
    };
    const positions = layout(rawNodes, rawEdges, nodeH, labelWidth);
    const lines = rawEdges.map((e) => ({ source: e.source, target: e.target, labelWidth: labelWidth(e) }));
    const routes = routeAround(positions, lines, NODE_W, nodeH);
    return { positions, routes, places: placeLabels(positions, lines, routes, NODE_W, nodeH) };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [rawNodes, rawEdges, nodeH, mapForEdge, crossingOn, cut, fontsReady]);

  const short = useMemo(() => {
    const name = canvasMeasure();
    const chip = canvasMeasure("400 10px") ?? ((s: string) => s.length * 6);
    return {
      names: nodeNames(rawNodes.map((n) => n.service_name), name),
      schemas: shortNames(schemaNames, (s) => chip(s) <= CHIP_NAME_WIDTH),
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [rawNodes, schemaNames, fontsReady]);

  const nodes: Node<ServiceNodeData>[] = useMemo(
    () =>
      rawNodes.map((n) => {
        const p = positions.get(n.service_name) ?? { x: 0, y: 0 };
        return {
          id: n.service_name,
          type: "service",
          position: p,
          // Known, so React Flow need not hide the box to measure it again
          // each time the nodes change.
          width: NODE_W,
          height: nodeH,
          data: {
            label: n.service_name,
            shortLabel: short.names.get(n.service_name) ?? n.service_name,
            shortSchemas: (serviceSchemas?.[n.service_name] ?? []).slice(0, MAX_SCHEMA_LINES).map((s) => short.schemas.get(s.name) ?? s.name),
            errors: n.error_trace_count,
            traces: n.trace_count,
            status: statusByService?.[n.service_name],
            selected: n.service_name === selected,
            highlighted: highlightPath?.has(n.service_name) ?? false,
            schemas: serviceSchemas?.[n.service_name],
            heightPx: nodeH,
            traceState: traceStates?.[n.service_name],
          },
          draggable: false,
          selectable: true,
        };
      }),
    [rawNodes, positions, selected, highlightPath, serviceSchemas, nodeH, statusByService, traceStates, short],
  );

  // The lines whose label names a schema.
  const schemaLabels = useMemo(
    () =>
      new Map(
        rawEdges.flatMap((e): [string, ReactNode][] => {
          const schemas = crossingOn(e);
          if (schemas.length === 0 || e.kind === "confirmed" || mapForEdge.has(`${e.source}|${e.target}`)) return [];
          return [[routeKey(e), <EdgeSchemas key={routeKey(e)} edge={e} schemas={schemas} cut={cut} />]];
        }),
      ),
    [rawEdges, crossingOn, mapForEdge, cut],
  );

  const edges: Edge[] = useMemo(
    () =>
      labelsOnTop(rawEdges.map((e) => {
        // The integration graph shows health, not error traces — hops aren't
        // reddened by errored calls any more (only highlighted-path styling).
        const isError = false;
        const key = `${e.source}|${e.target}`;
        const isPath = highlightEdges?.has(key) ?? false;
        const mapName = mapForEdge.get(key);
        const schemas = crossingOn(e);
        const route = routes.get(routeKey(e));
        const back = !route && isBackEdge(positions, e);
        return {
          id: key,
          source: e.source,
          target: e.target,
          sourceHandle: back ? "back-out" : "out",
          targetHandle: back ? "back-in" : "in",
          type: route ? "routed" : "smoothstep",
          data: route,
          // Far enough below the boxes that the loop and its label clear
          // them.
          ...(back ? { pathOptions: { offset: LOOP_OFFSET } } : {}),
          animated: isPath,
          label: labelWithTitle(
            edgeLabel(e, mapName, schemas.map((s) => s.name), cut),
            mapName ? undefined : edgeTitle(e, schemas.map(schemaLabel)),
          ),
          labelStyle: {
            fill: mapName ? "var(--primary-ink)" : "var(--muted)",
            fontSize: EDGE_LABEL_PX,
            fontWeight: mapName ? 600 : 400,
          },
          labelBgStyle: { fill: mapName ? "var(--primary-soft)" : "var(--surface)" },
          labelBgPadding: [4, 2],
          style: {
            stroke: isError
              ? "var(--err)"
              : isPath
                ? "var(--ok)"
                : "var(--ink-2)",
            strokeWidth: isPath ? 2 : 1.4,
            opacity: isError || isPath ? 1 : e.remembered ? 0.4 : 0.55,
            ...(edgeDash(e) ? { strokeDasharray: edgeDash(e) } : {}),
          },
          markerEnd: {
            type: MarkerType.ArrowClosed,
            color: isError
              ? "var(--err)"
              : isPath
                ? "var(--ok)"
                : "var(--ink-2)",
            width: 14,
            height: 14,
          },
        };
      }), places, schemaLabels),
    [rawEdges, highlightEdges, mapForEdge, crossingOn, positions, routes, places, schemaLabels, cut],
  );

  // Auto-fit whenever the data shape changes.
  useEffect(() => {
    const t = window.setTimeout(() => rf.fitView({ padding: 0.15, maxZoom: 1.05 }), 0);
    return () => window.clearTimeout(t);
  }, [rf, rawNodes.length, rawEdges.length]);
  // After React Flow has measured its new box, which it does a frame later.
  const fitted = useRef(fitKey);
  useEffect(() => {
    if (fitted.current === fitKey) return;
    fitted.current = fitKey;
    const t = window.setTimeout(() => rf.fitView({ padding: 0.15, maxZoom: 1.05 }), 60);
    return () => window.clearTimeout(t);
  }, [rf, fitKey]);

  return (
    <ReactFlow
      nodes={nodes}
      edges={edges}
      nodeTypes={nodeTypes}
      edgeTypes={edgeTypes}
      onNodeClick={(_, n) => onSelect?.(n.id)}
      onPaneClick={() => onSelect?.("")}
      proOptions={{ hideAttribution: true }}
      nodesDraggable={false}
      nodesConnectable={false}
      panOnScroll
      fitView
    >
      <Background variant={BackgroundVariant.Dots} gap={20} size={1} color="var(--border)" />
      <Controls
        showInteractive={false}
        style={{ background: "var(--surface-2)", border: "1px solid var(--border)" }}
      />
    </ReactFlow>
  );
}

export default function IntegrationFlow(props: Props) {
  if (props.nodes.length === 0) {
    return (
      <div className="rounded-md border border-dashed border-border p-6 text-sm text-muted">
        No service flow to draw — this integration has no spans in the window.
      </div>
    );
  }
  // Fill the caller's box exactly — React Flow positions its zoom/fit
  // controls absolutely against this element, so it must not exceed the
  // parent's fixed height or the controls spill out of the card. (A
  // previous minHeight:320 overflowed the trace page's 280px box.)
  return (
    <div style={{ width: "100%", height: "100%" }}>
      <ReactFlowProvider>
        <Inner {...props} />
      </ReactFlowProvider>
    </div>
  );
}

/**
 * How many lines the longest of these service names needs, capped at
 * MAX_NAME_LINES because past that the node stops being a node.
 *
 * It lays each name out the way the browser will: breaking after a
 * hyphen, and anywhere inside a part too wide for a line. measure is
 * the rendered width of a piece of text; the component passes one that
 * measures with the real font. A character count stood in for it and
 * under-stated a name like wms-loader-part-sync, which the browser
 * breaks after "part-": the node stayed one line tall and its trace
 * count spilled out of the box.
 */
export function maxNameLines(names: string[], measure: (s: string) => number = estimateWidth, width = NAME_WIDTH): number {
  const lines = names.reduce((m, n) => Math.max(m, linesOf(n, measure, width)), 1);
  return Math.min(MAX_NAME_LINES, lines);
}

// The width a name has inside a node: the node less its padding and the
// 2px border a selected node gets, so selecting one never re-wraps it.
const NAME_WIDTH = NODE_W - 2 * 12 - 2 * 2;
// What is left of that for the name in a schema's chip: less its padding and
// border, and the word In or Out.
const CHIP_NAME_WIDTH = NAME_WIDTH - 2 * 5 - 2 * 1 - 3 - 19;

/** Names as their nodes show them, in as many lines as a name may take. The
 *  word joiner keeps the browser from starting a new line after the dots. */
export function nodeNames(names: string[], measure: (s: string) => number = estimateWidth, width = NAME_WIDTH): Map<string, string> {
  const short = shortNames(names, (s) => linesOf(s, measure, width) <= MAX_NAME_LINES);
  return new Map([...short].map(([name, s]) => [name, s.replace(/…(?=.)/g, "…\u2060")]));
}

function linesOf(name: string, measure: (s: string) => number, width: number): number {
  if (!name) return 1;
  let lines = 1;
  let used = 0;
  for (const part of name.split(/(?<=-)/)) {
    const w = measure(part);
    if (used > 0 && used + w <= width) {
      used += w;
      continue;
    }
    if (used > 0) lines++;
    // A part wider than a line breaks anywhere (overflowWrap: anywhere).
    const extra = Math.max(0, Math.ceil(w / width) - 1);
    lines += extra;
    used = w - extra * width;
  }
  return lines;
}

// Without a canvas (tests, very old browsers): a character's average
// width at 14px semibold.
function estimateWidth(s: string): number {
  return s.length * (NAME_WIDTH / NAME_CHARS_PER_LINE);
}

// canvasMeasure measures text in the page's font at the given weight and
// size (the node name's by default), or returns undefined where there is
// no 2D canvas.
export function canvasMeasure(font = "600 14px"): ((s: string) => number) | undefined {
  try {
    const ctx = document.createElement("canvas").getContext("2d");
    if (!ctx) return undefined;
    ctx.font = `${font} ${getComputedStyle(document.body).fontFamily}`;
    return (s) => ctx.measureText(s).width;
  } catch {
    return undefined;
  }
}

// labelWithTitle gives an edge label a tooltip. React Flow draws the label
// inside an SVG <text>, where a <title> child is the tooltip and does not
// count towards the width the label's background is sized to.
export function labelWithTitle(text: string | undefined, title: string | undefined): ReactNode {
  if (!text || !title) return text;
  return (
    <>
      <title>{title}</title>
      {text}
    </>
  );
}
