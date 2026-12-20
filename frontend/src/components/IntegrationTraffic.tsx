// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// An integration's traffic over time: what the Traffic tile says in one
// number, spread over the window, with the failed messages marked. Opened
// from that tile.

import { useEffect, useState } from "react";
import { useNavigate } from "react-router-dom";
import { api } from "../api/client";
import type { IntegrationTrafficResponse } from "../api/types";
import { envQuery, useEnvironmentChoice } from "../lib/activeEnvironment";
import { useAutoRefresh } from "../lib/autoRefresh";
import { useTimeWindow } from "../lib/useTimeWindow";
import StackedBars, { BarLegend, type BarSegment } from "./primitives/StackedBars";

const SEGMENTS: BarSegment[] = [
  { label: "ok", color: "var(--primary)" },
  { label: "failed", color: "var(--err)" },
];

export default function IntegrationTraffic({ integrationId }: { integrationId: string }) {
  const [windowVal, setWindow] = useTimeWindow();
  const navigate = useNavigate();
  const { envs } = useEnvironmentChoice();
  const tick = useAutoRefresh();
  // With the window it was read for: never one window's bars under another.
  const [read, setRead] = useState<{ window: string; data: IntegrationTrafficResponse } | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;
    api
      .integrationTraffic(integrationId, windowVal)
      .then((data) => {
        if (cancelled) return;
        setRead({ window: windowVal, data });
        setError(null);
      })
      .catch((e) => !cancelled && setError(String((e as Error).message ?? e)));
    return () => {
      cancelled = true;
    };
  }, [integrationId, windowVal, tick]);

  const env = envQuery(envs);
  const data = read?.window === windowVal ? read.data : null;
  const bars = (data?.buckets ?? []).map((b) => ({
    start: b.start,
    values: [Math.max(0, b.messages - b.failed), b.failed],
  }));

  return (
    <section
      id="integration-traffic"
      className="rounded-lg border bg-surface-2"
      style={{ borderColor: "var(--border)" }}
    >
      <div className="flex flex-wrap items-start justify-between gap-4 border-b border-border px-4 py-3">
        <div>
          <h2 className="text-base font-semibold">Traffic over time</h2>
          <p className="text-xs text-muted mt-1">
            Click a bar to see its messages, or drag across several to zoom in on that period.
          </p>
        </div>
        {data && (
          <BarLegend segments={SEGMENTS} totals={[Math.max(0, data.messages - data.failed), data.failed]} />
        )}
      </div>
      <div className="p-4">
        {error && !data ? (
          <div className="alert alert--error" style={{ margin: 0 }}>Failed to load the traffic: {error}</div>
        ) : !data ? (
          <div className="placeholder" style={{ margin: 0, height: 140 }}>Loading traffic…</div>
        ) : data.messages === 0 ? (
          <div className="placeholder" style={{ margin: 0 }}>No messages in this window.</div>
        ) : (
          <StackedBars
            bars={bars}
            stepSeconds={data.step_seconds}
            segments={SEGMENTS}
            height={130}
            label={`Traffic over time: ${data.messages.toLocaleString()} messages, ${data.failed.toLocaleString()} failed`}
            onBrush={(from, to) => setWindow(`${from}/${to}`)}
            onPick={(from, to) =>
              navigate(
                `/integrations/${encodeURIComponent(integrationId)}/messages${env}${env ? "&" : "?"}range=${encodeURIComponent(`${from}/${to}`)}`,
              )
            }
            pickHint="Click to see the messages"
          />
        )}
      </div>
    </section>
  );
}
