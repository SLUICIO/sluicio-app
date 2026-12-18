// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { describe, expect, it } from "vitest";
import { layout } from "../components/IntegrationFlow";
import { placeLabels, roundedPath, routeAround, routeKey, type Point, type Route } from "./flowRoute";

const W = 180;
const H = 76;
const line = (pair: string) => {
  const [source, target] = pair.split(">");
  return { source, target, labelWidth: 24 };
};

// What a line may not do: pass through a box. Its own two ends touch theirs.
function hits(route: Route, positions: Map<string, Point>): string[] {
  const out: string[] = [];
  for (let i = 1; i < route.points.length; i++) {
    const [a, b] = [route.points[i - 1], route.points[i]];
    expect(a.x === b.x || a.y === b.y, "level or upright").toBe(true);
    for (const [id, p] of positions) {
      if (Math.max(a.x, b.x) > p.x && Math.min(a.x, b.x) < p.x + W && Math.max(a.y, b.y) > p.y && Math.min(a.y, b.y) < p.y + H) out.push(id);
    }
  }
  return out;
}

function draw(pairs: string[]) {
  const lines = pairs.map(line);
  const names = [...new Set(lines.flatMap((l) => [l.source, l.target]))];
  const positions = layout(
    names.map((service_name) => ({ service_name, trace_count: 1, error_trace_count: 0 })),
    lines.map((l) => ({ ...l, call_count: 1, error_count: 0 })),
    H,
  );
  const routes = routeAround(positions, lines, W, H);
  return { positions, routes, labels: placeLabels(positions, lines, routes, W, H) };
}

describe("routeAround", () => {
  // As reported: a translator sends five documents, two of which are
  // answers that come two steps later, and one service takes all of them.
  // The line from the first document ran down through the ones under it.
  const documents = [
    "issued>translator", "translator>orders-a", "translator>orders-b", "translator>orders-c", "translator>booked",
    "booked>notify", "confirmed>translator-2", "booked>translator-2", "translator-2>answer-a", "translator-2>answer-b",
    "orders-a>partner", "orders-b>partner", "orders-c>partner", "answer-a>partner", "answer-b>partner",
  ];

  it("passes every box between the two ends", () => {
    const { positions, routes } = draw(documents);
    for (const from of ["orders-a", "orders-b", "orders-c"]) {
      const r = routes.get(`${from}>partner`.replace(">", "|"))!;
      expect(hits(r, positions), from).toEqual([]);
    }
  });

  it("keeps lines that share an opening apart, and their labels", () => {
    const { routes } = draw(documents);
    const rs = [...routes.values()];
    for (let i = 0; i < rs.length; i++) {
      for (let j = i + 1; j < rs.length; j++) {
        const [a, b] = [rs[i].label, rs[j].label];
        expect(Math.abs(a.x - b.x) >= 24 || Math.abs(a.y - b.y) >= 16).toBe(true);
      }
    }
  });

  // Two lines from one box through the same opening: on one row, the label
  // of the first was struck through by the second.
  it("draws two lines through one opening beside each other", () => {
    const { positions, routes } = draw(["shop>orders", "shop>billing", "orders>erp", "billing>erp", "erp>stock", "erp>mail", "shop>stock", "shop>erp"]);
    const [a, b] = [routes.get("shop|stock")!, routes.get("shop|erp")!];
    expect(Math.abs(a.label.y - b.label.y)).toBeGreaterThanOrEqual(10);
    expect([...hits(a, positions), ...hits(b, positions)]).toEqual([]);
  });

  it("leaves lines to the next column as they are", () => {
    const { routes } = draw(documents);
    expect(routes.has(routeKey(line("issued>translator")))).toBe(false);
    expect(routes.has(routeKey(line("answer-a>partner")))).toBe(false);
  });

  // A service that calls both the next one and the one after it, all on one
  // row: the line ran behind the middle box.
  it("goes outside a row with no opening", () => {
    const { positions, routes } = draw(["a>b", "b>c", "c>d", "b>d"]);
    expect([...routes.keys()]).toEqual(["b|d"]);
    expect(hits(routes.get("b|d")!, positions)).toEqual([]);
  });

  it("goes straight where nothing is in the way", () => {
    const positions = new Map([["a", { x: 0, y: 100 }], ["b", { x: 260, y: 300 }], ["c", { x: 520, y: 100 }]]);
    const r = routeAround(positions, [line("a>c")], W, H).get("a|c")!;
    expect(new Set(r.points.map((p) => p.y))).toEqual(new Set([138]));
  });

  it("loops back under two boxes, and around when a third is under them", () => {
    const two = new Map([["a", { x: 0, y: 0 }], ["b", { x: 260, y: 0 }]]);
    expect(routeAround(two, [line("b>a")], W, H).size).toBe(0);
    const three = new Map([...two, ["c", { x: 260, y: 104 }]]);
    const r = routeAround(three, [line("b>a")], W, H).get("b|a")!;
    expect(hits(r, three)).toEqual([]);
  });

  // Whatever the shape, no line passes through a box.
  it("holds for any flow", () => {
    let seed = 7;
    const rnd = (n: number) => (seed = (seed * 48271) % 2147483647) % n;
    for (let round = 0; round < 200; round++) {
      const pairs = new Set<string>();
      for (let i = 0; i < 18; i++) {
        const [a, b] = [rnd(12), rnd(12)];
        if (a !== b) pairs.add(`n${a}>n${b}`);
      }
      const { positions, routes } = draw([...pairs]);
      for (const [key, r] of routes) expect(hits(r, positions), `${round}: ${key}`).toEqual([]);
    }
  });
});

describe("placeLabels", () => {
  // As seen: the first document's line to the carrier and the third one's to
  // the translator have their middle in the same spot.
  it("keeps labels apart where lines meet", () => {
    const pairs = ["erp>d1", "erp>d2", "erp>d3", "web>d4", "web>d5", "d1>translator", "d3>translator", "d2>carrier", "d4>carrier", "d5>import", "d5>warehouse"];
    const { labels } = draw(pairs);
    expect(labels.size).toBe(pairs.length);
    const at = [...labels.values()];
    at.forEach((a, i) => at.slice(i + 1).forEach((b) => expect(Math.abs(a.x - b.x) >= 24 || Math.abs(a.y - b.y) >= 16).toBe(true)));
  });

  it("puts a label beside the box only its line touches", () => {
    const { positions, labels } = draw(["a>x", "b>x", "c>x", "x>p", "x>q"]);
    const row = (id: string) => positions.get(id)!.y + H / 2;
    for (const id of ["a", "b", "c"]) expect(labels.get(`${id}|x`)!.y).toBe(row(id));
    for (const id of ["p", "q"]) expect(labels.get(`x|${id}`)!.y).toBe(row(id));
  });

  it("stays halfway when there is room", () => {
    const positions = new Map([["a", { x: 0, y: 0 }], ["b", { x: 260, y: 200 }]]);
    expect(placeLabels(positions, [line("a>b")], new Map(), W, H).get("a|b")).toEqual({ x: 220, y: 138 });
    expect(placeLabels(positions, [{ ...line("a>b"), labelWidth: 0 }], new Map(), W, H).size).toBe(0);
  });
});

describe("roundedPath", () => {
  it("rounds a corner and stops at the end", () => {
    expect(roundedPath([{ x: 0, y: 0 }, { x: 20, y: 0 }, { x: 20, y: 30 }])).toBe("M0,0 L15,0 Q20,0 20,5 L20,30");
  });
});
