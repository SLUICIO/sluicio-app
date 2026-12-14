// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Dashboard / Home — the "how are we doing today?" page.
//
// v2 of this page is fully customisable: each user keeps one or more
// named Dashboards (saved server-side via /api/v1/dashboards) and the
// active dashboard chooses both which integrations appear and which
// widget every card renders (traffic sparkline, error count, or
// latency p95). The legacy "show every integration with a traffic
// sparkline" view is preserved as a seeded org-shared dashboard called
// "All integrations" so a fresh cell looks exactly like it did before.
//
// Auto-include semantics:
//   - autoIncludeAll=true  → render every integration in the org; items
//     act as per-integration widget-type overrides. Lets the user say
//     "show me everything but I want the Payments card to be latency".
//   - autoIncludeAll=false → render only the integrations listed in
//     items, in items[].position order. The curated case.
//
// Data: the integration names from api.listIntegrations(window, { stats:
// "defer" }), then their numbers in batches, a few at once, from
// api.integrationStats, refreshed every REFRESH_MS while in view.

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useNavigationReach } from "../lib/useNavigationReach";
import { Link } from "react-router-dom";
import { api } from "../api/client";
import { materializeItems, ruleIntegrations, toItemRequest } from "../lib/dashboardItems";
import { PRODUCTION_TOKEN, environmentLabel, expandProduction, useEnvironmentParam } from "../lib/activeEnvironment";
import { orderDashboards, pickActiveDashboard } from "../lib/dashboardPick";
import { byHealthThenName } from "../lib/healthOrder";
import { carryStats, fillStatsInBatches, mergeStats, prioritise } from "../lib/integrationStats";
import { SparklineCursorContext, createSparklineCursor, sumByTime, type TimedSeries } from "../lib/sparklineCursor";
import { useAccess } from "../lib/useAccess";
import { useCurrentUser } from "../lib/useCurrentUser";
import {
  Donut,
  KpiCard,
  Sparkline,
  StatusPip,
  pipForStatus,
} from "../components/primitives";
import type { PipKind } from "../components/primitives";
import type {
  Dashboard,
  DashboardIncludeRule,
  DashboardItem,
  DashboardItemRequest,
  DashboardWidgetType,
  Integration,
  ServiceSummary,
  System,
} from "../api/types";
import { DASHBOARD_WIDGET_LABELS, DASHBOARD_WIDGET_PICKER } from "../api/types";
import SearchableSelect from "../components/SearchableSelect";
import OnboardingGuide from "../components/OnboardingGuide";
import { formatNumber, statusLabel } from "../lib/format";
import { pickAttentionTarget } from "../lib/needsAttention";
import { usePageTitle } from "../lib/usePageTitle";
import { useTimeWindow } from "../lib/useTimeWindow";
import { useSystemKindLabel } from "../lib/useSystemTypes";
import { AUTO_REFRESH_MS, useAutoRefreshIndicator } from "../lib/autoRefresh";

// How long after one read of the numbers finishes the next one starts.
// Counted from the end of a pass rather than on a fixed interval, so a
// cell whose pass takes longer than this is never asked twice at once.
// The shared cadence (lib/autoRefresh); the dashboard keeps its own loop
// because it reads its numbers in batches.
const REFRESH_MS = AUTO_REFRESH_MS;

// Remembers the last-active dashboard between sessions. Server stores
// is_default; this is purely a per-browser nicety so a power user with
// many dashboards lands back on the one they were just looking at.
const LAST_DASHBOARD_KEY = "conduit.health.lastDashboardId";

// Severity ordering for rolling a dashboard's integrations up to one tab
// pip: the highest-ranked status among them wins (red beats green beats
// neutral). warn sits above ok so a future "degraded" status surfaces.
const PIP_RANK: Record<PipKind, number> = { muted: 0, ok: 1, warn: 2, err: 3 };

// dashboardPipTitle is the tooltip on a tab's status pip — a plain-English
// read of the rolled-up state so the colour isn't the only signal.
function dashboardPipTitle(kind: PipKind): string {
  switch (kind) {
    case "err":
      return "One or more integrations unhealthy or degraded";
    case "warn":
      return "One or more integrations degraded";
    case "ok":
      return "All integrations healthy";
    default:
      return "No active integrations";
  }
}

