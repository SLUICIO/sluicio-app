// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The geometry of the Steps picture, which is invisible in code review and
// obvious on screen. The faults reported were lines: through the boxes
// between two steps, and across the whole picture to another message.

import { describe, expect, it } from "vitest";
import type { SpanNode } from "./spanGraph";
import { callTree, layoutSpans, linePath, ranAlongside, type Box, type Neighbour } from "./spanLayout";

const step = (id: string, parentId?: string, startMs = 0, endMs = startMs + 1): SpanNode => ({
  id, parentId, startMs, endMs, spanIds: [id], service: "svc", name: id, count: 1, failed: false, overlapping: false,
});
const lay = (nodes: SpanNode[], width = 1200, before: Neighbour[] = [], after: Neighbour[] = [], text = 150) =>
  layoutSpans(callTree(nodes), before, after, (n) => text + (n.id.length % 5) * 20, () => 160, width);
const boxOf = (l: ReturnType<typeof lay>, id: string) => l.steps.find((s) => s.node.id === id)!.box;

const overlap = (a: Box, b: Box) => a.x < b.x + b.w && b.x < a.x + a.w && a.y < b.y + b.h && b.y < a.y + a.h;
function expectClear(l: ReturnType<typeof lay>) {
  const boxes = [...l.steps, ...l.neighbours].map((s) => s.box);
  boxes.forEach((a, i) => boxes.slice(i + 1).forEach((b) => expect(overlap(a, b)).toBe(false)));
  for (const line of l.lines) {
    for (let i = 1; i < line.points.length; i++) {
      const [x1, y1] = line.points[i - 1];
      const [x2, y2] = line.points[i];
      expect(x1 === x2 || y1 === y2).toBe(true);
      // Shrunk by a hair: a line may end on a box, not enter one.
      const s = { x: Math.min(x1, x2) + 0.1, y: Math.min(y1, y2) + 0.1, w: Math.abs(x2 - x1) - 0.2, h: Math.abs(y2 - y1) - 0.2 };
      for (const b of boxes) expect(overlap({ ...s, w: Math.max(s.w, 0.01), h: Math.max(s.h, 0.01) }, b)).toBe(false);
    }
  }
  for (const b of boxes) expect(b.x + b.w <= l.width && b.y + b.h <= l.height).toBe(true);
}

describe("layoutSpans", () => {
  it("puts a chain on one row, left to right", () => {
    const l = lay([step("a"), step("b", "a"), step("c", "b")]);
    expect(new Set(l.steps.map((s) => s.box.y)).size).toBe(1);
    expect(boxOf(l, "a").x < boxOf(l, "b").x && boxOf(l, "b").x < boxOf(l, "c").x).toBe(true);
  });

  it("continues a chain that is wider than the card on the next row", () => {
    const l = lay([step("a"), step("b", "a"), step("c", "b")], 420);
    expect(l.width).toBeLessThanOrEqual(420);
    expect(boxOf(l, "c").y).toBeGreaterThan(boxOf(l, "b").y);
    expectClear(l);
  });

  // The reported picture: nine steps of one pipeline, each looking as if it
  // had called the next.
  it("lists what one step called in the order it ran, each joined to the caller", () => {
    const l = lay([step("run"), step("send", "run", 30), step("read", "run", 10), step("map", "run", 20), step("put", "send", 31)]);
    expect(["run", "read", "map", "send"].map((id) => boxOf(l, id).y)).toEqual(
      ["run", "read", "map", "send"].map((id) => boxOf(l, id).y).sort((a, b) => a - b),
    );
    expect(new Set(["read", "map", "send"].map((id) => boxOf(l, id).x)).size).toBe(1);
    expect(boxOf(l, "put").y).toBe(boxOf(l, "send").y);
    expect(l.lines.map((x) => x.key).sort()).toEqual(["run-map", "run-read", "run-send", "send-put"]);
    expectClear(l);
  });

  it("places another message beside the step it touches", () => {
    const nodes = [step("a"), step("take", "a"), step("b", "take")];
    const l = lay(nodes, 1200, [{ traceId: "t1", anchorNodeId: "take" }], [{ traceId: "t2", anchorNodeId: "take" }]);
    const [from, into] = l.neighbours;
    expect(from.box.y).toBeLessThan(boxOf(l, "take").y);
    expect(into.box.y).toBeGreaterThan(boxOf(l, "take").y);
    expect(l.lines.filter((x) => x.handoff)).toHaveLength(2);
    expectClear(l);
  });

  it("shows another message whose step is not in the picture, with no line", () => {
    const l = lay([step("a")], 1200, [{ traceId: "t1" }]);
    expect(l.neighbours).toHaveLength(1);
    expect(l.lines).toHaveLength(0);
    expectClear(l);
  });

  it("draws every step once and no line through a box, whatever the shape", () => {
    let seed = 7;
    const random = (n: number) => (seed = (seed * 1103515245 + 12345) % 2147483648) % n;
    for (let round = 0; round < 300; round++) {
      const n = 1 + random(40);
      const nodes = Array.from({ length: n }, (_, i) =>
        step(`s${i}`, i === 0 || random(12) === 0 ? undefined : `s${random(3) ? i - 1 : random(i)}`, random(50)));
      const some = (k: number, p: string) =>
        Array.from({ length: k }, (_, i) => ({ traceId: p + i, anchorNodeId: `s${random(n)}` }));
      const l = lay(nodes, 300 + random(1500), some(random(4), "f"), some(random(4), "t"), 60 + random(300));
      expect(l.steps.map((s) => s.node.id).sort()).toEqual(nodes.map((x) => x.id).sort());
      expectClear(l);
    }
  });

  it("draws steps that name each other as parent, and one whose parent is missing", () => {
    const l = lay([step("a", "b"), step("b", "a"), step("c", "gone")]);
    expect(l.steps.map((s) => s.node.id).sort()).toEqual(["a", "b", "c"]);
  });
});

describe("ranAlongside", () => {
  it("marks a step that began before an earlier one had ended", () => {
    const { roots, calls } = callTree([step("p", undefined, 0, 100), step("a", "p", 0, 50), step("b", "p", 10, 20), step("c", "p", 30, 60), step("d", "p", 60, 70)]);
    expect([...ranAlongside(roots, calls)].sort()).toEqual(["b", "c"]);
  });
});

describe("linePath", () => {
  it("rounds the corners and ends where it should", () => {
    const d = linePath([[0, 0], [0, 40], [30, 40]]);
    expect(d).toBe("M0,0 L0,34 Q0,40 6,40 L30,40");
  });
});
