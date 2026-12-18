// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Message trace — variant A (Path + waterfall) by default, with a
// right-side error panel (variant C) when the trace has at least
// one error span. The wireframe header carries id, integration,
// received timestamp, hop count, total duration, and a status pip.

import { useEffect, useMemo, useState } from "react";
import ServiceRef from "../components/ServiceRef";
import { useCanOpenServices } from "../lib/useNavigationReach";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { api } from "../api/client";
import IntegrationFlow from "../components/IntegrationFlow";
import SpanGraph from "../components/SpanGraph";
import MessageChain from "../components/MessageChain";
import TraceErrorPanel from "../components/TraceErrorPanel";
import SpanEvents, { exceptionOf } from "../components/SpanEvents";
import { SpanSchemaInfo } from "../components/MessageSchemaCell";
import { SpanPayloadLinks } from "../components/PayloadLinkCell";
import TraceWaterfall from "../components/TraceWaterfall";
import TraceTrimPanel from "../components/traces/TraceTrimPanel";
import { KVTable, StatusPip, attributeRows } from "../components/primitives";
import type {
  LogEntry,
  SpanSummary,
  TraceCompletionFiring,
  TraceDetailResponse,
} from "../api/types";
import { formatDateTime, formatDurationMs } from "../lib/format";
import { pickKeyEntries, useKeyAttributes } from "../lib/keyAttributes";
import { usePageTitle } from "../lib/usePageTitle";
import { useBreadcrumbTrail, type Crumb } from "../lib/breadcrumb";
import { flowFromSpans } from "../lib/serviceFlow";
import TraceNotFound from "../components/TraceNotFound";
import { isMissingTrace, retentionDaysOf } from "../lib/missingTrace";

interface Range {
  start: number;
  end: number;
}

// sectionLabelFor names the place a ?from= path points at, for the
// breadcrumb's origin crumb. Mirrors AppShell's section names.
function sectionLabelFor(p: string): string {
  if (p.startsWith("/logs")) return "Logs";
  if (p.startsWith("/search")) return "Messages";
  if (p.startsWith("/stuck")) return "Errors";
  if (p.startsWith("/integrations")) return "Integrations";
  if (p.startsWith("/services")) return "Services";
  if (p.startsWith("/systems")) return "Systems";
  if (p.startsWith("/alerts")) return "Alerts";
  if (p.startsWith("/metrics")) return "Metrics";
  if (p.startsWith("/maps")) return "Maps";
  if (p.startsWith("/topology")) return "Topology";
  if (p === "/" || p.startsWith("/health")) return "Dashboard";
  return "Back";
}

function traceRange(spans: SpanSummary[]): Range {
  let start = Infinity;
  let end = -Infinity;
  spans.forEach((s) => {
    const t = new Date(s.timestamp).getTime();
    if (t < start) start = t;
    const e = t + s.duration_ms;
    if (e > end) end = e;
  });
  if (!isFinite(start) || !isFinite(end) || end <= start) {
    return { start: 0, end: 1 };
  }
  return { start, end };
}

const DETAILS_OPEN_KEY = "sluicio.trace.detailsOpen";

function useIsWide(): boolean {
  const query = "(min-width: 1024px)";
  const [wide, setWide] = useState(() => typeof window !== "undefined" && window.matchMedia?.(query).matches === true);
  useEffect(() => {
    const mq = window.matchMedia?.(query);
    if (!mq) return;
    const on = () => setWide(mq.matches);
    mq.addEventListener("change", on);
    return () => mq.removeEventListener("change", on);
  }, []);
  return wide;
}

