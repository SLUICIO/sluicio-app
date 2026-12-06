// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The usage report: what this cell ingests and stores across metrics, logs
// and traces, against what health checks and alert rules evaluate. The
// Usage page's main view.
//
// The page answers the question at a glance: one card per signal with its
// volume, what nobody watches and what trimming it could save, and one
// table of every signal per service or integration. A signal's details
// (its breakdown, coverage and, for metrics, the unused metrics) open in a
// blade from the right, so the cards stay in view to compare signals;
// the trim suggestion is a work surface and opens as a modal.

import { Fragment, useEffect, useMemo, useRef, useState } from "react";
import { api } from "../../api/client";
import type { Integration, MetricCatalogEntry, UsageReportResponse, UsageSignalReport } from "../../api/types";
import MetricAttributesInline from "../metrics/MetricAttributesInline";
import TrimIngestionModal from "../metrics/TrimIngestionModal";
import EditDrawer from "../primitives/EditDrawer";
import SortableTh from "../primitives/SortableTh";
import { formatBytes, formatNumber } from "../../lib/format";
import { type GroupBy, groupSignal, groupSignals, signalTotal } from "../../lib/usageGrouping";
import { useTableSort } from "../../lib/useTableSort";

type Signal = "metrics" | "logs" | "traces";

const REPORT_RANGES = [
  { value: "1h", label: "Last hour" },
  { value: "24h", label: "Last 24h" },
  { value: "7d", label: "Last 7 days" },
  { value: "30d", label: "Last 30 days" },
];

// How many unused-metric rows render per chunk; more load as the list is
// scrolled (the catalog can be thousands of metrics).
const REPORTS_PAGE = 60;

const SIGNALS: { key: Signal; title: string; unit: string; noun: string }[] = [
  { key: "metrics", title: "Metrics", unit: "data points", noun: "metrics" },
  { key: "logs", title: "Logs", unit: "log records", noun: "services shipping logs" },
  { key: "traces", title: "Traces", unit: "spans", noun: "services shipping traces" },
];

function GroupToggle({ value, onChange }: { value: GroupBy; onChange: (g: GroupBy) => void }) {
  return (
    <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
      <span className="muted" style={{ fontSize: 12.5 }}>Group by</span>
      <div className="level-seg" role="tablist" aria-label="Group by">
        {(["service", "integration"] as GroupBy[]).map((g) => (
          <button
            key={g}
            type="button"
            role="tab"
            aria-selected={value === g}
            className={`level-seg__btn${value === g ? " is-active" : ""}`}
            onClick={() => onChange(g)}
          >
            {g === "service" ? "Service" : "Integration"}
          </button>
        ))}
      </div>
    </div>
  );
}

// The breakdown tables share one look for every signal: the same frame,
// height and number columns, and a total row. Grouped by integration, a
// service in several integrations counts in each, so the total is the
// services' own sum, each service once.
//
// The breakdowns take the room they need and scroll with the page or the
// blade, rather than inside a box of their own, so a tall window shows
// more rows; their total row sticks to the bottom of the visible area.
// Sticky is set on the cells, which every browser honours, not on tfoot.
const TABLE_FRAME: React.CSSProperties = { border: "1px solid var(--border)", borderRadius: 6 };
const TOTAL_CELL: React.CSSProperties = {
  fontWeight: 600,
  position: "sticky",
  bottom: "var(--sticky-inset, 0px)",
  background: "var(--surface)",
  boxShadow: "inset 0 1px 0 var(--border)",
};
// Column headers stick to the top of whatever scrolls (the blade or the
// page), so a long table never loses them. There is one scroll area: a
// table that scrolled inside the blade handed its scroll on to the blade
// at its end and pushed its own headers out of view.
// --sticky-inset pulls them over the padding of the area that scrolls, so
// no row shows above a stuck header or below a stuck total.
const HEAD_CELL: React.CSSProperties = { position: "sticky", top: "var(--sticky-inset, 0px)", background: "var(--surface)", zIndex: 1 };

function GroupCell({ name, groupBy }: { name: string; groupBy: GroupBy }) {
  return groupBy === "service" ? (
    <td className="mono" style={{ fontSize: 12.5 }}>{name}</td>
  ) : (
    <td>{name}</td>
  );
}

function Watched({ covered, services }: { covered: number; services: number }) {
  if (covered === services) return <span className="muted">✓ covered</span>;
  return (
    <span className="badge sev-warning">{covered === 0 ? "not covered" : `${covered} of ${services} covered`}</span>
  );
}

