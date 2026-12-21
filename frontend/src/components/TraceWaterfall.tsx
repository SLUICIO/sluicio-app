// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// TraceWaterfall — hop-level waterfall from the Sluicio handoff
// (variant A). One row per hop, with a status pip on the left, a
// positioned bar in a 0-to-total-ms ruler, and the duration on the
// right. Parallel hops overlap in time on the ruler.

import { useEffect, useMemo, useRef, useState } from "react";
import type { SpanSummary } from "../api/types";
import { formatDurationMs } from "../lib/format";
import { otherTraceLinks } from "../lib/spanGraph";
import { StatusPip } from "./primitives";

interface Hop {
  span: SpanSummary;
  startMs: number;
  durationMs: number;
  // How deep this span sits under its parent, for the indent on the
  // label. The bar is not indented: it belongs to the time ruler, and
  // moving it would say something false about when the work happened.
  depth: number;
}

// How far one level of nesting shifts the label, and how many levels are
// drawn before the indent stops growing. Past six the label has nowhere
// left to go, and a trace that deep is better read in the Steps view.
const INDENT_PX = 14;
const MAX_INDENT_DEPTH = 6;

/**
 * The spans in tree order: a parent, then everything under it, siblings
 * by start time.
 *
 * Sorting purely by start time is what a waterfall usually does, and it
 * falls apart exactly where somebody needs it most: twenty spans that
 * begin in the same millisecond come back in an order the database
 * chose, so children of different parents interleave and the shape of
 * the trace is gone. Depth-first keeps each subtree together, and the
 * indent then means something.
 *
 * A span whose parent is not in this trace is a root here. That is the
 * normal case for a trace fetched in part, and for the first span of a
 * message that continues another one.
 */
export function orderSpans(spans: SpanSummary[]): { span: SpanSummary; depth: number }[] {
  const byStart = (a: SpanSummary, b: SpanSummary) =>
    new Date(a.timestamp).getTime() - new Date(b.timestamp).getTime();
  const present = new Set(spans.map((s) => s.span_id));
  const children = new Map<string, SpanSummary[]>();
  const roots: SpanSummary[] = [];
  for (const s of spans) {
    const parent = s.parent_span_id;
    if (parent && present.has(parent) && parent !== s.span_id) {
      const arr = children.get(parent) ?? [];
      arr.push(s);
      children.set(parent, arr);
    } else {
      roots.push(s);
    }
  }
  const out: { span: SpanSummary; depth: number }[] = [];
  // A parent link that loops would otherwise recurse forever. Malformed
  // telemetry is somebody else's bug and must not be ours to crash on.
  const seen = new Set<string>();
  const walk = (s: SpanSummary, depth: number) => {
    if (seen.has(s.span_id)) return;
    seen.add(s.span_id);
    out.push({ span: s, depth });
    for (const child of (children.get(s.span_id) ?? []).sort(byStart)) {
      walk(child, depth + 1);
    }
  };
  for (const r of roots.sort(byStart)) walk(r, 0);
  // Anything a cycle kept out still has to be drawn: a span missing from
  // the list is worse than one at the wrong depth.
  for (const s of spans) {
    if (!seen.has(s.span_id)) out.push({ span: s, depth: 0 });
  }
  return out;
}

interface Props {
  spans: SpanSummary[];
  onHopClick?: (spanId: string) => void;
  selected?: string;
  // When true, the waterfall opens filtered to error spans only — used by
  // the trace drawer on an errored trace so the failing span isn't buried
  // under hundreds of healthy ones. The "Errors only" toggle still lets the
  // user expand to the full trace.
  defaultErrorsOnly?: boolean;
  // Spans that satisfied the search the user arrived from. Marked so a
  // trace opened from a filter shows WHY it came back — with several
  // matches, one is selected and the others stay findable instead of
  // the user re-reading the waterfall to work out which span was meant.
  //
  // Distinct from selection: matched says "this answered your query",
  // selected says "you are looking at this one". They start on the same
  // span and diverge as soon as the user clicks elsewhere.
  matchedSpanIds?: string[];
}

