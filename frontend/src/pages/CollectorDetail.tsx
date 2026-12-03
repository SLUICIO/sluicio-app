// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// One collector (Beta): what it reports about itself, its health, and the
// configuration it runs with its history. Configurations are always
// masked by the server; this page never sees a secret.

import { useEffect, useState } from "react";
import {
  Link,
  useNavigate,
  useParams,
  useSearchParams,
} from "react-router-dom";
import { api } from "../api/client";
import type {
  AdvisorCollectorChange,
  CollectorConfigResponse,
  CollectorDetailResponse,
  CollectorHealth,
  CollectorValidation,
} from "../api/types";
import { formatDateTime, formatRelative } from "../lib/format";
import { usePageTitle } from "../lib/usePageTitle";
import { useBreadcrumbLeaf } from "../lib/breadcrumb";
import KVTable, { attributeRows } from "../components/primitives/KVTable";
import StatusPip from "../components/primitives/StatusPip";
import SyntaxView from "../components/SyntaxView";
import BetaBadge from "../components/BetaBadge";
import TabStrip from "../components/primitives/TabStrip";
import SendConfigDrawer from "../components/collectors/SendConfigDrawer";
import DeploymentsPanel from "../components/collectors/DeploymentsPanel";
import DiffExport from "../components/collectors/DiffExport";
import ConfigCheckResult, {
  configErrors,
} from "../components/collectors/ConfigCheckResult";
import { checkCollectorConfig } from "../lib/collectorCheck";
import { EditDrawer } from "../components/primitives";
import { driftSummary, isDrifted } from "../lib/collectorDrift";
import { plainSecretsSummary } from "../lib/plainSecrets";
import { useFeature } from "../lib/useLicense";
import { useCurrentUser } from "../lib/useCurrentUser";
import {
  otelflowConfigHeight,
  otelflowFrameHeight,
  otelflowEmbedUrl,
  otelflowFallbackVersion,
  otelflowMeta,
  otelflowPayload,
} from "../lib/otelflowEmbed";
import { KindBadge, collectorName, collectorStatus } from "./Collectors";

function Section({
  title,
  subtitle,
  children,
}: {
  title: string;
  subtitle?: string;
  children: React.ReactNode;
}) {
  return (
    <section className="rounded-lg border bg-surface-2">
      <div className="border-b border-border px-4 py-3">
        <h2 style={{ margin: 0, fontSize: 15, fontWeight: 600 }}>{title}</h2>
        {subtitle && (
          <div className="muted" style={{ fontSize: 12.5 }}>
            {subtitle}
          </div>
        )}
      </div>
      <div style={{ padding: "12px 16px" }}>{children}</div>
    </section>
  );
}

function healthRows(
  h: CollectorHealth,
  prefix = "",
): { k: string; v: React.ReactNode }[] {
  const rows: { k: string; v: React.ReactNode }[] = [
    {
      k: prefix || "collector",
      v: (
        <span>
          <StatusPip
            kind={h.healthy ? "ok" : "err"}
            label={h.status || (h.healthy ? "healthy" : "unhealthy")}
          />
          {h.last_error && (
            <span
              className="mono"
              style={{ marginLeft: 8, color: "var(--err-ink)" }}
            >
              {h.last_error}
            </span>
          )}
        </span>
      ),
    },
  ];
  for (const [name, c] of Object.entries(h.components ?? {}).sort(([a], [b]) =>
    a.localeCompare(b),
  )) {
    rows.push(...healthRows(c, prefix ? `${prefix} / ${name}` : name));
  }
  return rows;
}