export default function TraceDetail() {
  const { traceId = "" } = useParams();
  const navigate = useNavigate();
  // ?integration=<uuid> - when present, the trace shows only that
  // integration's spans, and its status is scoped to that integration.
  // A trace can participate in many integrations; one being late
  // doesn't make it late everywhere.
  const [searchParams] = useSearchParams();
  const integrationContextId = searchParams.get("integration") ?? undefined;
  const spanParam = searchParams.get("span") ?? undefined;
  // When the log that linked here was written, so a missing trace can
  // say it has most likely expired.
  const seenParam = searchParams.get("seen") ?? undefined;
  // ?from=<path> — the in-app page (path + query) the user opened this
  // trace from, forwarded by the TraceDrawer's "open full view" and the
  // list pages' trace links. Drives the breadcrumb so the trail reads
  // e.g. "Logs / Trace ab12…" and links back to the exact filtered
  // list. Only same-app absolute paths are accepted.
  const fromRaw = searchParams.get("from");
  const fromPath =
    fromRaw && fromRaw.startsWith("/") && !fromRaw.startsWith("//") ? fromRaw : null;
  usePageTitle(traceId ? `Trace · ${traceId.slice(0, 12)}` : "Trace");
  const [data, setData] = useState<TraceDetailResponse | null>(null);
  const [error, setError] = useState<string | null>(null);
  // Set when the trace has no spans here; how long traces are kept.
  const [missing, setMissing] = useState<{ retentionDays?: number } | null>(null);
  const [loading, setLoading] = useState(true);
  const [selectedSpan, setSelectedSpan] = useState<string | null>(null);
  // The span details rail: folded by default, and remembered per browser
  // once the reader unfolds it, so it does not have to be opened again
  // on every trace.
  const [detailsOpen, setDetailsOpenState] = useState<boolean>(() => {
    try {
      return window.localStorage.getItem(DETAILS_OPEN_KEY) === "1";
    } catch {
      return false;
    }
  });
  const setDetailsOpen = (open: boolean) => {
    setDetailsOpenState(open);
    try {
      window.localStorage.setItem(DETAILS_OPEN_KEY, open ? "1" : "0");
    } catch {
      // Storage unavailable: the choice lasts for this page only.
    }
  };
  // Side by side only from the lg breakpoint; below it the details stack
  // under the page and there is no width to save by folding them.
  const isWide = useIsWide();
  // Which view of the trace is on screen.
  //
  // Steps leads, because it answers the question people arrive with:
  // what happened to my message. The service flow answers which services
  // it crossed, which the reader usually already knows -- they clicked
  // through from one. The service view stays one click away rather than
  // being removed; it is the better picture when a trace spans many
  // services and you care about the boundaries rather than the steps.
  // Chain is a third view rather than an expansion of Steps, because it
  // answers a question about a different unit: Steps is about THIS
  // message, Chain is about the sequence it belongs to.
  const [traceView, setTraceView] = useState<"services" | "steps" | "chain">("steps");
  // Whether a service page is reachable at all for this reader.
  const canOpenServices = useCanOpenServices();
  useEffect(() => {
    // If the view was restored from a link or a previous session and the
    // reader cannot open services, fall back rather than rendering a tab
    // that is no longer offered.
    if (!canOpenServices && traceView === "services") setTraceView("steps");
  }, [canOpenServices, traceView]);
  const graphView = traceView === "steps";
  const [integrationContextName, setIntegrationContextName] = useState<string | null>(null);
  const [trimOpen, setTrimOpen] = useState(false);
  const keyAttrs = useKeyAttributes();

  // Look up the integration's display name so the header can say
  // "as part of <name>" rather than a bare UUID.
  useEffect(() => {
    if (!integrationContextId) {
      setIntegrationContextName(null);
      return;
    }
    let cancelled = false;
    api
      .getIntegration(integrationContextId)
      .then((d) => {
        if (!cancelled) setIntegrationContextName(d.integration.name);
      })
      .catch(() => {
        /* fall through to UUID display on failure */
      });
    return () => {
      cancelled = true;
    };
  }, [integrationContextId]);

  useEffect(() => {
    setLoading(true);
    setError(null);
    setMissing(null);
    api
      .traceDetail(traceId, integrationContextId)
      .then((d) => {
        setData(d);
        // ?span= is set when arriving from the drawer's "open full
        // view", so the span the user was already reading stays
        // selected across the step up.
        //
        // Only honoured when the id is really in this trace, and NOT
        // via pickInitialSpan: its fallbacks are wrong here. A stale or
        // hand-edited param would then select the first error span, and
        // the user would read someone else's span believing it was the
        // one they linked to. Selecting nothing is the honest answer.
        if (spanParam && d.spans.some((sp) => sp.span_id === spanParam)) {
          setSelectedSpan(spanParam);
        }
      })
      .catch((e) => {
        if (isMissingTrace(e)) setMissing({ retentionDays: retentionDaysOf(e) });
        else setError(String(e.message ?? e));
      })
      .finally(() => setLoading(false));
  }, [traceId, spanParam, integrationContextId]);

  // Breadcrumb: origin first, then (when in an integration context)
  // the integration, then this trace. Without any context the default
  // URL-derived trail ("Trace / <id>") stands.
  const shortId = traceId.length > 12 ? `${traceId.slice(0, 12)}…` : traceId;
  const trail = useMemo<Crumb[] | null>(() => {
    if (!fromPath && !integrationContextId) return null;
    const crumbs: Crumb[] = [];
    if (integrationContextId) {
      crumbs.push({ label: "Integrations", to: "/integrations" });
      crumbs.push({
        label: integrationContextName ?? "Integration",
        // The integration crumb returns to the exact list (messages,
        // errors, logs tab…) when we know it, else the overview.
        to: fromPath ?? `/integrations/${integrationContextId}`,
      });
    } else if (fromPath) {
      crumbs.push({ label: sectionLabelFor(fromPath), to: fromPath });
    }
    crumbs.push({ label: `Trace ${shortId}` });
    return crumbs;
  }, [fromPath, integrationContextId, integrationContextName, shortId]);
  useBreadcrumbTrail(trail);

  // Trace-completion firings on THIS trace. A warning-severity rule
  // flips the header pip to warn; critical flips it to err (same as
  // a real error span). Sticky-delayed: once a trace breaches its
  // SLA, it stays delayed even after the closing span lands — so
  // the pip stays loud until someone acknowledges or the firing
  // resolves manually.
  const [firings, setFirings] = useState<TraceCompletionFiring[]>([]);
  useEffect(() => {
    if (!traceId) return;
    let cancelled = false;
    const load = () =>
      api
        .listCompletionFiringsForTrace(traceId)
        .then((r) => {
          if (!cancelled) setFirings(r.firings);
        })
        .catch(() => {
          /* silent — pip just falls back to span-based status */
        });
    load();
    const t = window.setInterval(load, 30000);
    return () => {
      cancelled = true;
      window.clearInterval(t);
    };
  }, [traceId]);

  const range = useMemo(() => traceRange(data?.spans ?? []), [data]);
  const totalMs = range.end - range.start;

  const flow = useMemo(
    () => (data ? flowFromSpans(data.spans) : { nodes: [], edges: [] }),
    [data],
  );

  // For the flow graph: highlight the path the message took.
  const { pathNodes, pathEdges } = useMemo(() => {
    if (!data) return { pathNodes: new Set<string>(), pathEdges: new Set<string>() };
    const nodes = new Set<string>();
    const edges = new Set<string>();
    const byId = new Map(data.spans.map((s) => [s.span_id, s]));
    data.spans.forEach((s) => {
      nodes.add(s.service_name);
      if (s.parent_span_id) {
        const p = byId.get(s.parent_span_id);
        if (p && p.service_name !== s.service_name) {
          edges.add(`${p.service_name}|${s.service_name}`);
        }
      }
    });
    return { pathNodes: nodes, pathEdges: edges };
  }, [data]);

  const services = useMemo(() => {
    const m = new Map<string, number>();
    (data?.spans ?? []).forEach((s) => {
      m.set(s.service_name, (m.get(s.service_name) ?? 0) + 1);
    });
    return Array.from(m.entries()).map(([name, count]) => ({ name, count }));
  }, [data]);

  const errorSpans = useMemo(
    () => (data?.spans ?? []).filter((s) => s.status_code === "Error"),
    [data],
  );
  const hasError = errorSpans.length > 0;
  // The failing span that recorded an exception, when one did: a parent
  // that failed because its child threw usually carries only a status,
  // and the exception is what the reader came for (#42).
  const primaryErrorSpan = errorSpans.find((s) => exceptionOf(s) !== null) ?? errorSpans[0];

  // Active firings scoped to the current integration context (if
  // any). The status pip + alert banner only consider these so the
  // page can't disagree with itself depending on where the user
  // came from.
  const scopedFirings = useMemo(
    () =>
      firings.filter(
        (f) =>
          !integrationContextId || f.integration_id === integrationContextId,
      ),
    [firings, integrationContextId],
  );

  // Highest severity among ACTIVE firings on this trace. Resolved
  // firings don't change current status — they're history.
  const activeFiringSeverity = useMemo<
    "critical" | "warning" | "info" | null
  >(() => {
    let best: "critical" | "warning" | "info" | null = null;
    const rank = (s: string) =>
      s === "critical" ? 3 : s === "warning" ? 2 : s === "info" ? 1 : 0;
    for (const f of scopedFirings) {
      // Handled firings are benign — they no longer mark the trace
      // warning/error.
      if (f.state !== "firing" || f.handled_at) continue;
      const sev = f.severity;
      if (!best || rank(sev) > rank(best)) {
        best = sev;
      }
    }
    return best;
  }, [scopedFirings]);

  // Active firings on OTHER integrations — surfaced as a small
  // note so the user knows the trace is also late elsewhere even
  // if it's fine in the integration they're viewing.
  const otherIntegrationFiringCount = useMemo(() => {
    if (!integrationContextId) return 0;
    return firings.filter(
      (f) =>
        f.state === "firing" &&
        !f.handled_at &&
        f.integration_id !== integrationContextId,
    ).length;
  }, [firings, integrationContextId]);

  // Resolved firings in the current scope. Indicates "delivered
  // with delay" — the closing span eventually arrived past the
  // SLA. We keep them visible (rather than treating the trace as
  // a clean success) so operators retain the audit trail.
  const resolvedScopedFirings = useMemo(
    () => scopedFirings.filter((f) => f.state === "resolved"),
    [scopedFirings],
  );
  const hadResolvedFiring = resolvedScopedFirings.length > 0;

  // Combined header status. Order matters:
  //   1. real error span → err (unambiguous)
  //   2. critical firing → err (business-critical SLA breach)
  //   3. warning firing → warn (delayed but not yet escalated)
  //   4. resolved firing (no active) → ok pip but "delivered with
  //      delay" label so the audit trail stays visible
  //   5. otherwise → ok / "delivered"
  const pipKind: "err" | "warn" | "ok" = hasError
    ? "err"
    : activeFiringSeverity === "critical"
      ? "err"
      : activeFiringSeverity === "warning"
        ? "warn"
        : "ok";
  const pipLabel = hasError
    ? "failed"
    : activeFiringSeverity === "critical"
      ? "delayed (critical)"
      : activeFiringSeverity === "warning"
        ? "delayed"
        : hadResolvedFiring
          ? "delivered with delay"
          : "delivered";

  const selectedSpanRecord =
    (data?.spans ?? []).find((s) => s.span_id === selectedSpan) ?? null;

  return (
    <div className="flex flex-col gap-6">
      {/* Header */}
      <header className="flex items-start justify-between gap-4">
        <div className="min-w-0">
          {/* Same above-title breadcrumb the integration pages carry, so
              orientation is consistent: the origin crumb returns to the
              exact list this trace was opened from. */}
          <p className="text-xs uppercase tracking-wide text-muted" data-testid="trace-crumbs">
            {trail ? (
              trail.map((c, i) => (
                <span key={`${c.label}-${i}`}>
                  {i > 0 && " / "}
                  {c.to ? (
                    <Link to={c.to} className="hover:underline">
                      {c.label}
                    </Link>
                  ) : (
                    c.label
                  )}
                </span>
              ))
            ) : (
              <>message trace</>
            )}
          </p>
          <h1 className="mt-1 truncate font-mono text-2xl">{traceId}</h1>
          {data && (
            <p className="mt-1 text-sm text-muted">
              {services.length} service{services.length === 1 ? "" : "s"} ·{" "}
              {data.spans.length} hop{data.spans.length === 1 ? "" : "s"} · total{" "}
              {formatDurationMs(totalMs)} · received{" "}
              {data.spans[0] && formatDateTime(data.spans[0].timestamp)}
            </p>
          )}
        </div>
        <div className="flex items-center gap-2">
          {data && data.spans.length > 0 && (
            <button className="btn btn--sm" type="button" onClick={() => setTrimOpen(true)} title="Generate a collector rule to drop these spans">
              ⚙ Trim ingestion
            </button>
          )}
          {data && <StatusPip kind={pipKind} label={pipLabel} />}
        </div>
      </header>

      {trimOpen && data && (
        <TraceTrimPanel spans={data.spans} onClose={() => setTrimOpen(false)} />
      )}

      {error && <div className="alert alert--error">{error}</div>}
      {missing && <TraceNotFound traceId={traceId} retentionDays={missing.retentionDays} seenAt={seenParam} />}
      {loading && !data && <div className="placeholder">Loading…</div>}

      {activeFiringSeverity && (
        <div
          className={
            activeFiringSeverity === "critical"
              ? "alert alert--error"
              : "alert alert--warn"
          }
          style={{ marginBottom: 0 }}
        >
          <strong>SLA breach</strong>
          {integrationContextName && <> on {integrationContextName}</>} ·{" "}
          {scopedFirings
            .filter((f) => f.state === "firing" && !f.handled_at)
            .map((f) => f.rule_name)
            .join(", ")}
          {(() => {
            const first = scopedFirings.find(
              (f) => f.state === "firing" && !f.handled_at,
            );
            return first?.summary ? <> — {first.summary}</> : null;
          })()}
        </div>
      )}

      {!activeFiringSeverity && hadResolvedFiring && (
        // The trace was delayed at some point but the closing span
        // eventually arrived. The audit trail matters even though
        // the trace is now technically delivered — somebody waited.
        <div className="alert alert--info" style={{ marginBottom: 0 }}>
          <strong>Delivered with delay</strong>
          {integrationContextName && <> on {integrationContextName}</>} ·{" "}
          {resolvedScopedFirings
            .slice(0, 3)
            .map((f) => f.rule_name)
            .join(", ")}
          {(() => {
            const first = resolvedScopedFirings[0];
            return first?.summary ? <> — {first.summary}</> : null;
          })()}
        </div>
      )}

      {!activeFiringSeverity && otherIntegrationFiringCount > 0 && (
        // The trace is fine for the integration the user is viewing,
        // but is delayed on others. Surface that so they don't think
        // "delivered" applies everywhere — it doesn't.
        <div className="alert alert--warn" style={{ marginBottom: 0 }}>
          This trace is delivered for{" "}
          <strong>{integrationContextName ?? "this integration"}</strong> but
          breaches the SLA on {otherIntegrationFiringCount} other integration
          {otherIntegrationFiringCount === 1 ? "" : "s"}.{" "}
          <Link
            to={`/traces/${encodeURIComponent(traceId)}`}
            style={{ color: "var(--primary)" }}
          >
            View cross-integration status →
          </Link>
        </div>
      )}

      {data?.truncated && (
        <div className="alert alert--warn" style={{ marginBottom: 12 }}>
          This trace has more spans than the server-side cap. Showing
          the first <strong>{data.spans.length.toLocaleString()}</strong> by
          start time. A trace this large usually indicates a runaway loop
          or a missing span boundary in the producer.
        </div>
      )}

      {data && services.length > 0 && (
        <div
          className="grid grid-cols-1 gap-4"
          style={
            selectedSpanRecord
              ? { gridTemplateColumns: isWide ? `minmax(0, 1fr) ${detailsOpen ? "440px" : "44px"}` : undefined }
              : undefined
          }
        >
          {/* Left: flow + waterfall (and optionally logs from the error span) */}
          {/* min-w-0: a grid item defaults to min-width:auto, so it
              refuses to shrink below its widest content. A deep trace
              draws a wide graph, and that width was pushing this whole
              column past its grid track — dragging the entire page
              right rather than staying inside its own card. */}
          <div className="flex min-w-0 flex-col gap-4">
            {/* What the message touched, and what failed, lead the page:
                they answer the first question before the steps do. */}
            {hasError ? (
              <TraceErrorPanel errorSpan={primaryErrorSpan} />
            ) : (
              <section
                className="rounded-lg border bg-surface-2 p-4"
                style={{ borderColor: "var(--border)" }}
              >
                <h3 className="text-base font-semibold">Services in this trace</h3>
                <div className="mt-3 flex flex-wrap gap-1">
                  {services.map((s) => (
                    <ServiceRef key={s.name} className="badge" name={s.name}>
                      {s.name}
                      <span className="muted"> · {s.count}</span>
                    </ServiceRef>
                  ))}
                </div>
              </section>
            )}

            {errorSpans.length > 1 && (
              <section
                className="rounded-lg border bg-surface-2 p-4"
                style={{ borderColor: "var(--border)" }}
              >
                <h3 className="text-base font-semibold">All error spans ({errorSpans.length})</h3>
                <ul className="mt-2 space-y-1 text-sm">
                  {errorSpans.map((s) => (
                    <li key={s.span_id}>
                      <button
                        type="button"
                        onClick={() => setSelectedSpan(s.span_id)}
                        className="text-left hover:underline"
                      >
                        <span className="font-medium">{s.service_name}</span>
                        <span className="text-muted"> · {s.span_name}</span>
                      </button>
                    </li>
                  ))}
                </ul>
              </section>
            )}

            <section
              className="overflow-hidden rounded-lg border bg-surface-2"
              style={{ borderColor: "var(--border)" }}
            >
              <div className="flex items-baseline justify-between border-b border-border px-4 py-3">
                <div>
                  <h2 className="text-base font-semibold">
                    {traceView === "steps"
                      ? "Steps · what ran, and what ran together"
                      : traceView === "chain"
                        ? "Chain · the messages this one belongs to"
                        : "Flow · this message's path"}
                  </h2>
                  <p className="text-xs text-muted">
                    {traceView === "steps"
                      ? "Every step this message took, repeats folded together. The waterfall below shows the same thing in time order."
                      : traceView === "chain"
                        ? "Messages handed off to and from this one, shown together — each stays a separate message."
                        : "Highlighted edges show the hops this message took."}
                  </p>
                </div>
                {/* Two views of one trace, because they answer different
                    questions: the service flow says which services it
                    crossed, the span graph says what actually ran inside
                    them and what overlapped. */}
                <div className="level-seg" role="tablist" aria-label="Trace view">
                  {/* Services is dropped for a reader who cannot open a
                      service (issue #32). The graph is a map of things
                      whose pages answer "not found" for them, so
                      offering it is an invitation to a dead end. Steps
                      and Chain are about the message itself and stay. */}
                  {(
                    [
                      ...(canOpenServices ? ([["services", "Services"]] as const) : []),
                      ["steps", "Steps"],
                      ["chain", "Chain"],
                    ] as const
                  ).map(
                    ([k, label]) => (
                      <button
                        key={k}
                        role="tab"
                        aria-selected={traceView === k}
                        className={`level-seg__btn${traceView === k ? " is-active" : ""}`}
                        onClick={() => setTraceView(k)}
                      >
                        {label}
                      </button>
                    ),
                  )}
                </div>
              </div>
              {/* Steps and Chain draw their own height, so the box grows
                  with the drawing rather than reserving 320px and
                  stranding the caption below an empty area.

                  Services CANNOT: React Flow measures its container and
                  renders into it, so a box with no fixed height
                  collapses to zero and the graph disappears — nodes in
                  the DOM, nothing on screen. It keeps an explicit
                  height, which is what it always had. */}
              <div
                style={
                  traceView === "services"
                    ? { height: 320, position: "relative", overflow: "auto" }
                    : // Steps wraps its bands to the available width, so
                      // depth now costs height instead of running off to
                      // the right. The budget is raised to match: a
                      // dozen-step chain draws about 500px and should be
                      // readable in one piece rather than through a
                      // nested scrollbar.
                      { minHeight: 160, maxHeight: 640, position: "relative", overflow: "auto" }
                }
              >
                {traceView === "chain" ? (
                  <MessageChain traceId={traceId} onOpenTrace={(id) => navigate(`/traces/${id}`)} />
                ) : graphView ? (
                  <SpanGraph
                    spans={data.spans}
                    linksRecordedSince={data.links_recorded_since}
                    selectedSpanId={selectedSpan}
                    onSelect={(id) => setSelectedSpan(id)}
                    continuedFrom={data.continued_from}
                    continuedInto={data.continued_into}
                    onOpenTrace={(id) => navigate(`/traces/${id}`)}
                  />
                ) : (
                <IntegrationFlow
                  nodes={flow.nodes}
                  edges={flow.edges}
                  // The selection is shared with the waterfall below, so
                  // picking a hop in either place marks the same service
                  // here. It only ever flowed graph → waterfall before,
                  // which left the graph looking inert while the reader
                  // worked down the rows it was supposed to explain.
                  selected={selectedSpanRecord?.service_name ?? null}
                  highlightPath={pathNodes}
                  highlightEdges={pathEdges}
                  onSelect={(name) => {
                    // Select the first span belonging to that service.
                    const span = data.spans.find((s) => s.service_name === name);
                    if (span) setSelectedSpan(span.span_id);
                  }}
                />
                )}
              </div>
            </section>

            <section
              className="overflow-hidden rounded-lg border bg-surface-2"
              style={{ borderColor: "var(--border)" }}
            >
              <div className="flex items-baseline justify-between border-b border-border px-4 py-3">
                <div>
                  <h2 className="text-base font-semibold">Waterfall</h2>
                  <p className="text-xs text-muted">Time spent at each hop. Click a row to inspect.</p>
                </div>
                <div className="text-xs text-muted">total · {formatDurationMs(totalMs)}</div>
              </div>
              <TraceWaterfall
                spans={data.spans}
                onHopClick={setSelectedSpan}
                selected={selectedSpan ?? undefined}
              />
            </section>

            <TraceLogsSection
              traceId={traceId}
              selectedSpanID={selectedSpan ?? undefined}
              selectedSpanLabel={
                selectedSpanRecord
                  ? `${selectedSpanRecord.service_name} · ${selectedSpanRecord.span_name}`
                  : undefined
              }
            />
          </div>

          {/* The selected span's details, folded to a narrow rail by
              default so the steps and the waterfall keep the width; the
              reader unfolds it, and it stays unfolded until folded again.
              Sticky, so they stay beside the waterfall in a long trace. */}
          {selectedSpanRecord && (
            <aside className="flex flex-col gap-4 lg:sticky lg:top-20" style={{ alignSelf: "start", minWidth: 0 }}>
              {detailsOpen || !isWide ? (
                <SpanDetailsPanel
                  span={selectedSpanRecord}
                  keyAttrs={keyAttrs}
                  onClose={() => setSelectedSpan(null)}
                  onFold={isWide ? () => setDetailsOpen(false) : undefined}
                />
              ) : (
                <button
                  type="button"
                  className="rounded-lg border bg-surface-2"
                  style={{
                    borderColor: "var(--border)",
                    width: 44,
                    padding: "12px 0",
                    display: "flex",
                    flexDirection: "column",
                    alignItems: "center",
                    gap: 8,
                    cursor: "pointer",
                    color: "var(--ink)",
                  }}
                  onClick={() => setDetailsOpen(true)}
                  title={`Show the attributes of ${selectedSpanRecord.service_name} · ${selectedSpanRecord.span_name}`}
                  aria-label="Show span attributes"
                >
                  <span aria-hidden>‹</span>
                  <span style={{ writingMode: "vertical-rl", fontSize: 12, fontWeight: 600 }}>Attributes</span>
                </button>
              )}
            </aside>
          )}
        </div>
      )}
    </div>
  );
}

