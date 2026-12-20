// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// SchemaFlow draws the schema topology (issue #53): schemas, and the
// services between them. It shares its layout and its look with
// IntegrationFlow. Solid lines are what the spans show, dashed ones a
// dependency no trace joins.

import { useEffect, useMemo, useRef } from "react";
import ReactFlow, {
  Background,
  BackgroundVariant,
  Controls,
  Handle,
  MarkerType,
  Position,
  ReactFlowProvider,
  useReactFlow,
  type Edge,
  type Node,
  type NodeProps,
} from "reactflow";
import "reactflow/dist/style.css";
import { chains, nearby, related, type SchemaEdgeState, type SchemaGraph, type SchemaGraphEdge, type SchemaGraphNode } from "../lib/schemaTopology";
import { LOOP_OFFSET, placeLabels, routeAround, routeKey, type Point, type Route } from "../lib/flowRoute";
import {
  EDGE_LABEL_PX,
  NAME_LINE_H,
  NODE_H,
  NODE_W,
  canvasMeasure,
  isBackEdge,
  labelWithTitle,
  layout,
  maxNameLines,
  nodeNames,
} from "./IntegrationFlow";
import { edgeTypes, labelsOnTop } from "./RoutedEdge";

export const EDGE_DASH: Record<SchemaEdgeState, string | undefined> = {
  step: undefined,
  alone: "2 4",
  observed: undefined,
  confirmed: "6 4",
  assumed: "6 4",
  unknown: "2 4",
};
// Assumed stands out from what is known by colour too: dashes alone are
// easy to miss on a short line.
export const EDGE_COLOR: Record<SchemaEdgeState, string> = {
  step: "var(--ink-2)",
  alone: "var(--muted)",
  observed: "var(--ink-2)",
  confirmed: "var(--ok)",
  assumed: "var(--warn)",
  unknown: "var(--muted)",
};

// Between two chains: room for a line that loops back under the upper one.
const CHAIN_GAP = 64;
const LOOP_ROOM = 24;

// The box less its padding, and the border a selected one gets.
const NAME_WIDTH = NODE_W - 2 * 14 - 2 * 2;

interface NodeData extends SchemaGraphNode {
  shortLabel: string;
  selected: boolean;
  dimmed: boolean;
  height: number;
  lines: number;
}

const hidden = { opacity: 0, width: 1, height: 1, minWidth: 0, minHeight: 0, border: "none" };
const handle = { background: "var(--border)", border: "none", width: 6, height: 6 };

function FlowBox({ data }: NodeProps<NodeData>) {
  const schema = data.kind === "schema";
  return (
    <div
      style={{
        width: NODE_W,
        height: data.height,
        borderRadius: schema ? 18 : 8,
        background: schema ? "var(--primary-soft)" : "var(--surface-2)",
        border: `${data.selected ? 2 : 1}px solid ${data.selected ? "var(--primary)" : "var(--border)"}`,
        boxShadow: data.selected ? "0 0 0 3px color-mix(in srgb, var(--primary) 22%, transparent)" : undefined,
        opacity: data.dimmed ? 0.3 : 1,
        padding: "10px 14px",
        position: "relative",
        cursor: "pointer",
        color: "var(--ink-2)",
      }}
    >
      <div style={{ fontSize: 10, color: "var(--muted)", whiteSpace: "nowrap", overflow: "hidden", textOverflow: "ellipsis" }}>
        <span style={{ textTransform: "uppercase", letterSpacing: "0.04em" }}>{data.kind}</span>
        {data.version && ` · version ${data.version}`}
      </div>
      <div
        title={data.version ? `${data.label}, version ${data.version}` : data.label}
        style={{
          fontSize: 14,
          fontWeight: 600,
          marginTop: 2,
          lineHeight: `${NAME_LINE_H}px`,
          overflowWrap: "anywhere",
          display: "-webkit-box",
          WebkitBoxOrient: "vertical",
          WebkitLineClamp: data.lines,
          overflow: "hidden",
        }}
      >
        {data.shortLabel}
      </div>
      <Handle id="in" type="target" position={Position.Left} style={handle} />
      <Handle id="out" type="source" position={Position.Right} style={handle} />
      <Handle id="back-out" type="source" position={Position.Bottom} style={hidden} />
      <Handle id="back-in" type="target" position={Position.Bottom} style={hidden} />
    </div>
  );
}

