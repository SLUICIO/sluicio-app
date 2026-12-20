// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// A trace drawn as a graph rather than a waterfall (issue #19).
//
// The waterfall answers "where did the time go". This answers "what
// called what, what ran together, and where did it hand off". Both
// questions get asked; this does not replace it.
//
// Deliberately hand-rolled SVG rather than a graph library: the shape here
// is a tree with a few extra edges, the node count is capped before we
// draw, and a layout engine would be a large dependency for a small
// problem. Where everything goes is lib/spanLayout.ts.

import { useLayoutEffect, useMemo, useRef, useState } from "react";
import type { LinkedTrace, SpanSummary } from "../api/types";
import { formatDurationMs } from "../lib/format";
import { shortName, shortNames } from "../lib/shortName";
import { buildSpanGraph, graphRefusal, type SpanNode } from "../lib/spanGraph";
import { callTree, layoutSpans, linePath, ranAlongside, TEXT_PAD, type Neighbour, type PlacedNeighbour } from "../lib/spanLayout";
import { useProductName } from "../lib/useProductName";
import { canvasMeasure } from "./IntegrationFlow";

// What a line of text in a box may be wide. A longer name is shortened so
// that it still differs from the others; the whole is in the tooltip.
const TEXT_MAX = 340;

interface Props {
  spans: SpanSummary[];
  /** When this cell began storing span links. See buildSpanGraph. */
  linksRecordedSince?: string;
  selectedSpanId?: string | null;
  onSelect?: (spanId: string) => void;
  /**
   * Messages this one follows on from, drawn above the step that took
   * them in. A hand-off with no entry here is still drawn — it just says
   * less: the trace is either outside the caller's policy or aged out of
   * retention, and both are honest answers.
   */
  continuedFrom?: LinkedTrace[];
  /** Messages that follow on from this one, drawn below the step that
   *  handed over. */
  continuedInto?: LinkedTrace[];
  /** Opens a linked trace. Omit to render the far side unclickable. */
  onOpenTrace?: (traceId: string) => void;
}

/** The two lines of a neighbouring message: what started over there, and
 *  where and in which direction. */
function neighbourText(n: Neighbour, direction: "from" | "into", fits: (s: string) => boolean): [string, string] {
  const name = n.head ? shortName(n.head.span_name, fits) : `${n.traceId.slice(0, 12)}…`;
  const service = n.head ? shortName(n.head.service_name, (s) => fits(`◀ came from ${s}`)) : "another message";
  return [name, direction === "from" ? `◀ came from ${service}` : `went on to ${service} ▶`];
}

/**
 * A neighbouring MESSAGE — one this trace continued from, or into.
 *
 * Dashed and set apart on purpose: it is a doorway into a different
 * message, not part of this picture. Inlining the other trace's spans
 * would erase the distinction the whole model rests on — one message is
 * one trace, and the counting, SLAs and health all follow from it.
 *
 * Neutral by default. Handing off is normal; only a failure over there
 * earns the error colour. The first version drew these in var(--warn),
 * which reads as red and claimed something was wrong about an ordinary
 * queue hop.
 */
function NeighbourMessage({
  n,
  lines,
  onOpen,
}: {
  n: PlacedNeighbour;
  lines: [string, string];
  onOpen?: (traceId: string) => void;
}) {
  const verb = n.direction === "from" ? "Continued from" : "Continued into";
  return (
    <g
      transform={`translate(${n.box.x},${n.box.y})`}
      style={{ cursor: onOpen ? "pointer" : "default" }}
      onClick={() => onOpen?.(n.traceId)}
    >
      <rect
        width={n.box.w}
        height={n.box.h}
        rx={6}
        fill="var(--surface)"
        stroke={n.head?.has_error ? "var(--err)" : "var(--border-strong)"}
        strokeWidth={n.head?.has_error ? 2 : 1}
        strokeDasharray="5 3"
      />
      <text x={TEXT_PAD} y={17} fontSize={12} fontWeight={600} fill="var(--ink)">
        {lines[0]}
      </text>
      <text x={TEXT_PAD} y={32} fontSize={11} fill="var(--muted)">
        {lines[1]}
      </text>
      <title>
        {n.head
          ? `${verb} another message: ${n.head.service_name} · ${n.head.span_name} (${n.head.span_count} spans). Click to open.`
          : `${verb} trace ${n.traceId} — not visible to you, or aged out of retention.`}
      </title>
    </g>
  );
}

