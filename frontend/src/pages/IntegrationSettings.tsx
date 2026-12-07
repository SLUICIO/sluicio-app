// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// IntegrationSettings — the per-integration configuration page mounted
// at /integrations/:id/settings. v1 carries the Trace Completion rules
// surface (the SLA we just built). More rule types will land in
// follow-up commits.
//
// Trace completion rules answer: "is this integration finishing its
// traces?" A rule defines:
//   - one or more closing span names (e.g. "Klart", "OrderComplete")
//   - a timeout — if no closing span within N seconds of the first
//     span on the trace, the trace is delayed
//   - a lookback — how far back the evaluator scans (defaults to 4×
//     the timeout if not provided)
//   - severity + channel routing — same channel pool as metric alerts
//
// Sticky delayed: once a trace flips to delayed, the firing stays
// open in alert_instances even if the closing span eventually arrives.
// That matches "you missed the SLA" semantic.

import { FormEvent, Fragment, useEffect, useRef, useState } from "react";
import { Link, useParams } from "react-router-dom";
import { api } from "../api/client";
import IntegrationPageHeader from "../components/IntegrationPageHeader";
import CloneIntegrationButton from "../components/integrations/CloneIntegrationButton";
import PublicBadgeControl from "../components/PublicBadgeControl";
import MessageColumnsEditor from "../components/integrations/MessageColumnsEditor";
import MessageFiltersEditor from "../components/integrations/MessageFiltersEditor";
import MatcherConfig from "../components/MatcherConfig";
import { EditDrawer, TabStrip } from "../components/primitives";
import type {
  AlertRule,
  ExternalLink,
  IntegrationDetail,
  NotificationChannel,
  RuleDelivery,
  TraceCompletionRule,
  TraceCompletionRuleInput,
  TraceCompletionSpan,
  TraceCompletionStage,
} from "../api/types";
import SearchableSelect from "../components/SearchableSelect";
import SendToField from "../components/SendToField";
import { deliveryLabel } from "../lib/delivery";
import { summarizeDryRun, type DryRunSummary } from "../lib/completionDryRun";
import { formatDurationSeconds } from "../lib/format";
import { addSpan, sameSpan, spanLabel, spansOf } from "../lib/completionStages";
import { alertCondition, alertRuleInput, alertSignalLabel } from "../lib/alertRule";
import { CHECK_PARAM } from "../lib/checkEditHref";
import IntegrationProfileSelect from "../components/IntegrationProfileSelect";
import { useCurrentUser } from "../lib/useCurrentUser";
import ResourceGroupsCard from "../components/ResourceGroupsCard";
import ResourceSharesCard from "../components/ResourceSharesCard";
import MetadataPanel from "../components/MetadataPanel";
import { usePageTitle } from "../lib/usePageTitle";
import { useTimeWindow } from "../lib/useTimeWindow";
import HealthChecks from "../components/health/HealthChecks";
import EnvironmentScopeField, { envScopeLabel, envScopePayload, initialEnvScope, type EnvScope } from "../components/health/EnvironmentScopeField";
import DeclaredEnvironments from "../components/integrations/DeclaredEnvironments";
import IntegrationSources from "../components/IntegrationSources";
import LinksEditor from "../components/links/LinksEditor";
import { cleanLinks, linksChanged } from "../lib/externalLinks";
import { useProductName } from "../lib/useProductName";

type TimeUnit = "seconds" | "minutes" | "hours";

// The severity choice as the health check editors show it.
const SEVERITIES: { v: TraceCompletionRule["severity"]; label: string }[] = [
  { v: "info", label: "Info" },
  { v: "warning", label: "Warning" },
  { v: "critical", label: "Critical" },
];

// secondsAs converts a raw second-count to (n, unit) where n is the
// largest whole-number quotient. Used to render the existing rule in
// the unit the operator probably meant.
function secondsAs(s: number): { n: number; unit: TimeUnit } {
  if (s % 3600 === 0) return { n: s / 3600, unit: "hours" };
  if (s % 60 === 0) return { n: s / 60, unit: "minutes" };
  return { n: s, unit: "seconds" };
}

function toSeconds(n: number, unit: TimeUnit): number {
  switch (unit) {
    case "hours":   return n * 3600;
    case "minutes": return n * 60;
    case "seconds": return n;
  }
}

// The settings page groups twelve cards into five tabs.
//
// They were a single column, which meant the notification profile sat
// between the RBAC groups and the metadata fields for no reason other
// than the order they were built in. Twelve cards is past the point where
// scrolling is navigation.
//
// The grouping is by the QUESTION somebody arrived with, not by which
// component renders it. "What does this integration alert on?" is one
// question with four answers - the checks, the alert rules, the
// completion stages and the profile that routes them - and they were
// scattered across the length of the page.
type SettingsTab = "general" | "services" | "messages" | "alerting" | "metadata" | "access";

const TABS: [SettingsTab, string][] = [
  ["general", "General"],
  // Second, because everything to its right acts on what it decides: the
  // message columns and filters on its traffic, the checks and completion
  // rules on its messages. It also has its own save, and General has its
  // own; one tab with two save buttons made "did I save the other part?"
  // a real question.
  ["services", "Services"],
  ["messages", "Messages"],
  ["alerting", "Alerting"],
  ["metadata", "Metadata"],
  ["access", "Access"],
];