function totalLabel(groupBy: GroupBy) {
  return groupBy === "integration" ? "Total (each service once)" : "Total";
}

// One signal per service or per integration: rows, size, alert coverage.
function SignalTable({
  rep,
  rowsLabel,
  groupBy,
  integrations,
}: {
  rep: UsageSignalReport;
  rowsLabel: string;
  groupBy: GroupBy;
  integrations: Integration[];
}) {
  const rows = useMemo(() => groupSignal(rep.services ?? [], groupBy, integrations), [rep.services, groupBy, integrations]);
  // Sortable by every column; with no sort the rows keep their order,
  // largest first.
  const { sortedRows, sort, toggleSort } = useTableSort(rows, {
    group: (r) => r.group.toLowerCase(),
    services: (r) => r.services,
    rows: (r) => r.rows,
    size: (r) => r.est_bytes,
    watched: (r) => (r.services > 0 ? r.covered / r.services : 0),
  });
  const total = signalTotal(rep.services);
  if (rows.length === 0) return <div className="placeholder">Nothing stored in this window.</div>;
  return (
    <div style={TABLE_FRAME}>
      <table className="table">
        <thead>
          <tr>
            <SortableTh sortKey="group" state={sort} onSort={toggleSort} style={HEAD_CELL}>
              {groupBy === "service" ? "Service" : "Integration"}
            </SortableTh>
            {groupBy === "integration" && (
              <SortableTh sortKey="services" state={sort} onSort={toggleSort} className="num" style={HEAD_CELL}>
                Services
              </SortableTh>
            )}
            <SortableTh sortKey="rows" state={sort} onSort={toggleSort} className="num" style={HEAD_CELL}>
              {rowsLabel}
            </SortableTh>
            <SortableTh sortKey="size" state={sort} onSort={toggleSort} className="num" style={HEAD_CELL}>
              Est. size
            </SortableTh>
            <SortableTh sortKey="watched" state={sort} onSort={toggleSort} style={HEAD_CELL}>
              Watched by alerts
            </SortableTh>
          </tr>
        </thead>
        <tbody>
          {sortedRows.map((r) => (
            <tr key={r.group}>
              <GroupCell name={r.group} groupBy={groupBy} />
              {groupBy === "integration" && <td className="num">{r.services}</td>}
              <td className="num">{r.rows.toLocaleString()}</td>
              <td className="num">{formatBytes(r.est_bytes)}</td>
              <td>
                <Watched covered={r.covered} services={r.services} />
              </td>
            </tr>
          ))}
        </tbody>
        <tfoot>
          <tr>
            <td style={TOTAL_CELL}>{totalLabel(groupBy)}</td>
            {groupBy === "integration" && <td className="num" style={TOTAL_CELL}>{total.services}</td>}
            <td className="num" style={TOTAL_CELL}>{total.rows.toLocaleString()}</td>
            <td className="num" style={TOTAL_CELL}>{formatBytes(total.est_bytes)}</td>
            <td style={TOTAL_CELL}>
              <Watched covered={total.covered} services={total.services} />
            </td>
          </tr>
        </tfoot>
      </table>
    </div>
  );
}

