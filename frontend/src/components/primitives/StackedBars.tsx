// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// StackedBars: counts per time bucket as thin stacked bars, the way the
// Logs page draws its volume and an integration its traffic. The bucket
// under the pointer is named with its time and counts; dragging across
// the bars selects a period, and a click one bucket.

import { useRef, useState } from "react";
import { createPortal } from "react-dom";
import { formatNumber } from "../../lib/format";
import { formatBucket } from "../../lib/sparklineCursor";

export interface BarSegment {
  label: string;
  // A CSS colour, e.g. "var(--err)".
  color: string;
  // Ring the segment, to tell it from a neighbour of the same colour.
  outline?: boolean;
}

export interface TimeBar {
  start: string; // ISO
  // One count per segment, drawn from the bottom up.
  values: number[];
}

interface Props {
  bars: TimeBar[];
  stepSeconds: number;
  segments: BarSegment[];
  // What the chart shows, for a reader who cannot see it.
  label: string;
  height?: number;
  // A drag over two buckets or more: the period they cover.
  onBrush?: (fromISO: string, toISO: string) => void;
  // A click on one bucket.
  onPick?: (fromISO: string, toISO: string) => void;
  // What a click does, as a last line under the counts.
  pickHint?: string;
}

const DAY = 24 * 60 * 60 * 1000;

function tick(ms: number, spanMs: number): string {
  const d = new Date(ms);
  const clock = d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit", hour12: false });
  if (spanMs <= DAY) return clock;
  return `${d.toLocaleDateString(undefined, { day: "numeric", month: "short" })} ${clock}`;
}

export default function StackedBars({ bars, stepSeconds, segments, label, height = 80, onBrush, onPick, pickHint }: Props) {
  const box = useRef<HTMLDivElement>(null);
  const [hovered, setHovered] = useState<number | null>(null);
  const [drag, setDrag] = useState<{ from: number; to: number } | null>(null);

  const n = bars.length;
  if (n === 0) return null;
  const step = stepSeconds * 1000;
  const startOf = (i: number) => Date.parse(bars[i].start);
  const total = (b: TimeBar) => b.values.reduce((a, v) => a + v, 0);
  const max = Math.max(1, ...bars.map(total));
  const span = startOf(n - 1) + step - startOf(0);

  const indexAt = (clientX: number): number => {
    const r = box.current?.getBoundingClientRect();
    if (!r || r.width <= 0) return 0;
    return Math.min(n - 1, Math.max(0, Math.floor(((clientX - r.left) / r.width) * n)));
  };
  const iso = (ms: number) => new Date(ms).toISOString();
  const onMouseUp = (e: React.MouseEvent) => {
    if (!drag) return;
    const to = indexAt(e.clientX);
    const [a, b] = drag.from <= to ? [drag.from, to] : [to, drag.from];
    setDrag(null);
    if (b > a) onBrush?.(iso(startOf(a)), iso(startOf(b) + step));
    else onPick?.(iso(startOf(a)), iso(startOf(a) + step));
  };

  const rect = hovered !== null ? box.current?.getBoundingClientRect() : undefined;
  const [lo, hi] = drag ? [Math.min(drag.from, drag.to), Math.max(drag.from, drag.to)] : [0, -1];

  return (
    <div className="stacked-bars">
      <div className="stacked-bars__max" aria-hidden>
        {formatNumber(max)}
      </div>
      <div
        ref={box}
        className="stacked-bars__plot"
        role="img"
        aria-label={label}
        style={{ height, cursor: onPick && !drag ? "pointer" : onBrush ? "crosshair" : undefined }}
        onMouseDown={(e) => {
          if (e.button !== 0) return;
          e.preventDefault(); // no text selection while dragging
          const i = indexAt(e.clientX);
          setDrag({ from: i, to: i });
        }}
        onMouseMove={(e) => {
          const i = indexAt(e.clientX);
          setHovered(i);
          if (drag) setDrag({ ...drag, to: i });
        }}
        onMouseUp={onMouseUp}
        onMouseLeave={() => {
          setHovered(null);
          setDrag(null);
        }}
      >
        {hi > lo && (
          <span className="stacked-bars__brush" style={{ left: `${(lo / n) * 100}%`, width: `${((hi - lo + 1) / n) * 100}%` }} />
        )}
        {bars.map((b, i) => (
          <span key={b.start} className={`stacked-bars__bar${i === hovered ? " is-hovered" : ""}`}>
            {segments.map((s, j) =>
              b.values[j] > 0 ? (
                <span
                  key={s.label}
                  style={{
                    // One failure among thousands is still drawn.
                    height: `max(2px, ${(b.values[j] / max) * 100}%)`,
                    background: s.color,
                    boxShadow: s.outline ? "inset 0 0 0 1px var(--ink)" : undefined,
                  }}
                />
              ) : null,
            )}
          </span>
        ))}
      </div>
      <div className="stacked-bars__ticks" aria-hidden>
        <span>{tick(startOf(0), span)}</span>
        <span>{tick(startOf(Math.floor(n / 2)), span)}</span>
        <span>{tick(startOf(n - 1) + step, span)}</span>
      </div>
      {rect &&
        hovered !== null &&
        hovered < n &&
        createPortal(
          <div
            className="sparkline__tip"
            role="tooltip"
            style={{ left: rect.left + (rect.width * (hovered + 0.5)) / n, top: rect.top - 6 }}
          >
            <div className="sparkline__tip-time">
              {formatBucket(startOf(hovered), step)}
              {startOf(hovered) + step > Date.now() ? " · so far" : ""}
            </div>
            {segments.map((s, j) => (
              <div key={s.label} className="sparkline__tip-value">
                <span className="sparkline__tip-swatch" style={{ background: s.color }} />
                {formatNumber(bars[hovered].values[j])} {s.label}
              </div>
            ))}
            {onPick && pickHint && <div className="sparkline__tip-time">{pickHint}</div>}
          </div>,
          document.body,
        )}
    </div>
  );
}

/** The chart's legend: what each colour counts, and how many in all. */
export function BarLegend({ segments, totals }: { segments: BarSegment[]; totals: number[] }) {
  return (
    <div className="stacked-bars__legend">
      {segments.map((s, i) => (
        <span key={s.label}>
          <span className="stacked-bars__swatch" style={{ background: s.color, boxShadow: s.outline ? "inset 0 0 0 1px var(--ink)" : undefined }} />
          <span className="muted">{s.label}</span>
          <span className="mono">{totals[i].toLocaleString()}</span>
        </span>
      ))}
    </div>
  );
}