export default function IntegrationSettings() {
  const { id = "" } = useParams();
  const { can } = useCurrentUser();
  const isAdmin = can("org.manage");
  const [windowVal] = useTimeWindow();
  // Bumped when the alert-rules card mutates a rule, so the health-check
  // list above it (which fetches independently) does not go stale.
  const [healthReloadKey, setHealthReloadKey] = useState(0);

  const [integration, setIntegration] = useState<IntegrationDetail | null>(null);
  // Scoped manage (RBAC v2): server-computed per integration.
  const canWrite = integration?.can_manage ?? can("integration.write");
  const [rules, setRules] = useState<TraceCompletionRule[]>([]);
  const [alertRules, setAlertRules] = useState<AlertRule[]>([]);
  const [alertDelivery, setAlertDelivery] = useState<Record<string, RuleDelivery>>({});
  const [channels, setChannels] = useState<NotificationChannel[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [editing, setEditing] = useState<TraceCompletionRule | "new" | null>(null);

  usePageTitle(integration ? `${integration.integration.name} · Settings` : "Integration settings");

  const refresh = () => {
    if (!id) return;
    Promise.all([
      api.getIntegration(id, windowVal),
      api.listTraceCompletionRules(id),
      api.listAlertRules({ integration: id }),
      api.listChannels(),
    ])
      .then(([detail, ruleResp, alertResp, chResp]) => {
        setIntegration(detail);
        setRules(ruleResp.rules);
        setAlertRules(alertResp.rules ?? []);
        setAlertDelivery(alertResp.delivery ?? {});
        setChannels(chResp.channels);
      })
      .catch((e) => setError(String((e as Error).message ?? e)));
  };
  // Deep-linkable, matching the service page's ?tab= convention.
  //
  // The ?check= case is the one that matters: checkEditHref sends "edit
  // this failing check" here from the Errors page, and the health-check
  // list opens that rule's drawer on arrival. Behind a tab it is only
  // mounted when Alerting is showing, so without this the link would
  // land on General and the drawer would never open - the exact journey
  // that link exists to make work.
  const initialParams = useRef(new URLSearchParams(window.location.search)).current;
  const [tab, setTab] = useState<SettingsTab>(() => {
    if (initialParams.get(CHECK_PARAM)) return "alerting";
    const t = initialParams.get("tab") as SettingsTab | null;
    return t && TABS.some(([id]) => id === t) ? t : "general";
  });

  // Keep the active tab in the URL so it is a shareable link, preserving
  // whatever else is there (?range= from the header).
  useEffect(() => {
    const params = new URLSearchParams(window.location.search);
    if (tab === "general") params.delete("tab");
    else params.set("tab", tab);
    const next = params.toString();
    const target = `${window.location.pathname}${next ? `?${next}` : ""}`;
    if (target !== `${window.location.pathname}${window.location.search}`) {
      window.history.replaceState(null, "", target);
    }
  }, [tab]);

  useEffect(refresh, [id, windowVal]);

  if (error) return <div className="alert alert--error">Failed to load: {error}</div>;
  if (!integration) return <div className="placeholder">Loading…</div>;

  const onDelete = async (rule: TraceCompletionRule) => {
    if (!confirm(`Delete trace-completion rule "${rule.name}"?`)) return;
    try {
      await api.deleteTraceCompletionRule(id, rule.id);
      refresh();
    } catch (e) {
      alert(String((e as Error).message ?? e));
    }
  };

  return (
    <div className="flex flex-col gap-6">
      <IntegrationPageHeader
        detail={integration}
        actions={
          integration &&
          canWrite && <CloneIntegrationButton integrationId={id} name={integration.integration.name} />
        }
      />
      {/* The integration's OWN tab strip (Overview/Messages/Metrics/…) stays
          hidden here, mirroring the service editor, so this reads as a
          focused settings page. The strip below is a different thing: it
          navigates within these settings, not away from them. */}
      <div>
        <Link className="btn ghost" to={`/integrations/${encodeURIComponent(id)}`}>← Back to integration</Link>
      </div>

      <TabStrip
        ariaLabel="Integration settings sections"
        items={TABS.map(([tabID, label]) => ({
          key: tabID,
          label,
          active: tab === tabID,
          onClick: () => setTab(tabID),
        }))}
      />

      {tab === "general" && (
        <div className="flex flex-col gap-6">
        <IntegrationDetailsEditor
          integrationId={id}
          name={integration.integration.name}
          description={integration.integration.description}
          canWrite={canWrite}
          onSaved={refresh}
        />
        <IntegrationLinksEditor
          integrationId={id}
          links={integration.links ?? []}
          canWrite={canWrite}
          onSaved={(links) => setIntegration((d) => (d ? { ...d, links } : d))}
        />
        </div>
      )}

      {tab === "services" && (
        <div className="flex flex-col gap-6">
          <MatcherConfig
            integrationId={id}
            data={integration}
            canWrite={canWrite}
            windowVal={windowVal}
            onChanged={refresh}
          />
          {/* Metric and log sources (issue #43): telemetry from services
              that are not members, configured beside the members. */}
          <IntegrationSources
            integrationId={id}
            sources={integration.sources ?? []}
            canManage={canWrite}
            onSaved={(sources) => setIntegration((d) => (d ? { ...d, sources } : d))}
          />
        </div>
      )}

      {tab === "messages" && (
        <div className="flex flex-col gap-6">
        {/* Which span attributes this integration shows as columns in its
            Messages list (issue #23). */}
        <MessageColumnsEditor
          integrationID={integration.integration.id}
          value={integration.integration.message_columns ?? []}
          canWrite={canWrite}
          onSaved={refresh}
        />


        {/* Which span attributes this integration can be FILTERED by, and
            what each is called (issue #31). Beside the column editor on
            purpose: same person, same attributes, and a column header and
            the filter that narrows it should read the same. */}
        <MessageFiltersEditor
          integrationID={integration.integration.id}
          value={integration.integration.message_filters ?? []}
          columns={integration.integration.message_columns ?? []}
          canWrite={canWrite}
          onSaved={refresh}
        />
        </div>
      )}

      {tab === "alerting" && (
        <div className="flex flex-col gap-6">
        {/* Health checks for the INTEGRATION itself. The rule row has
            carried integration_id for every signal all along, and each
            evaluator already honours it — this component was simply never
            mounted with scope="integration", so the only way to create one
            was the failed-trace drawer on the Errors breakdown. */}
        {canWrite && <HealthChecks
            scope="integration"
            target={id}
            targetLabel={integration?.integration.name}
            window={windowVal}
            reloadKey={healthReloadKey}
            // Re-reads the integration so its health pill reflects the
            // check that was just added, edited or removed.
            onChanged={refresh}
            onAddCompletion={() => setEditing("new")}
            frame="section"
          />}

        <IntegrationAlertRules
          rules={alertRules}
          delivery={alertDelivery}
          channels={channels}
          canWrite={canWrite}
          onChanged={() => {
            refresh();
            setHealthReloadKey((k) => k + 1);
          }}
          onError={setError}
        />

        <section
          className="overflow-hidden rounded-lg border bg-surface-2"
          style={{ borderColor: "var(--border)" }}
        >
          <div className="flex items-start justify-between gap-4 border-b border-border px-4 py-3">
            <div>
              <h2 className="text-base font-semibold">Trace completion rules</h2>
              <p className="text-xs text-muted mt-1">
                A rule starts from a <b>start span</b> (only traces that
                emit it are evaluated and counted as this integration's
                messages) and walks an ordered chain of stages. Each stage
                must arrive within its timeout of the previous one;
                whichever hop runs late marks the trace delayed and fires
                the integration's alert channels.
              </p>
            </div>
            {isAdmin && (
              <button
                type="button"
                className="btn btn--primary"
                style={{ flexShrink: 0 }}
                onClick={() => setEditing("new")}
              >
                + New rule
              </button>
            )}
          </div>
          <div className="p-4">
            {rules.length === 0 ? (
              <div className="placeholder">
                No trace-completion rules yet.{" "}
                {isAdmin
                  ? <>Click <b>+ New rule</b> to define one.</>
                  : "Ask an org admin to define one."}
              </div>
            ) : (
              <table className="table">
                <thead>
                  <tr>
                    <th>Name</th>
                    <th>Pipeline</th>
                    <th>Severity</th>
                    <th>Sends to</th>
                    <th>Enabled</th>
                    <th></th>
                  </tr>
                </thead>
                <tbody>
                  {rules.map((r) => {
                    return (
                      <tr key={r.id}>
                        <td>
                          <div style={{ fontWeight: 600 }}>{r.name}</div>
                          {r.description && (
                            <div className="muted" style={{ fontSize: 12 }}>{r.description}</div>
                          )}
                          {envScopeLabel(r) && (
                            <div className="muted" style={{ fontSize: 12 }}>{envScopeLabel(r)}</div>
                          )}
                        </td>
                        <td>
                          <RulePipeline rule={r} />
                        </td>
                        <td><span className={`badge sev-${r.severity}`}>{r.severity}</span></td>
                        <td className="muted" style={{ fontSize: 12 }}>
                          {deliveryLabel(r.delivery, (cid) => channels.find((c) => c.id === cid)?.name ?? "—")}
                        </td>
                        <td>{r.enabled ? "✓" : "—"}</td>
                        <td className="num">
                          {isAdmin && (
                            <>
                              <button type="button" className="btn btn--link" onClick={() => setEditing(r)}>
                                Edit
                              </button>
                              <button
                                type="button"
                                className="btn btn--link"
                                style={{ color: "var(--err-ink, #ef4444)" }}
                                onClick={() => onDelete(r)}
                              >
                                Delete
                              </button>
                            </>
                          )}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            )}
          </div>
        </section>

        <section
          className="overflow-hidden rounded-lg border bg-surface-2"
          style={{ borderColor: "var(--border)" }}
        >
          <div className="border-b border-border px-4 py-3">
            <h2 className="text-base font-semibold">Notification profile</h2>
            <p className="text-xs text-muted mt-1">
              The profile used for this integration's alerts, and for its unacknowledged errors when that is on below:
              it decides the channels, grouping, and re-notify interval. Leave on “Inherit”
              to use the owning team's default, then the org-wide default. Manage profiles
              per team in Settings → Teams and org-wide on the <Link to="/alerts">Alerts</Link> page.
            </p>
          </div>
          <div className="p-4">
            <IntegrationProfileSelect integrationId={id} canWrite={canWrite} />
            {integration && (
              <ErrorNotificationToggle
                integrationId={id}
                enabled={integration.integration.notify_unacknowledged_errors === true}
                canWrite={canWrite}
                onSaved={refresh}
                onError={setError}
              />
            )}
          </div>
        </section>

        {integration && (
          <DeclaredEnvironments
            integrationId={id}
            declared={integration.integration.declared_environments ?? []}
            canWrite={canWrite}
            onSaved={refresh}
            onError={setError}
          />
        )}
        </div>
      )}

      {tab === "metadata" && (
        <div className="flex flex-col gap-6">
        {/* Same editor as the Metadata tab — editing an integration should
            not require leaving Settings to fill in its metadata. */}
        {integration && (
          <MetadataPanel
            fields={integration.metadata_fields ?? []}
            values={integration.metadata_values ?? {}}
            onSave={async (next) => {
              await api.setIntegrationMetadata(id, next);
              refresh();
            }}
          />
        )}
        </div>
      )}

      {tab === "access" && (
        <div className="flex flex-col gap-6">
        <ResourceGroupsCard kind="integration" id={id} />
        <ResourceSharesCard kind="integrations" id={id} canManage={canWrite} />

        <section
          className="overflow-hidden rounded-lg border bg-surface-2"
          style={{ borderColor: "var(--border)" }}
        >
          <div className="border-b border-border px-4 py-3">
            <h2 className="text-base font-semibold">Public status badge</h2>
            <p className="text-xs text-muted mt-1">
              Serve a shields-style health badge for this integration at a public URL — embed
              it in a README like a CI badge. Off by default.
            </p>
          </div>
          <div className="p-4">
            <PublicBadgeControl
              kind="integration"
              id={integration.integration.id}
              enabled={integration.integration.badge_public ?? false}
              canManage={canWrite}
              onChange={refresh}
            />
          </div>
        </section>
        </div>
      )}

      {editing && (
        <EditDrawer
          title={editing === "new" ? "New trace-completion rule" : `Edit “${editing.name}”`}
          width="wide"
          onClose={() => setEditing(null)}
        >
          <RuleForm
            integrationID={id}
            rule={editing === "new" ? null : editing}
            channels={channels}
            onClose={() => setEditing(null)}
            onSaved={() => {
              setEditing(null);
              refresh();
            }}
          />
        </EditDrawer>
      )}
    </div>
  );
}

// ── form ──────────────────────────────────────────────────────────────

// fmtSeconds renders a second-count compactly (e.g. "5m", "30s", "2h").
function fmtSeconds(s: number): string {
  const { n, unit } = secondsAs(s);
  const suffix = unit === "hours" ? "h" : unit === "minutes" ? "m" : "s";
  return `${n}${suffix}`;
}

// RulePipeline renders a rule's start span + ordered stages as a chain
// of badges with each hop's effective timeout.
function RulePipeline({ rule }: { rule: TraceCompletionRule }) {
  const def = rule.default_timeout_seconds || rule.timeout_seconds || 0;
  const stages: TraceCompletionStage[] =
    rule.stages && rule.stages.length > 0
      ? rule.stages
      : [{ span_names: rule.closing_span_names ?? [], timeout_seconds: rule.timeout_seconds }];
  return (
    <div style={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: 4 }}>
      {rule.start_span_name ? (
        <span className="badge mono">{rule.start_span_name}</span>
      ) : (
        <span className="muted" style={{ fontSize: 12 }}>any start</span>
      )}
      {stages.map((st, i) => {
        const t = st.timeout_seconds && st.timeout_seconds > 0 ? st.timeout_seconds : def;
        return (
          <span key={i} style={{ display: "inline-flex", alignItems: "center", gap: 4 }}>
            <span className="muted" style={{ fontSize: 12 }}>→</span>
            {spansOf(st).map((sp, j) => (
              <span key={j} style={{ display: "inline-flex", alignItems: "center", gap: 4 }}>
                {j > 0 && (
                  <span className="muted" style={{ fontSize: 12 }}>
                    {st.require === "all" ? "+" : "/"}
                  </span>
                )}
                <span className="badge mono">{spanLabel(sp)}</span>
              </span>
            ))}
            {t > 0 && (
              <span className="muted" style={{ fontSize: 11 }}>({fmtSeconds(t)})</span>
            )}
          </span>
        );
      })}
    </div>
  );
}

// StageDraft is the editor's in-memory shape for one pipeline hop.
interface StageDraft {
  spans: TraceCompletionSpan[];
  require: "any" | "all";
  inherit: boolean; // use the rule's default timeout
  timeoutN: number;
  timeoutUnit: TimeUnit;
}

function stageDraftsFromRule(rule: TraceCompletionRule | null): StageDraft[] {
  const src: TraceCompletionStage[] =
    rule?.stages && rule.stages.length > 0
      ? rule.stages
      : rule
        ? [{ span_names: rule.closing_span_names ?? [], timeout_seconds: rule.timeout_seconds }]
        : [{ span_names: [], timeout_seconds: 0 }];
  return src.map((st) => {
    const explicit = !!st.timeout_seconds && st.timeout_seconds > 0;
    const t = explicit ? secondsAs(st.timeout_seconds!) : { n: 5, unit: "minutes" as TimeUnit };
    return {
      spans: spansOf(st),
      require: st.require === "all" ? "all" : "any",
      inherit: !explicit,
      timeoutN: t.n,
      timeoutUnit: t.unit,
    };
  });
}

// StageSpanPicker adds a span to a stage: optionally pick the service
// that must emit it first, then the span name, offered from what that
// service (or the whole integration) has emitted.
function StageSpanPicker({
  integrationID,
  services,
  allNames,
  onAdd,
}: {
  integrationID: string;
  services: string[];
  allNames: string[];
  onAdd: (sp: TraceCompletionSpan) => void;
}) {
  const [service, setService] = useState("");
  const [names, setNames] = useState<string[] | null>(null);
  useEffect(() => {
    if (!service) {
      setNames(null);
      return;
    }
    let active = true;
    api
      .integrationSpanNames(integrationID, "7d", service)
      .then((r) => active && setNames(r.span_names ?? []))
      .catch(() => active && setNames([]));
    return () => {
      active = false;
    };
  }, [integrationID, service]);
  return (
    <>
      <SearchableSelect
        value={service}
        onChange={setService}
        options={services}
        allLabel="Any service"
        placeholder="Search services"
      />
      <SearchableSelect
        value=""
        onChange={(v) => onAdd(service ? { service, span_name: v } : { span_name: v })}
        options={names ?? allNames}
        withoutAll
        creatable
        allLabel="Add a span…"
        placeholder="Search, or type a span name"
        createLabel={(typed) => `Add “${typed}”`}
      />
    </>
  );
}

function RuleForm({
  integrationID,
  rule,
  channels,
  onClose,
  onSaved,
}: {
  integrationID: string;
  rule: TraceCompletionRule | null;
  channels: NotificationChannel[];
  onClose: () => void;
  onSaved: () => void;
}) {
  const defInit = rule
    ? secondsAs(rule.default_timeout_seconds || rule.timeout_seconds || 300)
    : { n: 5, unit: "minutes" as TimeUnit };
  const [name, setName] = useState(rule?.name ?? "");
  const [description, setDescription] = useState(rule?.description ?? "");
  const [severity, setSeverity] = useState<TraceCompletionRule["severity"]>(rule?.severity ?? "warning");
  const [enabled, setEnabled] = useState(rule?.enabled ?? true);
  const [startSpan, setStartSpan] = useState<string>(rule?.start_span_name ?? "");
  const [stages, setStages] = useState<StageDraft[]>(() => stageDraftsFromRule(rule));
  const [defTimeoutN, setDefTimeoutN] = useState<number>(defInit.n);
  const [defTimeoutUnit, setDefTimeoutUnit] = useState<TimeUnit>(defInit.unit);
  const [channelIDs, setChannelIDs] = useState<string[]>(rule?.channel_ids ?? []);
  const [envScope, setEnvScope] = useState<EnvScope>(() => initialEnvScope(rule));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // Span names and services seen on this integration's traces, offered
  // by the start and stage span pickers. Empty (new or quiet
  // integration) → the pickers take what is typed.
  const [spanSuggestions, setSpanSuggestions] = useState<string[]>([]);
  const [memberServices, setMemberServices] = useState<string[]>([]);

  useEffect(() => {
    let active = true;
    api
      .integrationSpanNames(integrationID)
      .then((r) => {
        if (!active) return;
        setSpanSuggestions(r.span_names ?? []);
        setMemberServices([...(r.services ?? [])].sort());
      })
      .catch(() => active && setSpanSuggestions([]));
    return () => {
      active = false;
    };
  }, [integrationID]);

  const updateStage = (idx: number, patch: Partial<StageDraft>) => {
    setStages((prev) => prev.map((s, i) => (i === idx ? { ...s, ...patch } : s)));
  };
  const addStage = () =>
    setStages((prev) => [...prev, { spans: [], require: "any", inherit: true, timeoutN: 5, timeoutUnit: "minutes" }]);
  const removeStage = (idx: number) =>
    setStages((prev) => prev.filter((_, i) => i !== idx));
  const moveStage = (idx: number, dir: -1 | 1) =>
    setStages((prev) => {
      const next = [...prev];
      const j = idx + dir;
      if (j < 0 || j >= next.length) return prev;
      [next[idx], next[j]] = [next[j], next[idx]];
      return next;
    });

  // The rule as the form holds it, or why it cannot be one yet. Saving
  // and trying it out send the same thing.
  const buildBody = (): TraceCompletionRuleInput | string => {
    const defaultTimeoutSeconds = toSeconds(defTimeoutN, defTimeoutUnit);
    const builtStages = stages
      .filter((s) => s.spans.length > 0)
      .map((s) => {
        const stage: TraceCompletionStage = {
          spans: s.spans,
          require: s.spans.length > 1 ? s.require : "any",
        };
        if (!s.inherit) stage.timeout_seconds = toSeconds(s.timeoutN, s.timeoutUnit);
        return stage;
      });
    if (builtStages.length === 0) return "Add at least one stage with a span name.";
    if (envScope.mode === "only" && envScope.environments.length === 0) return "Pick at least one environment.";
    const longest = Math.max(
      defaultTimeoutSeconds,
      ...builtStages.map((s) => s.timeout_seconds ?? defaultTimeoutSeconds),
    );
    const body: TraceCompletionRuleInput = {
      name: name.trim(),
      description: description.trim(),
      severity,
      enabled,
      start_span_name: startSpan.trim(),
      stages: builtStages,
      default_timeout_seconds: defaultTimeoutSeconds,
      lookback_seconds: longest * 4, // ≥ 2× longest hop; server clamps too
      channel_ids: channelIDs,
      ...envScopePayload("integration", envScope),
    };
    return body;
  };

  const [dryRun, setDryRun] = useState<DryRunSummary | null>(null);
  const [trying, setTrying] = useState(false);
  const DRY_RUN_HOURS = 24;
  const tryIt = async () => {
    const body = buildBody();
    if (typeof body === "string") {
      setDryRun({ tone: "warn", lines: [body] });
      return;
    }
    setTrying(true);
    try {
      const r = await api.dryRunCompletionRule(integrationID, { rule: { ...body, name: body.name || "dry run" }, hours: DRY_RUN_HOURS });
      setDryRun(summarizeDryRun(r, body.start_span_name ?? "", DRY_RUN_HOURS));
    } catch (e) {
      setDryRun({ tone: "warn", lines: [String((e as Error).message ?? e)] });
    } finally {
      setTrying(false);
    }
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setError(null);
    const body = buildBody();
    if (typeof body === "string") {
      setError(body);
      setBusy(false);
      return;
    }
    try {
      if (rule) {
        await api.updateTraceCompletionRule(integrationID, rule.id, body);
      } else {
        await api.createTraceCompletionRule(integrationID, body);
      }
      onSaved();
    } catch (e) {
      setError(String((e as Error).message ?? e));
      setBusy(false);
    }
  };


  return (
    // The same stack of .m-field rows as the health check editors, so
    // every blade the "+ Add health check" menu opens reads alike.
    <form onSubmit={submit} style={{ display: "flex", flexDirection: "column", gap: 16 }}>
      <div className="m-field">
        <label className="m-field-label">Name</label>
        <input
          className="search__input"
          value={name}
          onChange={(e) => setName(e.target.value)}
          placeholder="e.g. Order processing must complete"
          required
          autoFocus
        />
      </div>

      <div className="m-field">
        <label className="m-field-label">Description <span className="muted" style={{ fontWeight: 400 }}>optional</span></label>
        <input
          className="search__input"
          value={description}
          onChange={(e) => setDescription(e.target.value)}
          placeholder="What this SLA is for"
        />
      </div>

      <div className="m-field">
        <label className="m-field-label">Default stage timeout</label>
        <div className="m-rule-sentence">
          <span className="m-rs-prose">Each stage may take</span>
          <input
            type="number"
            min={1}
            className="m-rs-num"
            aria-label="Default stage timeout"
            value={defTimeoutN}
            onChange={(e) => setDefTimeoutN(Math.max(1, parseInt(e.target.value, 10) || 0))}
            required
          />
          <select
            className="m-rs-sel"
            aria-label="Default stage timeout unit"
            value={defTimeoutUnit}
            onChange={(e) => setDefTimeoutUnit(e.target.value as TimeUnit)}
          >
            <option value="seconds">seconds</option>
            <option value="minutes">minutes</option>
            <option value="hours">hours</option>
          </select>
          <span className="m-rs-prose">unless it sets its own</span>
        </div>
      </div>

      <div className="m-field">
        <label className="m-field-label">Flow</label>
        <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
          <div
            data-testid="completion-start"
            style={{
              display: "flex",
              gap: 6,
              alignItems: "center",
              flexWrap: "wrap",
              padding: 8,
              border: "1px solid var(--border)",
              borderRadius: 6,
            }}
          >
            <span className="muted" style={{ fontSize: 12, minWidth: 40 }}>Start</span>
            <div style={{ flex: "1 1 280px" }}>
              <SearchableSelect
                value={startSpan}
                onChange={setStartSpan}
                options={spanSuggestions}
                allLabel="Any trace (no start span)"
                placeholder="Search, or type a span name"
                creatable
                createLabel={(typed) => `Use “${typed}”`}
                      />
            </div>
            <span className="muted" style={{ fontSize: 12, flexBasis: "100%" }}>
              {startSpan
                ? "Every trace with this span is followed, and the clock starts when it begins. Traces without it are ignored."
                : "Every trace on the integration's services is followed, from its first span. Pick a start span to follow only the messages this rule is about."}
            </span>
          </div>
          {stages.map((s, i) => (
            <Fragment key={i}>
            <div className="muted" style={{ fontSize: 12, paddingLeft: 12 }} data-testid="completion-within">
              ↓ then within {formatDurationSeconds(s.inherit ? toSeconds(defTimeoutN, defTimeoutUnit) : toSeconds(s.timeoutN, s.timeoutUnit))}
            </div>
            <div
              style={{
                display: "flex",
                gap: 6,
                alignItems: "center",
                flexWrap: "wrap",
                padding: 8,
                border: "1px solid var(--border)",
                borderRadius: 6,
              }}
            >
              <span className="muted mono" style={{ fontSize: 12, minWidth: 18 }}>{i + 1}.</span>
              <div style={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: 6, flex: "1 1 calc(100% - 30px)" }}>
                {s.spans.length === 0 && <span className="muted" style={{ fontSize: 12 }}>No span yet</span>}
                {s.spans.map((sp) => (
                  <span
                    key={spanLabel(sp)}
                    className="badge mono"
                    style={{ display: "inline-flex", alignItems: "center", gap: 4 }}
                  >
                    {spanLabel(sp)}
                    <button
                      type="button"
                      aria-label={`Remove ${spanLabel(sp)}`}
                      onClick={() => updateStage(i, { spans: s.spans.filter((x) => !sameSpan(x, sp)) })}
                      style={{ background: "none", border: 0, cursor: "pointer", color: "var(--muted)", padding: 0 }}
                    >
                      ×
                    </button>
                  </span>
                ))}
                {s.spans.length > 1 && (
                  <select
                    className="m-rs-sel"
                    aria-label={`Stage ${i + 1} completes when`}
                    value={s.require}
                    onChange={(e) => updateStage(i, { require: e.target.value as "any" | "all" })}
                  >
                    <option value="any">any one arrives</option>
                    <option value="all">all of them arrive</option>
                  </select>
                )}
              </div>
              <StageSpanPicker
                integrationID={integrationID}
                services={memberServices}
                allNames={spanSuggestions}
                onAdd={(sp) => updateStage(i, { spans: addSpan(s.spans, sp) })}
              />
              <label style={{ display: "flex", alignItems: "center", gap: 4, fontSize: 12 }}>
                <input
                  type="checkbox"
                  checked={s.inherit}
                  onChange={(e) => updateStage(i, { inherit: e.target.checked })}
                />
                default timeout
              </label>
              {!s.inherit && (
                <div style={{ display: "flex", gap: 4, alignItems: "center" }}>
                  <input
                    type="number"
                    min={1}
                    className="m-rs-num"
                    value={s.timeoutN}
                    onChange={(e) => updateStage(i, { timeoutN: Math.max(1, parseInt(e.target.value, 10) || 0) })}
                  />
                  <select
                    className="m-rs-sel"
                    value={s.timeoutUnit}
                    onChange={(e) => updateStage(i, { timeoutUnit: e.target.value as TimeUnit })}
                  >
                    <option value="seconds">s</option>
                    <option value="minutes">m</option>
                    <option value="hours">h</option>
                  </select>
                </div>
              )}
              <div style={{ marginLeft: "auto", display: "flex", gap: 2 }}>
                <button type="button" className="btn btn--link" disabled={i === 0} onClick={() => moveStage(i, -1)} title="Move up">↑</button>
                <button type="button" className="btn btn--link" disabled={i === stages.length - 1} onClick={() => moveStage(i, 1)} title="Move down">↓</button>
                <button
                  type="button"
                  className="btn btn--link"
                  style={{ color: "var(--err-ink, #ef4444)" }}
                  disabled={stages.length <= 1}
                  onClick={() => removeStage(i)}
                  title="Remove stage"
                >
                  ✕
                </button>
              </div>
            </div>
            </Fragment>
          ))}
        </div>
        <button type="button" className="btn" style={{ alignSelf: "flex-start", marginTop: 6 }} onClick={addStage}>
          + Add stage
        </button>
        <p className="muted" style={{ fontSize: 12, margin: "4px 0 0" }}>
          Read it top to bottom: after the start, each stage must arrive
          within its time of the stage before it, or the trace is delayed
          at that stage. A trace is complete only when every stage is
          reached. Pick a service when several services emit the same
          span name, and choose "all of them arrive" when a message fans
          out to several receivers that must each deliver. Match is
          case-sensitive.
        </p>
<div style={{ display: "flex", flexDirection: "column", gap: 6, marginTop: 8 }} data-testid="completion-dry-run">
          <button type="button" className="btn btn--sm" style={{ alignSelf: "flex-start" }} disabled={trying} onClick={tryIt}>
            {trying ? "Trying…" : `Try it on the last ${DRY_RUN_HOURS} hours`}
          </button>
          {dryRun && (
            <div className={dryRun.tone === "warn" ? "alert alert--warn" : "muted"} style={{ fontSize: 12, margin: 0 }}>
              {dryRun.lines.map((l) => (
                <div key={l}>{l}</div>
              ))}
            </div>
          )}
        </div>
      </div>

      <EnvironmentScopeField scope="integration" integrationId={integrationID} value={envScope} onChange={setEnvScope} perMessage />

      <div className="m-field">
        <label className="m-field-label">Severity</label>
        <div className="m-seg">
          {SEVERITIES.map((sv) => (
            <button
              key={sv.v}
              type="button"
              className={`m-seg-b sev-${sv.v} ${severity === sv.v ? "on" : ""}`}
              onClick={() => setSeverity(sv.v)}
            >
              {sv.label}
            </button>
          ))}
        </div>
      </div>

      <div className="m-field">
        <label className="m-field-label">Status</label>
        <label style={{ display: "flex", gap: 8, alignItems: "center", fontSize: 13, cursor: "pointer" }}>
          <input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} />
          Enabled
        </label>
      </div>

      <div className="m-field">
        <label className="m-field-label">Send to</label>
        <SendToField value={channelIDs} onChange={setChannelIDs} channels={channels} variant="drawer" />
      </div>

      {error && <div className="alert alert--error" style={{ margin: 0 }}>{error}</div>}

      <div className="m-builder-actions">
        <button type="submit" className="btn btn--primary" disabled={busy || !name.trim()}>
          {busy ? "Saving…" : rule ? "Save changes" : "Add health check"}
        </button>
        <button type="button" className="btn" onClick={onClose} disabled={busy}>Cancel</button>
      </div>
    </form>
  );
}

// IntegrationAlertRules lists the alert_rules bound to this integration —
// the failed-trace rules created from the Errors breakdown, plus any
// metric/log rules scoped to it. These fire through the same delivery
// pipeline as everything on the Alerts page; surfacing them here (next to
// the trace-completion rules) means an integration's alerting is fully
// visible and manageable in one place, rather than silently living only
// on the global Alerts page. Enable/disable + delete mirror that page;
// full editing (and creating failed-trace rules) happens from the Errors
// breakdown and the Metrics/Logs explorers.
function IntegrationAlertRules({
  rules,
  delivery,
  channels,
  canWrite,
  onChanged,
  onError,
}: {
  rules: AlertRule[];
  // Where each rule's firings go, keyed by rule id.
  delivery: Record<string, RuleDelivery>;
  channels: NotificationChannel[];
  canWrite: boolean;
  onChanged: () => void;
  onError: (e: string) => void;
}) {
  const channelName = (cid: string) =>
    channels.find((c) => c.id === cid)?.name ?? "—";

  const toggle = async (rule: AlertRule) => {
    try {
      await api.updateAlertRule(rule.id, { ...alertRuleInput(rule), enabled: !rule.enabled });
      onChanged();
    } catch (e) {
      onError(String((e as Error).message ?? e));
    }
  };

  const remove = async (rule: AlertRule) => {
    if (!confirm(`Delete alert rule "${rule.name}"?`)) return;
    try {
      await api.deleteAlertRule(rule.id);
      onChanged();
    } catch (e) {
      onError(String((e as Error).message ?? e));
    }
  };

  return (
    <section
      className="overflow-hidden rounded-lg border bg-surface-2"
      style={{ borderColor: "var(--border)" }}
    >
      <div className="border-b border-border px-4 py-3">
        <h2 className="text-base font-semibold">Alert rules</h2>
        <p className="text-xs text-muted mt-1">
          Delivery for the same rules listed above: which channels each one
          notifies, and whether it is enabled. Add and edit the checks
          themselves in <b>Health checks</b>; this view exists to turn one
          off without deleting it. They notify through the same channels as
          everything on the <Link to="/alerts">Alerts</Link> page.
        </p>
      </div>
      <div className="p-4">
        {rules.length === 0 ? (
          <div className="placeholder">
            No alert rules bound to this integration yet. Add one under{" "}
            <b>Health checks</b> above, or from the <b>Errors</b> tab with
            “Alert on failed messages”.
          </div>
        ) : (
          <table className="table">
            <thead>
              <tr>
                <th>Name</th>
                <th>Condition</th>
                <th>Severity</th>
                <th>Sends to</th>
                <th>Status</th>
                {canWrite && <th></th>}
              </tr>
            </thead>
            <tbody>
              {rules.map((rule) => (
                <tr key={rule.id}>
                  <td>
                    <div style={{ fontWeight: 600 }}>{rule.name}</div>
                    {rule.description && (
                      <div className="muted" style={{ fontSize: 12 }}>{rule.description}</div>
                    )}
                  </td>
                  <td className="mono" style={{ fontSize: 12 }}>
                    {alertSignalLabel(rule.signal) && (
                      <span className="badge" style={{ marginRight: 6, fontSize: 10 }}>
                        {alertSignalLabel(rule.signal)}
                      </span>
                    )}
                    {alertCondition(rule)}
                  </td>
                  <td><span className={`badge sev-${rule.severity}`}>{rule.severity}</span></td>
                  <td className="muted" style={{ fontSize: 12 }}>
                    {deliveryLabel(delivery[rule.id], channelName)}
                  </td>
                  <td>
                    {canWrite ? (
                      <button className="btn btn--sm" type="button" onClick={() => toggle(rule)}>
                        {rule.enabled ? "Enabled" : "Disabled"}
                      </button>
                    ) : (
                      <span className="muted" style={{ fontSize: 12 }}>
                        {rule.enabled ? "Enabled" : "Disabled"}
                      </span>
                    )}
                  </td>
                  {canWrite && (
                    <td className="num">
                      <button
                        type="button"
                        className="btn btn--link"
                        style={{ color: "var(--err-ink, #ef4444)" }}
                        onClick={() => remove(rule)}
                      >
                        Delete
                      </button>
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </section>
  );
}

// IntegrationDetailsEditor — rename an integration / edit its description.
// The slug (used in URLs and as the stable identifier) is fixed at
// creation, so it isn't editable here. Editing is gated on integration
// write permission; the cell-api enforces the same.
function IntegrationDetailsEditor({
  integrationId,
  name: initialName,
  description: initialDescription,
  canWrite,
  onSaved,
}: {
  integrationId: string;
  name: string;
  description: string;
  canWrite: boolean;
  onSaved: () => void;
}) {
  const productName = useProductName();
  const [name, setName] = useState(initialName);
  const [description, setDescription] = useState(initialDescription ?? "");
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [savedAt, setSavedAt] = useState(0);

  // Re-seed when the parent reloads the integration (e.g. after save →
  // refresh), so the fields track server state rather than going stale.
  useEffect(() => {
    setName(initialName);
    setDescription(initialDescription ?? "");
  }, [initialName, initialDescription]);

  const trimmedName = name.trim();
  const valid = trimmedName.length > 0;
  const dirty =
    trimmedName !== initialName || description.trim() !== (initialDescription ?? "").trim();

  const save = async (e: FormEvent) => {
    e.preventDefault();
    if (!valid || !dirty) return;
    setSaving(true);
    setError(null);
    try {
      await api.updateIntegration(integrationId, {
        name: trimmedName,
        description: description.trim(),
      });
      setSavedAt(Date.now());
      onSaved();
    } catch (e) {
      setError(String((e as Error).message ?? e));
    } finally {
      setSaving(false);
    }
  };

  return (
    <section
      className="overflow-hidden rounded-lg border bg-surface-2"
      style={{ borderColor: "var(--border)" }}
    >
      <div className="border-b border-border px-4 py-3">
        <h2 className="text-base font-semibold">Integration details</h2>
        <p className="text-xs text-muted mt-1">
          The name and description shown across {productName}. The slug (used in URLs)
          is fixed once the integration is created.
        </p>
      </div>
      <form
        onSubmit={save}
        className="p-4"
        style={{ display: "flex", flexDirection: "column", gap: 12, maxWidth: 560 }}
      >
        {error && <div className="alert alert--error">{error}</div>}
        <label className="form__label">
          Name
          <input
            className="search__input"
            value={name}
            maxLength={120}
            disabled={!canWrite}
            onChange={(e) => setName(e.target.value)}
            placeholder="Order Management"
          />
        </label>
        <label className="form__label">
          Description
          <textarea
            className="svc-textarea"
            rows={3}
            value={description}
            disabled={!canWrite}
            onChange={(e) => setDescription(e.target.value)}
            placeholder="What this integration does (optional)."
          />
        </label>
        {canWrite ? (
          <div style={{ display: "flex", alignItems: "center", gap: 10 }}>
            <button
              type="submit"
              className="btn btn--primary"
              disabled={saving || !dirty || !valid}
            >
              {saving ? "Saving…" : "Save changes"}
            </button>
            {!valid && <span className="muted" style={{ fontSize: 12 }}>Name is required.</span>}
            {savedAt > 0 && !dirty && valid && (
              <span className="muted" style={{ fontSize: 12 }}>Saved.</span>
            )}
          </div>
        ) : (
          <p className="muted" style={{ fontSize: 12 }}>
            Your role doesn't allow editing this integration.
          </p>
        )}
      </form>
    </section>
  );
}

// IntegrationLinksEditor: the integration's external links (runbook,
// console, repository), in the order the header's Links button lists
// them. Edited here rather than from the header, so the header only ever
// shows links and an integration without any shows nothing.
function IntegrationLinksEditor({
  integrationId,
  links,
  canWrite,
  onSaved,
}: {
  integrationId: string;
  links: ExternalLink[];
  canWrite: boolean;
  onSaved: (links: ExternalLink[]) => void;
}) {
  const [rows, setRows] = useState<ExternalLink[]>(links);
  const [problems, setProblems] = useState<Record<number, string>>({});
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [savedAt, setSavedAt] = useState(0);
  useEffect(() => setRows(links), [links]);
  const dirty = linksChanged(rows, links);

  const save = async (e: FormEvent) => {
    e.preventDefault();
    const cleaned = cleanLinks(rows);
    setProblems(cleaned.problems);
    if (Object.keys(cleaned.problems).length > 0) return;
    setSaving(true);
    setError(null);
    try {
      const r = await api.putIntegrationLinks(integrationId, cleaned.links);
      setSavedAt(Date.now());
      onSaved(r.links);
    } catch (e) {
      setError(String((e as Error).message ?? e));
    } finally {
      setSaving(false);
    }
  };

  return (
    <section className="overflow-hidden rounded-lg border bg-surface-2" style={{ borderColor: "var(--border)" }}>
      <div className="border-b border-border px-4 py-3">
        <h2 className="text-base font-semibold">Links</h2>
        <p className="text-xs text-muted mt-1">
          Where people go from here: the runbook, the vendor console, the repository, the ticket queue. They open from the Links
          button in the integration's header, in this order.
        </p>
      </div>
      <form onSubmit={save} className="p-4" style={{ display: "flex", flexDirection: "column", gap: 12, maxWidth: 720 }}>
        {error && <div className="alert alert--error">{error}</div>}
        {rows.length === 0 && !canWrite && <p className="muted" style={{ fontSize: 13, margin: 0 }}>No links.</p>}
        <LinksEditor rows={rows} onChange={setRows} problems={problems} disabled={!canWrite} />
        {canWrite && (
          <div style={{ display: "flex", alignItems: "center", gap: 10 }}>
            <button type="submit" className="btn btn--primary" disabled={saving || !dirty}>
              {saving ? "Saving…" : "Save links"}
            </button>
            {savedAt > 0 && !dirty && <span className="muted" style={{ fontSize: 12 }}>Saved.</span>}
          </div>
        )}
      </form>
    </section>
  );
}

// ErrorNotificationToggle: whether this integration's profile is notified
// when its services record errors nobody has acknowledged. Off by
// default; the errors stay on the Errors page either way.
function ErrorNotificationToggle({
  integrationId,
  enabled,
  canWrite,
  onSaved,
  onError,
}: {
  integrationId: string;
  enabled: boolean;
  canWrite: boolean;
  onSaved: () => void;
  onError: (msg: string | null) => void;
}) {
  const [busy, setBusy] = useState(false);
  const toggle = async (on: boolean) => {
    setBusy(true);
    onError(null);
    try {
      await api.setErrorNotifications(integrationId, on);
      onSaved();
    } catch (e) {
      onError(`Could not save the error notification setting: ${String((e as Error).message ?? e)}`);
    } finally {
      setBusy(false);
    }
  };
  return (
    <label style={{ display: "flex", alignItems: "flex-start", gap: 8, fontSize: 13, cursor: canWrite ? "pointer" : "default", marginTop: 14 }}>
      <input
        type="checkbox"
        checked={enabled}
        disabled={!canWrite || busy}
        onChange={(e) => toggle(e.target.checked)}
        style={{ marginTop: 3 }}
      />
      <span>
        Notify about unacknowledged errors
        <span className="text-xs text-muted" style={{ display: "block", marginTop: 2 }}>
          When this integration&rsquo;s services record errors nobody has acknowledged, send one notification
          through this profile, and again after they are acknowledged and new ones arrive. Off: the errors stay
          on the Errors page without a notification.
        </span>
      </span>
    </label>
  );
}
