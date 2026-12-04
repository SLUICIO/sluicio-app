// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The usage report: what this cell ingests and stores across metrics, logs
// and traces, against what health checks and alert rules evaluate, with
// savings suggestions and the trim panel. The Usage page's main view; it
// used to be Settings → Reports, while the Usage page counted every stored
// row on each visit and was slow on a busy cell.

import { Fragment, useEffect, useMemo, useState } from "react";
import { api } from "../../api/client";
import type { Integration, MetricCatalogEntry, UsageReportResponse, UsageSignalReport } from "../../api/types";
import MetricAttributesInline from "../metrics/MetricAttributesInline";
import TrimIngestionPanel from "../metrics/TrimIngestionPanel";
import { formatBytes } from "../../lib/format";
import { type GroupBy, groupSignal, groupSignals, signalTotal } from "../../lib/usageGrouping";


// "Unused metrics" report: every metric Sluicio is ingesting + storing
// that no health check / alert references (rule_count === 0). These are
// the prime candidates to trim from ingestion. Reuses the metric catalog
// (which already carries per-metric rule counts), so it's read-only and
// adds no new endpoint.
const REPORT_RANGES = [
  { value: "1h", label: "Last hour" },
  { value: "24h", label: "Last 24h" },
  { value: "7d", label: "Last 7 days" },
  { value: "30d", label: "Last 30 days" },
];

// PAGE is how many unused-metric rows the report renders per chunk; more
// load in as the table is scrolled (the catalog can be thousands of metrics).
const REPORTS_PAGE = 60;

// One savings-suggestion card: "we found X <things> not used in any
// alert — trimming could save ≈ Y/day (≈ Z/month)". Sizes come from the
// usage report's compressed-bytes estimate, so they're approximations.
function SavingsCard({
  title,
  noun,
  rep,
  onTrim,
}: {
  title: string;
  noun: string;
  rep: UsageSignalReport;
  onTrim: () => void;
}) {
  if (rep.total === 0) return null;
  return (
    <div className="card" style={{ padding: "12px 14px", flex: "1 1 220px", minWidth: 220, display: "flex", flexDirection: "column", gap: 8 }}>
      <div style={{ fontWeight: 600 }}>{title}</div>
      {rep.unused === 0 ? (
        <div className="muted" style={{ fontSize: 13 }}>
          All {rep.total.toLocaleString()} {noun} are covered by alert rules. 🟢
        </div>
      ) : (
        <>
          <div style={{ fontSize: 13.5 }}>
            <strong>{rep.unused.toLocaleString()}</strong> of {rep.total.toLocaleString()} {noun} aren't used in any
            alert. Trimming them could save <strong>≈ {formatBytes(rep.est_bytes_per_day)}/day</strong>{" "}
            <span className="muted">(≈ {formatBytes(rep.est_bytes_per_30d)}/month)</span>.
          </div>
          <div style={{ marginTop: "auto" }}>
            <button type="button" className="btn btn--sm" onClick={onTrim}>
              Show trim suggestion
            </button>
          </div>
        </>
      )}
    </div>
  );
}

// The breakdown tables share one look for every signal: the same frame,
// height and number columns, and a total row. Grouped by integration, a
// service in several integrations counts in each, so the total is the
// services' own sum, each service once.
const TABLE_FRAME: React.CSSProperties = { maxHeight: 420, overflow: "auto", border: "1px solid var(--border)", borderRadius: 6 };
// The total row stays at the bottom of the frame while the rows scroll.
const TOTAL_ROW: React.CSSProperties = { fontWeight: 600, position: "sticky", bottom: 0, background: "var(--surface)", boxShadow: "0 -1px 0 var(--border)" };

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
  const total = signalTotal(rep.services);
  if (rows.length === 0) return <div className="placeholder">Nothing stored in this window.</div>;
  return (
    <div style={TABLE_FRAME}>
      <table className="table">
        <thead>
          <tr>
            <th>{groupBy === "service" ? "Service" : "Integration"}</th>
            {groupBy === "integration" && <th className="num">Services</th>}
            <th className="num">{rowsLabel}</th>
            <th className="num">Est. size</th>
            <th>Watched by alerts</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => (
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
        <tfoot style={TOTAL_ROW}>
          <tr>
            <td>{totalLabel(groupBy)}</td>
            {groupBy === "integration" && <td className="num">{total.services}</td>}
            <td className="num">{total.rows.toLocaleString()}</td>
            <td className="num">{formatBytes(total.est_bytes)}</td>
            <td>
              <Watched covered={total.covered} services={total.services} />
            </td>
          </tr>
        </tfoot>
      </table>
    </div>
  );
}