// SpanDetailsPanel renders the selected span's attributes in the sticky
// right rail. It caps its own height and scrolls internally so a span
// with hundreds of attributes never pushes the sticky panel past the
// viewport (which would defeat the point of keeping it in view).
function SpanDetailsPanel({
  span,
  keyAttrs,
  onClose,
  onFold,
}: {
  span: SpanSummary;
  keyAttrs: string[];
  onClose: () => void;
  onFold?: () => void;
}) {
  // A call to action is dropped rather than rendered inert for a
  // reader who cannot open a service (issue #32).
  const canOpenServices = useCanOpenServices();
  return (
    <section
      className="overflow-hidden rounded-lg border bg-surface-2"
      style={{
        borderColor: "var(--border)",
        display: "flex",
        flexDirection: "column",
        maxHeight: "calc(100vh - 96px)",
      }}
    >
      <div className="flex items-baseline justify-between border-b border-border px-4 py-3 gap-2">
        <div className="min-w-0">
          <h2 className="text-base font-semibold truncate">
            {span.service_name} <span className="text-muted">· {span.span_name}</span>
          </h2>
          <p className="text-xs text-muted">
            kind={span.span_kind} · duration={formatDurationMs(span.duration_ms)} ·{" "}
            status={span.status_code}
          </p>
        </div>
        <div className="flex items-center gap-2" style={{ flexShrink: 0 }}>
          {canOpenServices && (
          <Link
            to={`/services/${encodeURIComponent(span.service_name)}`}
            className="text-sm hover:underline"
            style={{ color: "var(--primary)" }}
          >
            open service →
          </Link>
          )}
          {onFold && (
            <button
              type="button"
              className="btn btn--link"
              style={{ padding: 0, fontSize: 14 }}
              onClick={onFold}
              title="Fold the attributes to the side"
              aria-label="Fold span attributes"
            >
              ›
            </button>
          )}
          <button
            type="button"
            className="btn btn--link"
            style={{ padding: 0, fontSize: 14 }}
            onClick={onClose}
            title="Close span details"
            aria-label="Close span details"
          >
            ✕
          </button>
        </div>
      </div>
      <div className="p-4" style={{ overflowY: "auto" }}>
        <KeyAttributes span={span} keyAttrs={keyAttrs} />
        <SpanSchemaInfo schema={span.schema} />
        <SpanPayloadLinks links={span.payload_links} />
        <SpanEvents span={span} />
        <Attrs label="Resource attributes" attrs={span.resource_attributes} />
        <Attrs label="Span attributes" attrs={span.span_attributes} />
      </div>
    </section>
  );
}

