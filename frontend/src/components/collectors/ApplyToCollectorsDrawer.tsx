// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Applying a change to collectors: an Advisor suggestion (stage 3), or a
// trim from the Trim ingestion panels. Each row says where the change
// would go and where it would not, and, for collectors that stamp their
// data, how much of it came through them; those that carry it are ticked
// to begin with. One collector opens in the usual send drawer, on its
// review, where the change can be adjusted in OTelFlow. Several are
// reviewed together and sent together: one change per collector, each
// to the team that owns that collector. An Advisor change is always
// proposed for approval; any other follows the team's own setting.

import {
  lazy,
  Suspense,
  useEffect,
  useMemo,
  useState,
  type ReactNode,
} from "react";
import { Link } from "react-router-dom";
import { api } from "../../api/client";
import type {
  AdvisorCollectorChange,
  AdvisorCollectorRow,
  CollectorSendResult,
  CollectorValidation,
} from "../../api/types";
import { EditDrawer } from "../primitives";
import ConfigDiff from "./ConfigDiff";
import DiffExport from "./DiffExport";
import SendConfigDrawer from "./SendConfigDrawer";
import { checkCollectorConfig } from "../../lib/collectorCheck";
import { useCurrentUser } from "../../lib/useCurrentUser";
import { otelflowCanEdit, otelflowMeta } from "../../lib/otelflowEmbed";
import OtelflowEditor from "./OtelflowEditor";

const CodeEditor = lazy(() => import("../CodeEditor"));

// ApplySource is what is applied and how: the Advisor's suggestion, or a
// trim.
export interface ApplySource {
  // What the change does, in a few words ("Drop DEBUG logs of orders").
  title: string;
  // How the collectors were chosen and where the change goes.
  lead: ReactNode;
  // Options above the list (the Advisor's hash or delete).
  options?: ReactNode;
  // Changes when an option does, so a preview is made again.
  key: string;
  list: () => Promise<AdvisorCollectorRow[]>;
  preview: (collectorId: string) => Promise<AdvisorCollectorChange>;
  send: (
    collectorId: string,
    config: string,
    message: string,
    force: boolean,
  ) => Promise<CollectorSendResult>;
  // Every change waits for the owner team's approval (the Advisor).
  alwaysProposed: boolean;
  // Rows say how much of the telemetry each collector carried (the
  // Advisor, which knows what the change acts on).
  carried?: boolean;
  messagePlaceholder: string;
  // Sent with the single collector's change (the Advisor suggestion).
  suggestionId?: string;
  suggestionHash?: boolean;
}

type Prepared = {
  row: AdvisorCollectorRow;
  change: AdvisorCollectorChange;
  validation: CollectorValidation | null;
  checked: boolean;
  // OTelFlow is configured but could not check this change.
  checkError?: string;
  errors: number;
};

type Outcome = {
  row: AdvisorCollectorRow;
  ok: boolean;
  proposed: boolean;
  note: string;
};

const nameOf = (r: AdvisorCollectorRow) =>
  r.collector.description["host.name"] || r.collector.instance_uid;

const applies = (r: AdvisorCollectorRow) =>
  !r.unavailable && !r.already_dropped && r.changed.length > 0;

// A collector whose configuration the team's pipeline owns gets the change
// as a diff instead of a proposal.
const pipelineOwned = (r: AdvisorCollectorRow) =>
  r.collector.config_owner === "pipeline";

const usable = (r: AdvisorCollectorRow) => applies(r) && !pipelineOwned(r);