function hops(spans: SpanSummary[]): { hops: Hop[]; total: number; t0: number } {
  let t0 = Infinity;
  let tn = -Infinity;
  for (const s of spans) {
    const t = new Date(s.timestamp).getTime();
    if (t < t0) t0 = t;
    if (t + s.duration_ms > tn) tn = t + s.duration_ms;
  }
  if (!isFinite(t0) || !isFinite(tn) || tn <= t0) return { hops: [], total: 1, t0: 0 };
  const list: Hop[] = orderSpans(spans).map(({ span, depth }) => ({
    span,
    startMs: new Date(span.timestamp).getTime() - t0,
    durationMs: span.duration_ms,
    depth,
  }));
  return { hops: list, total: tn - t0, t0 };
}

export default function TraceWaterfall({
  spans,
  onHopClick,
  selected,
  defaultErrorsOnly,
  matchedSpanIds,
}: Props) {
  const matched = useMemo(() => new Set(matchedSpanIds ?? []), [matchedSpanIds]);
  // "Errors only" filter — for long traces where the failing spans are
  // buried. We still derive total/t0 from ALL spans below, so the error
  // bars keep their true position on the full-trace timeline.
  const [errorsOnly, setErrorsOnly] = useState(defaultErrorsOnly ?? false);
  // Scroll the selected span into view (e.g. the auto-selected error span on
  // open) so it's visible without hunting through a long trace.
  const selectedRef = useRef<HTMLButtonElement | null>(null);
  useEffect(() => {
    selectedRef.current?.scrollIntoView({ block: "nearest" });
  }, [selected, errorsOnly]);
  const { hops: list, total } = hops(spans);
  if (list.length === 0) {
    return (
      <div className="p-6 text-sm text-muted">No spans in this trace.</div>
    );
  }

  const errorCount = list.filter((h) => h.span.status_code === "Error").length;
  // Show the toggle on any trace that has error spans. (It's a no-op when
  // every span errored, but staying visible there is less surprising than
  // vanishing on a fully-failed trace.)
  const showErrorsToggle = errorCount > 0;
  // Errors-only never hides a span the user searched for. On an errored
  // trace the toggle defaults ON, so without this exception arriving from
  // "file.name contains orders" onto a trace whose match is a healthy
  // span would hide that span — the one row the user came to see —
  // behind a filter they never set.
  const visible = errorsOnly
    ? list.filter((h) => h.span.status_code === "Error" || matched.has(h.span.span_id))
    : list;

  // Ruler ticks at 0%, 25%, 50%, 75%, 100% of total.
  const ticks = [0, 0.25, 0.5, 0.75, 1].map((p) => ({
    pct: p,
    label: formatDurationMs(total * p),
  }));

  return (
    <div className="overflow-x-auto">
      {/* Errors-only toggle — shown only when filtering would actually
          help (some, but not all, spans errored). */}
      {showErrorsToggle && (
        <div
          className="flex items-center justify-between gap-3 border-b px-4 py-1.5 text-xs"
          style={{ borderColor: "var(--border)" }}
        >
          <span className="text-muted">
            {errorsOnly
              ? `Showing ${errorCount} error span${errorCount === 1 ? "" : "s"} of ${list.length}`
              : `${list.length} spans · ${errorCount} error${errorCount === 1 ? "" : "s"}`}
          </span>
          <label className="inline-flex cursor-pointer select-none items-center gap-1.5">
            <input
              type="checkbox"
              checked={errorsOnly}
              onChange={(e) => setErrorsOnly(e.target.checked)}
            />
            Errors only
          </label>
        </div>
      )}

      {/* Ruler */}
      <div
        className="grid items-center gap-3 border-b px-4 py-2 text-[11px] uppercase tracking-wide text-muted"
        style={{ gridTemplateColumns: "260px 1fr 90px", borderColor: "var(--border)" }}
      >
        <div>service · span</div>
        <div className="relative h-4">
          {ticks.map((t) => (
            <div
              key={t.pct}
              className="absolute -translate-x-1/2 text-muted"
              style={{ left: `${t.pct * 100}%` }}
            >
              {t.label}
            </div>
          ))}
        </div>
        <div className="text-right">duration</div>
      </div>

      {/* Hops */}
      {visible.map((h) => {
        const left = (h.startMs / total) * 100;
        const width = Math.max(0.3, (h.durationMs / total) * 100);
        const isError = h.span.status_code === "Error";
        const isSelected = selected === h.span.span_id;
        const isMatch = matched.has(h.span.span_id);
        return (
          <button
            type="button"
            key={h.span.span_id}
            ref={isSelected ? selectedRef : null}
            onClick={() => onHopClick?.(h.span.span_id)}
            className="grid w-full items-center gap-3 px-4 py-2 text-left text-sm hover:bg-surface-elevated"
            style={{
              gridTemplateColumns: "260px 1fr 90px",
              borderBottom: "1px solid var(--border)",
              background: isSelected ? "var(--surface-3)" : undefined,
              // A match is marked on the leading edge rather than by
              // background, so it survives being the selected row —
              // background alone would make selection erase the very
              // thing that explains why the trace is on screen.
              boxShadow: isMatch ? "inset 3px 0 0 0 var(--primary)" : undefined,
            }}
          >
            <div
              className="flex min-w-0 items-center gap-2"
              style={{ paddingLeft: Math.min(h.depth, MAX_INDENT_DEPTH) * INDENT_PX }}
            >
              {h.depth > 0 && (
                // A quiet mark of descent, so the eye can find the
                // parent without counting pixels. Not a tree with
                // elbows: twenty of those in a column is a diagram
                // competing with the bars, which are the point.
                <span
                  aria-hidden="true"
                  className="text-muted"
                  style={{ flex: "none", fontSize: 11, marginLeft: -10, opacity: 0.7 }}
                >
                  └
                </span>
              )}
              <StatusPip kind={isError ? "err" : "ok"} />
              <div className="min-w-0">
                <div className="flex min-w-0 items-center gap-1.5">
                  {/* Long names are cut to the column; hovering shows the whole name. */}
                  <span className="truncate font-medium" title={h.span.service_name}>
                    {h.span.service_name}
                  </span>
                  {isMatch && (
                    <span
                      title="This span matched your search"
                      style={{
                        flex: "none",
                        fontSize: 10,
                        lineHeight: "14px",
                        padding: "0 5px",
                        borderRadius: 999,
                        color: "var(--primary)",
                        border: "1px solid color-mix(in srgb, var(--primary) 45%, transparent)",
                        background: "color-mix(in srgb, var(--primary) 12%, transparent)",
                      }}
                    >
                      match
                    </span>
                  )}
                </div>
                <div className="truncate text-xs text-muted" title={h.span.span_name}>
                  {h.span.span_name}
                  {/* A hand-off is a fact about this span, and the
                      waterfall is the DEFAULT view — leaving it only in
                      Steps meant most readers never learned the message
                      was part of a chain. Neutral styling: continuing is
                      normal, not a warning.

                      "from", not "to". An OTel link is written on the
                      span that was CAUSED and points back at its cause,
                      so a span's own links are the messages it FOLLOWS.
                      Where it went next is not on this span at all — it
                      is on somebody else's, and the Steps view shows it
                      by searching. */}
                  {otherTraceLinks(h.span).length > 0 && (
                    <span
                      className="badge"
                      style={{ marginLeft: 6, fontSize: 10 }}
                      title={`Continues ${otherTraceLinks(h.span).length} earlier message${otherTraceLinks(h.span).length === 1 ? "" : "s"} — see the Steps view to follow the chain`}
                    >
                      ◀ continues
                    </span>
                  )}
                </div>
              </div>
            </div>
            <div className="relative h-5">
              <div
                className="absolute top-0 h-full rounded-sm"
                style={{
                  left: `${left}%`,
                  width: `${width}%`,
                  background: isError
                    ? "color-mix(in srgb, var(--err) 80%, transparent)"
                    : "color-mix(in srgb, var(--primary) 85%, transparent)",
                  border: `1px solid ${isError ? "var(--err)" : "var(--primary)"}`,
                }}
              >
                {h.durationMs > total * 0.08 && (
                  <span
                    className="ml-1 text-[11px] font-medium"
                    style={{ color: "white" }}
                  >
                    {formatDurationMs(h.durationMs)}
                  </span>
                )}
              </div>
            </div>
            <div className="text-right font-mono text-xs text-muted">
              {formatDurationMs(h.durationMs)}
            </div>
          </button>
        );
      })}
    </div>
  );
}