// Every signal side by side per service or per integration.
function AllSignalsTable({
  report,
  groupBy,
  integrations,
}: {
  report: UsageReportResponse;
  groupBy: GroupBy;
  integrations: Integration[];
}) {
  const rows = useMemo(() => groupSignals(report, groupBy, integrations), [report, groupBy, integrations]);
  const spans = signalTotal(report.traces.services);
  const points = signalTotal(report.metrics.services);
  const logs = signalTotal(report.logs.services);
  const services = groupSignals(report, "service", []).length;
  const { sortedRows, sort, toggleSort } = useTableSort(rows, {
    group: (r) => r.group.toLowerCase(),
    services: (r) => r.services,
    spans: (r) => r.spans,
    points: (r) => r.metric_points,
    logs: (r) => r.logs,
    size: (r) => r.est_bytes,
  });
  if (rows.length === 0) return <div className="placeholder">Nothing stored in this window.</div>;
  return (
    <div style={TABLE_FRAME}>
      <table className="table">
        <thead>
          <tr>
            <SortableTh sortKey="group" state={sort} onSort={toggleSort} style={HEAD_CELL}>
              {groupBy === "service" ? "Service" : "Integration"}
            </SortableTh>
            {groupBy === "integration" && (
              <SortableTh sortKey="services" state={sort} onSort={toggleSort} className="num" style={HEAD_CELL}>
                Services
              </SortableTh>
            )}
            <SortableTh sortKey="spans" state={sort} onSort={toggleSort} className="num" style={HEAD_CELL}>
              Spans
            </SortableTh>
            <SortableTh sortKey="points" state={sort} onSort={toggleSort} className="num" style={HEAD_CELL}>
              Metric data points
            </SortableTh>
            <SortableTh sortKey="logs" state={sort} onSort={toggleSort} className="num" style={HEAD_CELL}>
              Log records
            </SortableTh>
            <SortableTh sortKey="size" state={sort} onSort={toggleSort} className="num" style={HEAD_CELL}>
              Est. size
            </SortableTh>
          </tr>
        </thead>
        <tbody>
          {sortedRows.map((r) => (
            <tr key={r.group}>
              <GroupCell name={r.group} groupBy={groupBy} />
              {groupBy === "integration" && <td className="num">{r.services}</td>}
              <td className="num">{r.spans.toLocaleString()}</td>
              <td className="num">{r.metric_points.toLocaleString()}</td>
              <td className="num">{r.logs.toLocaleString()}</td>
              <td className="num">{formatBytes(r.est_bytes)}</td>
            </tr>
          ))}
        </tbody>
        <tfoot>
          <tr>
            <td style={TOTAL_CELL}>{totalLabel(groupBy)}</td>
            {groupBy === "integration" && <td className="num" style={TOTAL_CELL}>{services}</td>}
            <td className="num" style={TOTAL_CELL}>{spans.rows.toLocaleString()}</td>
            <td className="num" style={TOTAL_CELL}>{points.rows.toLocaleString()}</td>
            <td className="num" style={TOTAL_CELL}>{logs.rows.toLocaleString()}</td>
            <td className="num" style={TOTAL_CELL}>{formatBytes(spans.est_bytes + points.est_bytes + logs.est_bytes)}</td>
          </tr>
        </tfoot>
      </table>
    </div>
  );
}

// What one signal's card and blade show: its volume in the window, what
// nobody watches and what that costs, and how much is covered by alerts.
// Metrics count coverage per metric, logs and traces per service.
interface SignalSummary {
  rows: number;
  bytes: number;
  covered: number;
  total: number;
  coverageNoun: string;
}

function summarise(sig: Signal, rep: UsageSignalReport, metrics: MetricCatalogEntry[]): SignalSummary {
  const t = signalTotal(rep.services);
  if (sig === "metrics") {
    // The catalog has every metric's points even where the cell predates
    // the per-service rows the report now carries.
    const rows = t.rows || metrics.reduce((n, m) => n + (m.point_count ?? 0), 0);
    return { rows, bytes: t.est_bytes, covered: rep.total - rep.unused, total: rep.total, coverageNoun: "metrics" };
  }
  return { rows: t.rows, bytes: t.est_bytes, covered: t.covered, total: t.services, coverageNoun: "services" };
}

function CoverageBar({ covered, total }: { covered: number; total: number }) {
  const pct = total > 0 ? Math.round((covered / total) * 100) : 0;
  return (
    <div
      role="meter"
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={pct}
      aria-label="Covered by alerts"
      style={{ height: 6, borderRadius: 3, background: "var(--surface-3)", overflow: "hidden" }}
    >
      <div style={{ width: `${pct}%`, height: "100%", background: pct === 100 ? "var(--ok)" : "var(--accent)" }} />
    </div>
  );
}

