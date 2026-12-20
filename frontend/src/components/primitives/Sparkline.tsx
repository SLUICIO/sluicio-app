// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Sparkline — minimal line chart suitable for dashboard cards.
// Accepts an array of numbers or undefined; renders a deterministic
// pseudo-random shape when data is missing so cards don't go blank
// before the API has loaded (the seed comes from the parent).
//
// Given where its buckets fall in time (start, stepSeconds) it answers the
// pointer: the hovered line names the bucket's time and value, and every
// sparkline under the same SparklineCursorContext marks that time too.

import { useRef, useState } from "react";
import { createPortal } from "react-dom";
import { formatNumber } from "../../lib/format";
import { bucketAt, formatBucket, useSparklineCursor } from "../../lib/sparklineCursor";

interface Props {
  data?: number[];
  seed?: number;
  // `width` defines the path coordinate space (the SVG viewBox). When
  // `stretch` is false (the default) it is also the rendered pixel
  // width. When `stretch` is true the SVG element fills its parent's
  // width via CSS while the path math stays inside this coordinate
  // space, so the line keeps its proportions but scales to any card.
  width?: number;
  height?: number;
  className?: string;
  tone?: "default" | "ok" | "warn" | "err" | "muted";
  showDots?: boolean;
  // Stretch the rendered SVG to 100% of its parent's width. Use this
  // on cards whose width is decided by a responsive grid (e.g. the
  // dashboard) so the sparkline doesn't end mid-card.
  stretch?: boolean;
  // Where the buckets fall: data[i] counts from start + i*stepSeconds.
  // Without both the line is a picture and ignores the pointer.
  start?: string;
  stepSeconds?: number;
  // What a value counts, after the number in the hover ("12 messages").
  unit?: string;
  // Writes the number in the hover itself, for a value that is not a count
  // (a duration, a share). i is the bucket.
  format?: (value: number, i: number) => string;
}

const TONE_COLOR: Record<NonNullable<Props["tone"]>, string> = {
  default: "var(--primary)",
  ok: "var(--ok)",
  warn: "var(--warn)",
  err: "var(--err)",
  muted: "var(--muted)",
};

export default function Sparkline({
  data,
  seed = 1,
  width = 160,
  height = 40,
  className,
  tone = "default",
  showDots = false,
  stretch = false,
  start,
  stepSeconds,
  unit,
  format,
}: Props) {
  const [cursor, at] = useSparklineCursor();
  const box = useRef<HTMLDivElement>(null);
  const [hovered, setHovered] = useState(false);
  const values = data && data.length > 0 ? data : pseudo(seed, 24);
  const max = Math.max(...values, 0.0001);
  const min = Math.min(...values, 0);
  const range = max - min || 1;
  const stepX = values.length > 1 ? width / (values.length - 1) : width;

  const points = values.map((v, i) => {
    const x = i * stepX;
    const y = height - 3 - ((v - min) / range) * (height - 6);
    return [x, y] as const;
  });

  const d = points
    .map((p, i) => (i === 0 ? `M ${p[0]} ${p[1]}` : `L ${p[0]} ${p[1]}`))
    .join(" ");

  const area = `${d} L ${width} ${height} L 0 ${height} Z`;
  const color = TONE_COLOR[tone];

  const startMs = start ? Date.parse(start) : NaN;
  const timed =
    data !== undefined && data.length > 0 && Number.isFinite(startMs) && stepSeconds !== undefined && stepSeconds > 0;

  const svg = (
    <svg
      // When stretch is on, let CSS pick the rendered width so the SVG
      // fills its container; the viewBox keeps the path math intact and
      // preserveAspectRatio defaults to xMidYMid meet, which we don't
      // want — set it to none so the line spans edge-to-edge.
      width={stretch ? "100%" : width}
      height={height}
      viewBox={`0 0 ${width} ${height}`}
      preserveAspectRatio={stretch ? "none" : "xMidYMid meet"}
      className={className}
      style={{
        display: "block",
        overflow: "visible",
        ...(stretch ? { width: "100%" } : {}),
      }}
      aria-hidden
    >
      <path d={area} fill={color} opacity={0.12} />
      <path
        d={d}
        fill="none"
        stroke={color}
        strokeWidth={1.5}
        strokeLinecap="round"
        strokeLinejoin="round"
        // Keep a consistent pixel-thickness stroke even when the SVG is
        // stretched horizontally (preserveAspectRatio="none" would
        // otherwise scale the stroke non-uniformly and the line would
        // look chunky in wide cards).
        vectorEffect="non-scaling-stroke"
      />
      {showDots &&
        points.map((p, i) => (
          <circle key={i} cx={p[0]} cy={p[1]} r={1.5} fill={color} />
        ))}
    </svg>
  );
  if (!timed) return svg;

  const series = { start: startMs, step: stepSeconds * 1000, values };
  const i = at === null ? null : bucketAt(series, at);
  // Percent of the width, so the marker stays put on a stretched line
  // (an SVG circle would be drawn as an ellipse there).
  const x = i === null ? 0 : values.length > 1 ? (i / (values.length - 1)) * 100 : 0;
  const rect = hovered && i !== null ? box.current?.getBoundingClientRect() : undefined;

  const onMouseMove = (e: React.MouseEvent<HTMLDivElement>) => {
    const r = e.currentTarget.getBoundingClientRect();
    if (r.width <= 0) return;
    const frac = Math.min(1, Math.max(0, (e.clientX - r.left) / r.width));
    const n = Math.round(frac * (values.length - 1));
    setHovered(true);
    cursor.set(series.start + n * series.step);
  };
  const onMouseLeave = () => {
    setHovered(false);
    cursor.set(null);
  };

  return (
    <div
      ref={box}
      className={stretch ? "sparkline sparkline--stretch" : "sparkline"}
      style={stretch ? undefined : { width }}
      onMouseMove={onMouseMove}
      onMouseLeave={onMouseLeave}
    >
      {svg}
      {i !== null && (
        <>
          <span className="sparkline__marker" style={{ left: `${x}%` }} />
          <span
            className="sparkline__dot"
            style={{ left: `${x}%`, top: points[i][1], background: color }}
          />
        </>
      )}
      {rect &&
        i !== null &&
        createPortal(
          <div
            className="sparkline__tip"
            role="tooltip"
            style={{ left: rect.left + (rect.width * x) / 100, top: rect.top - 6 }}
          >
            <div className="sparkline__tip-time">{formatBucket(series.start + i * series.step, series.step)}</div>
            <div className="sparkline__tip-value">
              <span className="sparkline__tip-swatch" style={{ background: color }} />
              {format ? format(values[i], i) : formatNumber(values[i])}
              {unit ? ` ${unit}` : ""}
            </div>
          </div>,
          document.body,
        )}
    </div>
  );
}

function pseudo(seed: number, n: number): number[] {
  const out: number[] = [];
  for (let i = 0; i < n; i++) {
    const v =
      Math.sin(seed * 9.7 + i * 1.3) * 0.5 +
      Math.cos(seed * 2.1 + i * 0.7) * 0.5 +
      1.2;
    out.push(Math.max(0.1, v));
  }
  return out;
}