// OtelflowEmbed shows the configuration with the cell's own OTelFlow, read
// only: the pipeline (Flow) or OTelFlow's own config viewer with its
// highlighting and line diagnostics (YAML), so both views look and behave
// like OTelFlow. The configuration travels in the URL fragment of the
// iframe, so it reaches neither OTelFlow's server nor anything outside
// the cell.
//
// OTelFlow marks an error only on its component (Flow) or line (YAML) and
// counts them in its bar at the frame's foot, so the errors are listed
// above the frame as well, where they are read without scrolling.
function OtelflowEmbed({
  collectorId,
  base,
  yaml,
  version,
  view,
  written,
}: {
  collectorId: string;
  base: string;
  yaml: string;
  version: string;
  view: "canvas" | "config";
  written: boolean;
}) {
  const [payload, setPayload] = useState<string | null>(null);
  const [fallback, setFallback] = useState<string | null>(null);
  const [validation, setValidation] = useState<CollectorValidation | null>(
    null,
  );
  // Measured once, like the Logs view: the frame fits the window it opens in.
  const [viewport] = useState(() =>
    typeof window !== "undefined" ? window.innerHeight : 900,
  );
  useEffect(() => {
    let cancelled = false;
    setValidation(null);
    // Only to list the errors; when OTelFlow cannot check, the frame says
    // so itself and there is nothing to add here.
    checkCollectorConfig(collectorId, yaml, !written)
      .then((r) => !cancelled && setValidation(r.validation ?? null))
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [collectorId, yaml, written]);
  useEffect(() => {
    let cancelled = false;
    otelflowPayload(yaml, version, !written).then(
      (p) => !cancelled && setPayload(p),
    );
    return () => {
      cancelled = true;
    };
  }, [yaml, version, written]);
  useEffect(() => {
    let cancelled = false;
    otelflowMeta(base).then(
      (m) => !cancelled && setFallback(otelflowFallbackVersion(m, version)),
    );
    return () => {
      cancelled = true;
    };
  }, [base, version]);
  if (!payload) return null;
  const root = base.endsWith("/") ? base : base + "/";
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
      <div
        className="muted"
        style={{
          fontSize: 12.5,
          display: "flex",
          gap: 12,
          alignItems: "baseline",
        }}
      >
        <span>
          {written
            ? "The configuration as written, checked by OTelFlow. Secrets are masked."
            : "The effective configuration, checked by OTelFlow as the collector reported it: with its defaults filled in and some fields left out (a receiver's scrapers, for example)."}
        </span>
        <a
          href={`${root}#share=${payload}`}
          target="_blank"
          rel="noopener"
          style={{ marginLeft: "auto", whiteSpace: "nowrap" }}
        >
          Open in OTelFlow
        </a>
      </div>
      {validation && configErrors(validation).length > 0 && (
        <ConfigCheckResult
          validation={validation}
          detailsHref={`${root}#share=${payload}`}
        />
      )}
      {fallback && (
        <div
          className="alert alert--warn"
          style={{ margin: 0, fontSize: 12.5 }}
        >
          This OTelFlow does not know collector v{version.replace(/^v/, "")}, so
          it checks the configuration against v{fallback}. Findings may not
          apply to the version the collector runs.
        </div>
      )}
      <iframe
        title={
          view === "canvas"
            ? "Collector pipeline (OTelFlow)"
            : "Collector configuration (OTelFlow)"
        }
        src={otelflowEmbedUrl(base, payload, view)}
        style={{
          width: "100%",
          height: otelflowFrameHeight(
            view === "canvas" ? 480 : otelflowConfigHeight(yaml),
            viewport,
          ),
          border: "1px solid var(--border)",
          borderRadius: 8,
          background: "var(--surface)",
        }}
        loading="lazy"
      />
    </div>
  );
}

// The tabs, in order. ?tab= keeps the choice in the URL, so a link or a
// reload lands on the same tab.
const TABS = [
  { key: "agent", label: "Agent" },
  { key: "health", label: "Health" },
  { key: "configuration", label: "Configuration" },
  { key: "deployments", label: "Deployments" },
] as const;
type TabKey = (typeof TABS)[number]["key"];