function SignalCard({
  title,
  unit,
  noun,
  rep,
  sum,
  onDetails,
  onTrim,
}: {
  title: string;
  unit: string;
  noun: string;
  rep: UsageSignalReport;
  sum: SignalSummary;
  onDetails: () => void;
  onTrim: () => void;
}) {
  return (
    // A click anywhere on the card opens the details, as a shortcut for
    // the Details button, which is what keyboards and screen readers use.
    <div
      className="card"
      onClick={onDetails}
      style={{ padding: "14px 16px", display: "flex", flexDirection: "column", gap: 10, cursor: "pointer" }}
    >
      <div style={{ display: "flex", alignItems: "baseline", justifyContent: "space-between", gap: 8 }}>
        <span style={{ fontWeight: 600 }}>{title}</span>
        <span className="muted" style={{ fontSize: 12 }}>{sum.bytes > 0 ? `≈ ${formatBytes(sum.bytes)}` : ""}</span>
      </div>
      <div>
        <span style={{ fontSize: 22, fontWeight: 700, fontVariantNumeric: "tabular-nums" }}>{formatNumber(sum.rows)}</span>{" "}
        <span className="muted" style={{ fontSize: 12.5 }}>{unit}</span>
      </div>
      {rep.total === 0 ? (
        <div className="muted" style={{ fontSize: 13 }}>Nothing stored in this window.</div>
      ) : rep.unused === 0 ? (
        <div className="muted" style={{ fontSize: 13 }}>All {rep.total.toLocaleString()} {noun} are covered by alert rules. 🟢</div>
      ) : (
        <div style={{ fontSize: 13.5 }}>
          <strong>{rep.unused.toLocaleString()}</strong> of {rep.total.toLocaleString()} {noun} aren't used in any alert.
          Trimming them could save <strong>≈ {formatBytes(rep.est_bytes_per_day)}/day</strong>{" "}
          <span className="muted">(≈ {formatBytes(rep.est_bytes_per_30d)}/month)</span>.
        </div>
      )}
      <div>
        <CoverageBar covered={sum.covered} total={sum.total} />
        <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>
          {sum.covered.toLocaleString()} of {sum.total.toLocaleString()} {sum.coverageNoun} watched by alerts
        </div>
      </div>
      <div style={{ display: "flex", gap: 8, marginTop: "auto" }} onClick={(e) => e.stopPropagation()}>
        <button type="button" className="btn btn--sm" aria-label={`${title} details`} onClick={onDetails}>
          Details
        </button>
        {rep.unused > 0 && (
          <button type="button" className="btn btn--sm" onClick={onTrim}>
            Show trim suggestion
          </button>
        )}
      </div>
    </div>
  );
}

// The metrics no health check or alert rule references, highest series
// count first, each expandable to its attribute breakdown (what feeds an
// attribute-scoped trim).
function UnusedMetrics({ metrics, loading, range }: { metrics: MetricCatalogEntry[]; loading: boolean; range: string }) {
  const [renderCount, setRenderCount] = useState(REPORTS_PAGE);
  const [expanded, setExpanded] = useState<Set<string>>(new Set());
  const unused = useMemo(
    () => metrics.filter((m) => (m.rule_count ?? 0) === 0).sort((a, b) => (b.series_count ?? 0) - (a.series_count ?? 0)),
    [metrics],
  );
  useEffect(() => setRenderCount(REPORTS_PAGE), [metrics]);
  const { sortedRows, sort, toggleSort } = useTableSort(unused, {
    name: (m) => m.name.toLowerCase(),
    type: (m) => m.type,
    series: (m) => m.series_count ?? 0,
    points: (m) => m.point_count ?? 0,
  });
  const shown = sortedRows.slice(0, renderCount);
  // More rows render when the end of the list comes into view, whichever
  // area is scrolling it.
  const sentinel = useRef<HTMLDivElement | null>(null);
  useEffect(() => {
    const el = sentinel.current;
    if (!el || shown.length >= unused.length) return;
    const io = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) setRenderCount((c) => Math.min(unused.length, c + REPORTS_PAGE));
      },
      { rootMargin: "200px" },
    );
    io.observe(el);
    return () => io.disconnect();
  }, [shown.length, unused.length]);
  if (loading) return <div className="placeholder">Loading…</div>;
  if (metrics.length === 0) return <div className="placeholder">No metrics seen in this window.</div>;
  if (unused.length === 0) return <div className="placeholder">Every metric in this window is watched by a health check. Nothing to trim. 🟢</div>;
  return (
    <>
      <div style={TABLE_FRAME}>
        <table className="table">
          <thead>
            <tr>
              <SortableTh sortKey="name" state={sort} onSort={toggleSort} style={HEAD_CELL}>
                Metric
              </SortableTh>
              <SortableTh sortKey="type" state={sort} onSort={toggleSort} style={HEAD_CELL}>
                Type
              </SortableTh>
              <SortableTh sortKey="series" state={sort} onSort={toggleSort} className="num" style={HEAD_CELL}>
                Series
              </SortableTh>
              <SortableTh sortKey="points" state={sort} onSort={toggleSort} className="num" style={HEAD_CELL}>
                Data points
              </SortableTh>
            </tr>
          </thead>
          <tbody>
            {shown.map((m) => (
              <Fragment key={m.name}>
                <tr
                  onClick={() =>
                    setExpanded((prev) => {
                      const n = new Set(prev);
                      if (n.has(m.name)) n.delete(m.name);
                      else n.add(m.name);
                      return n;
                    })
                  }
                  style={{ cursor: "pointer" }}
                  title="Show attribute breakdown"
                >
                  <td className="mono" style={{ fontSize: 12.5 }}>
                    <span className="muted" style={{ marginRight: 6 }}>{expanded.has(m.name) ? "▾" : "▸"}</span>
                    {m.name}
                  </td>
                  <td className="muted">{m.type}</td>
                  <td className="num">{(m.series_count ?? 0).toLocaleString()}</td>
                  <td className="num">{(m.point_count ?? 0).toLocaleString()}</td>
                </tr>
                {expanded.has(m.name) && (
                  <tr>
                    <td colSpan={4} style={{ padding: "2px 12px 10px 34px", background: "var(--surface-3)" }}>
                      <MetricAttributesInline metric={m.name} window={range} />
                    </td>
                  </tr>
                )}
              </Fragment>
            ))}
          </tbody>
        </table>
      </div>
      <div ref={sentinel} />
      <div className="muted" style={{ fontSize: 12, marginTop: 6 }}>
        {unused.length} of {metrics.length} metrics unused · showing {shown.length}
        {shown.length < unused.length ? ", scroll for more" : ""}
      </div>
    </>
  );
}