const nodeTypes = { box: FlowBox };

interface Props {
  graph: SchemaGraph;
  // Node ids. A service can have a box for each thing it does with a message.
  selected: string[];
  // The node clicked, or null for the empty canvas.
  onSelect: (node: SchemaGraphNode | null) => void;
  // Keep the whole picture in view, whatever is selected.
  whole?: boolean;
  // Fits the picture again when it changes: the box got another size.
  fitKey?: unknown;
}

function Inner({ graph, selected, onSelect, whole, fitKey }: Props) {
  const rf = useReactFlow();
  const lines = useMemo(() => maxNameLines(graph.nodes.map((n) => n.label), canvasMeasure(), NAME_WIDTH), [graph]);
  const names = useMemo(() => nodeNames(graph.nodes.map((n) => n.label), canvasMeasure(), NAME_WIDTH), [graph]);
  const height = NODE_H - 18 + (lines - 1) * NAME_LINE_H;

  const { positions, routes, places } = useMemo(() => {
    const measure = canvasMeasure(`600 ${EDGE_LABEL_PX}px`);
    const labels = new Map(graph.edges.map((e) => [`${e.source}|${e.target}`, e.label ?? ""]));
    const all = new Map<string, { x: number; y: number }>();
    const around = new Map<string, Route>();
    const places = new Map<string, Point>();
    const labelWidth = (e: { source: string; target: string }) => {
      const text = labels.get(`${e.source}|${e.target}`) ?? "";
      return measure ? measure(text) : text.length * EDGE_LABEL_PX * 0.6;
    };
    let top = 0;
    for (const chain of chains(graph)) {
      // A service that sends on what it received has a line back under it.
      const loops = chain.edges.some((e) => chain.edges.some((x) => x.source === e.target && x.target === e.source));
      const placed = layout(
        chain.nodes.map((n) => ({ service_name: n.id, trace_count: 0, error_trace_count: 0 })),
        chain.edges.map((e) => ({ source: e.source, target: e.target, call_count: e.count, error_count: 0 })),
        height + (loops ? LOOP_ROOM : 0),
        labelWidth,
      );
      let bottom = top;
      placed.forEach((p) => {
        p.y += top;
        bottom = Math.max(bottom, p.y + height);
      });
      placed.forEach((p, id) => all.set(id, p));
      const lines = chain.edges.map((e) => ({ source: e.source, target: e.target, labelWidth: labelWidth(e) }));
      const ways = routeAround(placed, lines, NODE_W, height);
      ways.forEach((r, key) => around.set(key, r));
      placeLabels(placed, lines, ways, NODE_W, height).forEach((at, key) => places.set(key, at));
      top = bottom + CHAIN_GAP;
    }
    return { positions: all, routes: around, places };
  }, [graph, height]);

  const about = useMemo(
    () => (selected.length > 0 ? new Set(selected.flatMap((id) => [...related(graph, id)])) : null),
    [graph, selected],
  );

  const nodes: Node<NodeData>[] = graph.nodes.map((n) => ({
    id: n.id,
    type: "box",
    position: positions.get(n.id) ?? { x: 0, y: 0 },
    // Without its size React Flow hides a box it is handed again until it
    // has measured it, and the picture cannot be fitted meanwhile.
    width: NODE_W,
    height,
    data: { ...n, shortLabel: names.get(n.label) ?? n.label, height, lines, selected: selected.includes(n.id), dimmed: about !== null && !about.has(n.id) },
    draggable: false,
  }));
  const dimmedEdge = (e: { source: string; target: string }) => about !== null && !(about.has(e.source) && about.has(e.target));
  const draw = (e: SchemaGraphEdge): Edge => {
    const route = routes.get(routeKey(e));
    const back = !route && isBackEdge(positions, e);
    const dimmed = dimmedEdge(e);
    const guess = e.state === "assumed" || e.state === "confirmed";
    return {
      id: `${e.source}|${e.target}`,
      source: e.source,
      target: e.target,
      sourceHandle: back ? "back-out" : "out",
      targetHandle: back ? "back-in" : "in",
      type: route ? "routed" : "smoothstep",
      data: route,
      ...(back ? { pathOptions: { offset: LOOP_OFFSET } } : {}),
      label: labelWithTitle(e.label, e.title),
      labelStyle: {
        fill: e.state === "assumed" ? "var(--warn-ink)" : e.state === "confirmed" ? "var(--ok-ink)" : "var(--muted)",
        fontSize: EDGE_LABEL_PX,
        fontWeight: guess ? 600 : 400,
        opacity: dimmed ? 0.3 : 1,
      },
      labelBgStyle: { fill: "var(--surface)" },
      labelBgPadding: [4, 2],
      style: {
        stroke: EDGE_COLOR[e.state],
        strokeWidth: guess ? 1.8 : 1.4,
        opacity: dimmed ? 0.15 : guess ? 0.9 : 0.55,
        ...(EDGE_DASH[e.state] ? { strokeDasharray: EDGE_DASH[e.state] } : {}),
      },
      markerEnd: { type: MarkerType.ArrowClosed, color: EDGE_COLOR[e.state], width: 14, height: 14 },
    };
  };
  // What is not about the selected one goes under what is, labels too.
  const edges = [true, false].flatMap((dim) => labelsOnTop(graph.edges.filter((e) => dimmedEdge(e) === dim).map(draw), places));

  // A selection made beside the graph (the list, the panel, a link) moves the
  // picture to it. One made in the graph does not: it is already in view, and
  // the picture must not move under the pointer. null is no click, "" the
  // empty canvas.
  const clicked = useRef<string | null>(null);
  const drawn = useRef(false);
  const selection = whole ? "" : selected.join("\n");
  useEffect(() => {
    const ids = selection ? selection.split("\n") : [];
    const click = clicked.current;
    clicked.current = null;
    if (!whole && click !== null && (click === "" ? ids.length === 0 : ids.includes(click))) return;
    const t = window.setTimeout(() => {
      rf.fitView({
        padding: 0.15,
        maxZoom: 1.05,
        duration: drawn.current ? 300 : 0,
        ...(ids.length > 0 ? { nodes: [...nearby(graph, ids)].map((id) => ({ id })) } : {}),
      });
      drawn.current = true;
    }, drawn.current ? 60 : 0);
    return () => window.clearTimeout(t);
    // Only a graph of another size moves the picture, not every read of it.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [rf, graph.nodes.length, graph.edges.length, selection, fitKey]);

  const pick = (node: SchemaGraphNode | null) => {
    clicked.current = node?.id ?? "";
    onSelect(node);
  };

  return (
    <ReactFlow
      nodes={nodes}
      edges={edges}
      nodeTypes={nodeTypes}
      edgeTypes={edgeTypes}
      onNodeClick={(_, n: Node<NodeData>) => pick(graph.nodes.find((x) => x.id === n.id) ?? null)}
      onPaneClick={() => pick(null)}
      proOptions={{ hideAttribution: true }}
      nodesDraggable={false}
      nodesConnectable={false}
      minZoom={0.1}
      panOnScroll
      fitView
    >
      <Background variant={BackgroundVariant.Dots} gap={20} size={1} color="var(--border)" />
      <Controls showInteractive={false} style={{ background: "var(--surface-2)", border: "1px solid var(--border)" }} />
    </ReactFlow>
  );
}

export default function SchemaFlow(props: Props) {
  return (
    <div style={{ width: "100%", height: "100%" }}>
      <ReactFlowProvider>
        <Inner {...props} />
      </ReactFlowProvider>
    </div>
  );
}
