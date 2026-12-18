// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The way around the boxes, for the lines of a flow that cannot go straight:
// one that passes a column, and one that runs back past other boxes. React
// Flow draws a line from its two ends alone, so such a line ran through
// whatever lay between them.
//
// A line keeps to the space between the columns and between the boxes of a
// column. Where it passes a column it takes the opening that makes the whole
// way shortest, and lines that share one run beside each other.

export interface Point {
  x: number;
  y: number;
}

export interface Route {
  points: Point[];
  label: Point;
}

interface Line {
  source: string;
  target: string;
  // How wide the line's label is, 0 for none.
  labelWidth?: number;
}

// How near a box a line may run, and how far outside the outermost box.
const CLEAR = 8;
const OUTSIDE = 18;
// Where a line turns: after leaving a box, and before entering one, with
// room for the arrowhead.
const LEAVE = 14;
const ENTER = 24;
const LANE = 6;
// Between two lines beside each other: room for a label on one, or, where
// the opening is too narrow for that, just apart.
const ROWS = [10, 5];
// A turn counts as this much extra way, so a line does not step up and down
// to save a little.
const TURN = 60;
const LABEL_H = 16;
// How far under the boxes the loop of two that call each other runs.
export const LOOP_OFFSET = 28;

export const routeKey = (e: Pick<Line, "source" | "target">) => `${e.source}|${e.target}`;