// One signal's details, in the blade: its numbers, its breakdown by
// service or integration with a total, and for metrics the unused ones.
function SignalDetails({
  sig,
  report,
  sum,
  metrics,
  loading,
  range,
  integrations,
  onTrim,
}: {
  sig: (typeof SIGNALS)[number];
  report: UsageReportResponse;
  sum: SignalSummary;
  metrics: MetricCatalogEntry[];
  loading: boolean;
  range: string;
  integrations: Integration[];
  onTrim: () => void;
}) {
  const [groupBy, setGroupBy] = useState<GroupBy>("service");
  const rep = report[sig.key];
  const rowsLabel = sig.unit[0].toUpperCase() + sig.unit.slice(1);
  return (
    // The blade's body pads its scroll area by 18px (.edit-drawer-body).
    <div style={{ display: "flex", flexDirection: "column", gap: 18, ["--sticky-inset" as string]: "-18px" } as React.CSSProperties}>
      <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(150px, 1fr))", gap: 10 }}>
        <Stat label={sig.unit} value={formatNumber(sum.rows)} />
        <Stat label="estimated size" value={sum.bytes > 0 ? formatBytes(sum.bytes) : "—"} />
        <Stat label={`${sum.coverageNoun} watched`} value={`${sum.covered.toLocaleString()} of ${sum.total.toLocaleString()}`} />
        <Stat label="unwatched, per day" value={rep.unused > 0 ? `≈ ${formatBytes(rep.est_bytes_per_day)}` : "—"} />
      </div>
      {rep.unused > 0 && (
        <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 12, flexWrap: "wrap" }}>
          <span style={{ fontSize: 13.5 }}>
            <strong>{rep.unused.toLocaleString()}</strong> of {rep.total.toLocaleString()} {sig.noun} aren't used in any alert.
          </span>
          <button type="button" className="btn btn--primary btn--sm" onClick={onTrim}>
            Show trim suggestion
          </button>
        </div>
      )}
      <section>
        <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 12, flexWrap: "wrap", marginBottom: 8 }}>
          <h3 className="drawer__section-title" style={{ margin: 0 }}>By {groupBy}</h3>
          <GroupToggle value={groupBy} onChange={setGroupBy} />
        </div>
        <SignalTable rep={rep} rowsLabel={rowsLabel} groupBy={groupBy} integrations={integrations} />
        <p className="muted" style={{ fontSize: 12, margin: "6px 0 0" }}>
          {sig.key === "metrics"
            ? "Watched means a metric health check is bound to the service."
            : `Watched means a ${sig.key === "logs" ? "log" : "trace"} alert rule covers the service.`}{" "}
          {groupBy === "integration" ? "A service in several integrations counts in each; the total counts it once." : ""}
        </p>
      </section>
      {sig.key === "metrics" && (
        <section>
          <h3 className="drawer__section-title">Metrics not used in health checks</h3>
          <UnusedMetrics metrics={metrics} loading={loading} range={range} />
        </section>
      )}
    </div>
  );
}

function Stat({ label, value }: { label: string; value: string }) {
  return (
    <div className="card" style={{ padding: "10px 12px" }}>
      <div style={{ fontSize: 17, fontWeight: 700, fontVariantNumeric: "tabular-nums" }}>{value}</div>
      <div className="muted" style={{ fontSize: 12 }}>{label}</div>
    </div>
  );
}

