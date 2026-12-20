// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Integration detail — Graph + Inspector (variant B from the Conduit
// handoff). Left column: the integration's flow graph (React Flow)
// with per-node error badges + a traffic chart underneath + the
// error-attribution breakdown. Right rail: ServiceInspector for the
// currently-selected service.
//
// Configuration (matchers, delete, etc.) lives in a collapsible
// "configuration" disclosure below the primary content so the page
// opens on the operational view the handoff calls for, rather than
// the admin form.

import { useEffect, useMemo, useState } from "react";
import { useCanOpenServices } from "../lib/useNavigationReach";
import { Link, useSearchParams } from "react-router-dom";
import { api } from "../api/client";
import ErrorBreakdown from "../components/ErrorBreakdown";
import IntegrationTraffic from "../components/IntegrationTraffic";
import IntegrationServicesGuide from "../components/IntegrationServicesGuide";
import ServiceFlowPanel from "../components/ServiceFlowPanel";
import type {
  FlowResponse,
  IntegrationDetail,
} from "../api/types";
import { formatNumber } from "../lib/format";
import { FAILED_MESSAGES_QUERY } from "../lib/messageFilterUrl";
import { useIntegrationPage } from "../lib/integrationPage";
import { usePageTitle } from "../lib/usePageTitle";
import { traceStatesByService, traceSummaryLine } from "../lib/traceNodeVisual";
import { useTimeWindow } from "../lib/useTimeWindow";
import { useAutoRefresh } from "../lib/autoRefresh";