// routeAround gives the lines that need one a way around. A line that is not
// in the answer is clear as React Flow draws it: straight to the next
// column, or in a loop under the two boxes when it runs back.
export function routeAround(positions: Map<string, Point>, lines: Line[], w: number, h: number): Map<string, Route> {
  const columns = new Map<number, number[]>();
  for (const p of positions.values()) columns.set(p.x, [...(columns.get(p.x) ?? []), p.y].sort((a, b) => a - b));
  const xs = [...columns.keys()].sort((a, b) => a - b);
  const clear = (x: number, y: number, by = CLEAR) => (columns.get(x) ?? []).every((b) => y <= b - by || y >= b + h + by);
  const out = new Map<string, Route>();
  const rows: { y: number; from: number; to: number }[] = [];
  const turns: { x: number; from: number; to: number; source: string; target: string }[] = [];
  const labels: { x: number; y: number; w: number }[] = [];

  for (const e of lines) {
    const s = positions.get(e.source);
    const t = positions.get(e.target);
    if (!s || !t || e.source === e.target) continue;
    const back = t.x <= s.x;
    const passed = back ? xs.filter((x) => x >= t.x && x <= s.x).reverse() : xs.filter((x) => x > s.x && x < t.x);
    if (back ? loopIsClear(positions, e, w, h) : passed.length === 0) continue;

    const sy = s.y + h / 2;
    const ty = t.y + h / 2;
    const ys = new Set([sy, ty]);
    const all = passed.flatMap((x) => columns.get(x)!);
    ys.add(Math.min(...all) - OUTSIDE).add(Math.max(...all) + h + OUTSIDE);
    for (const x of passed) {
      const col = columns.get(x)!;
      col.slice(1).forEach((y, i) => ys.add((col[i] + h + y) / 2));
    }

    // The shortest way through: for each column, the best way to each opening.
    let best = new Map<number, { cost: number; way: number[] }>([[sy, { cost: 0, way: [] }]]);
    const step = (to: number) => {
      let found: { cost: number; way: number[] } | undefined;
      for (const [y, b] of best) {
        const cost = b.cost + (y === to ? 0 : Math.abs(y - to) + TURN);
        if (!found || cost < found.cost) found = { cost, way: b.way };
      }
      return found!;
    };
    for (const x of passed) {
      const next = new Map<number, { cost: number; way: number[] }>();
      for (const y of ys) {
        if (!clear(x, y)) continue;
        const b = step(y);
        next.set(y, { cost: b.cost, way: [...b.way, y] });
      }
      best = next;
    }
    const way = step(ty).way;

    // The stretches between two turns, each with the columns it passes.
    const stretches: { y: number; cols: number[]; from: number; to: number }[] = [];
    way.forEach((y, i) => {
      const last = stretches[stretches.length - 1];
      if (last && last.y === y) last.cols.push(passed[i]);
      else stretches.push({ y, cols: [passed[i]], from: 0, to: 0 });
    });
    const turnX = (i: number) => {
      if (i === 0) return s.x + w + LEAVE;
      if (i === stretches.length) return t.x - ENTER;
      return stretches[i].cols[0] + (back ? w + ENTER : -ENTER);
    };
    stretches.forEach((st, i) => {
      st.from = Math.min(turnX(i), turnX(i + 1));
      st.to = Math.max(turnX(i), turnX(i + 1));
      const free = (y: number, apart: number) =>
        rows.every((r) => Math.abs(r.y - y) >= apart || r.to < st.from || r.from > st.to) && st.cols.every((x) => clear(x, y, 3));
      for (const apart of ROWS) {
        const lane = [0, 1, -1, 2, -2, 3, -3].map((n) => st.y + n * apart).find((y) => free(y, apart));
        if (lane === undefined) continue;
        st.y = lane;
        break;
      }
      rows.push({ y: st.y, from: st.from, to: st.to });
    });

    const points: Point[] = [{ x: s.x + w, y: sy }];
    let y = sy;
    const turn = (x: number, to: number) => {
      if (to === y) return;
      const [from, until] = [Math.min(y, to), Math.max(y, to)];
      // Lines with an end in common may share a turn; others stand beside.
      const taken = (at: number) =>
        turns.some((v) => Math.abs(v.x - at) < LANE - 1 && v.from < until && v.to > from && v.source !== e.source && v.target !== e.target);
      const at = [0, 1, -1, 2].map((n) => x + n * LANE).find((v) => !taken(v)) ?? x;
      turns.push({ x: at, from, to: until, source: e.source, target: e.target });
      points.push({ x: at, y }, { x: at, y: to });
      y = to;
    };
    stretches.forEach((st, i) => turn(turnX(i), st.y));
    turn(turnX(stretches.length), ty);
    points.push({ x: t.x, y: ty });

    // The label goes where the line passes a column: between columns are
    // the other lines' labels.
    const lw = e.labelWidth ?? 0;
    const places = stretches.flatMap((st) => st.cols.map((x) => ({ x: x + w / 2, y: st.y })));
    const middle = Math.floor((places.length - 1) / 2);
    places.sort((a, b) => Math.abs(places.indexOf(a) - middle) - Math.abs(places.indexOf(b) - middle));
    const beside = places.flatMap((p) => [0, 1, -1].map((n) => ({ x: p.x + (n * w) / 3, y: p.y })));
    const label =
      beside.find((p) => labels.every((l) => Math.abs(l.y - p.y) >= LABEL_H || Math.abs(l.x - p.x) >= (l.w + lw) / 2 + 8)) ?? places[0];
    if (lw > 0) labels.push({ ...label, w: lw });
    out.set(routeKey(e), { points, label });
  }
  return out;
}