export default function UsageReport() {
  const [range, setRange] = useState("24h");
  const [metrics, setMetrics] = useState<MetricCatalogEntry[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [report, setReport] = useState<UsageReportResponse | null>(null);
  // The membership for grouping by integration: the list without its
  // numbers (stats=defer), a Postgres read.
  const [integrations, setIntegrations] = useState<Integration[]>([]);
  const [groupBy, setGroupBy] = useState<GroupBy>("service");
  // The signal whose details are open in the blade.
  const [detail, setDetail] = useState<Signal | null>(null);
  // The trim modal: the signal it opens on, and whether with that
  // signal's suggestion picked (from a card or the blade) or empty.
  const [trim, setTrim] = useState<{ signal: Signal; suggest: boolean } | null>(null);

  useEffect(() => {
    setLoading(true);
    setError(null);
    api
      .metricCatalog(range)
      .then((r) => setMetrics(r.metrics ?? []))
      .catch((e) => setError(String(e.message ?? e)))
      .finally(() => setLoading(false));
    api
      .listIntegrations(range, { stats: "defer" })
      .then((r) => setIntegrations(r.integrations ?? []))
      .catch(() => setIntegrations([]));
    api
      .usageReport(range)
      .then(setReport)
      .catch(() => setReport(null));
  }, [range]);

  const summaries = useMemo(() => {
    if (!report) return null;
    return {
      metrics: summarise("metrics", report.metrics, metrics),
      logs: summarise("logs", report.logs, metrics),
      traces: summarise("traces", report.traces, metrics),
    };
  }, [report, metrics]);
  const open = SIGNALS.find((x) => x.key === detail);

  return (
    <div>
      <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 12, flexWrap: "wrap", marginBottom: 12 }}>
        <p className="muted" style={{ fontSize: 13.5, margin: 0, flex: "1 1 320px" }}>
          What you ingest and store against what your health checks and alert rules evaluate. Open a signal for its
          details. Sizes are estimates from compressed table averages.
        </p>
        <div style={{ display: "flex", gap: 8 }}>
          <button type="button" className="btn" onClick={() => setTrim({ signal: detail ?? "metrics", suggest: false })}>
            ✂ Trim ingestion
          </button>
          <select className="toolbar__select" value={range} onChange={(e) => setRange(e.target.value)} aria-label="Report window">
            {REPORT_RANGES.map((r) => <option key={r.value} value={r.value}>{r.label}</option>)}
          </select>
        </div>
      </div>

      {error && <div className="alert alert--error">{error}</div>}

      {!report || !summaries ? (
        <div className="placeholder">Loading…</div>
      ) : (
        <>
          <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(260px, 1fr))", gap: 12, marginBottom: 22 }}>
            {SIGNALS.map((sig) => (
              <SignalCard
                key={sig.key}
                title={sig.title}
                unit={sig.unit}
                noun={sig.noun}
                rep={report[sig.key]}
                sum={summaries[sig.key]}
                onDetails={() => setDetail(sig.key)}
                onTrim={() => setTrim({ signal: sig.key, suggest: true })}
              />
            ))}
          </div>

          <section>
            <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 12, flexWrap: "wrap", marginBottom: 8 }}>
              <h2 style={{ margin: 0 }}>All signals by {groupBy}</h2>
              <GroupToggle value={groupBy} onChange={setGroupBy} />
            </div>
            <AllSignalsTable report={report} groupBy={groupBy} integrations={integrations} />
            <p className="muted" style={{ fontSize: 12, margin: "6px 0 0" }}>
              What each {groupBy} stored in the window.{" "}
              {groupBy === "integration" ? "A service in several integrations counts in each; the total counts it once." : ""}
            </p>
          </section>
        </>
      )}

      {open && report && summaries && (
        <EditDrawer title={`${open.title} · ${REPORT_RANGES.find((r) => r.value === range)?.label.toLowerCase()}`} width="wide" onClose={() => setDetail(null)}>
          <SignalDetails
            sig={open}
            report={report}
            sum={summaries[open.key]}
            metrics={metrics}
            loading={loading}
            range={range}
            integrations={integrations}
            onTrim={() => setTrim({ signal: open.key, suggest: true })}
          />
        </EditDrawer>
      )}

      {trim && (
        <TrimIngestionModal window={range} signal={trim.signal} suggest={trim.suggest} onClose={() => setTrim(null)} />
      )}
    </div>
  );
}