export default function IntegrationDetailPage() {
  // The layout reads the integration (and keeps it fresh) and draws the
  // header and the tabs; this tab reads its flow.
  const { id, detail: data } = useIntegrationPage();
  // ?trace=<id> projects one message onto the flow graph (issue #15).
  // It lives in the URL rather than in component state so the answer can
  // be pasted into a ticket and reopened exactly as it was seen.
  const [searchParams, setSearchParams] = useSearchParams();
  const traceParam = (searchParams.get("trace") ?? "").trim();
  // ?traffic=1 opens the traffic over time under the tiles; in the URL so
  // the view can be shared and survives a change of window.
  const trafficOpen = searchParams.get("traffic") === "1";
  const toggleTraffic = () =>
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        if (trafficOpen) next.delete("traffic");
        else next.set("traffic", "1");
        return next;
      },
      { replace: true },
    );
  const [windowVal] = useTimeWindow();
  // Where a tile leads: the tab that lists what it counts, over the window
  // it was counted in. An address with ?range= is not remembered by the
  // app, so without it the list could be another window's.
  const tileHref = (tab: string) =>
    `/integrations/${encodeURIComponent(id)}/${tab}${tab.includes("?") ? "&" : "?"}range=${encodeURIComponent(windowVal)}`;
  const [flow, setFlow] = useState<FlowResponse | null>(null);
  // Set by the "show historical shape" button. Kept in state rather than
  // fetched inline so a refresh keeps showing what the reader asked for,
  // and reset when the window changes - a new window is a new question.
  const [showHistorical, setShowHistorical] = useState(false);
  useEffect(() => {
    setShowHistorical(false);
  }, [windowVal]);
  // Currently-delayed message count for the metric strip. Polled
  // every 30s so the dashboard tile reflects what's actually open
  // right now, not a stale snapshot from page load. Distinct from
  // `error_message_count` — a delayed trace hasn't failed, it just
  // hasn't delivered within its SLA.
  const [delayedCount, setDelayedCount] = useState<number | null>(null);

  // Inspector state — the currently-selected service in the flow.
  const [selectedService, setSelectedService] = useState<string | null>(null);
  // Whether a service page is reachable for this reader at all.
  const canOpenServices = useCanOpenServices();

  // Per-service state for the projected message, indexed for the graph.
  const traceStates = useMemo(
    () => traceStatesByService(flow?.trace?.nodes),
    [flow?.trace?.nodes],
  );

  // quiet: an auto-refresh of the same view; a failed read keeps what is
  // on screen rather than blanking it.
  const refresh = (quiet = false) => {
    api
      // ?trace= projects one message onto the graph (issue #15). Read
      // from the URL so the view is linkable straight into a ticket.
      //
      // No historical fill on the automatic load: it is a self-join over
      // ninety days, and the panel offers it as a button when the window
      // turns out to be empty.
      .integrationFlow(id, windowVal, traceParam || undefined, showHistorical)
      .then(setFlow)
      .catch(() => !quiet && setFlow(null));
  };

  // showHistorical belongs here: the flag is read inside refresh, so
  // without it the button set state and nothing refetched - a control
  // that looked live and did nothing.
  // refresh is redefined on every render; listing it would refetch on
  // every render.
  // eslint-disable-next-line react-hooks/exhaustive-deps
  useEffect(() => refresh(), [id, windowVal, traceParam, showHistorical]);
  // Live state: re-read the flow on the shared cadence (the layout
  // re-reads the integration).
  const tick = useAutoRefresh();
  useEffect(() => {
    if (tick > 0) refresh(true);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tick]);

  // Delayed-count tile: counts currently-firing trace-completion
  // alert instances on this integration, on the shared refresh cadence.
  useEffect(() => {
    if (!id) return;
    let cancelled = false;
    const load = () =>
      api
        .listCompletionFirings(id)
        .then((r) => {
          if (cancelled) return;
          const open = r.firings.filter(
            (f) => f.state === "firing" && !f.handled_at,
          ).length;
          setDelayedCount(open);
        })
        .catch(() => {
          if (!cancelled) setDelayedCount(null);
        });
    load();
    return () => {
      cancelled = true;
    };
  }, [id, tick]);

  usePageTitle(data.integration.name);

  const stats = useMemo(() => deriveStats(data), [data]);

  // First-run state: the integration matches no services this window AND
  // the flow has no historical nodes either — i.e. nothing has ever
  // flowed through it. Show the onboarding guide instead of an empty
  // graph + inspector.
  const showOnboarding =
    !!data &&
    stats.serviceCount === 0 &&
    flow !== null &&
    flow.nodes.length === 0;

  return (
    <div className="flex flex-col gap-6">
      {data && (
        <>
          {/* Metric strip */}
          <div className="grid grid-cols-2 gap-3 md:grid-cols-6">
            <MetricTile
              label="traffic (window)"
              value={formatNumber(stats.traces)}
              onToggle={toggleTraffic}
              expanded={trafficOpen}
              controls="integration-traffic"
              title={trafficOpen ? "Hide the traffic over time" : "Show the traffic over time"}
            />
            <MetricTile
              label="success"
              value={`${stats.successPct.toFixed(1)}%`}
              tone={
                stats.successPct >= 99
                  ? "ok"
                  : stats.successPct >= 95
                    ? "warn"
                    : "err"
              }
            />
            <MetricTile
              label="failed messages"
              value={formatNumber(stats.errors)}
              tone={stats.errors > 0 ? "err" : "default"}
              to={
                stats.errors > 0
                  ? tileHref(`messages${FAILED_MESSAGES_QUERY}`)
                  : undefined
              }
              title={
                stats.errors > 0
                  ? "See the failed messages on the Messages tab"
                  : undefined
              }
            />
            <MetricTile
              label="delayed (open)"
              value={delayedCount === null ? "—" : formatNumber(delayedCount)}
              tone={delayedCount && delayedCount > 0 ? "warn" : "default"}
              to={tileHref("messages?delayed=1")}
              title="View delayed messages on the Messages tab"
            />
            {/* Dropped for a reader who cannot open a service (issue
                #32). It counts things they are refused, and a number
                alone still describes an estate — it is the last place
                on this page that said anything about services. */}
            {canOpenServices && (
              <MetricTile
                label="services"
                value={String(stats.serviceCount)}
                to={tileHref("services")}
                title="See the services on the Services tab"
              />
            )}
            <MetricTile
              label="unhealthy"
              value={formatNumber(stats.unhealthy)}
              tone={stats.unhealthy > 0 ? "err" : "default"}
              to={
                stats.unhealthy > 0
                  ? tileHref("errors")
                  : undefined
              }
              title={
                stats.unhealthy > 0
                  ? "See the failing health checks on the Errors tab"
                  : undefined
              }
            />
          </div>

          {trafficOpen && <IntegrationTraffic integrationId={id} />}

          {/* Onboarding: a freshly-created integration has no services
              until matching telemetry arrives. Guide the user to send
              data + add matchers instead of showing an empty flow graph.
              Gated on an empty flow too, so an established-but-quiet
              integration (no traffic this window, but historical services)
              still shows its graph rather than the first-run guide. */}
          {showOnboarding && (
            <section
              className="rounded-lg border bg-surface-2"
              style={{ borderColor: "var(--border)" }}
            >
              <IntegrationServicesGuide integrationId={id} />
            </section>
          )}

          {/* Error breakdown — moved up here, directly below the stats, so
              what's wrong on this integration reads before the flow graph.
              User-defined metadata now lives on its own Metadata tab. */}
          {/* Single column once the inspector is gone (issue #32): the
              two-column grid would otherwise reserve 360px for a panel
              that never renders, leaving the page looking like something
              failed to load rather than like something was not offered. */}
          {!showOnboarding && (
            <section
              className="rounded-lg border bg-surface-2 p-4"
              style={{ borderColor: "var(--border)" }}
            >
              <ErrorBreakdown
                integrationId={id}
                services={data.services ?? []}
                onJumpToService={(name) => setSelectedService(name)}
                window={windowVal}
              />
            </section>
          )}

          {/* Graph on the left, inspector on the right. Hidden in the
              first-run onboarding state, where the guide above replaces the
              (empty) graph, and for a reader who cannot open a service (issue
              #32): every node leads somewhere they are refused. Their
              integration's own story is on the tabs beside this one. */}
          {!showOnboarding && canOpenServices && (
            <ServiceFlowPanel
              detail={data}
              flow={flow}
              window={windowVal}
              onShowHistorical={() => setShowHistorical(true)}
              selected={selectedService}
              onSelect={setSelectedService}
              traceStates={traceStates}
            >
              {flow?.trace && (
                // The answer, in a sentence, above the picture. The
                // graph shows it too, but an operator mid-incident
                // should not have to read a diagram to get it.
                <div
                  className="alert"
                  role="status"
                  style={{
                    margin: "12px 16px 0",
                    display: "flex",
                    alignItems: "baseline",
                    gap: 10,
                    flexWrap: "wrap",
                  }}
                >
                  <span style={{ flex: 1, minWidth: 240 }}>
                    {traceSummaryLine(
                      flow.trace.last_reached,
                      flow.trace.nodes,
                    )}
                  </span>
                  <Link
                    className="btn btn--sm"
                    to={`/traces/${encodeURIComponent(flow.trace.trace_id)}`}
                  >
                    Open trace
                  </Link>
                  <button
                    type="button"
                    className="btn btn--sm"
                    onClick={() => {
                      setSearchParams(
                        (prev) => {
                          const next = new URLSearchParams(prev);
                          next.delete("trace");
                          return next;
                        },
                        { replace: true },
                      );
                    }}
                  >
                    Clear
                  </button>
                </div>
              )}
              {flow?.trace_outside_window && (
                // Said rather than silently corrected: widening the
                // range would change every count on the page under a
                // reader who only asked about one message.
                <div className="alert" style={{ margin: "12px 16px 0" }}>
                  This message ran outside the selected time range. Its
                  path is correct, but the per-service counts describe a
                  period it was not part of.
                </div>
              )}
              {flow?.trace &&
                flow.trace.spans_outside_integration > 0 && (
                  <div
                    className="muted"
                    style={{ margin: "8px 16px 0", fontSize: 12 }}
                  >
                    {flow.trace.spans_outside_integration} of this
                    message's spans belong to services outside this
                    integration and are not drawn here.
                  </div>
                )}
            </ServiceFlowPanel>
          )}

          {/* The services list lives on the Services tab and matcher
              configuration on the Settings tab — the Overview stays the
              operational view. */}
        </>
      )}

    </div>
  );
}