// placeLabels gives every line with a label a place for it, none on top of
// another. Lines that meet share a stretch, and a label there could be any of
// theirs, so it goes to the end its line has to itself: beside the box only
// this line leaves, or only this one enters. Otherwise it is halfway, where
// React Flow would put it. From there it moves along its line until it is
// free.
export function placeLabels(positions: Map<string, Point>, lines: Line[], routes: Map<string, Route>, w: number, h: number): Map<string, Point> {
  const out = new Map<string, Point>();
  const placed: { x: number; y: number; w: number }[] = [];
  const put = (e: Line, at: Point) => {
    out.set(routeKey(e), at);
    placed.push({ ...at, w: e.labelWidth ?? 0 });
  };
  const direct: { e: Line; x: number; from: number; to: number }[] = [];
  for (const e of lines) {
    const s = positions.get(e.source);
    const t = positions.get(e.target);
    if (!s || !t || !e.labelWidth) continue;
    const route = routes.get(routeKey(e));
    if (route) put(e, route.label);
    else if (t.x <= s.x) put(e, { x: (s.x + t.x + w) / 2, y: Math.max(s.y, t.y) + h + LOOP_OFFSET });
    else direct.push({ e, x: (s.x + w + t.x) / 2, from: s.y + h / 2, to: t.y + h / 2 });
  }
  // The level parts of the others, which a label had better not cover.
  const level = direct.flatMap((d) => [{ e: d.e, x: d.x, y: d.from }, { e: d.e, x: d.x, y: d.to }]);
  const leaving = new Map<string, number>();
  const entering = new Map<string, number>();
  for (const { e } of direct) {
    leaving.set(e.source, (leaving.get(e.source) ?? 0) + 1);
    entering.set(e.target, (entering.get(e.target) ?? 0) + 1);
  }
  // The short ones first: they have the least choice.
  direct.sort((a, b) => Math.abs(a.to - a.from) - Math.abs(b.to - b.from));
  for (const { e, x, from, to } of direct) {
    const lw = e.labelWidth!;
    const [out1, in1] = [leaving.get(e.source) === 1, entering.get(e.target) === 1];
    const start = out1 === in1 ? (from + to) / 2 : out1 ? from : to;
    const ys = [start];
    const [top, bottom] = [Math.min(from, to), Math.max(from, to)];
    for (let d = 4; d <= bottom - top; d += 4) ys.push(...[start + d, start - d].filter((y) => y >= top && y <= bottom));
    const apart = (y: number) => placed.every((l) => Math.abs(l.y - y) >= LABEL_H || Math.abs(l.x - x) >= (l.w + lw) / 2 + 8);
    const open = (y: number) => level.every((l) => l.e === e || l.x !== x || Math.abs(l.y - y) >= LABEL_H / 2);
    put(e, { x, y: ys.find((y) => apart(y) && open(y)) ?? ys.find(apart) ?? start });
  }
  return out;
}

// loopIsClear says whether a line that runs back can go from the bottom of
// one box to the bottom of the other without meeting a third.
function loopIsClear(positions: Map<string, Point>, e: Line, w: number, h: number): boolean {
  const s = positions.get(e.source)!;
  const t = positions.get(e.target)!;
  const under = Math.max(s.y, t.y) + h + LOOP_OFFSET;
  for (const [id, b] of positions) {
    const inRow = b.y < under + CLEAR && b.y + h > under - CLEAR && b.x <= s.x + w / 2 && b.x + w >= t.x + w / 2;
    const inColumn = (p: Point) => Math.abs(b.x - p.x) < w / 2 && b.y > p.y && b.y < under;
    if (inRow || (id !== e.source && id !== e.target && (inColumn(s) || inColumn(t)))) return false;
  }
  return true;
}

// roundedPath draws the points with the corners React Flow gives its own.
export function roundedPath(points: Point[], radius = 5): string {
  const p = points.filter((a, i) => i === 0 || a.x !== points[i - 1].x || a.y !== points[i - 1].y);
  let d = `M${p[0].x},${p[0].y}`;
  for (let i = 1; i < p.length; i++) {
    const [a, b, c] = [p[i - 1], p[i], p[i + 1]];
    if (!c) {
      d += ` L${b.x},${b.y}`;
      break;
    }
    const before = Math.hypot(b.x - a.x, b.y - a.y);
    const after = Math.hypot(c.x - b.x, c.y - b.y);
    const r = Math.min(radius, before / 2, after / 2);
    const toward = (q: Point, len: number) => `${b.x + ((q.x - b.x) * r) / len},${b.y + ((q.y - b.y) * r) / len}`;
    d += ` L${toward(a, before)} Q${b.x},${b.y} ${toward(c, after)}`;
  }
  return d;
}