export default function Health() {
  // What this reader can reach; null while unknown, which reads as
  // "offer everything".
  const reach = useNavigationReach();
  usePageTitle("Dashboard");
  const [windowVal] = useTimeWindow();

  // Environment label from the cell-wide system setting (Settings →
  // System settings, #27), so the dashboard subtitle reflects reality
  // instead of a hardcoded "production". Falls back until loaded.
  const [env, setEnv] = useState("production");
  useEffect(() => {
    let cancelled = false;
    api
      .getSystemSettings()
      .then((s) => {
        if (!cancelled && s.environment) setEnv(s.environment);
      })
      .catch(() => {
        /* keep the fallback */
      });
    return () => {
      cancelled = true;
    };
  }, []);

  // Integrations: source of truth for which cards *could* appear.
  const [integrations, setIntegrations] = useState<Integration[] | null>(null);
  const [intError, setIntError] = useState<string | null>(null);
  // The integrations whose numbers have not arrived yet on this read.
  // Empty again once the first pass is through; a refresh keeps the
  // numbers on screen instead of putting them back in here.
  const [pendingStats, setPendingStats] = useState<Set<string>>(new Set());
  // Bumped at every auto-refresh, so the smaller reads beside the
  // integrations (systems, system services) refresh with them.
  const [refreshTick, setRefreshTick] = useState(0);
  useAutoRefreshIndicator();

  // Dashboards: the user's saved layouts. Editing happens locally
  // (`draft`) and is committed via Save.
  const access = useAccess();
  const { can } = useCurrentUser();
  const canOrgWrite = can("integration.write");
  const [dashboards, setDashboards] = useState<Dashboard[] | null>(null);
  const [dashError, setDashError] = useState<string | null>(null);
  const [activeId, setActiveId] = useState<string | null>(null);
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState<Dashboard | null>(null);
  const [saving, setSaving] = useState(false);
  const [newOpen, setNewOpen] = useState(false);

  // ── data loading ────────────────────────────────────────────────

  // Environments (issue #40): the dashboard's own, unless the reader
  // switched to another (?env=, remembered for the tab, never saved on
  // the dashboard). One
  // environment narrows every card to it; several add a row per
  // environment to each card.
  const [viewEnv, setViewEnv] = useEnvironmentParam();
  const [envDashSource, setEnvDashSource] = useState<string[]>([]);
  // "Production environments" on a dashboard is the role, read as the
  // environments that have it now. With none, the token itself goes to
  // the server, where it names no environment: the dashboard reads
  // nothing rather than everything.
  const known = useKnownEnvironments(windowVal);
  const expanded = expandProduction(envDashSource, known.production);
  const effectiveEnvs =
    viewEnv !== null ? [viewEnv] : expanded.length === 0 && envDashSource.includes(PRODUCTION_TOKEN) ? [PRODUCTION_TOKEN] : expanded;
  const waitingForRoles = viewEnv === null && envDashSource.includes(PRODUCTION_TOKEN) && !known.loaded;
  const envKey = effectiveEnvs.join("\u0000");
  const [metadataFields, setMetadataFields] = useState<{ key: string; label: string; options?: string[] }[]>([]);

  // Dashboards load once — they don't depend on the time window. The
  // editor reloads from the server after save/delete so any new
  // computed timestamps stay in sync.
  const loadDashboards = useCallback(() => {
    setDashError(null);
    api
      .listDashboards()
      .then((r) => setDashboards(r.dashboards ?? []))
      .catch((e) => setDashError(String(e.message ?? e)));
  }, []);
  useEffect(() => {
    loadDashboards();
  }, [loadDashboards]);

  // Pick the active dashboard once both lists have loaded. The default
  // wins; last-used is the fallback when there is no default. See
  // lib/dashboardPick.ts for why that order and not the reverse.
  useEffect(() => {
    if (dashboards === null) return;
    if (dashboards.length === 0) {
      setActiveId(null);
      return;
    }
    if (activeId && dashboards.some((d) => d.id === activeId)) return;
    const remembered =
      typeof window !== "undefined"
        ? window.localStorage.getItem(LAST_DASHBOARD_KEY)
        : null;
    const next = pickActiveDashboard(dashboards, remembered);
    if (next) setActiveId(next.id);
  }, [dashboards, activeId]);

  // Tab order: the default leads, then the server's order. Derived
  // rather than sorted on load so a rename or a default-flag change
  // reorders the strip without a refetch.
  const orderedDashboards = useMemo(() => orderDashboards(dashboards ?? []), [dashboards]);

  // Persist the user's selection so refreshes don't jump around.
  useEffect(() => {
    if (activeId && typeof window !== "undefined") {
      window.localStorage.setItem(LAST_DASHBOARD_KEY, activeId);
    }
  }, [activeId]);

  // Keep the local edit draft in sync with the active dashboard, and
  // drop edit mode whenever the user switches tabs (avoid losing edits
  // silently — the Save button is the only commit).
  useEffect(() => {
    const active = dashboards?.find((d) => d.id === activeId) ?? null;
    setDraft(active ? structuredClone(active) : null);
    setEditing(false);
  }, [dashboards, activeId]);

  // ── derived: the cards to render ────────────────────────────────

  const active = useMemo(
    () => dashboards?.find((d) => d.id === activeId) ?? null,
    [dashboards, activeId],
  );

  // visibleSource is the dashboard whose items drive the layout —
  // the draft while editing, the saved copy otherwise. Keeping it as
  // one variable means the renderer below is identical for both modes.
  const visibleSource: Dashboard | null = editing ? draft : active;
  // The fetch above reads the dashboard's environments; kept in sync
  // here rather than derived there, so the effect does not refire on
  // every unrelated draft edit.
  const sourceEnvKey = (visibleSource?.environments ?? []).join("\u0000");
  useEffect(() => {
    setEnvDashSource(visibleSource?.environments ?? []);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sourceEnvKey]);

  // Which dashboard's cards to fill first, read when a pass starts.
  const visibleRef = useRef(visibleSource);
  visibleRef.current = visibleSource;

  // The numbers wait for the dashboard to be known, because its
  // environments decide what they are read in. Reading first and again
  // once the dashboard arrived paid for the slow read twice, and the
  // first answer could land after the second and overwrite it.
  const dashReady =
    dashError !== null ||
    (dashboards !== null &&
      (dashboards.length === 0 || (activeId !== null && envDashSource.join("\u0000") === sourceEnvKey)));
  const envReady = !waitingForRoles && (viewEnv !== null || dashReady);

  // The names first, then the numbers in batches (the same split
  // as the Integrations page, lib/integrationStats.ts): the cards are on
  // screen as soon as Postgres answers and fill in top down, instead of
  // the whole page waiting for the slowest telemetry read. Then again
  // every REFRESH_MS while the tab is in view, keeping the numbers on
  // screen until the new ones arrive.
  useEffect(() => {
    if (!envReady) return;
    // Cleared when the window or environment changes: an older pass's
    // answers describe a read nobody is looking at.
    let current = true;
    const isCurrent = () => current;
    // Every number on a card is read in the dashboard's environments,
    // and several add a row per environment.
    const env = effectiveEnvs.length > 0 ? effectiveEnvs : null;
    const perEnv = effectiveEnvs.length > 1;
    let timer: number | undefined;

    const pass = async (first: boolean) => {
      try {
        const r = await api.listIntegrations(windowVal, { stats: "defer", env, environments: perEnv });
        if (!isCurrent()) return;
        const rows = r.integrations ?? [];
        // A first pass (a new window or environment) drops the old
        // numbers: they describe a read nobody is looking at any more.
        setIntegrations((prev) => (first ? rows : carryStats(prev, rows)));
        setMetadataFields((r.metadata_fields ?? []).map((f) => ({ key: f.key, label: f.label, options: f.options })));
        setIntError(null);
        const order = prioritise(
          rows.map((x) => x.id),
          composeCards(rows, visibleRef.current, false).map((c) => c.integration.id),
        );
        if (!r.stats_pending) {
          setPendingStats(new Set());
        } else {
          if (first) setPendingStats(new Set(order));
          await fillStatsInBatches(
            order,
            (batch) =>
              api.integrationStats(batch, windowVal, { series: true, env, environments: perEnv }).then((d) => d.stats ?? []),
            {
              isCurrent,
              stats: (stats) => setIntegrations((prev) => mergeStats(prev ?? [], stats)),
              done: (batch) => {
                if (!first) return;
                setPendingStats((prev) => {
                  const next = new Set(prev);
                  for (const id of batch) next.delete(id);
                  return next;
                });
              },
            },
          );
        }
      } catch (e) {
        if (!isCurrent()) return;
        // A failed refresh keeps the last numbers rather than blanking a
        // page someone may have up on a wall screen; only a failed first
        // read has nothing to show and says so.
        if (first) {
          setIntError(String((e as Error)?.message ?? e));
          setPendingStats(new Set());
        }
      }
      if (!isCurrent()) return;
      timer = window.setTimeout(tick, REFRESH_MS);
    };
    // A tab out of view is not read: a dashboard left open in a
    // background tab would otherwise read the whole cell every ten
    // seconds for nobody.
    const tick = () => {
      if (document.hidden) {
        timer = window.setTimeout(tick, REFRESH_MS);
        return;
      }
      setRefreshTick((n) => n + 1);
      void pass(false);
    };
    void pass(true);
    return () => {
      current = false;
      window.clearTimeout(timer);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [windowVal, envKey, envReady]);

  // Until the first pass is through, totals and health would be read off
  // part of the integrations: an "All clear" that is really "not read".
  const statsLoading = integrations === null || pendingStats.size > 0;

  // Ordered by name while the numbers arrive, by health once they are
  // in: otherwise every batch would shuffle the cards under the reader.
  const cards = useMemo(
    () => composeCards(integrations ?? [], visibleSource, !statsLoading),
    [integrations, visibleSource, statsLoading],
  );

  // Systems pinned to the dashboard render as their own strip (status +
  // error count + kind), driven by the flagged-systems list.
  const [systems, setSystems] = useState<ServiceSummary[]>([]);
  useEffect(() => {
    api
      .listServices(windowVal)
      .then((r) => setSystems(r.services ?? []))
      .catch(() => {
        /* keep what is shown */
      });
  }, [windowVal, refreshTick]);

  const systemCards = useMemo(() => {
    const byName = new Map(systems.map((s) => [s.service_name, s] as const));
    return (visibleSource?.items ?? [])
      .filter((i) => i.entityKind === "system")
      .map((i) => ({ name: i.systemName ?? "", summary: byName.get(i.systemName ?? "") }))
      .sort(byHealthThenName((c) => c.summary?.status, (c) => c.name));
  }, [visibleSource, systems]);

  // No addSystem counterpart: service cards can no longer be CREATED
  // (a board holds integrations and systems), but the ones already on
  // boards must stay removable.
  const removeSystem = useCallback((name: string) => {
    setDraft((d) =>
      d ? { ...d, items: d.items.filter((i) => !(i.entityKind === "system" && i.systemName === name)) } : d,
    );
  }, []);

  const summary = useMemo(() => summarise(integrations ?? []), [integrations]);
  // One pointer time for every sparkline on the page: hovering one card
  // marks the same moment on the others.
  const [sparkCursor] = useState(createSparklineCursor);

  // System entities (phase 2/4) for the org-wide "systems running" KPI — their
  // own list with a rollup health status, independent of the pinned cards.
  const [systemEntities, setSystemEntities] = useState<System[]>([]);
  const [systemsLoaded, setSystemsLoaded] = useState(false);
  useEffect(() => {
    api
      .listSystems()
      .then((r) => setSystemEntities(r.systems ?? []))
      .catch(() => {
        /* keep what is shown */
      })
      .finally(() => setSystemsLoaded(true));
  }, [refreshTick]);

  // Systems pinned as ENTITIES — keyed by id, and carrying the server's
  // rollup status, which already folds in the checks bound to the system
  // itself. An id with no matching entity means it was deleted; the card
  // renders as unknown rather than disappearing, so it stays removable.
  const systemEntityCards = useMemo(() => {
    const byId = new Map(systemEntities.map((s) => [s.id, s] as const));
    // An unresolved id is kept ONLY for someone who can edit this
    // dashboard (issue #32).
    //
    // The card exists so a deleted system can be cleared off the board,
    // which is a job for whoever owns the board. For everybody else it
    // is two lies at once: on a shared dashboard a reader who cannot see
    // a system is told it was "(deleted system)" — it was not — and the
    // row of cards still counts out how many exist.
    const canEdit = visibleSource?.canManage ?? true;
    return (visibleSource?.items ?? [])
      .filter((i) => i.entityKind === "system_entity" && i.systemId)
      .map((i) => ({ id: i.systemId as string, system: byId.get(i.systemId as string) }))
      .filter((c) => c.system || canEdit)
      .sort(byHealthThenName((c) => c.system?.status, (c) => c.system?.name ?? c.id));
  }, [visibleSource, systemEntities]);

  const addSystemEntity = useCallback((id: string) => {
    setDraft((d) => {
      if (!d) return d;
      if (d.items.some((i) => i.entityKind === "system_entity" && i.systemId === id)) return d;
      return { ...d, items: [...d.items, synthesizeSystemEntityItem(id, d.items.length)] };
    });
  }, []);
  const removeSystemEntity = useCallback((id: string) => {
    setDraft((d) =>
      d
        ? { ...d, items: d.items.filter((i) => !(i.entityKind === "system_entity" && i.systemId === id)) }
        : d,
    );
  }, []);
  const sysSummary = useMemo(() => summariseSystems(systemEntities), [systemEntities]);

  // Team names, to say whose a team dashboard is. Every member may list
  // the teams; a failure leaves the id unnamed rather than the page down.
  const [teamNames, setTeamNames] = useState<Map<string, string>>(new Map());
  useEffect(() => {
    api
      .listGroups()
      .then((r) => setTeamNames(new Map((r.groups ?? []).map((g) => [g.id, g.name] as const))))
      .catch(() => {
        /* unnamed */
      });
  }, []);

  // Per-dashboard rolled-up health for the tab pips: the worst status
  // among the integrations that dashboard shows (composeCards honours its
  // scope — every integration for an auto-include dashboard, only the
  // curated set otherwise). So a tab turns red the moment one of its
  // integrations is unhealthy, green when all are healthy, neutral when
  // it's all quiet / empty.
  const statusByDashboard = useMemo(() => {
    const m = new Map<string, PipKind>();
    for (const d of dashboards ?? []) {
      let worst: PipKind = "muted";
      for (const c of composeCards(integrations ?? [], d, true)) {
        const k = pipForStatus(c.integration.status);
        if (PIP_RANK[k] > PIP_RANK[worst]) worst = k;
      }
      m.set(d.id, worst);
    }
    return m;
  }, [dashboards, integrations]);

  // Across integrations AND systems: a cell whose only trouble was three
  // unhealthy systems used to read "All clear" right beside a tile
  // saying "3 of 3 unhealthy".
  const needsAttention = useMemo(
    () => pickAttentionTarget(integrations ?? [], systemEntities ?? []),
    [integrations, systemEntities],
  );

  // ── edit handlers ───────────────────────────────────────────────

  const updateDraft = useCallback((patch: Partial<Dashboard>) => {
    setDraft((d) => (d ? { ...d, ...patch } : d));
  }, []);

  const setCardWidget = useCallback(
    (integrationId: string, widget: DashboardWidgetType) => {
      setDraft((d) => {
        if (!d) return d;
        const items = [...d.items];
        const idx = items.findIndex((i) => i.integrationId === integrationId);
        if (idx >= 0) {
          items[idx] = { ...items[idx], widgetType: widget };
        } else {
          items.push(synthesizeItem(integrationId, widget, items.length));
        }
        return { ...d, items };
      });
    },
    [],
  );

  const removeCard = useCallback(
    (integrationId: string) => {
      setDraft((d) => {
        if (!d) return d;
        // Materialize first so an auto-include dashboard keeps every
        // currently-visible card minus the removed one when it flips to
        // manual mode. Without this, items[] only stores overrides and
        // every non-overridden card would silently disappear.
        const materialized = materializeItems(d, integrations ?? []);
        const remaining = materialized.filter(
          (i) => i.integrationId !== integrationId,
        );
        // Removing implies the user is curating, so always commit to
        // manual mode. The Edit-mode "show every integration" checkbox
        // lets them revert deliberately.
        return { ...d, autoIncludeAll: false, items: remaining };
      });
    },
    [integrations],
  );

  const addCard = useCallback(
    (integrationId: string) => {
      setDraft((d) => {
        if (!d) return d;
        if (d.items.some((i) => i.integrationId === integrationId)) return d;
        const items = [
          ...d.items,
          synthesizeItem(integrationId, d.defaultWidgetType, d.items.length),
        ];
        return { ...d, items };
      });
    },
    [],
  );

  // quickRemove drops an integration from the active dashboard *without*
  // entering edit mode and saves immediately. This is what the small ×
  // on each card calls. Mirrors the in-draft removeCard logic so both
  // paths produce identical state on disk; the only difference is that
  // this one persists in one shot.
  const quickRemove = useCallback(
    async (integrationId: string) => {
      const target = dashboards?.find((d) => d.id === activeId);
      if (!target) return;
      const ok =
        typeof window !== "undefined"
          ? window.confirm("Remove this integration from the dashboard?")
          : true;
      if (!ok) return;

      // Materialize the full visible list first so an auto-include
      // dashboard keeps every other card after the flip to manual.
      // Without this the saved items[] would only contain the previous
      // explicit overrides and every other card would disappear.
      const materialized = materializeItems(target, ruleIntegrations(target, integrations ?? []));
      const remaining = materialized.filter(
        (i) => i.integrationId !== integrationId,
      );

      setSaving(true);
      setDashError(null);
      try {
        const saved = await api.updateDashboard(target.id, {
          name: target.name,
          isDefault: target.isDefault,
          autoIncludeAll: false,
          defaultWidgetType: target.defaultWidgetType,
          position: target.position,
          items: remaining.map<DashboardItemRequest>(toItemRequest),
          // A full replace: carry the settings this action does not
          // touch, or removing one card would drop them.
          environments: target.environments ?? [],
          includeRule: null,
        });
        setDashboards((all) =>
          (all ?? []).map((d) => (d.id === saved.id ? saved : d)),
        );
      } catch (e: unknown) {
        setDashError(String((e as Error)?.message ?? e));
      } finally {
        setSaving(false);
      }
    },
    [activeId, dashboards, integrations],
  );

  const saveDraft = useCallback(async () => {
    if (!draft) return;
    setSaving(true);
    setDashError(null);
    try {
      // Reify any synthesized items into the server's request shape.
      // Server returns the persisted dashboard; replace the local copy.
      const saved = await api.updateDashboard(draft.id, {
        name: draft.name,
        isDefault: draft.isDefault,
        autoIncludeAll: draft.autoIncludeAll,
        defaultWidgetType: draft.defaultWidgetType,
        position: draft.position,
        items: draft.items.map<DashboardItemRequest>(toItemRequest),
        environments: draft.environments ?? [],
        includeRule: draft.autoIncludeAll ? (draft.includeRule ?? null) : null,
      });
      setDashboards((all) =>
        (all ?? []).map((d) => (d.id === saved.id ? saved : d)),
      );
      setEditing(false);
    } catch (e: unknown) {
      setDashError(String((e as Error)?.message ?? e));
    } finally {
      setSaving(false);
    }
  }, [draft]);

  const cancelEdit = useCallback(() => {
    setDraft(active ? structuredClone(active) : null);
    setEditing(false);
  }, [active]);

  const deleteActive = useCallback(async () => {
    if (!active) return;
    if (dashboards && dashboards.length <= 1) {
      // Refuse to delete the last dashboard — without one the page has
      // nothing to show. Encourage the user to rename instead.
      setDashError(
        "Can't delete your only dashboard. Rename it or create another first.",
      );
      return;
    }
    const ok =
      typeof window !== "undefined"
        ? window.confirm(`Delete the "${active.name}" dashboard?`)
        : true;
    if (!ok) return;
    setSaving(true);
    setDashError(null);
    try {
      await api.deleteDashboard(active.id);
      setDashboards((all) => (all ?? []).filter((d) => d.id !== active.id));
      setActiveId(null);
      setEditing(false);
    } catch (e: unknown) {
      setDashError(String((e as Error)?.message ?? e));
    } finally {
      setSaving(false);
    }
  }, [active, dashboards]);

  const createDashboard = useCallback(
    async (name: string, start_with_all: boolean, groupId: string | null) => {
      setSaving(true);
      setDashError(null);
      try {
        // A new dashboard starts on the production environments when
        // there are any; untick it in the editor to read them all.
        const roles = await api.listEnvironments().catch(() => null);
        const startEnvs = roles && roles.production.length > 0 ? [PRODUCTION_TOKEN] : [];
        const created = await api.createDashboard({
          name,
          autoIncludeAll: start_with_all,
          defaultWidgetType: "traffic_sparkline",
          environments: startEnvs,
          ...(groupId ? { groupId } : {}),
        });
        setDashboards((all) => [...(all ?? []), created]);
        setActiveId(created.id);
        setEditing(true);
        setNewOpen(false);
      } catch (e: unknown) {
        setDashError(String((e as Error)?.message ?? e));
      } finally {
        setSaving(false);
      }
    },
    [],
  );

  // ── render ──────────────────────────────────────────────────────

  return (
    <SparklineCursorContext.Provider value={sparkCursor}>
    <div>
      <div className="mb-6 flex items-end justify-between">
        <div>
          <h1 className="text-3xl font-semibold tracking-tight">
            How are we doing today?
          </h1>
          <p className="mt-1 text-sm text-muted">
            Last {windowVal} · {env} · auto-refresh 10s
          </p>
        </div>
      </div>

      {/* Adaptive getting-started guide — self-gates: only renders for an
          org with no telemetry, or telemetry but no integrations. */}
      <OnboardingGuide />

      {intError && (
        <div className="alert alert--error" role="alert">
          {intError}
        </div>
      )}
      {dashError && (
        <div className="alert alert--error" role="alert">
          {dashError}
        </div>
      )}
      <>
        {/* KPI row — org-wide, dashboard-independent. */}
        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-6">
          <KpiCard
            // When integrations are unhealthy the tile flips to a red,
            // attention-bordered "N of M unhealthy" so a degraded org reads
            // at a glance instead of hiding behind a healthy-looking
            // "running" count. "Unhealthy" (not "down") because an
            // integration can be degraded/erroring while still serving
            // traffic. All-healthy keeps the calm "running / total".
            label={summary.err > 0 ? "integrations unhealthy" : "integrations running"}
            pending={statsLoading}
            to={summary.err > 0 ? "/integrations?status=unhealthy" : "/integrations"}
            tone={summary.err > 0 ? "err" : "default"}
            emphasis={summary.err > 0 ? "attention" : "none"}
            value={
              summary.err > 0 ? (
                <>
                  {summary.err}
                  <span className="ml-1 text-base font-normal text-muted">
                    of {summary.total} unhealthy
                  </span>
                </>
              ) : (
                <>
                  {summary.running}
                  <span className="ml-1 text-base font-normal text-muted">
                    / {summary.total}
                  </span>
                </>
              )
            }
            sub={
              <div className="flex flex-wrap items-center gap-3">
                <StatusPip kind="ok" label={`${summary.ok} ok`} />
                {summary.quiet > 0 && (
                  <StatusPip kind="muted" label={`${summary.quiet} quiet`} />
                )}
                {summary.err > 0 && (
                  <StatusPip kind="err" label={`${summary.err} unhealthy`} />
                )}
              </div>
            }
          />

          {/* Dropped for a reader who cannot reach systems at all
              (issue #32). The tile links to /systems and counts things
              they are refused, so at best it reads 0/0 and at worst it
              says how many exist. */}
          {reach?.systems !== false && (
          <KpiCard
            // Mirrors "integrations running": green running/total when all
            // healthy, red "N of M unhealthy" when a system's member checks
            // are firing. Driven by the system entities' rollup status.
            label={sysSummary.err > 0 ? "systems unhealthy" : "systems running"}
            pending={!systemsLoaded}
            to={sysSummary.err > 0 ? "/systems?status=unhealthy" : "/systems"}
            tone={sysSummary.err > 0 ? "err" : "default"}
            emphasis={sysSummary.err > 0 ? "attention" : "none"}
            value={
              sysSummary.err > 0 ? (
                <>
                  {sysSummary.err}
                  <span className="ml-1 text-base font-normal text-muted">
                    of {sysSummary.total} unhealthy
                  </span>
                </>
              ) : (
                <>
                  {sysSummary.running}
                  <span className="ml-1 text-base font-normal text-muted">
                    / {sysSummary.total}
                  </span>
                </>
              )
            }
            sub={
              <div className="flex flex-wrap items-center gap-3">
                <StatusPip kind="ok" label={`${sysSummary.ok} ok`} />
                {sysSummary.quiet > 0 && (
                  <StatusPip kind="muted" label={`${sysSummary.quiet} quiet`} />
                )}
                {sysSummary.err > 0 && (
                  <StatusPip kind="err" label={`${sysSummary.err} unhealthy`} />
                )}
              </div>
            }
          />
          )}

          <KpiCard
            label={`messages / ${windowVal}`}
            pending={statsLoading}
            value={formatNumber(summary.messages)}
            sub={
              <Sparkline
                data={summary.messagesSeries}
                seed={summary.messages || 7}
                width={220}
                height={40}
                tone="default"
                stretch
                start={summary.messagesStart}
                stepSeconds={summary.messagesStepSeconds}
                unit="messages"
              />
            }
          />

          <KpiCard
            label="success rate"
            pending={statsLoading}
            value={
              <div className="flex items-center gap-3">
                <Donut size={64} pct={summary.successRate} sub="ok" />
                <div className="text-xs leading-relaxed text-muted">
                  ok&nbsp;&nbsp;
                  <span className="font-medium text-foreground">
                    {formatNumber(Math.max(0, summary.messages - summary.errors - summary.delayed))}
                  </span>
                  <br />
                  err&nbsp;
                  <span className="font-medium" style={{ color: "var(--err)" }}>
                    {formatNumber(summary.errors)}
                  </span>
                  {summary.delayed > 0 && (
                    <>
                      <br />
                      delayed&nbsp;
                      <span className="font-medium" style={{ color: "var(--warn)" }}>
                        {formatNumber(summary.delayed)}
                      </span>
                    </>
                  )}
                </div>
              </div>
            }
          />

          <KpiCard
            label={`delayed / ${windowVal}`}
            pending={statsLoading}
            tone={summary.delayed > 0 ? "warn" : "default"}
            value={formatNumber(summary.delayed)}
            sub={
              summary.delayed > 0 ? (
                <>
                  {summary.delayedIntegrations} integration
                  {summary.delayedIntegrations === 1 ? "" : "s"} · missed SLA
                </>
              ) : (
                <>all traces within SLA</>
              )
            }
          />

          <KpiCard
            label="needs attention"
            pending={statsLoading}
            emphasis={needsAttention ? "attention" : "none"}
            value={
              needsAttention ? (
                <div className="text-xl font-semibold leading-tight">
                  {needsAttention.name}
                </div>
              ) : (
                <span className="text-base text-muted">All clear</span>
              )
            }
            sub={
              needsAttention ? (
                <>
                  <div style={{ color: "var(--ink)" }}>
                    {needsAttention.kind === "system" ? (
                      <>system · a bound health check is firing</>
                    ) : (
                      <>
                        {needsAttention.errorTraceCount} error traces ·{" "}
                        {needsAttention.unhealthyCount} unhealthy services
                      </>
                    )}
                  </div>
                  <Link
                    to={needsAttention.href}
                    className="mt-2 inline-block text-sm font-medium underline-offset-2 hover:underline"
                    style={{ color: "var(--primary)" }}
                  >
                    open →
                  </Link>
                </>
              ) : (
                <span className="text-muted">
                  No incidents in the current window.
                </span>
              )
            }
          />
        </div>

        {/* Dashboard picker + edit controls */}
        <div className="mt-8 flex flex-wrap items-center justify-between gap-3">
          <DashboardTabs
            dashboards={orderedDashboards}
            activeId={activeId}
            statusByDashboard={statusByDashboard}
            teamNames={teamNames}
            onSelect={setActiveId}
            onNew={access.writeAnywhere ? () => setNewOpen(true) : undefined}
          />
          <div className="flex items-center gap-2 text-xs text-muted">
            <EnvironmentSwitch
              dashboardEnvs={visibleSource?.environments ?? []}
              viewEnv={viewEnv}
              setViewEnv={setViewEnv}
              window={windowVal}
            />
            {!editing && active && (active.canManage ?? true) && (
              <button
                type="button"
                onClick={() => setEditing(true)}
                className="rounded-md border px-2.5 py-1 hover:border-border-strong"
                style={{ borderColor: "var(--border)" }}
              >
                edit dashboard
              </button>
            )}
            {editing && (
              <>
                <button
                  type="button"
                  onClick={saveDraft}
                  disabled={saving}
                  className="rounded-md px-2.5 py-1 font-medium text-white"
                  style={{ background: "var(--primary)" }}
                >
                  {saving ? "saving…" : "save"}
                </button>
                <button
                  type="button"
                  onClick={cancelEdit}
                  disabled={saving}
                  className="rounded-md border px-2.5 py-1"
                  style={{ borderColor: "var(--border)" }}
                >
                  cancel
                </button>
                <button
                  type="button"
                  onClick={deleteActive}
                  disabled={saving}
                  className="rounded-md border px-2.5 py-1"
                  style={{ borderColor: "var(--border)", color: "var(--err)" }}
                >
                  delete
                </button>
              </>
            )}
          </div>
        </div>

        {/* Editor: title, mode, default widget */}
        {editing && draft && (
          <DashboardEditorBar
            draft={draft}
            integrations={integrations ?? []}
            cards={cards}
            systemEntities={systemEntities}
            pinnedSystemEntities={systemEntityCards.map((s) => s.id)}
            onChange={updateDraft}
            onAddCard={addCard}
            onAddSystemEntity={addSystemEntity}
            metadataFields={metadataFields}
            window={windowVal}
            teamName={draft.groupId ? (teamNames.get(draft.groupId) ?? "a team") : null}
          />
        )}

        {newOpen && (
          <NewDashboardDialog
            onCancel={() => setNewOpen(false)}
            onCreate={createDashboard}
            saving={saving}
            editorGroups={access.editorGroups}
            orgWide={canOrgWrite}
          />
        )}

        {/* Cards */}
        {integrations === null && !intError ? (
          <div className="placeholder mt-3">Loading integrations…</div>
        ) : cards.length === 0 && systemCards.length === 0 && systemEntityCards.length === 0 ? (
          <div className="placeholder mt-3">
            {(integrations ?? []).length === 0 ? (
              <>
                No integrations yet.{" "}
                <Link to="/integrations/new" style={{ color: "var(--primary)" }}>
                  Create one →
                </Link>
              </>
            ) : editing && draft && !draft.autoIncludeAll ? (
              <>This dashboard is empty. Use the picker above to add integrations or systems.</>
            ) : (
              <>This dashboard has nothing pinned to it.</>
            )}
          </div>
        ) : (
          <>
            {cards.length > 0 && (
              <div className="mt-3 grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-3">
                {cards.map((c) => (
                  <IntegrationCard
                    key={c.integration.id}
                    it={c.integration}
                    widget={c.widget}
                    envs={effectiveEnvs.length > 1 ? effectiveEnvs : undefined}
                  pending={pendingStats.has(c.integration.id)}
                    editing={editing}
                    onWidgetChange={(w) => setCardWidget(c.integration.id, w)}
                    onRemove={() => removeCard(c.integration.id)}
                    onQuickRemove={() => quickRemove(c.integration.id)}
                    busy={saving}
                  />
                ))}
              </div>
            )}
            {systemEntityCards.length > 0 && (
              <div className="mt-3">
                <div className="muted" style={{ fontSize: 13, fontWeight: 600, margin: "8px 0 6px" }}>Systems</div>
                <div className="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-3">
                  {systemEntityCards.map((sc) => (
                    <SystemEntityCard
                      key={sc.id}
                      id={sc.id}
                      system={sc.system}
                      editing={editing}
                      onRemove={() => removeSystemEntity(sc.id)}
                      busy={saving}
                    />
                  ))}
                </div>
              </div>
            )}
            {systemCards.length > 0 && (
              <div className="mt-3">
                <div className="muted" style={{ fontSize: 13, fontWeight: 600, margin: "8px 0 6px" }}>
                  {/* Always distinct from "Systems" above: these are
                      SERVICES flagged is_system, pinned before the
                      editor stopped offering them. Calling both strips
                      "Systems" is what made the old picker confusing. */}
                  System services
                </div>
                <div className="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-3">
                  {systemCards.map((sc) => (
                    <SystemCard
                      key={sc.name}
                      name={sc.name}
                      summary={sc.summary}
                      editing={editing}
                      onRemove={() => removeSystem(sc.name)}
                      busy={saving}
                    />
                  ))}
                </div>
              </div>
            )}
          </>
        )}
      </>
    </div>
    </SparklineCursorContext.Provider>
  );
}

// ── Dashboard tabs ──────────────────────────────────────────────────

interface TabsProps {
  dashboards: Dashboard[];
  activeId: string | null;
  // Rolled-up health per dashboard id, for the per-tab status pip.
  statusByDashboard: Map<string, PipKind>;
  teamNames: Map<string, string>;
  onSelect: (id: string) => void;
  onNew?: () => void;
}

function DashboardTabs({ dashboards, activeId, statusByDashboard, teamNames, onSelect, onNew }: TabsProps) {
  return (
    <div className="flex flex-wrap items-center gap-1">
      {dashboards.map((d) => {
        const active = d.id === activeId;
        const pip = statusByDashboard.get(d.id) ?? "muted";
        return (
          <button
            type="button"
            key={d.id}
            onClick={() => onSelect(d.id)}
            className="inline-flex items-center gap-1.5 rounded-md px-3 py-1.5 text-sm font-medium transition-colors"
            style={{
              background: active ? "var(--surface-2)" : "transparent",
              color: active ? "var(--ink)" : "var(--muted)",
              borderBottom: active ? "2px solid var(--primary)" : "2px solid transparent",
            }}
          >
            <StatusPip kind={pip} className="!gap-0" />
            <span title={dashboardPipTitle(pip)}>{d.name}</span>
            {d.isDefault && (
              <span
                className="ml-1.5 text-[10px] uppercase"
                style={{ color: "var(--muted)" }}
              >
                default
              </span>
            )}
            {d.groupId && (
              <span
                className="ml-1.5 text-[10px] uppercase"
                style={{ color: "var(--muted)" }}
                title="A team dashboard: its members see it, and so do org editors"
              >
                {teamNames.get(d.groupId) ?? "team"}
              </span>
            )}
          </button>
        );
      })}
      {onNew && (
      <button
        type="button"
        onClick={onNew}
        className="ml-1 rounded-md border px-2 py-1 text-xs text-muted hover:border-border-strong"
        style={{ borderColor: "var(--border)" }}
        title="New dashboard"
      >
        + new
      </button>
      )}
    </div>
  );
}

// ── Editor bar ──────────────────────────────────────────────────────

interface EditorBarProps {
  draft: Dashboard;
  integrations: Integration[];
  cards: ComposedCard[];
  systemEntities: System[];
  pinnedSystemEntities: string[];
  onChange: (patch: Partial<Dashboard>) => void;
  onAddCard: (integrationId: string) => void;
  onAddSystemEntity: (id: string) => void;
  metadataFields: { key: string; label: string; options?: string[] }[];
  window: string;
  /** The team the dashboard belongs to; null for an org-wide one. */
  teamName: string | null;
}

function DashboardEditorBar({
  draft,
  integrations,
  cards,
  systemEntities,
  pinnedSystemEntities,
  onChange,
  onAddCard,
  onAddSystemEntity,
  metadataFields,
  window: windowVal,
  teamName,
}: EditorBarProps) {
  // Integrations not already in the visible card list — candidates for
  // the "+ add integration" picker. In auto mode this is empty (every
  // integration is already visible).
  const visible = new Set(cards.map((c) => c.integration.id));
  const candidates = integrations.filter((i) => !visible.has(i.id));
  // Systems not already pinned. Only entities are offered: a board holds
  // integrations and systems, not individual services. The older picker
  // listed services flagged is_system under the label "add system",
  // which was both wrong and off-model for an integration-centric
  // product. Cards created by it still render and can still be removed —
  // see the "System services" strip — but no new ones can be made.
  const pinnedEnt = new Set(pinnedSystemEntities);
  const entityCandidates = systemEntities.filter((s) => !pinnedEnt.has(s.id));

  return (
    <div
      className="mt-3 flex flex-wrap items-center gap-3 rounded-md border p-3"
      style={{ borderColor: "var(--border)", background: "var(--surface-2)" }}
    >
      <label className="flex items-center gap-2 text-sm">
        <span className="text-muted">name</span>
        <input
          type="text"
          value={draft.name}
          onChange={(e) => onChange({ name: e.target.value })}
          className="rounded-md border bg-transparent px-2 py-1 text-sm"
          style={{ borderColor: "var(--border)", color: "var(--ink)" }}
        />
      </label>

      {/* Chosen when the dashboard is created; not changed here. */}
      <span className="flex items-center gap-2 text-sm text-muted" title="Chosen when the dashboard was created">
        {teamName ? "team" : "shared with"}
        <span style={{ color: "var(--ink)" }}>{teamName ?? "everyone (org-wide)"}</span>
      </span>

      <label className="flex items-center gap-2 text-sm text-muted">
        <input
          type="checkbox"
          checked={draft.autoIncludeAll}
          onChange={(e) => onChange({ autoIncludeAll: e.target.checked })}
        />
        show every integration
      </label>

      {draft.autoIncludeAll && (
        <IncludeRuleEditor
          rule={draft.includeRule ?? null}
          integrations={integrations}
          metadataFields={metadataFields}
          onChange={(includeRule) => onChange({ includeRule })}
        />
      )}

      <DashboardEnvironmentsEditor
        value={draft.environments ?? []}
        window={windowVal}
        onChange={(environments) => onChange({ environments })}
      />

      <label className="flex items-center gap-2 text-sm text-muted">
        <input
          type="checkbox"
          checked={draft.isDefault}
          onChange={(e) => onChange({ isDefault: e.target.checked })}
        />
        my default
      </label>

      <label className="flex items-center gap-2 text-sm text-muted">
        default widget
        <WidgetSelect
          value={draft.defaultWidgetType}
          onChange={(w) => onChange({ defaultWidgetType: w })}
        />
      </label>

      {candidates.length > 0 && (
        <label className="ml-auto flex items-center gap-2 text-sm text-muted">
          add
          {/* Searchable picker (not a plain <select>): an org can have
              hundreds of integrations, so a typeahead is essential. Picking
              one adds it and the field resets to the placeholder. */}
          <SearchableSelect
            value=""
            onChange={(id) => {
              if (id) onAddCard(id);
            }}
            options={candidates.map((i) => i.id)}
            labelFor={(id) => candidates.find((c) => c.id === id)?.name ?? id}
            allLabel="choose integration…"
            placeholder="Filter integrations…"
            align="right"
          />
        </label>
      )}

      {entityCandidates.length > 0 && (
        <label
          className={`flex items-center gap-2 text-sm text-muted${candidates.length > 0 ? "" : " ml-auto"}`}
        >
          add system
          <SearchableSelect
            value=""
            onChange={(id) => {
              if (id) onAddSystemEntity(id);
            }}
            options={entityCandidates.map((s) => s.id)}
            labelFor={(id) => {
              const s = entityCandidates.find((c) => c.id === id);
              if (!s) return id;
              return s.member_count > 0 ? `${s.name} · ${s.member_count} services` : s.name;
            }}
            allLabel="choose system…"
            placeholder="Filter systems…"
            align="right"
          />
        </label>
      )}
    </div>
  );
}

// ── New-dashboard dialog ────────────────────────────────────────────

interface NewDashboardDialogProps {
  saving: boolean;
  onCreate: (name: string, autoIncludeAll: boolean, groupId: string | null) => void;
  onCancel: () => void;
  editorGroups: { id: string; name: string }[];
  orgWide: boolean;
}

function NewDashboardDialog({ saving, onCreate, onCancel, editorGroups, orgWide }: NewDashboardDialogProps) {
  const [name, setName] = useState("");
  const [autoAll, setAutoAll] = useState(false);
  // Team scoping (RBAC v2 A'): org editors may create org-wide ("") or
  // team dashboards; group-editors MUST pick one of their teams.
  const [groupId, setGroupId] = useState<string>(orgWide ? "" : (editorGroups[0]?.id ?? ""));
  const valid = name.trim().length > 0 && (orgWide || groupId !== "");
  return (
    <div
      className="mt-3 rounded-md border p-3"
      style={{ borderColor: "var(--border)", background: "var(--surface-2)" }}
    >
      <div className="text-sm font-medium">New dashboard</div>
      <div className="mt-2 flex flex-wrap items-center gap-3">
        <input
          autoFocus
          type="text"
          placeholder="e.g. Payments view"
          value={name}
          onChange={(e) => setName(e.target.value)}
          onKeyDown={(e) => {
            // Enter saves, matching the create button's guard. !saving
            // avoids a double submit since the input isn't disabled mid-create.
            if (e.key === "Enter" && valid && !saving) onCreate(name.trim(), autoAll, groupId || null);
          }}
          className="rounded-md border bg-transparent px-2 py-1 text-sm"
          style={{ borderColor: "var(--border)", color: "var(--ink)" }}
        />
        <label className="flex items-center gap-2 text-sm text-muted">
          <input
            type="checkbox"
            checked={autoAll}
            onChange={(e) => setAutoAll(e.target.checked)}
          />
          start with every integration
        </label>
        {(editorGroups.length > 0) && (
          <label className="flex items-center gap-2 text-sm text-muted">
            Team
            <select
              className="rounded-md border bg-transparent px-2 py-1 text-sm"
              style={{ borderColor: "var(--border)", color: "var(--ink)" }}
              value={groupId}
              onChange={(e) => setGroupId(e.target.value)}
            >
              {orgWide && <option value="">Org-wide</option>}
              {editorGroups.map((g) => (
                <option key={g.id} value={g.id}>{g.name}</option>
              ))}
            </select>
          </label>
        )}
        <button
          type="button"
          onClick={() => valid && onCreate(name.trim(), autoAll, groupId || null)}
          disabled={!valid || saving}
          className="rounded-md px-2.5 py-1 text-sm font-medium text-white"
          style={{ background: "var(--primary)", opacity: valid ? 1 : 0.5 }}
        >
          {saving ? "creating…" : "create"}
        </button>
        <button
          type="button"
          onClick={onCancel}
          disabled={saving}
          className="rounded-md border px-2.5 py-1 text-sm"
          style={{ borderColor: "var(--border)" }}
        >
          cancel
        </button>
      </div>
    </div>
  );
}

// ── Cards ───────────────────────────────────────────────────────────

interface CardProps {
  it: Integration;
  widget: DashboardWidgetType;
  // The environments the dashboard reads, when it reads several: one
  // status row each.
  envs?: string[];
  // Its numbers have not arrived yet: "···" rather than zeroes, which
  // would read as an integration that carried nothing.
  pending?: boolean;
  editing: boolean;
  busy: boolean;
  onWidgetChange: (w: DashboardWidgetType) => void;
  // onRemove drops the integration from the local draft inside edit
  // mode (it's bundled into the next Save).
  onRemove: () => void;
  // onQuickRemove drops the integration and persists in one shot,
  // without entering edit mode. Wired to the small × in the corner.
  onQuickRemove: () => void;
}

function IntegrationCard({
  it,
  widget,
  envs,
  pending = false,
  editing,
  busy,
  onWidgetChange,
  onRemove,
  onQuickRemove,
}: CardProps) {
  const status = pipForStatus(it.status);
  const traces = it.trace_count ?? 0;
  const errors = it.error_trace_count ?? 0;
  const delayed = it.delayed_trace_count ?? 0;
  // Delayed traces are a missed-SLA failure, so they count against the
  // ok %. errors and delayed are disjoint server-side.
  const okPct = traces > 0 ? (Math.max(0, traces - errors - delayed) / traces) * 100 : null;
  const isErrored = status === "err";

  // Per the Color System: errored/attention cards keep --surface-2
  // body with a 4px --err left border. Do *not* fill the whole card
  // red — the goal is calm-with-a-spike, not red-overload.
  //
  // In edit mode the card stops being a link (otherwise every click on
  // the widget picker / remove button would navigate away) and shows
  // its config strip instead.
  const body = (
    <>
      {/* Header: status pip sits to the left of the title, on the same
          baseline, so the top-right corner stays clear for the × quick-
          remove. pr-7 reserves space so long names don't slide under it. */}
      <div className="min-w-0 pr-7">
        <div className="flex items-center gap-2">
          <StatusPip kind={status} />
          <span className="truncate text-base font-semibold text-foreground">
            {it.name}
          </span>
        </div>
        <div className="mt-0.5 font-mono text-xs text-muted">{it.slug}</div>
      </div>

      <div className="mt-3">
        {pending ? (
          // The sparkline's height, so the card does not jump when it lands.
          <div className="flex items-center text-muted" style={{ height: 44 }} aria-label="loading" title="Still loading">
            ···
          </div>
        ) : (
          <CardWidget it={it} widget={widget} status={status} />
        )}
      </div>

      <div
        className={`mt-2 grid gap-2 text-sm ${delayed > 0 ? "grid-cols-4" : "grid-cols-3"}`}
      >
        <div>
          <div className="text-[11px] uppercase tracking-wide text-muted">msgs</div>
          <div className="font-medium tabular-nums">{pending ? <PendingMark /> : formatNumber(traces)}</div>
        </div>
        <div>
          <div className="text-[11px] uppercase tracking-wide text-muted">ok %</div>
          <div
            className="font-medium tabular-nums"
            style={{
              color:
                okPct === null
                  ? "var(--muted)"
                  : okPct >= 99
                    ? "var(--ok)"
                    : okPct >= 95
                      ? "var(--warn)"
                      : "var(--err)",
            }}
          >
            {pending ? <PendingMark /> : okPct === null ? "—" : `${okPct.toFixed(1)}%`}
          </div>
        </div>
        <div>
          <div className="text-[11px] uppercase tracking-wide text-muted">errors</div>
          <div
            className="font-medium tabular-nums"
            style={{ color: errors > 0 ? "var(--err)" : "var(--ink)" }}
          >
            {pending ? <PendingMark /> : formatNumber(errors)}
          </div>
        </div>
        {delayed > 0 && (
          <div>
            <div className="text-[11px] uppercase tracking-wide text-muted">delayed</div>
            <div className="font-medium tabular-nums" style={{ color: "var(--warn)" }}>
              {formatNumber(delayed)}
            </div>
          </div>
        )}
      </div>

      {/* One row per environment the dashboard reads (issue #40), so
          "production ok, test failing" reads off the card. */}
      {envs && !pending && <CardEnvironmentRows it={it} envs={envs} />}

      {editing && (
        <div
          className="mt-3 flex items-center justify-between gap-2 border-t pt-3 text-xs text-muted"
          style={{ borderColor: "var(--border)" }}
        >
          <label className="flex items-center gap-2">
            widget
            <WidgetSelect value={widget} onChange={onWidgetChange} />
          </label>
          <button
            type="button"
            onClick={(e) => {
              e.preventDefault();
              e.stopPropagation();
              onRemove();
            }}
            className="rounded-md border px-2 py-0.5"
            style={{ borderColor: "var(--border)", color: "var(--err)" }}
          >
            remove
          </button>
        </div>
      )}
    </>
  );

  const sharedStyle = {
    borderColor: "var(--border)",
    background: "var(--surface-2)",
    color: "var(--ink)",
    borderLeft: isErrored ? "4px solid var(--err)" : undefined,
  } as const;

  // The quick-remove × sits in a relative wrapper, outside the Link,
  // so its onClick can never be swallowed by the card-wide navigation.
  // Edit-mode only (decision 2026-07-04): a destructive control on every
  // card in view mode invites accidental clicks; customisation lives
  // behind "edit dashboard".
  const removeButton = (
    <button
      type="button"
      aria-label="Remove from dashboard"
      title="Remove from dashboard"
      onClick={(e) => {
        e.preventDefault();
        e.stopPropagation();
        onQuickRemove();
      }}
      disabled={busy}
      className="absolute right-2 top-2 z-10 inline-flex h-6 w-6 items-center justify-center rounded-full text-sm leading-none opacity-40 transition-opacity hover:opacity-100"
      style={{
        background: "var(--surface)",
        border: "1px solid var(--border)",
        color: "var(--muted)",
      }}
    >
      ×
    </button>
  );

  if (editing) {
    return (
      <div className="relative">
        {removeButton}
        <div
          className="block rounded-xl border p-4 shadow-sm"
          style={sharedStyle}
        >
          {body}
        </div>
      </div>
    );
  }

  return (
    <div className="relative">
      <Link
        to={`/integrations/${it.id}`}
        className="group block rounded-xl border p-4 shadow-sm transition-colors hover:border-border-strong"
        style={sharedStyle}
      >
        {body}
      </Link>
    </div>
  );
}

function PendingMark() {
  return (
    <span className="text-muted" aria-label="loading" title="Still loading">
      ···
    </span>
  );
}

// systemPip maps a service status to a card pip. unhealthy (a firing health
// check) is the loudest; errors are warn; no telemetry is muted.
function systemPip(status: string | undefined): PipKind {
  switch (status) {
    case "unhealthy":
      return "err";
    case "errors":
      return "warn";
    case "quiet":
      return "muted";
    case "ok":
      return "ok";
    default:
      return "muted";
  }
}

// SystemCard is the dashboard widget for a pinned system: status pip + name +
// kind badge + error count, linking to the service. summary is undefined when
// the system isn't in the current window's systems list (shown as unknown).
// SystemEntityCard renders a pinned row from `systems`: the server's
// rollup status (which already folds in checks bound to the system
// itself — recomputing it client-side is how three other surfaces came
// to call a system with a firing check "quiet"), plus its member count.
function SystemEntityCard({
  id,
  system,
  editing,
  busy,
  onRemove,
}: {
  id: string;
  system?: System;
  editing: boolean;
  busy: boolean;
  onRemove: () => void;
}) {
  const pip = systemPip(system?.status);
  const isErrored = pip === "err";
  return (
    <div className="relative">
      {/* Edit-mode only, same rule as the integration card: outside edit
          mode this only mutates a draft that is not being rendered, so
          it looks broken — the card stays put and nothing is saved. */}
      {editing && (
        <button
          type="button"
          aria-label="Remove from dashboard"
          title="Remove from dashboard"
          onClick={(e) => {
            e.preventDefault();
            e.stopPropagation();
            onRemove();
          }}
          disabled={busy}
          className="absolute right-2 top-2 z-10 inline-flex h-6 w-6 items-center justify-center rounded-full text-sm leading-none opacity-40 transition-opacity hover:opacity-100"
          style={{ background: "var(--surface)", border: "1px solid var(--border)", color: "var(--muted)" }}
        >
          ×
        </button>
      )}
      <Link
        to={`/systems/${encodeURIComponent(id)}`}
        className="group block rounded-xl border p-4 shadow-sm transition-colors hover:border-border-strong"
        style={{
          borderColor: "var(--border)",
          background: "var(--surface-2)",
          color: "var(--ink)",
          borderLeft: isErrored ? "4px solid var(--err)" : undefined,
        }}
      >
        <div className="min-w-0 pr-7">
          <div className="flex items-center gap-2">
            <StatusPip kind={pip} />
            <span className="truncate text-base font-semibold text-foreground">
              {system?.name ?? "(deleted system)"}
            </span>
          </div>
          <div className="mt-0.5 text-xs">
            {system ? (
              <span className="badge-brand">⚙ {system.type_key}</span>
            ) : (
              // Kept visible on purpose: an invisible card cannot be removed.
              <span className="text-muted">no longer exists</span>
            )}
          </div>
        </div>
        <div className="mt-3 grid grid-cols-2 gap-2 text-sm">
          <div>
            <div className="text-[11px] uppercase tracking-wide text-muted">status</div>
            <div className="font-medium">{system?.status ?? "unknown"}</div>
          </div>
          <div>
            <div className="text-[11px] uppercase tracking-wide text-muted">services</div>
            <div className="font-medium tabular-nums">{formatNumber(system?.member_count ?? 0)}</div>
          </div>
        </div>
      </Link>
    </div>
  );
}

function SystemCard({
  name,
  summary,
  editing,
  busy,
  onRemove,
}: {
  name: string;
  summary?: ServiceSummary;
  editing: boolean;
  busy: boolean;
  onRemove: () => void;
}) {
  const systemKindLabelFn = useSystemKindLabel();
  const pip = systemPip(summary?.status);
  const errors = summary?.error_trace_count ?? 0;
  const isErrored = pip === "err";
  const body = (
    <>
      <div className="min-w-0 pr-7">
        <div className="flex items-center gap-2">
          <StatusPip kind={pip} />
          <span className="truncate text-base font-semibold text-foreground">{name}</span>
        </div>
        <div className="mt-0.5 text-xs">
          {summary ? (
            <span className="badge-brand">⚙ {systemKindLabelFn(summary.system_kind)}</span>
          ) : (
            <span className="text-muted">no telemetry in window</span>
          )}
        </div>
      </div>
      <div className="mt-3 grid grid-cols-2 gap-2 text-sm">
        <div>
          <div className="text-[11px] uppercase tracking-wide text-muted">status</div>
          <div className="font-medium">{summary?.status ?? "unknown"}</div>
        </div>
        <div>
          <div className="text-[11px] uppercase tracking-wide text-muted">errors</div>
          <div className="font-medium tabular-nums" style={{ color: errors > 0 ? "var(--err)" : "var(--ink)" }}>
            {formatNumber(errors)}
          </div>
        </div>
      </div>
    </>
  );
  const sharedStyle = {
    borderColor: "var(--border)",
    background: "var(--surface-2)",
    color: "var(--ink)",
    borderLeft: isErrored ? "4px solid var(--err)" : undefined,
  } as const;

  const removeButton = (
    <button
      type="button"
      aria-label="Remove from dashboard"
      title="Remove from dashboard"
      onClick={(e) => {
        e.preventDefault();
        e.stopPropagation();
        onRemove();
      }}
      disabled={busy}
      className="absolute right-2 top-2 z-10 inline-flex h-6 w-6 items-center justify-center rounded-full text-sm leading-none opacity-40 transition-opacity hover:opacity-100"
      style={{ background: "var(--surface)", border: "1px solid var(--border)", color: "var(--muted)" }}
    >
      ×
    </button>
  );

  return (
    <div className="relative">
      {editing && removeButton}
      <Link
        to={`/services/${encodeURIComponent(name)}`}
        className="group block rounded-xl border p-4 shadow-sm transition-colors hover:border-border-strong"
        style={sharedStyle}
      >
        {body}
      </Link>
    </div>
  );
}

// ── Widget renderer ────────────────────────────────────────────────

interface CardWidgetProps {
  it: Integration;
  widget: DashboardWidgetType;
  status: PipKind;
}

function CardWidget({ it, widget, status }: CardWidgetProps) {
  const tone = status === "err" ? "err" : status === "warn" ? "warn" : "default";
  switch (widget) {
    case "error_count":
      return <ErrorWidget it={it} />;
    case "latency_p95":
      return <LatencyWidget it={it} />;
    case "traffic_sparkline":
    default:
      return (
        // Real per-integration traffic (distinct traces bucketed across the
        // window). All-zeros for a quiet integration → a flat line. The seed
        // is only a fallback for older API responses without the series.
        <Sparkline
          data={it.traffic_series}
          seed={Math.abs(hashString(it.id)) || 1}
          width={320}
          height={44}
          tone={tone}
          stretch
          start={it.traffic_series_start}
          stepSeconds={it.traffic_series_step_seconds}
          unit="messages"
        />
      );
  }
}

function ErrorWidget({ it }: { it: Integration }) {
  const errors = it.error_trace_count ?? 0;
  const traces = it.trace_count ?? 0;
  const rate = traces > 0 ? (errors / traces) * 100 : 0;
  const tone =
    errors === 0 ? "var(--ok)" : rate >= 5 ? "var(--err)" : "var(--warn)";
  return (
    <div className="flex items-baseline gap-3">
      <div
        className="text-3xl font-semibold tabular-nums leading-none"
        style={{ color: tone }}
      >
        {formatNumber(errors)}
      </div>
      <div className="text-xs text-muted">
        error traces · {traces > 0 ? `${rate.toFixed(2)}%` : "no traffic"}
      </div>
    </div>
  );
}

function LatencyWidget({ it }: { it: Integration }) {
  // The real p95 from the list response (it was a placeholder seeded
  // from the integration id until the list carried it). A dash when no
  // span was timed in the window, never an invented number.
  if (it.p95_duration_ms === undefined || it.p95_duration_ms === null) {
    return (
      <div className="flex items-baseline gap-3">
        <div className="text-3xl font-semibold tabular-nums leading-none text-muted">—</div>
        <div className="text-xs text-muted">p95 latency · no timed spans</div>
      </div>
    );
  }
  const p95 = Math.round(it.p95_duration_ms);
  const tone =
    p95 < 200 ? "var(--ok)" : p95 < 800 ? "var(--warn)" : "var(--err)";
  return (
    <div className="flex items-baseline gap-3">
      <div
        className="text-3xl font-semibold tabular-nums leading-none"
        style={{ color: tone }}
      >
        {p95}
        <span className="ml-1 text-base font-normal text-muted">ms</span>
      </div>
      <div className="text-xs text-muted">p95 latency</div>
    </div>
  );
}

// ── Reusable widget picker ─────────────────────────────────────────

interface WidgetSelectProps {
  value: DashboardWidgetType;
  onChange: (w: DashboardWidgetType) => void;
}

function WidgetSelect({ value, onChange }: WidgetSelectProps) {
  return (
    <select
      value={value}
      onChange={(e) => onChange(e.target.value as DashboardWidgetType)}
      className="rounded-md border bg-transparent px-2 py-1 text-xs"
      style={{ borderColor: "var(--border)", color: "var(--ink)" }}
    >
      {DASHBOARD_WIDGET_PICKER.map((k) => (
        <option key={k} value={k}>
          {DASHBOARD_WIDGET_LABELS[k]}
        </option>
      ))}
    </select>
  );
}

// ── Composition: integrations × dashboard → cards ───────────────────

interface ComposedCard {
  integration: Integration;
  widget: DashboardWidgetType;
}

// composeCards turns the org's integration list and the active
// dashboard into the ordered list of cards to render.
//
//   autoIncludeAll  → every integration in the org, with items[] as
//                     widget-type overrides; ordering keeps items[]
//                     first (in declared position) then the rest by
//                     traffic, matching the legacy default.
//   !autoIncludeAll → only integrations explicitly listed in items[],
//                     in items[].position order.
//
// When no dashboard exists yet (the initial-empty state), fall back to
// the legacy "everything by traffic" view so the page isn't blank.
function composeCards(
  integrations: Integration[],
  dashboard: Dashboard | null,
  // false while the numbers are still arriving: name order only, so the
  // cards hold still until every status is in.
  byHealth: boolean,
): ComposedCard[] {
  const byId = new Map(integrations.map((i) => [i.id, i] as const));

  // Every branch below builds the card list, then hands it to one
  // ordering: worst health first, name as the tiebreak. Traffic volume
  // used to decide this, which buried a broken integration under the
  // busy healthy ones.
  const ordered = (cards: ComposedCard[]) =>
    cards.sort(byHealthThenName((c) => (byHealth ? c.integration.status : undefined), (c) => c.integration.name));

  if (!dashboard) {
    return ordered(integrations.map((i) => ({ integration: i, widget: "traffic_sparkline" })));
  }

  const itemByIntegration = new Map(
    dashboard.items.map((i) => [i.integrationId, i] as const),
  );

  if (dashboard.autoIncludeAll) {
    // Every integration in the org, or the ones its rule picks (issue
    // #40: "Country = Sweden"); items[] only says which widget each one
    // uses. There is no "pinned" affordance in this mode, so the old
    // items-first split was invisible to the reader — health decides.
    return ordered(
      ruleIntegrations(dashboard, integrations).map((i) => ({
        integration: i,
        widget: itemByIntegration.get(i.id)?.widgetType ?? dashboard.defaultWidgetType,
      })),
    );
  }

  // Manual mode: only items[].
  return ordered(
    dashboard.items
      .map((i) => {
        const it = byId.get(i.integrationId);
        if (!it) return null;
        return { integration: it, widget: i.widgetType };
      })
      .filter((c): c is ComposedCard => Boolean(c)),
  );
}

// synthesizeItem builds a draft-only DashboardItem for in-memory edits.
// The server assigns the real id and createdAt on save.
function synthesizeItem(
  integrationId: string,
  widgetType: DashboardWidgetType,
  position: number,
): DashboardItem {
  return {
    id: `draft-${integrationId}`,
    entityKind: "integration",
    integrationId,
    widgetType,
    position,
    createdAt: new Date().toISOString(),
  };
}

// synthesizeSystemEntityItem builds a draft-only system-entity item.
function synthesizeSystemEntityItem(systemId: string, position: number): DashboardItem {
  return {
    id: `draft-sysent-${systemId}`,
    entityKind: "system_entity",
    integrationId: "",
    systemId,
    widgetType: "system_health",
    position,
    createdAt: new Date().toISOString(),
  };
}

// ── KPI summary (unchanged from v1) ────────────────────────────────

interface DashSummary {
  total: number;
  running: number;
  ok: number;
  // quiet = no traffic in the selected window. That's a fine/idle state,
  // not a warning — counted separately and shown as a neutral pip.
  quiet: number;
  err: number;
  messages: number;
  errors: number;
  delayed: number;
  delayedIntegrations: number;
  successRate: number;
  // Org-wide messages over the window, bucketed — the element-wise sum
  // of every integration's traffic_series (same real series the
  // per-integration cards draw), so the "messages / {window}" sparkline
  // reflects actual traffic instead of a decorative seeded shape.
  messagesSeries: number[];
  // Where messagesSeries' buckets fall, when the integrations said.
  messagesStart?: string;
  messagesStepSeconds?: number;
}

// summariseSystems rolls system entities up to the "systems running" KPI,
// mirroring summarise() for integrations. running = total - unhealthy.
function summariseSystems(systems: System[]): { total: number; running: number; ok: number; quiet: number; err: number } {
  let ok = 0;
  let quiet = 0;
  let err = 0;
  for (const s of systems) {
    if (s.status === "ok") ok += 1;
    else if (s.status === "errors" || s.status === "unhealthy") err += 1;
    else if (s.status === "quiet") quiet += 1;
  }
  const total = systems.length;
  return { total, running: total - err, ok, quiet, err };
}

function summarise(ints: Integration[]): DashSummary {
  let ok = 0;
  let quiet = 0;
  let err = 0;
  let messages = 0;
  let errors = 0;
  let delayed = 0;
  let delayedIntegrations = 0;
  // Org-wide traffic series = the sum of each integration's bucketed
  // traffic_series, bucket by bucket in time where the series say where
  // they fall (two cards read seconds apart can start a bucket apart), by
  // position for a server that does not. Defensive against differing
  // lengths / absent series.
  const byIndex: number[] = [];
  const timed: TimedSeries[] = [];
  for (const it of ints) {
    const s = it.status;
    if (s === "ok") ok += 1;
    else if (s === "errors") err += 1;
    else if (s === "unhealthy") err += 1;
    // "quiet" = no data in the window. It's a healthy idle state (it
    // still counts as running), not a warning — keep it in its own
    // bucket, matching the neutral per-card pip (pipForStatus).
    else if (s === "quiet") quiet += 1;
    messages += it.trace_count ?? 0;
    errors += it.error_trace_count ?? 0;
    const d = it.delayed_trace_count ?? 0;
    delayed += d;
    if (d > 0) delayedIntegrations += 1;
    const series = it.traffic_series;
    if (series) {
      for (let i = 0; i < series.length; i++) {
        byIndex[i] = (byIndex[i] ?? 0) + (series[i] ?? 0);
      }
      const start = it.traffic_series_start ? Date.parse(it.traffic_series_start) : NaN;
      const step = it.traffic_series_step_seconds ?? 0;
      if (Number.isFinite(start) && step > 0) timed.push({ start, step: step * 1000, values: series });
    }
  }
  const sum = timed.length > 0 && timed.length === ints.filter((it) => it.traffic_series).length ? sumByTime(timed) : null;
  const messagesSeries = sum ? sum.values : byIndex;
  const total = ints.length;
  const running = total - err;
  // A delayed trace is a missed-SLA failure; errors and delayed are
  // disjoint (server-side), so both subtract from the success rate.
  const failures = errors + delayed;
  const successRate = messages > 0 ? Math.max(0, messages - failures) / messages : 1;
  return {
    total,
    running,
    ok,
    quiet,
    err,
    messages,
    errors,
    delayed,
    delayedIntegrations,
    successRate,
    messagesSeries,
    messagesStart: sum ? new Date(sum.start).toISOString() : undefined,
    messagesStepSeconds: sum ? sum.step / 1000 : undefined,
  };
}

function hashString(s: string): number {
  let h = 0;
  for (let i = 0; i < s.length; i++) {
    h = (h << 5) - h + s.charCodeAt(i);
    h |= 0;
  }
  return h;
}

// ── Environments and rules (issue #40) ──────────────────────────────

interface KnownEnvironments {
  environments: string[];
  /** Those with the production role. */
  production: string[];
  loaded: boolean;
}

/** The environments seen in the window and which are production, for
 *  the dashboard pickers. */
function useKnownEnvironments(windowVal: string): KnownEnvironments {
  const [envs, setEnvs] = useState<KnownEnvironments>({ environments: [], production: [], loaded: false });
  useEffect(() => {
    let cancelled = false;
    api
      .listEnvironments(windowVal)
      .then((r) => !cancelled && setEnvs({ environments: r.environments ?? [], production: r.production ?? [], loaded: true }))
      .catch(() => !cancelled && setEnvs({ environments: [], production: [], loaded: true }));
    return () => {
      cancelled = true;
    };
  }, [windowVal]);
  return envs;
}

/** Which environments the dashboard reads: none ticked is all of them. */
function DashboardEnvironmentsEditor({
  value,
  window: windowVal,
  onChange,
}: {
  value: string[];
  window: string;
  onChange: (envs: string[]) => void;
}) {
  const known = useKnownEnvironments(windowVal);
  const names = [...known.environments];
  for (const e of value) if (e !== PRODUCTION_TOKEN && !names.includes(e)) names.push(e);
  if (names.length === 0) return null;
  // "Production environments" first: it follows the roles in the
  // settings as environments come and go, where ticking names does not.
  if (known.production.length > 0 || value.includes(PRODUCTION_TOKEN)) names.unshift(PRODUCTION_TOKEN);
  return (
    <div className="flex flex-wrap items-center gap-2 text-sm text-muted" data-testid="dashboard-environments">
      environments
      {names.map((e) => (
        <label key={e} className="flex items-center gap-1">
          <input
            type="checkbox"
            checked={value.includes(e)}
            onChange={(ev) => onChange(ev.target.checked ? [...value, e] : value.filter((x) => x !== e))}
          />
          {environmentLabel(e)}
        </label>
      ))}
      <span className="text-xs">{value.length === 0 ? "(none ticked: all)" : ""}</span>
    </div>
  );
}

/** "Only integrations where Country = Sweden" or "tagged payments". */
function IncludeRuleEditor({
  rule,
  integrations,
  metadataFields,
  onChange,
}: {
  rule: DashboardIncludeRule | null;
  integrations: Integration[];
  metadataFields: { key: string; label: string; options?: string[] }[];
  onChange: (rule: DashboardIncludeRule | null) => void;
}) {
  const tags = useMemo(() => {
    const m = new Map<string, string>();
    for (const i of integrations) for (const t of i.tags ?? []) m.set(t.slug, t.name);
    return [...m.entries()].sort((a, b) => a[1].localeCompare(b[1]));
  }, [integrations]);
  // The selector: "" = every integration, "tag" or "meta:<key>".
  const selector = !rule ? "" : rule.kind === "tag" ? "tag" : `meta:${rule.key ?? ""}`;
  const field = rule?.kind === "metadata" ? metadataFields.find((f) => f.key === rule.key) : undefined;
  const valuesForField = (key: string) => {
    const f = metadataFields.find((x) => x.key === key);
    const seen = new Set<string>(f?.options ?? []);
    for (const i of integrations) {
      const v = (i.metadata_values ?? {})[key];
      if (v) seen.add(v);
    }
    return [...seen].sort();
  };
  if (metadataFields.length === 0 && tags.length === 0) return null;
  return (
    <span className="flex flex-wrap items-center gap-2 text-sm text-muted" data-testid="dashboard-include-rule">
      where
      <select
        className="rounded-md border bg-transparent px-1 py-0.5 text-sm"
        style={{ borderColor: "var(--border)", color: "var(--ink)" }}
        value={selector}
        onChange={(e) => {
          const v = e.target.value;
          if (v === "") onChange(null);
          else if (v === "tag") onChange({ kind: "tag", value: tags[0]?.[0] ?? "" });
          else {
            const key = v.slice(5);
            onChange({ kind: "metadata", key, value: valuesForField(key)[0] ?? "" });
          }
        }}
      >
        <option value="">(any)</option>
        {metadataFields.map((f) => (
          <option key={f.key} value={`meta:${f.key}`}>
            {f.label}
          </option>
        ))}
        {tags.length > 0 && <option value="tag">tag</option>}
      </select>
      {rule?.kind === "metadata" && (
        <>
          =
          <select
            className="rounded-md border bg-transparent px-1 py-0.5 text-sm"
            style={{ borderColor: "var(--border)", color: "var(--ink)" }}
            value={rule.value}
            onChange={(e) => onChange({ ...rule, value: e.target.value })}
            aria-label={`${field?.label ?? "field"} value`}
          >
            {valuesForField(rule.key ?? "").map((v) => (
              <option key={v} value={v}>
                {v}
              </option>
            ))}
          </select>
        </>
      )}
      {rule?.kind === "tag" && (
        <select
          className="rounded-md border bg-transparent px-1 py-0.5 text-sm"
          style={{ borderColor: "var(--border)", color: "var(--ink)" }}
          value={rule.value}
          onChange={(e) => onChange({ ...rule, value: e.target.value })}
          aria-label="tag"
        >
          {tags.map(([slug, name]) => (
            <option key={slug} value={slug}>
              {name}
            </option>
          ))}
        </select>
      )}
    </span>
  );
}

/** Reading the dashboard in another environment for a moment, without
 *  changing what it is saved with. */
function EnvironmentSwitch({
  dashboardEnvs,
  viewEnv,
  setViewEnv,
  window: windowVal,
}: {
  dashboardEnvs: string[];
  viewEnv: string | null;
  setViewEnv: (e: string | null) => void;
  window: string;
}) {
  const known = useKnownEnvironments(windowVal);
  const names = [...known.environments];
  for (const e of [...dashboardEnvs, ...(viewEnv !== null ? [viewEnv] : [])]) {
    if (e !== PRODUCTION_TOKEN && !names.includes(e)) names.push(e);
  }
  if (names.length === 0 || (names.length === 1 && names[0] === "")) return null;
  const own =
    dashboardEnvs.length === 0 ? "all environments" : dashboardEnvs.map(environmentLabel).join(", ");
  return (
    <select
      className="rounded-md border bg-transparent px-2 py-1 text-xs"
      style={{ borderColor: viewEnv !== null ? "var(--primary)" : "var(--border)", color: "var(--ink)" }}
      value={viewEnv === null ? "\u0000own" : viewEnv}
      onChange={(e) => setViewEnv(e.target.value === "\u0000own" ? null : e.target.value)}
      aria-label="Environment"
      title="Read this dashboard in another environment for now; the saved dashboard is not changed"
      data-testid="dashboard-environment-switch"
    >
      <option value={"\u0000own"}>Environment: {own}</option>
      {names.map((n) => (
        <option key={n} value={n}>
          Only {environmentLabel(n)} (for now)
        </option>
      ))}
    </select>
  );
}

/** One row per environment on a card: its status and traffic. */
function CardEnvironmentRows({ it, envs }: { it: Integration; envs: string[] }) {
  const byEnv = new Map((it.environments ?? []).map((e) => [e.environment, e] as const));
  return (
    <div className="mt-2 flex flex-col gap-1 border-t pt-2 text-xs" style={{ borderColor: "var(--border)" }} data-testid="card-environments">
      {envs.map((env) => {
        const e = byEnv.get(env);
        return (
          <div key={env} className="flex items-center gap-2">
            <StatusPip kind={pipForStatus(e?.status ?? "quiet")} />
            <span className="font-medium">{environmentLabel(env)}</span>
            <span className="text-muted">
              {e ? statusLabel(e.status) : "no traffic"}
              {e && e.trace_count > 0 && <> · {formatNumber(e.trace_count)} msgs</>}
              {e && e.error_trace_count > 0 && <> · {formatNumber(e.error_trace_count)} failed</>}
            </span>
          </div>
        );
      })}
    </div>
  );
}