export default function SpanGraph({
  spans,
  linksRecordedSince,
  selectedSpanId,
  onSelect,
  continuedFrom,
  continuedInto,
  onOpenTrace,
}: Props) {
  const productName = useProductName();
  const graph = useMemo(
    () => buildSpanGraph(spans, linksRecordedSince),
    [spans, linksRecordedSince],
  );

  // How much width the drawing actually gets. A trace is usually a
  // chain, and laid out without a limit a 12-step Node-RED flow drew
  // 2664px wide inside a 900px card, two thirds of it behind a hidden
  // overlay scrollbar. Knowing the width lets a long row continue on the
  // next one instead.
  const wrapRef = useRef<HTMLDivElement>(null);
  const [availWidth, setAvailWidth] = useState(960);
  // Measured three ways, and deliberately not by ResizeObserver alone.
  // The observer is the nicest of the three and the only one that can
  // silently never fire - an element observed while its tab is
  // display:none is the everyday case - and when it doesn't, availWidth
  // stays at its first guess, and the graph runs off the side of its card
  // with the only route to it a hidden overlay scrollbar. The
  // synchronous read covers the first paint, the listener the rest.
  useLayoutEffect(() => {
    const measure = () => {
      const el = wrapRef.current;
      if (el) setAvailWidth(el.clientWidth);
    };
    measure();
    window.addEventListener("resize", measure);
    let ro: ResizeObserver | undefined;
    if (typeof ResizeObserver !== "undefined" && wrapRef.current) {
      ro = new ResizeObserver(([entry]) => setAvailWidth(entry.contentRect.width));
      ro.observe(wrapRef.current);
    }
    return () => {
      window.removeEventListener("resize", measure);
      ro?.disconnect();
    };
    // No dependency array on purpose: a sibling can resize this element
    // without anything in here changing, and a stale width is the bug.
  });
  // Predecessors: the resolved heads, plus any link this trace carries
  // whose head we could not resolve. The second group still gets a node
  // — an unresolvable hand-off is a fact, and dropping it would report
  // "nothing came before" when what we mean is "we cannot say".
  const predecessors = useMemo(() => {
    // anchorNodeId: the node whose span carries the link. That is the
    // step the message continued FROM, so the connector leaves there
    // rather than from the trace as a whole.
    const anchorFor = new Map<string, string>();
    for (const h of graph.handoffs) {
      if (!anchorFor.has(h.traceId)) anchorFor.set(h.traceId, h.from);
    }
    const out: { traceId: string; head?: LinkedTrace; anchorNodeId?: string }[] = (
      continuedFrom ?? []
    ).map((t) => ({ traceId: t.trace_id, head: t, anchorNodeId: anchorFor.get(t.trace_id) }));
    const seen = new Set(out.map((o) => o.traceId));
    for (const h of graph.handoffs) {
      if (!seen.has(h.traceId)) {
        seen.add(h.traceId);
        out.push({ traceId: h.traceId, anchorNodeId: h.from });
      }
    }
    return out;
  }, [continuedFrom, graph.handoffs]);

  const successors = useMemo(() => {
    // For a successor the linked span is one of OURS — the step that
    // handed over. Fall back to the last node so the connector still
    // has somewhere to leave from when the span is not in this trace's
    // loaded window.
    const bySpan = new Map<string, string>();
    for (const n of graph.nodes) {
      for (const sid of n.spanIds) bySpan.set(sid, n.id);
    }
    const fallback = graph.nodes.length > 0 ? graph.nodes[graph.nodes.length - 1].id : undefined;
    return (continuedInto ?? []).map((t) => ({
      traceId: t.trace_id,
      head: t,
      anchorNodeId: (t.from_span_id && bySpan.get(t.from_span_id)) || fallback,
    }));
  }, [continuedInto, graph.nodes]);

  const refusal = graphRefusal(graph);

  const services = useMemo(() => [...new Set(graph.nodes.map((n) => n.service))], [graph]);
  const drawing = useMemo(() => {
    if (graphRefusal(graph)) return null;
    const strong = canvasMeasure("600 12px") ?? ((s: string) => s.length * 7);
    const plain = canvasMeasure("400 11px") ?? ((s: string) => s.length * 6);
    const fits = (s: string) => strong(s) <= TEXT_MAX;
    const tree = callTree(graph.nodes);
    const alongside = ranAlongside(tree.roots, tree.calls);
    const byId = new Map(graph.nodes.map((n) => [n.id, n]));
    const names = shortNames([...new Set(graph.nodes.map((n) => n.name))], fits);

    const text = new Map<string, { name: string; failed: string; rest: string }>();
    for (const n of graph.nodes) {
      // The service where it changes. The same name in every box said
      // nothing, and took the room the step's own name needed.
      const caller = n.parentId ? byId.get(n.parentId) : undefined;
      const says = services.length > 1 && n.service !== caller?.service;
      const rest = [
        formatDurationMs(n.endMs - n.startMs),
        // "overlapping" rather than "parallel": overlapping time ranges
        // are measured, parallelism is an interpretation, and a retry
        // looks the same from out here.
        n.count > 1 && `${n.count} runs, ${n.overlapping ? "overlapping" : "one after another"}`,
        alongside.has(n.id) && "while an earlier one ran",
      ]
        .filter(Boolean)
        .join(" · ");
      const failed = n.failed ? "failed · " : "";
      const room = (s: string) => plain(`${failed}in ${s} · ${rest}`) <= TEXT_MAX;
      text.set(n.id, {
        name: names.get(n.name) ?? n.name,
        failed,
        rest: says ? `in ${shortName(n.service, room)} · ${rest}` : rest,
      });
    }
    const widthOf = (n: SpanNode) => {
      const t = text.get(n.id)!;
      return Math.max(strong(t.name), plain(t.failed + t.rest));
    };
    const neighbourLines = (n: Neighbour, direction: "from" | "into") => neighbourText(n, direction, fits);
    const layout = layoutSpans(
      tree,
      predecessors,
      successors,
      widthOf,
      (n, direction) => {
        const [name, where] = neighbourLines(n, direction);
        return Math.max(strong(name), plain(where));
      },
      availWidth,
    );
    return { ...layout, text, neighbourLines };
  }, [graph, services, predecessors, successors, availWidth]);

  if (graph.nodes.length === 0) {
    return <div className="placeholder">No spans to draw.</div>;
  }

  if (refusal || !drawing) {
    return (
      <div className="alert" role="status" style={{ margin: 12 }}>
        <div style={{ fontWeight: 600, marginBottom: 4 }}>Too many steps to draw</div>
        <div>{refusal?.reason}</div>
        <div className="muted" style={{ marginTop: 6, fontSize: 12.5 }}>
          {refusal?.fallback}
        </div>
      </div>
    );
  }

  return (
    <div ref={wrapRef} style={{ overflowX: "auto" }}>
      {services.length === 1 && (
        <div className="muted" style={{ fontSize: 12, padding: "10px 16px 0", overflowWrap: "anywhere" }}>
          Every step ran in <b>{services[0]}</b>.
        </div>
      )}
      <svg
        width={drawing.width}
        height={drawing.height}
        viewBox={`0 0 ${drawing.width} ${drawing.height}`}
        role="img"
        aria-label={`Span graph: ${graph.nodes.length} steps across ${services.length} services`}
      >
        <defs>
          {/* --muted, not --border. A connector is a line the reader
              FOLLOWS, and --border is for the outline of a box that is
              already a solid shape: measured at 1.18:1 against the card,
              against 6.1:1 for --muted. The arrows were fainter than the
              boxes they joined. */}
          <marker id="sg-arrow" markerWidth="7" markerHeight="7" refX="6" refY="3" orient="auto">
            <path d="M0,0 L0,6 L6,3 z" fill="var(--muted)" />
          </marker>
        </defs>

        {/* Same weight and colour for a hand-off as for a call; the DASH
            is what says "this leaves the message". Carrying that in the
            colour instead left it at 1.42:1 against the card. */}
        {drawing.lines.map((l) => (
          <path
            key={l.key}
            d={linePath(l.points)}
            fill="none"
            stroke="var(--muted)"
            strokeWidth={1.5}
            strokeDasharray={l.handoff ? "4 3" : undefined}
            markerEnd="url(#sg-arrow)"
          />
        ))}

        {drawing.neighbours.map((n) => (
          <NeighbourMessage
            key={`${n.direction}-${n.traceId}`}
            n={n}
            lines={drawing.neighbourLines(n, n.direction)}
            onOpen={onOpenTrace}
          />
        ))}

        {drawing.steps.map(({ node: n, box }) => {
          const active = n.spanIds.includes(selectedSpanId ?? "");
          const t = drawing.text.get(n.id)!;
          return (
            <g
              key={n.id}
              transform={`translate(${box.x},${box.y})`}
              onClick={() => onSelect?.(n.id)}
              style={{ cursor: onSelect ? "pointer" : "default" }}
            >
              <rect
                width={box.w}
                height={box.h}
                rx={6}
                fill="var(--surface-2)"
                stroke={active ? "var(--primary)" : n.failed ? "var(--err)" : "var(--border)"}
                strokeWidth={active || n.failed ? 2 : 1}
              />
              <text x={TEXT_PAD} y={17} fontSize={12} fontWeight={600} fill="var(--ink)">
                {t.name}
              </text>
              <text x={TEXT_PAD} y={32} fontSize={11} fill="var(--muted)">
                {t.failed && <tspan fill="var(--err)">{t.failed}</tspan>}
                {t.rest}
              </text>
              <title>
                {n.service} · {n.name}
                {n.count > 1
                  ? ` · ${n.count} runs, ${n.overlapping ? "overlapping in time" : "one after another"}`
                  : ""}
              </title>
            </g>
          );
        })}
      </svg>

      <div className="muted" style={{ fontSize: 12, padding: "6px 12px 0" }}>
        {graph.rawSpans !== graph.nodes.length && (
          <>
            {graph.rawSpans} spans folded into {graph.nodes.length} steps.{" "}
          </>
        )}
        {graph.handoffsUnknown
          ? `Hand-offs to other traces are not known for this message: it was recorded before ${productName} stored them, and there is no way to fill that in afterwards.`
          : graph.handoffs.length > 0 && `${graph.handoffs.length} hand-off to another trace.`}
      </div>
    </div>
  );
}