export default function CollectorDetail() {
  const { id = "" } = useParams();
  const { otelflowUrl } = useCurrentUser();
  const navigate = useNavigate();
  const [removeError, setRemoveError] = useState<string | null>(null);
  const [sending, setSending] = useState(false);
  const [accepting, setAccepting] = useState(false);
  const stampEntitled = useFeature("advisor");
  const [stampChange, setStampChange] = useState<AdvisorCollectorChange | null>(
    null,
  );
  const [stampError, setStampError] = useState<string | null>(null);
  // Bumped after a send, so the Deployments tab reloads.
  const [sentKey, setSentKey] = useState(0);
  const [searchParams, setSearchParams] = useSearchParams();
  const tab: TabKey =
    TABS.find((t) => t.key === searchParams.get("tab"))?.key ?? "agent";
  const selectTab = (key: TabKey) =>
    setSearchParams(
      (prev) => {
        const p = new URLSearchParams(prev);
        if (key === "agent") p.delete("tab");
        else p.set("tab", key);
        return p;
      },
      { replace: true },
    );
  const [detail, setDetail] = useState<CollectorDetailResponse | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [version, setVersion] = useState<string>("latest");
  const [config, setConfig] = useState<CollectorConfigResponse | null>(null);
  const [configError, setConfigError] = useState<string | null>(null);

  const name = detail ? collectorName(detail.collector) : null;
  usePageTitle(name ?? "Collector");
  useBreadcrumbLeaf(name);

  useEffect(() => {
    api
      .getCollector(id)
      .then(setDetail)
      .catch((e) => setError(String((e as Error).message ?? e)));
  }, [id]);
  const [volume, setVolume] = useState<{
    volume: { spans: number; metric_points: number; log_records: number };
    window_hours: number;
  } | null>(null);
  const stamped = !!detail?.stamped;
  const pipelineOwned = detail?.collector.config_owner === "pipeline";
  useEffect(() => {
    if (!stamped || !stampEntitled) return;
    api
      .collectorVolume(id)
      .then(setVolume)
      .catch(() => setVolume(null));
  }, [id, stamped, stampEntitled]);

  const hasConfig =
    !!detail && detail.config_storage && detail.history.length > 0;
  useEffect(() => {
    if (!hasConfig) return;
    setConfigError(null);
    api
      .getCollectorConfig(id, version)
      .then(setConfig)
      .catch((e) => setConfigError(String((e as Error).message ?? e)));
  }, [id, version, hasConfig]);

  if (error)
    return (
      <div className="alert alert--error">
        Failed to load collector: {error}
      </div>
    );
  if (!detail) return <div className="placeholder">Loading…</div>;
  const c = detail.collector;
  const st = collectorStatus(c);
  // The collector reports one unnamed file; the flow view draws that one.
  // The configuration as written (the extension's reports_raw_config, or
  // what a supervisor merged) is what the views show first; the effective
  // configuration fills in defaults and leaves fields out, so it is a
  // second choice. ?rep=effective switches when both are there.
  const rawFile = config?.files.find((f) => f.name === "raw");
  const effectiveFile = config?.files.find((f) => f.name === "");
  const hasBoth = !!rawFile && !!effectiveFile;
  const rep: "written" | "effective" =
    rawFile && !(hasBoth && searchParams.get("rep") === "effective")
      ? "written"
      : "effective";
  const mainFile =
    (rep === "written" ? rawFile : effectiveFile) ?? config?.files[0];
  const otherRep = rep === "written" ? effectiveFile : rawFile;
  const selectRep = (r: "written" | "effective") =>
    setSearchParams(
      (prev) => {
        const p = new URLSearchParams(prev);
        if (r === "written") p.delete("rep");
        else p.set("rep", r);
        return p;
      },
      { replace: true },
    );
  const canFlow = !!otelflowUrl && !!mainFile && !mainFile.hidden;
  // Flow by default where it can be drawn; ?view=yaml remembers the code
  // view in the URL like the tab.
  const configView: "flow" | "yaml" =
    canFlow && searchParams.get("view") !== "yaml" ? "flow" : "yaml";
  const selectConfigView = (v: "flow" | "yaml") =>
    setSearchParams(
      (prev) => {
        const p = new URLSearchParams(prev);
        if (v === "flow") p.delete("view");
        else p.set("view", v);
        return p;
      },
      { replace: true },
    );

  return (
    <div>
      <div className="page__header">
        <div>
          <h1 className="page__title">
            {collectorName(c)}
            <BetaBadge />
          </h1>
          <p className="page__subtitle">
            <KindBadge kind={c.kind} />{" "}
            <StatusPip kind={st.kind} label={st.label} /> in team{" "}
            <Link to="/collectors">{c.group_name}</Link>, last seen{" "}
            {formatRelative(c.last_seen_at)}.
          </p>
        </div>
        {detail.can_manage && !c.online && (
          <div className="toolbar">
            <button
              className="btn"
              onClick={async () => {
                if (
                  !confirm(
                    `Remove ${collectorName(c)} and its configuration history? It reappears if it connects again.`,
                  )
                )
                  return;
                try {
                  await api.deleteCollector(c.id);
                  navigate("/collectors");
                } catch (e) {
                  setRemoveError(String((e as Error).message ?? e));
                }
              }}
            >
              Remove collector
            </button>
          </div>
        )}
      </div>
      {removeError && <div className="alert alert--error">{removeError}</div>}
      {(c.plain_secrets?.length ?? 0) > 0 && (
        <div className="alert alert--warn">
          {plainSecretsSummary(c.plain_secrets)} Written into the configuration,
          a secret sits in a file on the host and in every copy of it. Set it as
          an environment variable there and refer to it as{" "}
          <code>{"${env:NAME}"}</code>.
          {c.plain_secrets_at &&
            ` Since ${formatRelative(c.plain_secrets_at)}.`}
        </div>
      )}
      {isDrifted(c.drift) && (
        <div className="alert alert--warn">
          {driftSummary(c.drift)} Its local configuration files were probably
          edited on the host, or something else changed its configuration. Undo
          the change on the host, or accept it if it is meant to stay.
          {c.drift?.accepted_at &&
            ` Measured from the configuration ${c.drift.accepted_by || "someone"} accepted ${formatRelative(c.drift.accepted_at)}.`}{" "}
          {detail.can_push && (
            <button
              className="btn btn--link"
              disabled={accepting}
              onClick={async () => {
                if (
                  !confirm(
                    "Accept the collector's configuration as it is now? Nothing is sent to it; drift is measured from here until the next change sent from Sluicio.",
                  )
                )
                  return;
                setAccepting(true);
                try {
                  await api.acceptCollectorDrift(c.id);
                  setDetail(await api.getCollector(c.id));
                } catch (e) {
                  setRemoveError(String((e as Error).message ?? e));
                } finally {
                  setAccepting(false);
                }
              }}
            >
              Accept as the new baseline
            </button>
          )}
          {tab !== "deployments" && (
            <button
              className="btn btn--link"
              onClick={() => selectTab("deployments")}
            >
              Show deployments
            </button>
          )}
        </div>
      )}

      <TabStrip
        ariaLabel="Collector sections"
        items={TABS.filter(
          // Only the supervisor type is sent configurations.
          (t) => t.key !== "deployments" || c.kind === "supervisor",
        ).map((t) => ({
          key: t.key,
          label: t.label,
          active: tab === t.key,
          onClick: () => selectTab(t.key),
          count: t.key === "configuration" ? detail.history.length : undefined,
          countTitle: t.key === "configuration" ? "Stored versions" : undefined,
        }))}
      />

      <div
        style={{
          display: "flex",
          flexDirection: "column",
          gap: 16,
          marginTop: 16,
        }}
      >
        {tab === "agent" && (
          <Section
            title="Agent"
            subtitle="What the collector reported when it connected"
          >
            <KVTable
              variant="mono"
              rows={[
                {
                  k: "instance_uid",
                  v: c.instance_uid,
                  copyValue: c.instance_uid,
                },
                { k: "team", v: c.group_name, copyValue: null },
                {
                  k: "type",
                  v:
                    c.kind === "supervisor"
                      ? "supervisor (accepts remote configuration)"
                      : "extension (read only)",
                  copyValue: null,
                },
                { k: "transport", v: c.transport || "-", copyValue: null },
                {
                  k: "remote address",
                  v: c.remote_addr || "-",
                  copyValue: c.remote_addr || null,
                },
                {
                  k: "first seen",
                  v: formatDateTime(c.first_seen_at),
                  copyValue: null,
                },
                {
                  k: "last seen",
                  v: formatDateTime(c.last_seen_at),
                  copyValue: null,
                },
                {
                  k: "capabilities",
                  v: c.capabilities.join(", ") || "-",
                  copyValue: null,
                },
                ...attributeRows(c.description),
              ]}
            />
          </Section>
        )}
        {tab === "agent" && c.kind === "supervisor" && stampEntitled && (
          <Section
            title="Collector stamp"
            subtitle="Whether Sluicio can tell which telemetry came through this collector"
          >
            {detail.stamped ? (
              <p className="muted" style={{ margin: 0, fontSize: 13 }}>
                This collector puts its id on the data it sends to Sluicio (
                <code>sluicio.collector.id</code>), so suggestions and their
                effect can be tied to it.
                {volume &&
                  ` In the last ${volume.window_hours} hours it carried ${volume.volume.spans.toLocaleString()} spans, ${volume.volume.metric_points.toLocaleString()} metric data points and ${volume.volume.log_records.toLocaleString()} log records.`}
              </p>
            ) : (
              <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
                <p className="muted" style={{ margin: 0, fontSize: 13 }}>
                  Not stamped: Sluicio cannot tell which telemetry came through
                  this collector. The stamp adds{" "}
                  <code>sluicio.collector.id</code> to what it sends to Sluicio
                  only, kept apart from your attributes; data already stamped by
                  a collector before it keeps that stamp. It changes the
                  collector&apos;s configuration, so the team approves it.
                </p>
                {stampError && (
                  <div className="alert alert--error" style={{ margin: 0 }}>
                    {stampError}
                  </div>
                )}
                {detail.can_push && (
                  <div>
                    <button
                      className="btn"
                      onClick={async () => {
                        setStampError(null);
                        try {
                          const ch = await api.previewCollectorStamp(c.id);
                          if (ch.unavailable || !ch.config) {
                            setStampError(
                              ch.unavailable
                                ? `It cannot be stamped: ${ch.unavailable}.`
                                : "It is stamped already.",
                            );
                            return;
                          }
                          setStampChange(ch);
                        } catch (e) {
                          setStampError(String((e as Error).message ?? e));
                        }
                      }}
                    >
                      {pipelineOwned
                        ? "Get the stamp as a diff"
                        : "Propose the collector stamp"}
                    </button>
                  </div>
                )}
              </div>
            )}
          </Section>
        )}

        {tab === "agent" && c.kind === "supervisor" && (
          <Section
            title="Configuration owner"
            subtitle="Who changes this collector's configuration"
          >
            <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
              <p className="muted" style={{ margin: 0, fontSize: 13 }}>
                {pipelineOwned
                  ? "The team's own pipeline owns it. Sluicio sends nothing from here (a pipeline that deploys through Sluicio still can, with an API token), offers its changes as a diff to make in the repository, and does not flag drift."
                  : "Sluicio owns it: changes are made and sent from here. If the team's pipeline deploys this collector's configuration, make the pipeline its owner, so the two do not overwrite each other."}
              </p>
              {detail.can_manage && (
                <label
                  style={{
                    display: "flex",
                    alignItems: "center",
                    gap: 8,
                    fontSize: 13,
                  }}
                >
                  Owner
                  <select
                    className="search__input"
                    style={{ maxWidth: 260 }}
                    value={c.config_owner ?? "sluicio"}
                    onChange={async (e) => {
                      const owner = e.target.value as "sluicio" | "pipeline";
                      if (
                        !confirm(
                          owner === "pipeline"
                            ? "Make the team's pipeline the owner? Sluicio will send nothing to this collector from here."
                            : "Make Sluicio the owner? Changes are then sent from here, and drift is flagged again.",
                        )
                      )
                        return;
                      try {
                        await api.setCollectorOwner(c.id, owner);
                        setDetail(await api.getCollector(c.id));
                      } catch (err) {
                        setRemoveError(String((err as Error).message ?? err));
                      }
                    }}
                  >
                    <option value="sluicio">Sluicio</option>
                    <option value="pipeline">The team&apos;s pipeline</option>
                  </select>
                </label>
              )}
            </div>
          </Section>
        )}

        {tab === "health" && (
          <Section
            title="Health"
            subtitle={
              c.online
                ? "As the collector reports it"
                : "Last report before the collector went offline"
            }
          >
            {c.health ? (
              <KVTable
                variant="mono"
                rows={healthRows(c.health).map((r) => ({
                  ...r,
                  copyValue: null,
                }))}
              />
            ) : (
              <div className="muted" style={{ fontSize: 13 }}>
                The collector has not reported its health.
              </div>
            )}
          </Section>
        )}

        {tab === "configuration" && (
          <Section
            title="Configuration"
            subtitle="The configuration the collector reports, secrets masked. A new version is kept whenever it changes."
          >
            {!detail.config_storage ? (
              <div className="alert alert--warn" style={{ margin: 0 }}>
                Configurations are not stored on this cell:{" "}
                <code>SLUICIO_COLLECTOR_CONFIG_KEY</code> is not set.
              </div>
            ) : detail.history.length === 0 ? (
              <div className="muted" style={{ fontSize: 13 }}>
                The collector has not reported a configuration. The OpAMP
                extension needs <code>reports_effective_config: true</code>.
              </div>
            ) : (
              <div
                style={{ display: "flex", flexDirection: "column", gap: 10 }}
              >
                <div
                  style={{
                    display: "flex",
                    alignItems: "center",
                    gap: 12,
                    flexWrap: "wrap",
                  }}
                >
                  <label
                    style={{
                      display: "flex",
                      alignItems: "center",
                      gap: 8,
                      fontSize: 13,
                    }}
                  >
                    Version
                    <select
                      className="search__input"
                      value={version}
                      onChange={(e) => setVersion(e.target.value)}
                      style={{ maxWidth: 360 }}
                    >
                      {detail.history.map((v, i) => (
                        <option key={v.id} value={i === 0 ? "latest" : v.id}>
                          {formatDateTime(v.received_at)}
                          {i === 0 ? " (current)" : ""} · {v.hash.slice(0, 8)}
                        </option>
                      ))}
                    </select>
                    <span className="muted">
                      {detail.history.length} version
                      {detail.history.length === 1 ? "" : "s"}
                    </span>
                  </label>
                  <div
                    style={{
                      marginLeft: "auto",
                      display: "flex",
                      gap: 8,
                      flexWrap: "wrap",
                    }}
                  >
                    {detail.can_push &&
                      !pipelineOwned &&
                      version === "latest" &&
                      rawFile && (
                        <button
                          className="btn primary"
                          onClick={() => setSending(true)}
                        >
                          {detail.require_approval
                            ? "Propose a change"
                            : "Change configuration"}
                        </button>
                      )}
                    {pipelineOwned && (
                      <span className="muted" style={{ fontSize: 12.5 }}>
                        Owned by the team&apos;s pipeline: changed there, not
                        here.
                      </span>
                    )}
                    {hasBoth && (
                      <div
                        className="m-seg"
                        role="radiogroup"
                        aria-label="Configuration shown"
                      >
                        {(
                          [
                            ["written", "As written"],
                            ["effective", "Effective"],
                          ] as const
                        ).map(([r, label]) => (
                          <button
                            key={r}
                            type="button"
                            role="radio"
                            aria-checked={rep === r}
                            className={`m-seg-b ${rep === r ? "on" : ""}`}
                            onClick={() => selectRep(r)}
                          >
                            {label}
                          </button>
                        ))}
                      </div>
                    )}
                    {canFlow && (
                      <div
                        className="m-seg"
                        role="radiogroup"
                        aria-label="Configuration view"
                      >
                        {(
                          [
                            ["flow", "Flow"],
                            ["yaml", "YAML"],
                          ] as const
                        ).map(([v, label]) => (
                          <button
                            key={v}
                            type="button"
                            role="radio"
                            aria-checked={configView === v}
                            className={`m-seg-b ${configView === v ? "on" : ""}`}
                            onClick={() => selectConfigView(v)}
                          >
                            {label}
                          </button>
                        ))}
                      </div>
                    )}
                  </div>
                </div>
                {configError && (
                  <div className="alert alert--error">{configError}</div>
                )}
                {config && !rawFile && (
                  <div className="muted" style={{ fontSize: 12.5 }}>
                    To see the configuration as written, set{" "}
                    <code>reports_raw_config: true</code> on the
                    collector&apos;s OpAMP extension.
                    {detail.can_push &&
                      " Changing it from Sluicio needs that too: the effective configuration leaves fields out, and sending it back would drop them."}
                  </div>
                )}
                {canFlow && mainFile && (
                  <OtelflowEmbed
                    key={`${configView}-${rep}`}
                    collectorId={c.id}
                    written={rep === "written" && !!rawFile}
                    base={otelflowUrl}
                    yaml={mainFile.body}
                    version={c.description["service.version"] ?? ""}
                    view={configView === "flow" ? "canvas" : "config"}
                  />
                )}
                {config?.files
                  .filter((f) => f !== otherRep && !(canFlow && f === mainFile))
                  .map((f) => (
                    <div key={f.name}>
                      {config.files.length > 1 && (
                        <div
                          className="mono muted"
                          style={{ fontSize: 12, marginBottom: 4 }}
                        >
                          {f.name || "(main)"}
                        </div>
                      )}
                      {f.hidden ? (
                        <div
                          className="alert alert--warn"
                          style={{ margin: 0 }}
                        >
                          This file could not be read to mask its secrets, so it
                          is not shown.
                        </div>
                      ) : (
                        <SyntaxView
                          content={f.body}
                          format="yaml"
                          maxHeight={600}
                        />
                      )}
                    </div>
                  ))}
              </div>
            )}
          </Section>
        )}

        {tab === "deployments" && (
          <Section
            title="Deployments"
            subtitle="Configurations sent to this collector from Sluicio, and what it said about each."
          >
            <DeploymentsPanel
              collectorId={c.id}
              canPush={detail.can_push && !pipelineOwned}
              refreshKey={sentKey}
            />
          </Section>
        )}
        {stampChange && pipelineOwned && (
          <EditDrawer
            title={`The collector stamp: ${collectorName(c)}`}
            width="wide"
            onClose={() => setStampChange(null)}
          >
            <DiffExport
              before={stampChange.before}
              after={stampChange.config}
              file={`${collectorName(c)}.yaml`}
            />
          </EditDrawer>
        )}
        {stampChange && !pipelineOwned && (
          <SendConfigDrawer
            collectorId={c.id}
            collectorName={collectorName(c)}
            current={stampChange.before}
            initial={stampChange.config}
            stamp
            requireApproval
            onClose={() => setStampChange(null)}
            onSent={() => setSentKey((k) => k + 1)}
          />
        )}
        {sending && rawFile && (
          <SendConfigDrawer
            collectorId={c.id}
            collectorName={collectorName(c)}
            current={rawFile.body}
            requireApproval={detail.require_approval}
            otelflowBase={otelflowUrl || undefined}
            version={c.description["service.version"] ?? ""}
            onClose={() => setSending(false)}
            onSent={() => setSentKey((k) => k + 1)}
          />
        )}
      </div>
    </div>
  );
}