function KeyAttributes({
  span,
  keyAttrs,
}: {
  span: SpanSummary;
  keyAttrs: string[];
}) {
  const entries = pickKeyEntries(span.attributes, keyAttrs);
  if (entries.length === 0) return null;
  return (
    <div className="attrs attrs--key">
      {entries.map(([k, v]) => (
        <span className="attr attr--key" key={k}>
          <span className="attr__k">{k}</span>
          <span className="attr__sep">=</span>
          <span className="attr__v">{v}</span>
        </span>
      ))}
    </div>
  );
}

function Attrs({ label, attrs }: { label: string; attrs?: Record<string, string> }) {
  if (!attrs || Object.keys(attrs).length === 0) return null;
  return (
    <div className="mt-3">
      <div className="kv__section">{label}</div>
      <KVTable rows={attributeRows(attrs)} />
    </div>
  );
}

// ── Logs for this trace ────────────────────────────────────────────────
//
// Pulls every log row whose TraceId matches this trace. Backend already
// supports `?trace_id=…` on /api/v1/logs (filter is exact-match against
// the indexed TraceId column on otel_logs). We fetch once on mount with
// a wide time range — the trace_id filter is so narrow that opening up
// the range is cheap, and traces can be hours or days old by the time
// someone opens them from search.
//
// When a span is selected in the waterfall, the user can flip on
// "Filter to this hop" which clips the rows to span_id === selectedSpanID
// in-memory. Cheaper than a refetch + keeps the toggle instant.

