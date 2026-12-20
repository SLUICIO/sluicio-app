// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Where the steps of a message go in the picture.
//
// It reads like text. A step that calls one step is followed by it on the
// same row. A step that calls several has them below it, one row each, set
// in and in the order they started. What each of those leads to follows on
// its own row, before the next of them begins.
//
// That order is also what keeps the lines clear: everything below a step and
// above the next one beside it belongs to the step, so a line down the
// margin, or along the gap under a row, meets no box. The first version laid
// the steps in columns by depth, wrapped the columns to the width, and
// routed the connectors afterwards: steps called by one step lay under each
// other with a line through them all, as if each had called the next, and
// the lines to other messages ran across the whole picture.

import type { LinkedTrace } from "../api/types";
import type { SpanNode } from "./spanGraph";

export const BOX_H = 40;
const MIN_W = 120;
const MAX_W = 360;
export const TEXT_PAD = 10;
const CHAIN_GAP = 34;
const ROW_GAP = 12;
const INDENT = 34;
/** The line down to what a step calls leaves this far into the step. */
const TRUNK = 14;
const PAD = 16;
const CORNER = 6;

export interface Box {
  x: number;
  y: number;
  w: number;
  h: number;
}

export interface Neighbour {
  traceId: string;
  /** Absent when the trace is outside the caller's policy, or aged out. */
  head?: LinkedTrace;
  /** The step the link touches. */
  anchorNodeId?: string;
}

export interface PlacedNeighbour extends Neighbour {
  direction: "from" | "into";
  box: Box;
}

export interface Line {
  key: string;
  /** Corners, first to last. Every stretch is level or upright. */
  points: [number, number][];
  /** A hand-off to or from another message, not a call within this one. */
  handoff: boolean;
}

export interface SpanLayout {
  steps: { node: SpanNode; box: Box }[];
  neighbours: PlacedNeighbour[];
  lines: Line[];
  width: number;
  height: number;
}

/** What each step calls, in the order it started, and the steps nothing
 *  here called. A malformed parent chain must not hide a step or hang the
 *  page: what a root does not reach becomes one. */
export function callTree(nodes: SpanNode[]): { roots: SpanNode[]; calls: Map<string, SpanNode[]> } {
  const inOrder = [...nodes].sort((a, b) => a.startMs - b.startMs || a.name.localeCompare(b.name));
  const known = new Set(nodes.map((n) => n.id));
  const calls = new Map<string, SpanNode[]>();
  const roots: SpanNode[] = [];
  for (const n of inOrder) {
    if (!n.parentId || !known.has(n.parentId)) roots.push(n);
    else calls.set(n.parentId, [...(calls.get(n.parentId) ?? []), n]);
  }
  const reached = new Set<string>();
  const reach = (n: SpanNode) => {
    reached.add(n.id);
    const below = (calls.get(n.id) ?? []).filter((c) => !reached.has(c.id));
    calls.set(n.id, below);
    below.forEach(reach);
  };
  roots.forEach(reach);
  for (const n of inOrder) {
    if (reached.has(n.id)) continue;
    roots.push(n);
    reach(n);
  }
  return { roots, calls };
}

/** The steps that ran, at least in part, at the same time as one their
 *  caller had started before them. Measured, as overlapping time; whether
 *  it was meant to be parallel cannot be seen from here. */
export function ranAlongside(roots: SpanNode[], calls: Map<string, SpanNode[]>): Set<string> {
  const out = new Set<string>();
  for (const siblings of [roots, ...calls.values()]) {
    let end = -Infinity;
    for (const n of siblings) {
      if (n.startMs < end - 0.01) out.add(n.id);
      end = Math.max(end, n.endMs);
    }
  }
  return out;
}

