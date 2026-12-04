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
import { groupByIntegration } from "../../lib/usageGrouping";

type GroupBy = "service" | "integration";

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
function SavingsCard({ title, noun, rep }: { title: string; noun: string; rep: UsageSignalReport }) {
  if (rep.total === 0) return null;
  return (
    <div className="card" style={{ padding: "12px 14px", flex: "1 1 220px", minWidth: 220 }}>
      <div style={{ fontWeight: 600, marginBottom: 4 }}>{title}</div>
      {rep.unused === 0 ? (
        <div className="muted" style={{ fontSize: 13 }}>
          All {rep.total.toLocaleString()} {noun} are covered by alert rules. 🟢
        </div>
      ) : (
        <div style={{ fontSize: 13.5 }}>
          We found <strong>{rep.unused.toLocaleString()}</strong> of {rep.total.toLocaleString()} {noun} that aren't
          used in any alert. Trimming them could save{" "}
          <strong>≈ {formatBytes(rep.est_bytes_per_day)}/day</strong>{" "}
          <span className="muted">(≈ {formatBytes(rep.est_bytes_per_30d)}/month)</span>.
        </div>
      )}
    </div>
  );
}

// Per-service breakdown for logs/traces: who produces the data, how big
// it is, and whether any alert rule of that signal watches the service.
// Grouped by integration, a row is the integration's member services with
// data, and "watched" says how many of them a rule covers.
function SignalServicesSection({
  title,
  signal,
  rep,
  groupBy,
  integrations,
}: {
  title: string;
  signal: string;
  rep: UsageSignalReport;
  groupBy: GroupBy;
  integrations: Integration[];
}) {
  const services = useMemo(() => rep.services ?? [], [rep.services]);
  const groups = useMemo(
    () => (groupBy === "integration" ? groupByIntegration(services, integrations) : []),
    [groupBy, services, integrations],
  );
  if (services.length === 0) return null;
  return (
    <div style={{ marginTop: 22 }}>
      <h2 style={{ marginBottom: 4 }}>{title}</h2>
      <p className="muted" style={{ fontSize: 13.5, marginTop: 0 }}>
        {groupBy === "integration"
          ? `Each integration's member services, added up; a service in several integrations counts in each. Watched means a ${signal} alert rule covers the service.`
          : `Services without a ${signal} alert rule are listed first — their ${signal}s are stored but never evaluated.`}{" "}
        Sizes are estimated from the table's average compressed row size.
      </p>
      <div style={{ maxHeight: 320, overflow: "auto", border: "1px solid var(--border)", borderRadius: 6 }}>
        {groupBy === "integration" ? (
          <table className="table">
            <thead>
              <tr>
                <th>Integration</th>
                <th className="num">Services</th>
                <th className="num">Rows</th>
                <th className="num">Est. size</th>
                <th>Watched by alerts</th>
              </tr>
            </thead>
            <tbody>
              {groups.map((g) => (
                <tr key={g.group}>
                  <td>{g.group}</td>
                  <td className="num">{g.services}</td>
                  <td className="num">{g.rows.toLocaleString()}</td>
                  <td className="num">{formatBytes(g.est_bytes)}</td>
                  <td>
                    {g.covered === g.services ? (
                      <span className="muted">✓ covered</span>
                    ) : (
                      <span className="badge sev-warning">
                        {g.covered === 0 ? "not covered" : `${g.covered} of ${g.services} covered`}
                      </span>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        ) : (
          <table className="table">
            <thead>
              <tr>
                <th>Service</th>
                <th className="num">Rows</th>
                <th className="num">Est. size</th>
                <th>Watched by alerts</th>
              </tr>
            </thead>
            <tbody>
              {services.map((s) => (
                <tr key={s.service_name}>
                  <td className="mono" style={{ fontSize: 12.5 }}>{s.service_name}</td>
                  <td className="num">{s.rows.toLocaleString()}</td>
                  <td className="num">{formatBytes(s.est_bytes)}</td>
                  <td>
                    {s.covered ? (
                      <span className="muted">✓ covered</span>
                    ) : (
                      <span className="badge sev-warning">not covered</span>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </div>
  );
}

export default function UsageReport() {
  const [range, setRange] = useState("24h");
  const [metrics, setMetrics] = useState<MetricCatalogEntry[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [trimOpen, setTrimOpen] = useState(false);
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
  const [signal, setSignal] = useState<"metrics" | "logs" | "traces">("metrics");
  // Logs and traces can be read per service or rolled up per integration.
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
          <button type="button" className="btn" onClick={() => setTrimOpen(true)}>✂ Trim ingestion</button>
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
          <SavingsCard title="Metrics" noun="metrics" rep={report.metrics} />
          <SavingsCard title="Logs" noun="services shipping logs" rep={report.logs} />
          <SavingsCard title="Traces" noun="services shipping traces" rep={report.traces} />
        </div>
      )}

      <div className="level-seg" role="tablist" aria-label="Signal breakdown" style={{ marginBottom: 14 }}>
        {([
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

      {signal !== "metrics" && (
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
      )}

      {signal === "metrics" && (
        <div style={{ marginTop: 22 }}>
        <h2 style={{ marginBottom: 4 }}>Metrics not used in health checks</h2>
        <p className="muted" style={{ fontSize: 13.5, marginTop: 0 }}>
          These metrics are being ingested and stored, but no health check or alert rule references them — the prime
          candidates to trim. Open{" "}
          <button type="button" className="btn btn--link" style={{ padding: 0 }} onClick={() => setTrimOpen(true)}>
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
              style={{ maxHeight: 460, overflow: "auto", border: "1px solid var(--border)", borderRadius: 6 }}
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
        <SignalServicesSection
          title={groupBy === "integration" ? "Logs by integration" : "Logs by service"}
          signal="log"
          rep={report.logs}
          groupBy={groupBy}
          integrations={integrations}
        />
      )}
      {signal === "traces" && report && (
        <SignalServicesSection
          title={groupBy === "integration" ? "Traces by integration" : "Traces by service"}
          signal="trace"
          rep={report.traces}
          groupBy={groupBy}
          integrations={integrations}
        />
      )}

      {trimOpen && <TrimIngestionPanel window={range} onClose={() => setTrimOpen(false)} />}
    </div>
  );
}