const TRACE_LOG_RANGE = "7d";
const TRACE_LOG_LIMIT = 500;

function TraceLogsSection({
  traceId,
  selectedSpanID,
  selectedSpanLabel,
}: {
  traceId: string;
  selectedSpanID?: string;
  selectedSpanLabel?: string;
}) {
  const [logs, setLogs] = useState<LogEntry[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  // When true, narrow the displayed rows to the selected span. The
  // toggle is meaningless without a selected span, so we hide the
  // chip in that case.
  const [filterToSpan, setFilterToSpan] = useState(false);
  // Per-row expansion of attribute key/values.
  const [expanded, setExpanded] = useState<Set<string>>(new Set());

  useEffect(() => {
    if (!traceId) return;
    setLoading(true);
    setError(null);
    api
      .searchLogs(TRACE_LOG_RANGE, { traceId, limit: TRACE_LOG_LIMIT })
      .then((r) => setLogs(r.logs))
      .catch((e) => setError(String((e as Error).message ?? e)))
      .finally(() => setLoading(false));
  }, [traceId]);

  // When the user deselects the span (or it's never been selected),
  // make sure the filter toggle isn't sticky.
  useEffect(() => {
    if (!selectedSpanID) setFilterToSpan(false);
  }, [selectedSpanID]);

  const shown = useMemo(() => {
    if (!logs) return [];
    if (filterToSpan && selectedSpanID) {
      return logs.filter((l) => l.span_id === selectedSpanID);
    }
    return logs;
  }, [logs, filterToSpan, selectedSpanID]);

  return (
    <section
      className="overflow-hidden rounded-lg border bg-surface-2"
      style={{ borderColor: "var(--border)" }}
    >
      <div className="flex items-baseline justify-between border-b border-border px-4 py-3 gap-3">
        <div className="min-w-0">
          <h2 className="text-base font-semibold">Logs for this trace</h2>
          <p className="text-xs text-muted truncate">
            Correlated by TraceId. SDK trace-log propagation must be on for these to appear.
          </p>
        </div>
        <div className="flex items-center gap-3 text-xs">
          {selectedSpanID && (
            <label className="flex items-center gap-1.5 cursor-pointer" title={selectedSpanLabel}>
              <input
                type="checkbox"
                checked={filterToSpan}
                onChange={(e) => setFilterToSpan(e.target.checked)}
              />
              <span>Filter to selected hop</span>
            </label>
          )}
          {logs && (
            <span className="text-muted">
              {shown.length === logs.length
                ? `${logs.length} log${logs.length === 1 ? "" : "s"}`
                : `${shown.length} of ${logs.length}`}
            </span>
          )}
        </div>
      </div>

      {loading && <div className="placeholder">Loading logs…</div>}
      {error && <div className="alert alert--error">Failed to load logs: {error}</div>}

      {!loading && !error && logs && logs.length === 0 && (
        <div className="placeholder">
          No logs found correlated to this trace.
          <div className="muted text-xs mt-1">
            Logs need to carry the TraceId field — usually via your OpenTelemetry SDK's log appender or a tracer-aware logger.
          </div>
        </div>
      )}

      {!loading && !error && shown.length > 0 && (
        <ul style={{ listStyle: "none", margin: 0, padding: 0 }}>
          {shown.map((l, i) => {
            const id = `${l.timestamp}-${l.span_id ?? ""}-${i}`;
            const open = expanded.has(id);
            const allAttrs = {
              ...(l.resource_attributes ?? {}),
              ...(l.log_attributes ?? l.attributes ?? {}),
            };
            const hasAttrs = Object.keys(allAttrs).length > 0;
            return (
              <li
                key={id}
                style={{
                  borderTop: i === 0 ? "none" : "1px solid var(--border)",
                  padding: "8px 16px",
                  fontSize: 12.5,
                  lineHeight: 1.45,
                }}
              >
                <div style={{ display: "flex", gap: 10, alignItems: "baseline" }}>
                  <span
                    className="mono"
                    style={{ color: "var(--muted)", whiteSpace: "nowrap", flexShrink: 0 }}
                    title={new Date(l.timestamp).toLocaleString()}
                  >
                    {new Date(l.timestamp).toLocaleTimeString(undefined, { hour12: false })}
                    .{String(new Date(l.timestamp).getMilliseconds()).padStart(3, "0")}
                  </span>
                  <SeverityChip severity={l.severity_number} text={l.severity_text} />
                  <ServiceRef
                    name={l.service_name}
                    className="mono"
                  >
                    {l.service_name}
                  </ServiceRef>
                  <span style={{ flex: 1, minWidth: 0, wordBreak: "break-word" }}>
                    {l.body}
                  </span>
                  {hasAttrs && (
                    <button
                      type="button"
                      className="btn btn--link"
                      style={{ fontSize: 11, flexShrink: 0 }}
                      onClick={() =>
                        setExpanded((prev) => {
                          const next = new Set(prev);
                          if (next.has(id)) next.delete(id);
                          else next.add(id);
                          return next;
                        })
                      }
                    >
                      {open ? "Hide attrs" : "Attrs"}
                    </button>
                  )}
                </div>
                {open && hasAttrs && (
                  <div style={{ marginTop: 6, marginLeft: 100 }}>
                    <KVTable rows={attributeRows(allAttrs)} />
                  </div>
                )}
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}

// SeverityChip renders the OTel SeverityNumber as a colored chip
// matching the rest of the app's severity palette (Logs page reuses
// the same buckets).
function SeverityChip({ severity, text }: { severity: number; text: string }) {
  const label = (text || severityLabel(severity) || "INFO").toUpperCase();
  const bucket = severityBucket(severity);
  const colors: Record<string, { bg: string; ink: string }> = {
    error: { bg: "var(--err-soft)", ink: "var(--err-ink)" },
    warn: { bg: "var(--warn-soft)", ink: "var(--warn-ink)" },
    info: { bg: "var(--info-soft)", ink: "var(--info-ink)" },
    debug: { bg: "var(--surface-3)", ink: "var(--muted)" },
  };
  const c = colors[bucket];
  return (
    <span
      className="mono"
      style={{
        background: c.bg,
        color: c.ink,
        padding: "1px 6px",
        borderRadius: 4,
        fontSize: 10.5,
        fontWeight: 600,
        letterSpacing: "0.04em",
        flexShrink: 0,
      }}
    >
      {label}
    </span>
  );
}

function severityBucket(n: number): "error" | "warn" | "info" | "debug" {
  if (n >= 17) return "error";
  if (n >= 13) return "warn";
  if (n >= 5) return "info";
  return "debug";
}

function severityLabel(n: number): string {
  if (n >= 21) return "FATAL";
  if (n >= 17) return "ERROR";
  if (n >= 13) return "WARN";
  if (n >= 9) return "INFO";
  if (n >= 5) return "DEBUG";
  if (n >= 1) return "TRACE";
  return "";
}