interface MetricTileProps {
  label: string;
  value: string;
  tone?: "default" | "ok" | "warn" | "err";
  // When set, the tile becomes a link (e.g. the delayed tile → the
  // list of delayed traces) with a hover affordance.
  to?: string;
  title?: string;
  // When set, the tile is a button that opens more about its number
  // below the strip; controls is that section's id.
  onToggle?: () => void;
  expanded?: boolean;
  controls?: string;
}

function MetricTile({
  label,
  value,
  tone = "default",
  to,
  title,
  onToggle,
  expanded,
  controls,
}: MetricTileProps) {
  const color = {
    default: "var(--ink)",
    ok: "var(--ok)",
    warn: "var(--warn)",
    err: "var(--err)",
  }[tone];
  const inner = (
    <>
      <div className="text-[10px] uppercase tracking-wide text-muted">
        {label}
      </div>
      <div
        className="mt-1 text-xl font-semibold tabular-nums"
        style={{ color }}
      >
        {value}
      </div>
    </>
  );
  if (onToggle) {
    return (
      <button
        type="button"
        onClick={onToggle}
        aria-expanded={expanded}
        aria-controls={expanded ? controls : undefined}
        title={title}
        className="relative block rounded-md border bg-surface-2 p-3 text-left transition-colors hover:border-border-strong"
        style={{ borderColor: expanded ? "var(--primary)" : "var(--border)" }}
      >
        {inner}
        <span aria-hidden className="absolute right-3 top-2 text-xs text-muted">
          {expanded ? "▴" : "▾"}
        </span>
      </button>
    );
  }
  if (to) {
    return (
      <Link
        to={to}
        title={title}
        className="block rounded-md border bg-surface-2 p-3 transition-colors hover:border-border-strong"
        style={{ borderColor: "var(--border)" }}
      >
        {inner}
      </Link>
    );
  }
  return (
    <div
      className="rounded-md border bg-surface-2 p-3"
      style={{ borderColor: "var(--border)" }}
    >
      {inner}
    </div>
  );
}

