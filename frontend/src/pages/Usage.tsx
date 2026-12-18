// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Usage: what this cell stores against what anybody uses, and the licensed
// count of integrations and systems. Two tabs: the usage report (what is
// ingested versus what health checks and alert rules evaluate, per signal,
// by service or by integration) and the advisor. Org-admin only (route and
// API both gated).
//
// The page used to count every stored row per service on each visit, which
// read the whole database and took long on a busy cell; the report reads
// the metric catalog and table-size estimates instead.

import { useSearchParams } from "react-router-dom";
import type { IntegrationUsage } from "../api/types";
import AdvisorPanel from "../components/AdvisorPanel";
import UsageReport from "../components/usage/UsageReport";
import { nearEntityLimit } from "../lib/entityLimit";
import { formatNumber } from "../lib/format";
import { useLicense } from "../lib/useLicense";
import { usePageTitle } from "../lib/usePageTitle";

export default function Usage() {
  usePageTitle("Usage");
  // Two tabs on one page (design §8.4): what this cell stores, and what
  // of it anybody uses. The second question only makes sense next to the
  // first, which is why the advisor is not its own nav entry.
  const [params, setParams] = useSearchParams();
  const tab = params.get("tab") === "advisor" ? "advisor" : "report";
  const setTab = (t: "report" | "advisor") => {
    const next = new URLSearchParams(params);
    if (t === "report") next.delete("tab");
    else next.set("tab", t);
    setParams(next, { replace: true });
  };
  const { status, loading } = useLicense();

  return (
    <div>
      <div className="page__header">
        <div>
          <h1 className="page__title">Usage</h1>
          <p className="page__subtitle">
            What this cell ingests and stores, what your health checks and alert rules actually use, and how many
            integrations and systems your plan covers.
          </p>
        </div>
      </div>

      {/* licensed integration usage: the X-of-Y KPI against the license cap */}
      <IntegrationKpiCard usage={status?.integration_usage} loading={loading} />

      <div className="level-seg" role="tablist" aria-label="Usage view" style={{ marginBottom: 16 }}>
        <button
          role="tab"
          aria-selected={tab === "report"}
          className={`level-seg__btn${tab === "report" ? " is-active" : ""}`}
          onClick={() => setTab("report")}
        >
          Report
        </button>
        <button
          role="tab"
          aria-selected={tab === "advisor"}
          className={`level-seg__btn${tab === "advisor" ? " is-active" : ""}`}
          onClick={() => setTab("advisor")}
        >
          Advisor
        </button>
      </div>

      {tab === "report" ? <UsageReport /> : <AdvisorPanel />}
    </div>
  );
}

// The licensed-usage KPI: "5 of 25" (or "1 of unlimited") monitored entities —
// integrations + systems — with a breakdown sub-line. Tinted neutral /
// warning (close to the cap, see nearEntityLimit) / error (cap reached).
function IntegrationKpiCard({ usage, loading }: { usage?: IntegrationUsage; loading: boolean }) {
  if (loading || !usage) {
    return (
      <div className="card" style={{ padding: "12px 16px", marginBottom: 16 }}>
        <span className="muted" style={{ fontSize: 13 }}>
          {loading ? "Loading usage…" : "Usage unavailable."}
        </span>
      </div>
    );
  }
  const { used, integration_count, system_count, limit, unlimited, over_limit } = usage;
  const near = !unlimited && !over_limit && nearEntityLimit(used, limit);
  const tone: "ok" | "warn" | "error" = unlimited ? "ok" : over_limit ? "error" : near ? "warn" : "ok";
  const palette = {
    ok: { bg: "var(--surface-2)", border: "var(--border)", ink: "var(--ink)" },
    warn: { bg: "var(--warn-soft)", border: "var(--warn)", ink: "var(--warn-ink)" },
    error: { bg: "var(--err-soft)", border: "var(--err)", ink: "var(--err-ink)" },
  }[tone];
  const value = unlimited
    ? `${formatNumber(used)} of unlimited`
    : `${formatNumber(used)} of ${formatNumber(limit)}`;
  const left = unlimited ? 0 : limit - used;
  const msg = unlimited
    ? "Unlimited on your plan."
    : over_limit
      ? "You've reached your plan's limit — upgrade to add more."
      : near
        ? `Approaching your plan limit — ${left} left.`
        : "";
  const breakdown = `${formatNumber(integration_count)} integration${integration_count === 1 ? "" : "s"} + ${formatNumber(system_count)} system${system_count === 1 ? "" : "s"}`;
  return (
    <div
      className="card"
      style={{ padding: "12px 16px", marginBottom: 16, background: palette.bg, borderLeft: `4px solid ${palette.border}` }}
    >
      <div style={{ display: "flex", alignItems: "baseline", gap: 12, flexWrap: "wrap" }}>
        <span style={{ fontSize: 20, fontWeight: 700, color: palette.ink, fontVariantNumeric: "tabular-nums" }}>{value}</span>
        <span className="muted" style={{ fontSize: 12.5 }}>integrations &amp; systems</span>
        {msg && (
          <span style={{ fontSize: 12.5, color: palette.ink, marginLeft: "auto" }}>{msg}</span>
        )}
      </div>
      <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>{breakdown}</div>
    </div>
  );
}