// A breakdown's heading and note above its table, the same for each signal.
function BreakdownSection({
  title,
  note,
  groupBy,
  children,
}: {
  title: string;
  note: string;
  groupBy: GroupBy;
  children: React.ReactNode;
}) {
  return (
    <div style={{ marginTop: 22 }}>
      <h2 style={{ marginBottom: 4 }}>{title}</h2>
      <p className="muted" style={{ fontSize: 13.5, marginTop: 0 }}>
        {note}{" "}
        {groupBy === "integration"
          ? "A service in several integrations counts in each; the total counts every service once."
          : "Sizes are estimated from each table's average compressed row size."}
      </p>
      {children}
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
  if (rows.length === 0) return <div className="placeholder">Nothing stored in this window.</div>;
  return (
    <div style={TABLE_FRAME}>
      <table className="table">
        <thead>
          <tr>
            <th>{groupBy === "service" ? "Service" : "Integration"}</th>
            {groupBy === "integration" && <th className="num">Services</th>}
            <th className="num">Spans</th>
            <th className="num">Metric data points</th>
            <th className="num">Log records</th>
            <th className="num">Est. size</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => (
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
        <tfoot style={TOTAL_ROW}>
          <tr>
            <td>{totalLabel(groupBy)}</td>
            {groupBy === "integration" && <td className="num">{services}</td>}
            <td className="num">{spans.rows.toLocaleString()}</td>
            <td className="num">{points.rows.toLocaleString()}</td>
            <td className="num">{logs.rows.toLocaleString()}</td>
            <td className="num">{formatBytes(spans.est_bytes + points.est_bytes + logs.est_bytes)}</td>
          </tr>
        </tfoot>
      </table>
    </div>
  );
}

export default function UsageReport() {
  const [range, setRange] = useState("24h");
  const [metrics, setMetrics] = useState<MetricCatalogEntry[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [trimOpen, setTrimOpen] = useState(false);
  // The signal the trim panel opens on: a savings card opens it on its own.
  const [trimSignal, setTrimSignal] = useState<"metrics" | "logs" | "traces">("metrics");
  // A savings card opens it with its suggestion picked; the other buttons
  // open it empty.
  const [trimSuggest, setTrimSuggest] = useState(false);
  const openTrim = (sig: "metrics" | "logs" | "traces", suggest = false) => {
    setTrimSignal(sig);
    setTrimSuggest(suggest);
    setTrimOpen(true);
  };
  const [renderCount, setRenderCount] = useState(REPORTS_PAGE);
  // Expanded metric rows showing the attribute breakdown (keys → top
  // values with datapoint counts) — what feeds attribute-scoped trims.
  const [expanded, setExpanded] = useState<Set<string>>(new Set());
  // Cross-signal usage report: what's watched by alert rules vs merely
  // stored, with storage estimates — feeds the savings cards and the
  // logs/traces sections.
  const [report, setReport] = useState<UsageReportResponse | null>(null);
  // Which signal's breakdown is on screen. The three SUMMARY cards stay
  // above the tabs: the whole point of this page is the gap between what
  // you store and what you watch, and that comparison only works when
  // all three signals are visible at once. Only the long per-signal
  // lists are tabbed, because three scrolling tables stacked on one page
  // is how you end up never reading the second two.
  const [signal, setSignal] = useState<"all" | "metrics" | "logs" | "traces">("all");
  // Every breakdown can be read per service or rolled up per integration.
  // The membership comes from the list without its numbers (stats=defer),
  // a Postgres read.
  const [groupBy, setGroupBy] = useState<GroupBy>("service");
  const [integrations, setIntegrations] = useState<Integration[]>([]);

  useEffect(() => {
    setLoading(true);
    setError(null);
    setRenderCount(REPORTS_PAGE);
    api
      .metricCatalog(range)
      .then((r) => setMetrics(r.metrics ?? []))
      .catch((e) => setError(String(e.message ?? e)))
      .finally(() => setLoading(false));
    api
      .listIntegrations(range, { stats: "defer" })
      .then((r) => setIntegrations(r.integrations ?? []))
      .catch(() => setIntegrations([]));
    // Non-fatal: the metrics table still works if the report errors.
    api
      .usageReport(range)
      .then(setReport)
      .catch(() => setReport(null));
  }, [range]);

  const unused = useMemo(
    () =>
      metrics
        .filter((m) => (m.rule_count ?? 0) === 0)
        .sort((a, b) => (b.series_count ?? 0) - (a.series_count ?? 0)),
    [metrics],
  );
  const shown = unused.slice(0, renderCount);

  // Grow the rendered window when the user scrolls near the bottom.
  const onScroll = (e: React.UIEvent<HTMLDivElement>) => {
    const el = e.currentTarget;
    if (el.scrollHeight - el.scrollTop - el.clientHeight < 200) {
      setRenderCount((c) => Math.min(unused.length, c + REPORTS_PAGE));
    }
  };

  return (
    <div>
      <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 12, flexWrap: "wrap", marginBottom: 8 }}>
        <h2 style={{ margin: 0 }}>Usage report</h2>
        <div style={{ display: "flex", gap: 8 }}>
          <button type="button" className="btn" onClick={() => openTrim(signal === "all" ? "metrics" : signal)}>✂ Trim ingestion</button>
          <select className="toolbar__select" value={range} onChange={(e) => setRange(e.target.value)}>
            {REPORT_RANGES.map((r) => <option key={r.value} value={r.value}>{r.label}</option>)}
          </select>
        </div>
      </div>
      <p className="muted" style={{ fontSize: 13.5, marginTop: 0 }}>
        What you ingest and store versus what your health checks and alert rules actually evaluate — the gap is
        where storage money leaks. Sizes are estimates from compressed table averages.
      </p>

      {error && <div className="alert alert--error">{error}</div>}

      {report && (
        <div style={{ display: "flex", gap: 12, flexWrap: "wrap", margin: "10px 0 18px" }}>
          <SavingsCard title="Metrics" noun="metrics" rep={report.metrics} onTrim={() => openTrim("metrics", true)} />
          <SavingsCard title="Logs" noun="services shipping logs" rep={report.logs} onTrim={() => openTrim("logs", true)} />
          <SavingsCard title="Traces" noun="services shipping traces" rep={report.traces} onTrim={() => openTrim("traces", true)} />
        </div>
      )}

      <div className="level-seg" role="tablist" aria-label="Signal breakdown" style={{ marginBottom: 14 }}>
        {([
          ["all", "All signals"],
          ["metrics", "Metrics"],
          ["logs", "Logs"],
          ["traces", "Traces"],
        ] as const).map(([key, label]) => (
          <button
            key={key}
            type="button"
            role="tab"
            aria-selected={signal === key}
            className={`level-seg__btn${signal === key ? " is-active" : ""}`}
            onClick={() => setSignal(key)}
          >
            {label}
          </button>
        ))}
      </div>

      <div style={{ display: "flex", alignItems: "center", gap: 10, marginBottom: 4, flexWrap: "wrap" }}>
        <span className="muted" style={{ fontSize: 12.5 }}>Group by</span>
        <div className="level-seg" role="tablist" aria-label="Group by">
          {(["service", "integration"] as GroupBy[]).map((g) => (
            <button
              key={g}
              type="button"
              role="tab"
              aria-selected={groupBy === g}
              className={`level-seg__btn${groupBy === g ? " is-active" : ""}`}
              onClick={() => setGroupBy(g)}
            >
              {g === "service" ? "Service" : "Integration"}
            </button>
          ))}
        </div>
      </div>

      {signal === "all" && report && (
        <BreakdownSection
          title={`All signals by ${groupBy}`}
          note="Spans, metric data points and log records each service stored in the window."
          groupBy={groupBy}
        >
          <AllSignalsTable report={report} groupBy={groupBy} integrations={integrations} />
        </BreakdownSection>
      )}

      {signal === "metrics" && report && (
        <BreakdownSection
          title={`Metrics by ${groupBy}`}
          note="Metric data points each service stored. Watched means a metric health check is bound to the service."
          groupBy={groupBy}
        >
          <SignalTable rep={report.metrics} rowsLabel="Data points" groupBy={groupBy} integrations={integrations} />
        </BreakdownSection>
      )}

      {signal === "metrics" && (
        <div style={{ marginTop: 22 }}>
        <h2 style={{ marginBottom: 4 }}>Metrics not used in health checks</h2>
        <p className="muted" style={{ fontSize: 13.5, marginTop: 0 }}>
          These metrics are being ingested and stored, but no health check or alert rule references them — the prime
          candidates to trim. Open{" "}
          <button type="button" className="btn btn--link" style={{ padding: 0 }} onClick={() => openTrim("metrics")}>
            Trim ingestion
          </button>{" "}
          to generate a collector config that drops the ones you don't need.
        </p>

        {loading ? (
          <div className="placeholder">Loading…</div>
        ) : metrics.length === 0 ? (
          <div className="placeholder">No metrics seen in this window.</div>
        ) : unused.length === 0 ? (
          <div className="placeholder">Every metric in this window is watched by a health check. Nothing to trim. 🟢</div>
        ) : (
          <>
            <div className="muted" style={{ fontSize: 13, margin: "6px 0 10px" }}>
              <strong style={{ color: "var(--ink)" }}>{unused.length}</strong> of {metrics.length} metrics are unused
              (highest series count first).
            </div>
            <div
              style={TABLE_FRAME}
              onScroll={onScroll}
            >
              <table className="table">
                <thead>
                  <tr>
                    <th>Metric</th>
                    <th>Type</th>
                    <th className="num">Series</th>
                    <th className="num">Points</th>
                  </tr>
                </thead>
                <tbody>
                  {shown.map((m) => (
                    <Fragment key={m.name}>
                      <tr
                        onClick={() =>
                          setExpanded((prev) => {
                            const n = new Set(prev);
                            n.has(m.name) ? n.delete(m.name) : n.add(m.name);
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
            <div className="muted" style={{ fontSize: 12, marginTop: 6 }}>
              Showing {shown.length} of {unused.length}
              {shown.length < unused.length ? " — scroll for more" : ""}
            </div>
          </>
        )}
        </div>
      )}

      {signal === "logs" && report && (
        <BreakdownSection
          title={`Logs by ${groupBy}`}
          note="Log records each service stored. Services without a log alert rule store logs nobody evaluates."
          groupBy={groupBy}
        >
          <SignalTable rep={report.logs} rowsLabel="Log records" groupBy={groupBy} integrations={integrations} />
        </BreakdownSection>
      )}
      {signal === "traces" && report && (
        <BreakdownSection
          title={`Traces by ${groupBy}`}
          note="Spans each service stored. Services without a trace alert rule store spans nobody evaluates."
          groupBy={groupBy}
        >
          <SignalTable rep={report.traces} rowsLabel="Spans" groupBy={groupBy} integrations={integrations} />
        </BreakdownSection>
      )}

      {trimOpen && <TrimIngestionPanel window={range} signal={trimSignal} suggest={trimSuggest} onClose={() => setTrimOpen(false)} />}
    </div>
  );
}
