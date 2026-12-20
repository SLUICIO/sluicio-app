// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The volume histogram: log volume over the window, coloured by severity
// (info → warn → err → fatal, bottom to top). Drag across it to select a
// sub-range, which refines the page time window. A context widget: the
// rows live below.

import { useMemo } from "react";
import type { LogVolumeResponse } from "../../api/types";
import { fillBuckets } from "../../lib/fillBuckets";
import StackedBars, { BarLegend, type BarSegment } from "../primitives/StackedBars";

const SEVERITIES: BarSegment[] = [
  { label: "info", color: "var(--info-fill)" },
  { label: "warn", color: "var(--warn)" },
  { label: "error", color: "var(--err)" },
  { label: "fatal", color: "var(--err)", outline: true },
];

export default function VolumeHistogram({
  data,
  loading,
  onBrush,
}: {
  data: LogVolumeResponse | null;
  loading?: boolean;
  onBrush?: (fromISO: string, toISO: string) => void;
}) {
  const bars = useMemo(
    () =>
      data
        ? fillBuckets(
            data.buckets.map((b) => ({ start: b.start, values: [b.info, b.warn, b.err, b.fatal] })),
            data.step_seconds,
            data.window,
            (start) => ({ start, values: [0, 0, 0, 0] }),
          )
        : [],
    [data],
  );
  const totals = SEVERITIES.map((_, i) => bars.reduce((a, b) => a + b.values[i], 0));
  const all = totals.reduce((a, v) => a + v, 0);

  return (
    <div className="card" style={{ padding: "10px 14px 6px" }}>
      <div style={{ display: "flex", alignItems: "baseline", justifyContent: "space-between", flexWrap: "wrap", gap: 8 }}>
        <div>
          <strong>{all.toLocaleString()}</strong>{" "}
          <span className="muted" style={{ fontSize: 12 }}>events</span>{" "}
          {data && (
            <span className="mono" style={{ fontSize: 11, color: "var(--muted)" }}>
              · {data.step_seconds}s buckets
            </span>
          )}
        </div>
        <BarLegend segments={SEVERITIES} totals={totals} />
      </div>
      {loading && bars.length === 0 ? (
        <div className="placeholder" style={{ height: 60, margin: "6px 0" }}>Loading volume…</div>
      ) : bars.length === 0 ? (
        <div className="placeholder" style={{ height: 60, margin: "6px 0" }}>No volume in this window.</div>
      ) : (
        <StackedBars
          bars={bars}
          stepSeconds={data!.step_seconds}
          segments={SEVERITIES}
          label={`Log volume over time: ${all.toLocaleString()} events`}
          onBrush={onBrush}
        />
      )}
    </div>
  );
}