export function layoutSpans(
  { roots, calls }: ReturnType<typeof callTree>,
  before: Neighbour[],
  after: Neighbour[],
  /** The width of a step's widest line of text, and of a neighbour's. */
  textWidth: (n: SpanNode) => number,
  neighbourWidth: (n: Neighbour, direction: "from" | "into") => number,
  available: number,
): SpanLayout {
  const steps: SpanLayout["steps"] = [];
  const neighbours: PlacedNeighbour[] = [];
  const lines: Line[] = [];
  const right = available - PAD;
  const widthOf = (text: number) => Math.min(MAX_W, Math.max(MIN_W, Math.ceil(text) + 2 * TEXT_PAD));
  const wide = (n: SpanNode) => widthOf(textWidth(n));
  const touching = (all: Neighbour[]) => {
    const by = new Map<string, Neighbour[]>();
    for (const n of all) {
      const id = n.anchorNodeId ?? "";
      by.set(id, [...(by.get(id) ?? []), n]);
    }
    return by;
  };
  const cameFrom = touching(before);
  const wentInto = touching(after);
  const middle = (b: Box) => b.y + b.h / 2;
  let y = PAD;

  const neighbour = (n: Neighbour, direction: "from" | "into", x: number): Box => {
    const box = { x, y, w: widthOf(neighbourWidth(n, direction)), h: BOX_H };
    neighbours.push({ ...n, direction, box });
    y += BOX_H + ROW_GAP;
    return box;
  };

  // A step at the start of a row, and all that follows from it.
  const row = (first: SpanNode, x: number, w: number): Box => {
    const trunk = x + TRUNK;
    const arriving = (cameFrom.get(first.id) ?? []).map((n) => ({ n, box: neighbour(n, "from", x + INDENT) }));
    const top = y;
    for (const { n, box } of arriving) {
      lines.push({
        key: `from-${n.traceId}`,
        handoff: true,
        points: [[box.x, middle(box)], [trunk, middle(box)], [trunk, top]],
      });
    }
    const start: Box = { x, y: top, w, h: BOX_H };
    steps.push({ node: first, box: start });
    let last = first;
    let at = start;
    for (;;) {
      const next = calls.get(last.id) ?? [];
      if (next.length !== 1 || wentInto.has(last.id) || cameFrom.has(next[0].id)) break;
      const box = { x: at.x + at.w + CHAIN_GAP, y: top, w: wide(next[0]), h: BOX_H };
      if (box.x + box.w > right) break;
      steps.push({ node: next[0], box });
      lines.push({
        key: `${last.id}-${next[0].id}`,
        handoff: false,
        points: [[at.x + at.w, middle(at)], [box.x, middle(box)]],
      });
      last = next[0];
      at = box;
    }
    y = top + BOX_H + ROW_GAP;

    const below = calls.get(last.id) ?? [];
    const leaving = wentInto.get(last.id) ?? [];
    const bottom = top + BOX_H;
    // Down from the step, and back along the gap under the row when it is
    // not the first on it.
    const down: [number, number][] =
      last === first
        ? [[trunk, bottom]]
        : [[at.x + TRUNK, bottom], [at.x + TRUNK, bottom + ROW_GAP / 2], [trunk, bottom + ROW_GAP / 2]];
    // Each line goes on from where the one before it turned off: drawn
    // from the top every time, the trunk grew darker with every branch.
    let from = down;
    const to = (key: string, box: Box, handoff: boolean) => {
      lines.push({ key, handoff, points: [...from, [trunk, middle(box)], [box.x, middle(box)]] });
      from = [[trunk, middle(box) - CORNER]];
    };
    const column = Math.max(0, ...below.map(wide));
    for (const n of below) to(`${last.id}-${n.id}`, row(n, x + INDENT, column), false);
    for (const n of leaving) to(`into-${n.traceId}`, neighbour(n, "into", x + INDENT), true);
    return start;
  };
  const column = Math.max(0, ...roots.map(wide));
  for (const n of roots) row(n, PAD, column);
  // A link whose step is not in the picture is still a fact about the
  // message: the box stands, with no line to a step it did not touch.
  for (const n of cameFrom.get("") ?? []) neighbour(n, "from", PAD);
  for (const n of wentInto.get("") ?? []) neighbour(n, "into", PAD);

  const boxes = [...steps, ...neighbours].map((s) => s.box);
  return {
    steps,
    neighbours,
    lines,
    width: Math.max(0, ...boxes.map((b) => b.x + b.w)) + PAD,
    height: y - ROW_GAP + PAD,
  };
}

/** A line as an SVG path, its corners rounded so it reads as one line. */
export function linePath(points: [number, number][]): string {
  let d = `M${points[0].join()}`;
  for (let i = 1; i < points.length; i++) {
    const [x, y] = points[i];
    const next = points[i + 1];
    if (!next) return `${d} L${x},${y}`;
    const [px, py] = points[i - 1];
    const before = Math.abs(x - px) + Math.abs(y - py);
    const after = Math.abs(next[0] - x) + Math.abs(next[1] - y);
    const r = Math.min(CORNER, before / 2, after / 2);
    const toward = (a: number, b: number) => Math.sign(b - a) * r;
    d += ` L${x + toward(x, px)},${y + toward(y, py)} Q${x},${y} ${x + toward(x, next[0])},${y + toward(y, next[1])}`;
  }
  return d;
}