interface DerivedStats {
  traces: number;
  errors: number;
  delayed: number;
  successPct: number;
  serviceCount: number;
  unhealthy: number;
}

function deriveStats(data: IntegrationDetail | null): DerivedStats {
  if (!data)
    return {
      traces: 0,
      errors: 0,
      delayed: 0,
      successPct: 100,
      serviceCount: 0,
      unhealthy: 0,
    };
  // Prefer the backend's integration-level distinct counts (a trace that
  // spans two of the integration's services is counted once). Fall back
  // to summing per-service counts only if the field is absent (older API).
  const traces =
    data.message_count ??
    (data.services ?? []).reduce((acc, s) => acc + s.trace_count, 0);
  const errors =
    data.error_message_count ??
    (data.services ?? []).reduce((acc, s) => acc + s.error_trace_count, 0);
  // Window-scoped delayed count (a missed-SLA failure, disjoint from
  // errors). This is consistent with the trace/error counts' window —
  // unlike the sticky "delayed (open)" firings tile, which is the
  // evaluator's lookback window.
  const delayed = data.delayed_message_count ?? 0;
  const successPct =
    traces > 0 ? (Math.max(0, traces - errors - delayed) / traces) * 100 : 100;
  const unhealthy = (data.services ?? []).filter(
    (s) => s.status === "errors" || s.status === "unhealthy",
  ).length;
  return {
    traces,
    errors,
    delayed,
    successPct,
    serviceCount: (data.services ?? []).length,
    unhealthy,
  };
}