export default function ApplyToCollectorsDrawer({
  source,
  onClose,
}: {
  source: ApplySource;
  onClose: () => void;
}) {
  const { otelflowUrl } = useCurrentUser();
  const [rows, setRows] = useState<AdvisorCollectorRow[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const [single, setSingle] = useState<{
    row: AdvisorCollectorRow;
    change: AdvisorCollectorChange;
    requireApproval: boolean;
  } | null>(null);
  const [prepared, setPrepared] = useState<Prepared[] | null>(null);
  const [open, setOpen] = useState<string | null>(null);
  // A prepared change taken further before it is sent: its collector and
  // the text being edited.
  const [editing, setEditing] = useState<{ id: string; draft: string } | null>(
    null,
  );
  const [canFlow, setCanFlow] = useState(false);
  useEffect(() => {
    if (!otelflowUrl) return;
    let cancelled = false;
    otelflowMeta(otelflowUrl).then(
      (m) => !cancelled && setCanFlow(otelflowCanEdit(m)),
    );
    return () => {
      cancelled = true;
    };
  }, [otelflowUrl]);
  const [viewport] = useState(() =>
    typeof window !== "undefined" ? window.innerHeight : 900,
  );

  // keepEdit checks the edited text again and puts it in place of the
  // prepared change, so what is reviewed and sent is what was edited.
  const keepEdit = async () => {
    if (!editing || !prepared) return;
    setBusy(true);
    setError(null);
    try {
      const v = await checkCollectorConfig(editing.id, editing.draft);
      setPrepared(
        prepared.map((p) =>
          p.row.collector.id !== editing.id
            ? p
            : {
                ...p,
                change: { ...p.change, config: editing.draft },
                validation: v.validation ?? null,
                checked: v.checked,
                checkError: v.check_error,
                errors: (v.validation?.diagnostics ?? []).filter(
                  (d) => d.severity === "error",
                ).length,
              },
        ),
      );
      setOpen(editing.id);
      setEditing(null);
    } catch (e) {
      setError(String((e as Error).message ?? e));
    } finally {
      setBusy(false);
    }
  };
  const [message, setMessage] = useState("");
  const [outcomes, setOutcomes] = useState<Outcome[] | null>(null);
  const [diffFor, setDiffFor] = useState<{
    id: string;
    change: AdvisorCollectorChange;
  } | null>(null);

  const showDiff = async (r: AdvisorCollectorRow) => {
    if (diffFor?.id === r.collector.id) {
      setDiffFor(null);
      return;
    }
    setError(null);
    try {
      const change = await preview(r);
      if (change.unavailable || !change.config) {
        setError(change.unavailable ?? "Nothing to change on this collector.");
        return;
      }
      setDiffFor({ id: r.collector.id, change });
    } catch (e) {
      setError(String((e as Error).message ?? e));
    }
  };

  useEffect(() => {
    source
      .list()
      .then((list) => {
        setRows(list);
        // The collectors that carry it, by their stamp, to begin with.
        setPicked(
          new Set(
            list
              .filter((c) => usable(c) && (c.carried ?? 0) > 0)
              .map((c) => c.collector.id),
          ),
        );
      })
      .catch((e) => setError(String((e as Error).message ?? e)));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [source.key]);

  const chosen = useMemo(
    () => (rows ?? []).filter((r) => picked.has(r.collector.id)),
    [rows, picked],
  );

  const toggle = (id: string) =>
    setPicked((p) => {
      const n = new Set(p);
      if (n.has(id)) n.delete(id);
      else n.add(id);
      return n;
    });

  const preview = (r: AdvisorCollectorRow) => source.preview(r.collector.id);

  const review = async () => {
    setBusy(true);
    setError(null);
    try {
      if (chosen.length === 1) {
        const change = await preview(chosen[0]);
        if (change.unavailable || !change.config) {
          setError(
            change.unavailable ?? "Nothing to change on this collector.",
          );
          return;
        }
        // The team's own setting, unless every change is proposed.
        const requireApproval =
          source.alwaysProposed ||
          (await api
            .getCollector(chosen[0].collector.id)
            .then((d) => d.require_approval)
            .catch(() => false));
        setSingle({ row: chosen[0], change, requireApproval });
        return;
      }
      const out: Prepared[] = [];
      for (const row of chosen) {
        const change = await preview(row);
        if (change.unavailable || !change.config) {
          throw new Error(
            `${nameOf(row)}: ${change.unavailable ?? "nothing to change"}`,
          );
        }
        const v = await checkCollectorConfig(row.collector.id, change.config);
        const errors = (v.validation?.diagnostics ?? []).filter(
          (d) => d.severity === "error",
        ).length;
        out.push({
          row,
          change,
          validation: v.validation ?? null,
          checked: v.checked,
          checkError: v.check_error,
          errors,
        });
      }
      setPrepared(out);
    } catch (e) {
      setError(String((e as Error).message ?? e));
    } finally {
      setBusy(false);
    }
  };

  const proposeAll = async () => {
    if (!prepared) return;
    setBusy(true);
    const results: Outcome[] = [];
    for (const p of prepared) {
      try {
        const r = await source.send(
          p.row.collector.id,
          p.change.config,
          message,
          p.errors > 0 || p.checkError !== undefined,
        );
        results.push({
          row: p.row,
          ok: true,
          proposed: !!r.proposal,
          note: r.proposal
            ? `Proposed to ${p.row.collector.group_name}.`
            : r.delivered
              ? "Sent."
              : "Stored: the collector gets it when it next connects or polls.",
        });
      } catch (e) {
        results.push({
          row: p.row,
          ok: false,
          proposed: false,
          note: String((e as Error).message ?? e),
        });
      }
    }
    setOutcomes(results);
    setBusy(false);
  };

  if (single) {
    const c = single.row.collector;
    return (
      <SendConfigDrawer
        collectorId={c.id}
        collectorName={nameOf(single.row)}
        current={single.change.before}
        initial={single.change.config}
        suggestionId={source.suggestionId}
        suggestionHash={source.suggestionHash}
        requireApproval={single.requireApproval}
        otelflowBase={otelflowUrl || undefined}
        version={c.description["service.version"] ?? ""}
        onClose={onClose}
        onSent={() => undefined}
      />
    );
  }

  const withErrors = (prepared ?? []).filter((p) => p.errors > 0).length;

  return (
    <EditDrawer
      title={
        editing
          ? `Edit the change: ${nameOf(prepared!.find((p) => p.row.collector.id === editing.id)!.row)}`
          : prepared
            ? "Review the changes"
            : "Apply to collectors"
      }
      width={
        editing ? (canFlow ? "full" : "wide") : prepared ? "wide" : "medium"
      }
      onClose={onClose}
      dirty={!!editing}
    >
      <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
        {editing ? (
          <>
            {canFlow && otelflowUrl ? (
              <OtelflowEditor
                base={otelflowUrl}
                initial={editing.draft}
                version={
                  prepared!.find((p) => p.row.collector.id === editing.id)!.row
                    .collector.description["service.version"] ?? ""
                }
                height={Math.max(420, viewport - 230)}
                onChange={(c) =>
                  setEditing((e) => (e ? { ...e, draft: c.yaml } : e))
                }
              />
            ) : (
              <Suspense
                fallback={<div className="placeholder">Loading editor…</div>}
              >
                <CodeEditor
                  value={editing.draft}
                  onChange={(v) =>
                    setEditing((e) => (e ? { ...e, draft: v } : e))
                  }
                  format="yaml"
                  height={460}
                  showToolbar={false}
                />
              </Suspense>
            )}
            {error && <div className="alert alert--error">{error}</div>}
            <div style={{ display: "flex", gap: 8 }}>
              <button
                className="btn primary"
                disabled={busy}
                onClick={keepEdit}
              >
                {busy ? "Checking…" : "Check and keep"}
              </button>
              <button
                className="btn"
                disabled={busy}
                onClick={() => setEditing(null)}
              >
                Cancel
              </button>
            </div>
          </>
        ) : outcomes ? (
          <>
            <div className="mtbl">
              <div className="mtbl-body">
                {outcomes.map((o) => (
                  <div
                    key={o.row.collector.id}
                    className="mtbl-row"
                    style={{
                      display: "grid",
                      gridTemplateColumns: "1fr 2fr",
                      gap: 8,
                    }}
                  >
                    <div>{nameOf(o.row)}</div>
                    <div
                      className={o.ok ? "muted" : undefined}
                      style={{
                        fontSize: 12.5,
                        color: o.ok ? undefined : "var(--err-ink)",
                      }}
                    >
                      {o.note}
                    </div>
                  </div>
                ))}
              </div>
            </div>
            {outcomes.some((o) => o.proposed) && (
              <div className="alert alert--info" style={{ margin: 0 }}>
                {source.alwaysProposed
                  ? "Each change waits for approval by the team that owns its collector."
                  : "A proposed change waits for approval by the team that owns its collector."}{" "}
                <Link to="/proposals">Open Proposals</Link>
              </div>
            )}
            <div>
              <button className="btn" onClick={onClose}>
                Close
              </button>
            </div>
          </>
        ) : prepared ? (
          <>
            <p className="muted" style={{ margin: 0, fontSize: 13 }}>
              <strong>{source.title}.</strong> One change per collector,{" "}
              {source.alwaysProposed
                ? "each proposed to the team that owns it."
                : "each sent, or proposed where its team requires approval."}
            </p>
            <div className="mtbl">
              <div className="mtbl-body">
                {prepared.map((p) => (
                  <div key={p.row.collector.id}>
                    <div
                      className="mtbl-row"
                      style={{
                        display: "grid",
                        gridTemplateColumns: "1.2fr 1.8fr auto",
                        gap: 8,
                        alignItems: "center",
                      }}
                    >
                      <div style={{ minWidth: 0 }}>
                        <div className="truncate">{nameOf(p.row)}</div>
                        <div className="muted" style={{ fontSize: 12 }}>
                          {p.row.collector.group_name}
                        </div>
                      </div>
                      <div style={{ fontSize: 12.5 }}>
                        {!p.checked ? (
                          <span className="muted">
                            {p.checkError
                              ? "Not checked here: OTelFlow could not be reached. The collector still checks it."
                              : "Not checked here: OTelFlow is not available to this cell."}
                          </span>
                        ) : p.errors > 0 ? (
                          <span style={{ color: "var(--err-ink)" }}>
                            OTelFlow found {p.errors} error
                            {p.errors === 1 ? "" : "s"}
                          </span>
                        ) : (
                          <span className="muted">
                            OTelFlow found no errors
                            {p.validation?.checked_version
                              ? ` (collector v${p.validation.checked_version})`
                              : ""}
                            .
                          </span>
                        )}
                      </div>
                      <div style={{ display: "flex", gap: 6 }}>
                        <button
                          className="btn btn--sm"
                          onClick={() =>
                            setOpen(
                              open === p.row.collector.id
                                ? null
                                : p.row.collector.id,
                            )
                          }
                        >
                          {open === p.row.collector.id
                            ? "Hide change"
                            : "Show change"}
                        </button>
                        <button
                          className="btn btn--sm"
                          disabled={busy}
                          onClick={() =>
                            setEditing({
                              id: p.row.collector.id,
                              draft: p.change.config,
                            })
                          }
                        >
                          Edit
                        </button>
                      </div>
                    </div>
                    {open === p.row.collector.id && (
                      <div style={{ padding: "8px 12px 14px" }}>
                        <ConfigDiff
                          before={p.change.before}
                          after={p.change.config}
                        />
                      </div>
                    )}
                  </div>
                ))}
              </div>
            </div>
            <label
              style={{
                display: "flex",
                flexDirection: "column",
                gap: 4,
                fontSize: 13,
              }}
            >
              Why
              <input
                className="search__input"
                placeholder={source.messagePlaceholder}
                value={message}
                onChange={(e) => setMessage(e.target.value)}
              />
            </label>
            {error && <div className="alert alert--error">{error}</div>}
            <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
              <button
                className="btn primary"
                disabled={busy}
                onClick={proposeAll}
              >
                {busy
                  ? source.alwaysProposed
                    ? "Proposing…"
                    : "Sending…"
                  : `${source.alwaysProposed ? "Propose" : "Send"} ${prepared.length} changes${withErrors > 0 ? " despite errors" : ""}`}
              </button>
              <button
                className="btn"
                disabled={busy}
                onClick={() => setPrepared(null)}
              >
                Back
              </button>
            </div>
          </>
        ) : (
          <>
            <p className="muted" style={{ margin: 0, fontSize: 13 }}>
              <strong>{source.title}.</strong> {source.lead}
            </p>
            {source.options}
            {error && <div className="alert alert--error">{error}</div>}
            {!rows && !error && <div className="placeholder">Loading…</div>}
            {rows && rows.length === 0 && (
              <div className="muted" style={{ fontSize: 13 }}>
                No collector you may change runs under the supervisor, so none
                can be changed from Sluicio. Copy the snippet into the
                collector&apos;s configuration instead.
              </div>
            )}
            {rows && rows.length > 0 && (
              <div className="mtbl">
                <div
                  className="mtbl-head"
                  style={{ gridTemplateColumns: "auto 1.2fr 1.6fr", gap: 8 }}
                >
                  <div />
                  <div>Collector</div>
                  <div>Change</div>
                </div>
                <div className="mtbl-body">
                  {rows.map((r) => (
                    <label
                      key={r.collector.id}
                      className="mtbl-row"
                      style={{
                        display: "grid",
                        gridTemplateColumns: "auto 1.2fr 1.6fr",
                        gap: 8,
                        alignItems: "center",
                        cursor: usable(r) ? "pointer" : "default",
                      }}
                    >
                      <input
                        type="checkbox"
                        disabled={!usable(r)}
                        checked={picked.has(r.collector.id)}
                        onChange={() => toggle(r.collector.id)}
                        aria-label={`Apply to ${nameOf(r)}`}
                      />
                      <div style={{ minWidth: 0 }}>
                        <div className="truncate">{nameOf(r)}</div>
                        <div className="muted" style={{ fontSize: 12 }}>
                          {r.collector.group_name}
                        </div>
                      </div>
                      <div className="muted" style={{ fontSize: 12.5 }}>
                        {source.carried && <div>{carriedLine(r)}</div>}
                        {r.already_dropped
                          ? "Has this change already."
                          : r.unavailable
                            ? `Not here: ${r.unavailable}.`
                            : `Pipelines: ${r.changed.join(", ")}`}
                        {applies(r) && (r.scrape_jobs?.length ?? 0) > 0 && (
                          <div>
                            Dropped where it is scraped:{" "}
                            {scrapeJobsLine(r.scrape_jobs ?? [])}
                          </div>
                        )}
                        {applies(r) && pipelineOwned(r) && (
                          <div style={{ marginTop: 4 }}>
                            Owned by the team&apos;s pipeline.{" "}
                            <button
                              type="button"
                              className="btn btn--sm"
                              onClick={(e) => {
                                e.preventDefault();
                                void showDiff(r);
                              }}
                            >
                              {diffFor?.id === r.collector.id
                                ? "Hide the diff"
                                : "Get the diff"}
                            </button>
                          </div>
                        )}
                        {diffFor?.id === r.collector.id && (
                          <div style={{ marginTop: 8 }}>
                            <DiffExport
                              before={diffFor.change.before}
                              after={diffFor.change.config}
                              file={`${nameOf(r)}.yaml`}
                            />
                          </div>
                        )}
                        {applies(r) && r.skipped.length > 0 && (
                          <div>
                            Left alone:{" "}
                            {r.skipped
                              .map((s) => `${s.pipeline} (${s.reason})`)
                              .join("; ")}
                          </div>
                        )}
                      </div>
                    </label>
                  ))}
                </div>
              </div>
            )}
            {rows && rows.length > 0 && (
              <div>
                <button
                  className="btn primary"
                  disabled={busy || chosen.length === 0}
                  onClick={review}
                >
                  {busy
                    ? "Preparing…"
                    : chosen.length > 1
                      ? `Review ${chosen.length} changes`
                      : "Review the change"}
                </button>
              </div>
            )}
          </>
        )}
      </div>
    </EditDrawer>
  );
}

// scrapeJobsLine names the scrape jobs a metric is dropped in.
function scrapeJobsLine(jobs: { receiver: string; job: string }[]): string {
  return jobs.map((j) => `${j.job} (${j.receiver})`).join(", ");
}

// carriedLine says whether the collector carries this telemetry, from the
// stamp on the data.
function carriedLine(r: AdvisorCollectorRow): string {
  if (!r.stamped) return "Not stamped: Sluicio cannot tell what it carries.";
  if (r.carried === undefined) return "";
  return r.carried > 0
    ? `Carried ${r.carried.toLocaleString()} in the last 24 hours.`
    : "None of it came through here in the last 24 hours.";
}
