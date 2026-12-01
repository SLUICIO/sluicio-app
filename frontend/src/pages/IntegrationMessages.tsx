// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// IntegrationMessages — the Messages tab on an integration detail
// page. This is a scoped variant of the global Message Search; the
// FilterEditor is the same component, but the "integration" filter is
// pre-set and locked to the route's integration. Any filter combo can
// be saved as a view that surfaces both here and on the global search
// page (badged "in <integration>").
//
// Per the Sluicio handoff:
//   - locked pill rendering + interaction rules
//   - plain-English summary leads with the locked scope
//   - save-as-view callout visible when the user has added any free
//     filter to the locked scope, or no view is loaded
//   - URL state (?q / ?t / ?s) is the canonical source for the filter
//     set so links are shareable
//   - the locked filter is always added on top regardless of URL
//   - scope banner above the editor (role + accessible-integration
//     count + redacted-fields note)

import CompletionCell from "../components/integrations/CompletionCell";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Link, useParams } from "react-router-dom";
import { api } from "../api/client";
import FilterEditor, { type Field, type Filter } from "../components/search/FilterEditor";
import SaveAsViewDialog, { type SaveAsViewValues } from "../components/search/SaveAsViewDialog";
import { visibilityLabel } from "../components/search/viewVisibility";
import SharePermalinkButton from "../components/search/SharePermalinkButton";
import IntegrationTabs from "../components/IntegrationTabs";
import { integrationProblemCount } from "../lib/integrationHealth";
import IntegrationPageHeader from "../components/IntegrationPageHeader";
import { StatusPip } from "../components/primitives";
import VirtualInfiniteList from "../components/VirtualInfiniteList";
import MessageColumnsEditor from "../components/integrations/MessageColumnsEditor";
import TraceDrawer from "../components/TraceDrawer";
import PayloadLinkCell from "../components/PayloadLinkCell";
import { payloadLinkLabel, usePayloadLinkFill } from "../lib/payloadLinks";
import type {
  Integration,
  IntegrationDetail,
  MessageAttributeKey,
  MessageColumn,
  MessageCursor,
  MessageFilter,
  MessageView,
  TraceSearchResult,
  TraceCompletionStatus,
} from "../api/types";
import type { SavedView } from "../components/search/types";
import { formatDateTime, formatDurationMs, formatRelative } from "../lib/format";
import {
  hydrateFiltersFromUrl,
  writeFiltersToParams,
} from "../lib/messageFilterUrl";
import { useCurrentUser } from "../lib/useCurrentUser";
import { usePageTitle } from "../lib/usePageTitle";
import { useTimeWindow } from "../lib/useTimeWindow";
import {
  CSV_EXPORT_CAP,
  csvFilename,
  downloadCsv,
  fetchAllMessages,
  messageRowsToCsv,
} from "../lib/messagesCsv";
import { uid } from "../lib/uid";
import { useAutoRefresh } from "../lib/autoRefresh";

// The add-field options offered in the filter editor on this page.
// "integration" is intentionally omitted — the page is already scoped to one
// integration (the locked row), so filtering by integration here is
// redundant. Everything else stays available.
const INTEGRATION_FILTER_FIELDS: Field[] = ["payload", "status", "service", "errorType", "traceId", "spanId"];

// Which of the standard fields this integration offers (issue #31).
//
// Each KIND is governed by its own entries: a configuration naming only
// attributes leaves the standard fields alone. That is what keeps an
// integration configured before the standard fields became curatable
// working exactly as it did.
function offeredFields(filters: { kind?: string; key: string }[] | undefined): Field[] {
  const builtins = (filters ?? []).filter((f) => f.kind === "builtin").map((f) => f.key);
  if (builtins.length === 0) return INTEGRATION_FILTER_FIELDS;
  const allow = new Set(builtins);
  // payload survives on its own terms: it is the attribute kind, and its
  // own list decides what it offers.
  return INTEGRATION_FILTER_FIELDS.filter((f) => f === "payload" || allow.has(f));
}

// Shown for the instant between mount and the first response. The
// server owns the real default; this only exists so the table does not
// render zero columns and jump. Deliberately the same shape, so the
// layout does not move when the answer arrives.
const DEFAULT_COLUMNS_WHILE_LOADING: MessageColumn[] = [
  { kind: "builtin", key: "msg_id", label: "msg id" },
  { kind: "builtin", key: "service", label: "service" },
  { kind: "builtin", key: "step", label: "step" },
  { kind: "builtin", key: "duration", label: "duration" },
];

/**
 * The grid width for one column.
 *
 * Per-column rather than uniform because these hold different things: a
 * trace id needs room a duration never will, and a step name is usually
 * longer than a service name. `minmax` throughout so a narrow window
 * shrinks the flexible ones instead of overflowing the row.
 */
// The last segment of a qualified exception type, which is what tells
// two apart in a narrow cell: "System.InvalidOperationException" and
// "java.lang.IllegalStateException" become their class names. The full
// name stays on hover.
function shortExceptionType(t: string): string {
  const m = /(?:\.|::)([^.:]+)$/.exec(t);
  return m ? m[1] : t;
}

function columnWidth(c: MessageColumn): string {
  if (c.kind !== "builtin") return "minmax(112px,1fr)";
  switch (c.key) {
    case "msg_id":
      return "150px";
    case "service":
      return "minmax(110px,0.9fr)";
    case "step":
      return "minmax(110px,0.9fr)";
    case "duration":
      return "80px";
    case "completion":
      return "minmax(130px,1fr)";
    default:
      return "minmax(90px,1fr)";
  }
}

// makeLockedIntegrationFilter builds the locked row for this page.
// integrationName is what the search engine matches against, so we
// use the human-readable name rather than the UUID id — same as the
// global integration value picker.
function makeLockedIntegrationFilter(integrationName: string): Filter {
  return {
    id: "scope-integration",
    field: "integration",
    op: "is",
    value: integrationName,
    removable: false,
    locked: true,
  };
}

// filtersToWire mirrors the converter in Search.tsx so both pages
// serialize the same shape. Time filters are dropped — the time range
// comes from the page-wide header selector, not an in-search row.
function filtersToWire(filters: Filter[]): MessageFilter[] {
  return filters
    .filter((f) => !f.optional && f.field !== "time")
    .map((f) => ({
      field: f.field,
      fieldPath: f.fieldPath,
      op: f.op,
      value: f.value,
      removable: f.removable,
      locked: f.locked,
      includeDescendants: f.includeDescendants,
    }));
}

function viewFromWire(v: MessageView): SavedView {
  return {
    id: v.id,
    name: v.name,
    description: v.description,
    mine: v.mine,
    pinned: v.pinned,
    visibility: v.visibility,
    groupId: v.groupId,
    groupName: v.groupName,
    canManage: v.canManage,
    resultCount: v.resultCount,
    lastEditedAt: v.lastEditedAt,
    scope: v.scope?.integrationId
      ? { integrationId: v.scope.integrationId, serviceId: v.scope.serviceId }
      : undefined,
    messageColumns: v.messageColumns,
    // Drop any legacy time filter — time is the header's job now.
    filters: v.filters
      .filter((f) => f.field !== "time")
      .map((f) => ({
        id: f.id ?? uid(),
        field: f.field,
        fieldPath: f.fieldPath,
        op: f.op,
        value: f.value,
        removable: f.removable ?? true,
        locked: f.locked,
        includeDescendants: f.includeDescendants,
        optional: f.optional,
      })),
  };
}

export default function IntegrationMessagesPage() {
  const { id = "" } = useParams();
  const [windowVal] = useTimeWindow();
  const { can } = useCurrentUser();
  const canWrite = can("integration.write");

  // Delayed-only mode: arrived via the Overview "delayed (open)" tile
  // (`?delayed=1`). When on, the trace list is filtered to traces with an
  // open trace-completion firing — the dedicated view of SLA breaches that
  // used to live as a table on the Settings tab.
  const [delayedOnly, setDelayedOnly] = useState(
    () => new URLSearchParams(window.location.search).get("delayed") === "1",
  );
  const clearDelayedOnly = () => {
    setDelayedOnly(false);
    const params = new URLSearchParams(window.location.search);
    params.delete("delayed");
    const next = params.toString();
    window.history.replaceState(
      null,
      "",
      `${window.location.pathname}${next ? `?${next}` : ""}`,
    );
  };

  const [detail, setDetail] = useState<IntegrationDetail | null>(null);
  const [detailError, setDetailError] = useState<string | null>(null);

  // The locked filter can't be built until we know the integration's
  // human-readable name (the value the search engine matches against).
  // We hold the user-set filters separately and prepend the locked one
  // whenever we hand the list to FilterEditor or the search call.
  const [userFilters, setUserFilters] = useState<Filter[]>(() =>
    hydrateFiltersFromUrl(window.location.search),
  );

  const [allViews, setAllViews] = useState<SavedView[]>([]);
  const [activeView, setActiveView] = useState<SavedView | null>(null);
  const [showOpenSaved, setShowOpenSaved] = useState(false);
  const [showSaveDialog, setShowSaveDialog] = useState(false);

  const [results, setResults] = useState<TraceSearchResult[]>([]);
  // The column set this result set was queried under (issue #23). Empty
  // only before the first response has landed; the server resolves the
  // default, so the client never has to know what it is.
  const [messageColumns, setMessageColumns] = useState<MessageColumn[]>([]);
  const [showColumns, setShowColumns] = useState(false);
  const columns = messageColumns.length > 0 ? messageColumns : DEFAULT_COLUMNS_WHILE_LOADING;
  // The completion column is filled after the list has rendered, by its
  // own request, so showing it never makes the list slower: a page of
  // messages spread over a week costs a read of their spans per rule.
  // Keyed by trace id; a trace being fetched is absent and shows as
  // loading.
  const showCompletion = columns.some((c) => c.kind === "builtin" && c.key === "completion");
  const [completion, setCompletion] = useState<Record<string, TraceCompletionStatus[]>>({});
  const completionAsked = useRef(new Set<string>());
  useEffect(() => {
    if (!showCompletion || !id) return;
    const todo = results.filter((r) => r.trace_id && !completionAsked.current.has(r.trace_id));
    if (todo.length === 0) return;
    todo.forEach((r) => completionAsked.current.add(r.trace_id));
    const from = todo.reduce((min, r) => (r.trace_start < min ? r.trace_start : min), todo[0].trace_start);
    api
      .completionStatus(
        id,
        todo.map((r) => r.trace_id),
        from,
      )
      .then((res) => {
        setCompletion((prev) => {
          const next = { ...prev };
          // A trace no rule classified gets an empty list: answered, not loading.
          for (const r of todo) next[r.trace_id] = res.statuses?.[r.trace_id] ?? [];
          return next;
        });
      })
      .catch(() => {
        // Answered with nothing: the cell shows a dash rather than spinning.
        setCompletion((prev) => {
          const next = { ...prev };
          for (const r of todo) next[r.trace_id] = [];
          return next;
        });
      });
  }, [results, showCompletion, id]);
  // Payload links: one column per link attribute a message on the page
  // carries, filled after the list like the completion column.
  const payload = usePayloadLinkFill(results, id);
  const resetPayloadLinks = payload.reset;
  const [hasResults, setHasResults] = useState(false);
  const [nextCursor, setNextCursor] = useState<MessageCursor | undefined>(undefined);
  const [hasMore, setHasMore] = useState(false);
  const [loadingMore, setLoadingMore] = useState(false);
  const loadingRef = useRef(false);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);
  const [streamLive, setStreamLive] = useState(false);
  const [exporting, setExporting] = useState(false);
  // The trace whose waterfall + attributes are shown in the drawer.
  const [openTraceId, setOpenTraceId] = useState<string | null>(null);
  // See Search.tsx — the matched spans travel with the open trace.
  const [openMatchedSpans, setOpenMatchedSpans] = useState<string[] | undefined>();

  const PAGE = 100;
  // Org integrations are used by the FilterEditor's integration value
  // picker (for any *additional* integration row the user adds — they
  // shouldn't usually, but the editor's picker still expects this).
  const [integrations, setIntegrations] = useState<Integration[]>([]);
  useEffect(() => {
    api
      .listIntegrations(windowVal)
      .then((r) => setIntegrations(r.integrations ?? []))
      .catch(() => setIntegrations([]));
  }, [windowVal]);

  // Payload attribute keys scoped to *this* integration's traffic — drive
  // the field typeahead so the user picks from attributes that actually flow
  // through the integration rather than typing blind.
  const [attrKeys, setAttrKeys] = useState<MessageAttributeKey[]>([]);
  useEffect(() => {
    if (!id) return;
    api
      .integrationAttributeKeys(id, windowVal)
      .then((r) => setAttrKeys(r.attribute_keys ?? []))
      .catch(() => setAttrKeys([]));
  }, [id, windowVal]);

  // Value typeahead source: top-N observed values for an attribute key, scoped
  // to this integration + window. Fetched lazily when a value pill opens.
  const fetchAttrValues = useCallback(
    (key: string) =>
      api
        .integrationAttributeValues(id, key, windowVal)
        .then((r) => (r.values ?? []).map((v) => ({ value: v.value, count: v.events }))),
    [id, windowVal],
  );

  useEffect(() => {
    if (!id) return;
    setDetailError(null);
    api
      .getIntegration(id, windowVal)
      .then(setDetail)
      .catch((e) => setDetailError(String(e.message ?? e)));
  }, [id, windowVal]);

  // Trace-completion firings — used to mark delayed rows in the
  // trace list below. We don't need to block the page on this; a
  // missing fetch just means no "delayed" badge until the next
  // refresh cycle.
  //
  // Indexed by trace_id → severity of the matching firing. This
  // drives both the row's StatusPip kind (warn / err) AND the
  // "delayed" badge colour: a 'warning' rule shows yellow, a
  // 'critical' rule shows red — treating SLA breaches as
  // first-class status signals on the trace itself, not just a
  // side badge.
  //
  // Re-polled every 30s (matches the evaluator cadence) so a
  // trace that flips to delayed after the page is open shows up
  // without a manual refresh. A trace can in principle match
  // multiple rules; we keep the highest severity (critical > warning > info).
  const [delayedSeverity, setDelayedSeverity] = useState<
    Map<string, "info" | "warning" | "critical">
  >(new Map());
  // Traces that had a firing that has since resolved — the closing
  // span eventually arrived, but past the SLA. We show these with
  // a softer "delivered with delay" badge so the audit trail stays
  // visible without overstating the current status.
  const [deliveredWithDelay, setDeliveredWithDelay] = useState<Set<string>>(
    new Set(),
  );
  // trace_id → the open firing instance ids for that trace. A trace can
  // have several open stage-firings; "mark handled" acks them all so the
  // Overview "delayed (open)" count (which counts instances) clears for
  // the whole trace. Drives the mark-handled action in delayed-only mode.
  const [delayedInstances, setDelayedInstances] = useState<
    Map<string, string[]>
  >(new Map());
  const reloadFirings = useCallback(() => {
    if (!id) return;
    const sevRank = (s: string) =>
      s === "critical" ? 3 : s === "warning" ? 2 : s === "info" ? 1 : 0;
    // Scope the firing set to the header window so the delayed badges and
    // the delayed-only filter line up with the traces actually shown.
    return api
      .listCompletionFirings(id, windowVal)
      .then((r) => {
        // Build the views in one pass: active severity for any
        // currently-firing row, the open instance ids per trace, and a
        // separate set of trace_ids with at least one RESOLVED firing.
        const active = new Map<string, "info" | "warning" | "critical">();
        const instances = new Map<string, string[]>();
        const resolved = new Set<string>();
        for (const f of r.firings) {
          // A handled firing is benign — it gets neither the delayed
          // badge nor the delivered-with-delay badge.
          if (f.handled_at) continue;
          if (f.state === "firing") {
            const prev = active.get(f.trace_id);
            if (!prev || sevRank(f.severity) > sevRank(prev)) {
              active.set(f.trace_id, f.severity);
            }
            const ids = instances.get(f.trace_id) ?? [];
            ids.push(f.instance_id);
            instances.set(f.trace_id, ids);
          } else if (f.state === "resolved") {
            resolved.add(f.trace_id);
          }
        }
        setDelayedSeverity(active);
        setDelayedInstances(instances);
        setDeliveredWithDelay(resolved);
      })
      .catch(() => {
        /* network blip — silent; next tick retries */
      });
  }, [id, windowVal]);
  // Open firings are live state: re-read on the shared cadence.
  const tick = useAutoRefresh();
  useEffect(() => {
    if (!id) return;
    reloadFirings();
  }, [id, reloadFirings, tick]);

  // Mark every open firing on a trace handled, then re-poll so the badge
  // and the Overview count update without waiting for the next refresh.
  const markTraceHandled = useCallback(
    async (traceId: string) => {
      const ids = delayedInstances.get(traceId) ?? [];
      if (ids.length === 0) return;
      try {
        await Promise.all(
          ids.map((iid) => api.markCompletionFiringHandled(id, iid)),
        );
        await reloadFirings();
      } catch (e) {
        alert(String((e as Error).message ?? e));
      }
    },
    [delayedInstances, id, reloadFirings],
  );

  const integrationName = detail?.integration.name ?? "";

  usePageTitle(
    detail?.integration.name
      ? `Messages · ${detail.integration.name}`
      : "Messages",
  );

  const lockedFilter = useMemo<Filter | null>(
    () => (integrationName ? makeLockedIntegrationFilter(integrationName) : null),
    [integrationName],
  );

  // The composed filter list handed to FilterEditor / search. The
  // locked filter is always added on top regardless of URL state.
  const composedFilters: Filter[] = useMemo(
    () => (lockedFilter ? [lockedFilter, ...userFilters] : userFilters),
    [lockedFilter, userFilters],
  );

  // Load saved views. We surface both views scoped to this integration
  // and unscoped/global ones, with a per-section header in the menu.
  useEffect(() => {
    api
      .listMessageViews()
      .then((r) => setAllViews((r.views ?? []).map(viewFromWire)))
      .catch(() => setAllViews([]));
  }, [id]);

  const scopedViews = useMemo(
    () => allViews.filter((v) => v.scope?.integrationId === id),
    [allViews, id],
  );
  const globalViews = useMemo(
    () => allViews.filter((v) => !v.scope?.integrationId),
    [allViews],
  );

  // Sync URL whenever the user changes filters. We only encode
  // user-set filters — the locked row is implied by the route.
  useEffect(() => {
    // Preserve other query params — notably ?range= set by the header
    // time selector. We only own ?s / ?q here; ?t is legacy and dropped.
    const params = new URLSearchParams(window.location.search);
    writeFiltersToParams(userFilters, params);
    const next = params.toString();
    const target = `${window.location.pathname}${next ? `?${next}` : ""}`;
    if (target !== `${window.location.pathname}${window.location.search}`) {
      window.history.replaceState(null, "", target);
    }
  }, [userFilters]);

  // Run the search whenever composedFilters changes — but only once
  // we have a locked filter (i.e. the integration name is known).
  const run = useCallback(() => {
    if (!lockedFilter) return;
    setLoading(true);
    setError(null);
    api
      .searchMessages({
        range: windowVal,
        filters: filtersToWire(composedFilters),
        limit: PAGE,
        // Names the view so the SERVER resolves its columns. Sending
        // the columns themselves would let a stale client label a
        // heading the rows were not queried under.
        viewId: activeView?.id,
      })
      .then((r) => {
        // A new search reads completion afresh: a message waiting a
        // minute ago may be complete now.
        completionAsked.current = new Set();
        setCompletion({});
        resetPayloadLinks();
        setResults(r.results ?? []);
        setNextCursor(r.next_cursor);
        setHasMore(!!r.next_cursor);
        setHasResults(true);
        // Headers come from the same response as the values, so a
        // configuration change between requests can never label a
        // column with a heading the rows were not queried under.
        setMessageColumns(r.message_columns ?? []);
      })
      .catch((e) => setError(String(e.message ?? e)))
      .finally(() => setLoading(false));
    // activeView is a dependency for the COLUMNS, not the rows: two
    // views can carry identical filters and different column sets, and
    // without this switching between them would leave the table showing
    // the previous view's headings.
  }, [composedFilters, lockedFilter, windowVal, activeView?.id, resetPayloadLinks]);

  useEffect(() => {
    const t = window.setTimeout(run, 350);
    return () => window.clearTimeout(t);
  }, [run]);

  const loadMore = useCallback(() => {
    if (!nextCursor || loadingRef.current) return;
    loadingRef.current = true;
    setLoadingMore(true);
    api
      .searchMessages({
        range: windowVal,
        filters: filtersToWire(composedFilters),
        limit: PAGE,
        cursor: nextCursor,
        viewId: activeView?.id,
      })
      .then((r) => {
        setResults((prev) => [...prev, ...(r.results ?? [])]);
        setNextCursor(r.next_cursor);
        setHasMore(!!r.next_cursor);
      })
      .catch((e) => setError(String(e.message ?? e)))
      .finally(() => {
        loadingRef.current = false;
        setLoadingMore(false);
      });
  }, [nextCursor, composedFilters, windowVal, activeView?.id]);

  // Export the whole filtered result set to CSV. Paginates the same
  // /messages/search endpoint the table uses (up to CSV_EXPORT_CAP) so the
  // file isn't limited to the rows currently loaded into the table.
  const onExportCsv = useCallback(async () => {
    if (exporting) return;
    setExporting(true);
    setError(null);
    try {
      const { rows, capped } = await fetchAllMessages({
        range: windowVal,
        filters: filtersToWire(composedFilters),
      });
      if (rows.length === 0) {
        setError("Nothing to export for the current filters.");
        return;
      }
      downloadCsv(csvFilename(integrationName), messageRowsToCsv(rows, payload.attributes));
      if (capped) {
        setError(
          `Export capped at ${CSV_EXPORT_CAP.toLocaleString()} rows — narrow the filters or time window for the rest.`,
        );
      }
    } catch (e) {
      setError(`Export failed: ${String((e as Error).message ?? e)}`);
    } finally {
      setExporting(false);
    }
  }, [exporting, windowVal, composedFilters, integrationName, payload.attributes]);

  // Filter changes are dispatched from FilterEditor as a full list; we
  // strip the locked row (which the editor keeps but doesn't let the
  // user edit) and store the user-set rest.
  // Configured filter fields are offered as muted rows, once, on a page
  // the reader arrived at with no filters of their own.
  //
  // An integration whose editor picked four searchable fields should
  // show those four, not an empty box and a button. `optional` is
  // exactly this: visible, faded, and a no-op for the query until
  // somebody types a value.
  //
  // Guarded three ways, because seeding is only ever helpful on a blank
  // slate: not when the URL carried filters (a shared link), not when a
  // saved view is open, and not twice.
  const seededDefaults = useRef(false);
  useEffect(() => {
    if (seededDefaults.current || activeView) return;
    const configured = (detail?.integration.message_filters ?? []).filter(
      (f) => f.kind !== "builtin" && f.key,
    );
    if (configured.length === 0) return;
    seededDefaults.current = true;
    setUserFilters((cur) => {
      if (cur.length > 0) return cur;
      return configured.map((f) => ({
        id: `seed-${f.key}`,
        field: "payload" as const,
        fieldPath: f.key,
        op: "equals" as const,
        value: "",
        // Removable: a seeded row is a suggestion, not the page's scope.
        // Somebody who does not want it should be able to take it away.
        removable: true,
        // NOT muted. A seeded row and a row you add yourself are the same
        // thing - an attribute chosen, no value yet - and drawing one of
        // them greyed out says they behave differently when they do not.
        // Neither restricts anything until it has a value; the search
        // engine skips both (messageviews.Build).
      }));
    });
  }, [detail, activeView]);

  const onFiltersChange = (next: Filter[]) => {
    setUserFilters(next.filter((f) => !f.locked));
  };

  const isDirty = useMemo(() => {
    if (!activeView) return userFilters.length > 0;
    const viewUser = activeView.filters.filter((f) => !f.locked);
    return !filtersEqual(viewUser, userFilters);
  }, [activeView, userFilters]);

  // Loading a saved view: replace the user filters with the view's
  // non-locked filters. The page's own locked filter stays in place.
  const loadView = (v: SavedView) => {
    setActiveView(v);
    setUserFilters(
      v.filters
        .filter((f) => !f.locked && f.field !== "time")
        .map((f) => ({ ...f, id: f.id || uid() })),
    );
    setShowOpenSaved(false);
  };

  const onSaveAsView = async (values: SaveAsViewValues) => {
    try {
      const created = await api.createMessageView({
        name: values.name,
        description: values.description || undefined,
        pinned: values.pinned,
        visibility: values.visibility,
        groupId: values.groupId,
        filters: filtersToWire(composedFilters),
        scope: { integrationId: id },
        // The columns you were looking at when you saved. A view is
        // "this is how I want to look at this", and the column set is
        // half of that — saving the filters without them would restore
        // the wrong table.
        messageColumns: messageColumns.length > 0 ? messageColumns : undefined,
      });
      const v = viewFromWire(created);
      setAllViews((curr) => [v, ...curr]);
      setActiveView(v);
      setShowSaveDialog(false);
    } catch (e) {
      setError(`Save failed: ${String((e as Error).message ?? e)}`);
    }
  };

  // In delayed-only mode the list is filtered client-side to traces with
  // an open firing. The match set comes from the firings poll, so it's
  // exact for the loaded page; "load more" pulls more traces from the
  // search and surfaces any further-back delayed ones.
  const visibleResults = useMemo(
    () =>
      delayedOnly
        ? results.filter((r) => delayedSeverity.has(r.trace_id))
        : results,
    [delayedOnly, results, delayedSeverity],
  );
  // The status cell (what failed, delayed) is the last column. Each row
  // is its own grid, so an auto-sized cell that is wide in one row and
  // empty in the next would shift every column before it; when any row
  // on the page has one, all rows give it the same width.
  const hasStatusCell = useMemo(
    () => visibleResults.some((r) => r.exception_type || delayedSeverity.has(r.trace_id) || deliveredWithDelay.has(r.trace_id)),
    [visibleResults, delayedSeverity, deliveredWithDelay],
  );

  // In delayed-only mode the filtered list can be too short to scroll,
  // so the on-scroll loadMore never fires and delayed traces past the
  // first page stay hidden. Auto-fetch more pages until every known
  // delayed trace (from the firings poll) is loaded or we run out of
  // pages. Bounded by delayedSeverity.size, which is small.
  useEffect(() => {
    if (!delayedOnly || !hasMore || loadingMore) return;
    if (visibleResults.length < delayedSeverity.size) loadMore();
  }, [
    delayedOnly,
    hasMore,
    loadingMore,
    visibleResults.length,
    delayedSeverity.size,
    loadMore,
  ]);

  const loadedLabel = `${visibleResults.length}${hasMore ? "+" : ""} result${
    visibleResults.length === 1 ? "" : "s"
  }`;

  // Tab badge: the integration-level distinct message count from the
  // detail response, so it matches the Overview tab (both count distinct
  // traces, not per-service-summed). The footer below still shows how
  // many rows are actually loaded for the current filter set.
  const messagesCount = detail?.message_count;

  return (
    // Bounded to the viewport, like the global Messages page. Without a
    // height the results section's flex-1 has nothing to divide, so the
    // panel grows to its content and the footer — the line that says how
    // many results loaded and what the scope is — falls below the fold
    // even for a single row (issue #32). The section scrolls internally.
    <div className="flex h-[calc(100vh-7rem)] flex-col gap-4">
      {/* Shared identity header — same breadcrumb + status ("Receiving
          data" etc.) as every other integration tab. The Messages
          actions live in the header's right-side actions slot. */}
      <IntegrationPageHeader
        detail={detail}
        actions={
          <>
            <OpenSavedMenu
              open={showOpenSaved}
              onToggle={() => setShowOpenSaved((o) => !o)}
              onClose={() => setShowOpenSaved(false)}
              scopedViews={scopedViews}
              globalViews={globalViews}
              onSelect={loadView}
            />
            <SharePermalinkButton
              path={`/integrations/${encodeURIComponent(id)}/messages`}
              filters={userFilters}
              range={windowVal}
            />
            <button
              type="button"
              className="btn btn--primary"
              onClick={() => setShowSaveDialog(true)}
              disabled={!lockedFilter}
              title={
                activeView
                  ? "Saves the current filter set as a new view"
                  : "Saves these filters as a view"
              }
            >
              💾 save as view
            </button>
          </>
        }
      />

      <IntegrationTabs integrationId={id} messagesCount={messagesCount} errorsCount={integrationProblemCount(detail)} />

      {detailError && (
        <div className="alert alert--error">{detailError}</div>
      )}

      {/* Delayed-only banner — shown when the user arrived from the
          Overview "delayed (open)" tile. The list below is filtered to
          traces with an open completion firing. */}
      {delayedOnly && (
        <div
          className="flex items-center gap-3 rounded-md border px-3 py-2 text-sm"
          style={{
            borderColor: "color-mix(in oklab, var(--warn) 40%, transparent)",
            background: "color-mix(in oklab, var(--warn) 12%, transparent)",
          }}
        >
          <span aria-hidden="true">⏳</span>
          <div className="flex-1">
            <b>Delayed traces only</b>
            <span className="ml-1 text-muted">
              — showing traces that breached a trace-completion SLA and are
              still open ({delayedSeverity.size} in this window). Manage the SLA
              rules on the{" "}
              <Link
                to={`/integrations/${encodeURIComponent(id)}/settings?tab=alerting`}
                className="underline-offset-2 hover:underline"
              >
                Settings tab
              </Link>
              .
            </span>
          </div>
          <button
            type="button"
            className="font-medium underline-offset-2 hover:underline"
            onClick={clearDelayedOnly}
          >
            clear filter
          </button>
        </div>
      )}

      {/* If a saved view is loaded, surface its name + dirty state. */}
      {activeView && (
        <div className="flex items-center justify-between rounded-md border bg-surface-2 px-3 py-2 text-xs"
          style={{ borderColor: "var(--border)" }}
        >
          <div>
            <span className="uppercase tracking-wide text-muted">view · </span>
            <span className="font-semibold">{activeView.name}</span>
            <span className="ml-2 text-muted">{visibilityLabel(activeView)}</span>
            {activeView.lastEditedAt && (
              <span className="ml-2 text-muted">
                edited {formatRelative(activeView.lastEditedAt)}
              </span>
            )}
            {isDirty && (
              <span className="ml-2 font-medium" style={{ color: "var(--warn)" }}>
                ● unsaved changes
              </span>
            )}
          </div>
          <div className="flex items-center gap-3">
            {isDirty && (
              <button
                type="button"
                className="hover:underline"
                onClick={() => loadView(activeView)}
              >
                ↶ reset to saved
              </button>
            )}
            <button
              type="button"
              className="hover:underline"
              onClick={() => {
                setActiveView(null);
                setUserFilters([]);
              }}
            >
              clear view
            </button>
          </div>
        </div>
      )}

      {/* Columns, editable where you are looking rather than only in
          settings. Saves to the ACTIVE VIEW when one is loaded — that
          is what makes a view's columns its own — and to the
          integration's default otherwise. */}
      {showColumns && (
        <MessageColumnsEditor
          integrationID={id}
          value={messageColumns}
          // A loaded view's columns are the view's, so whoever manages
          // the view may change them; without a view they are the
          // integration's.
          canWrite={activeView ? activeView.canManage : canWrite}
          title={activeView ? `Columns · ${activeView.name}` : "Columns · integration default"}
          hint={
            activeView
              ? "These columns belong to this saved view. Other views of the same integration keep their own."
              : "No view is loaded, so this sets the integration's default — what every view that has no columns of its own will show."
          }
          save={
            activeView
              ? async (cols) => {
                  const updated = await api.updateMessageView(activeView.id, {
                    name: activeView.name,
                    description: activeView.description,
                    pinned: activeView.pinned,
                    filters: filtersToWire(composedFilters),
                    scope: { integrationId: id },
                    messageColumns: cols,
                  });
                  setActiveView(viewFromWire(updated));
                  setAllViews((curr) =>
                    curr.map((v) => (v.id === updated.id ? viewFromWire(updated) : v)),
                  );
                  return updated.messageColumns ?? [];
                }
              : undefined
          }
          onSaved={(cols) => setMessageColumns(cols)}
        />
      )}

      <FilterEditor
        filters={composedFilters}
        // The locked "integration is X" ROW is not drawn. The reader is
        // on that integration's own Messages tab, under a header
        // carrying its name, and the footer says "scope: X only" for as
        // long as the results are on screen. A pill restating it above
        // every search costs a row and tells nobody anything.
        //
        // The filter itself stays in the list, which is why this is a
        // display flag and not a shorter list: the summary sentence is
        // built from these filters, and handing it a list without the
        // lock made it announce "across any integration" on a page that
        // searches exactly one.
        hideLockedRows
        onChange={onFiltersChange}
        knownIntegrations={integrations.map((i) => ({ id: i.id, name: i.name, services: i.services }))}
        fields={offeredFields(detail?.integration.message_filters)}
        attributeKeys={attrKeys}
        // A configured filter list means the picker IS the vocabulary
        // (issue #31), so the free-text escape hatch goes away with it.
        attributesRestricted={(detail?.integration.message_filters ?? []).length > 0}
        fetchAttrValues={fetchAttrValues}
      />

      {/* Save-as-view callout — shown when the user has added at least
          one non-locked filter or no view is loaded. Mirrors the
          handoff's "nudge" pattern. The action is also always
          available via the top-right button. */}
      {(!activeView || isDirty) && userFilters.length > 0 && (
        <div
          className="flex items-center gap-3 rounded-md border px-3 py-2 text-sm"
          style={{
            borderColor: "color-mix(in oklab, var(--primary) 30%, transparent)",
            background: "var(--primary-soft)",
            color: "var(--primary-ink)",
          }}
        >
          <span aria-hidden="true">💾</span>
          <div className="flex-1">
            <b>Save these filters as a view</b>
            <span className="ml-1 text-muted">
              — available on this integration's Messages tab and in the global
              search rail (scope: {integrationName}).
            </span>
          </div>
          <button
            type="button"
            className="font-medium underline-offset-2 hover:underline"
            onClick={() => setShowSaveDialog(true)}
          >
            + save as view
          </button>
        </div>
      )}

      {/* Results */}
      <section
        className="flex min-h-0 flex-1 flex-col overflow-hidden rounded-lg border bg-surface-2"
        style={{ borderColor: "var(--border)" }}
      >
        {error && <div className="alert alert--error m-3">{error}</div>}
        {loading && results.length === 0 && (
          <div className="px-4 py-3 text-sm text-muted">Searching…</div>
        )}

        <div className="min-h-0 flex-1">
          <VirtualInfiniteList<TraceSearchResult>
            items={visibleResults}
            hasMore={hasMore}
            loadingMore={loadingMore}
            loadMore={loadMore}
            // Promoted columns displace the "matched fields" dump: it
            // showed the three alphabetically-first attributes, which on
            // most telemetry is host/process trivia. When the user has
            // said which attributes matter, showing that instead as well
            // would be noise competing with signal.
            // pip · time · [configured columns] · badge · open.
            // Each column carries its own width: an id needs room a
            // duration does not, and an attribute's minimum fits a date,
            // which is the widest short value they usually hold.
            gridTemplate={`24px 110px ${columns.map(columnWidth).join(" ")}${payload.columns.map(() => " minmax(120px,0.7fr)").join("")} ${hasStatusCell ? "minmax(0,260px)" : "minmax(0,auto)"} 56px`}
            rowHeight={40}
            fill
            itemKey={(r) => r.trace_id}
            onRowClick={(r) => {
              if (!r.trace_id) return;
              setOpenTraceId(r.trace_id);
              setOpenMatchedSpans(r.matched_span_ids);
            }}
            rowClassName={(r) => (r.trace_id ? "cursor-pointer hover:bg-surface-3" : "cursor-not-allowed opacity-60")}
            empty={
              <div className="px-4 py-6 text-sm text-muted">
                {delayedOnly
                  ? "No delayed messages in this window. When one breaches a completion SLA it'll appear here."
                  : hasResults
                    ? "No messages match in this integration for the current filters."
                    : "Set up filters above to run a search."}
              </div>
            }
            header={
              <>
                <span></span>
                <span>time</span>
                {columns.map((c) => (
                  // The tooltip carries both, because either can be the
                  // thing you need: a long label clips, and the key is
                  // what disambiguates two similar headings.
                  <span
                    key={`${c.kind ?? "attribute"}:${c.key}`}
                    title={c.kind === "builtin" ? c.label : `${c.label} — ${c.key}`}
                    className={c.key === "duration" && c.kind === "builtin" ? "truncate text-right" : "truncate"}
                  >
                    {c.label}
                  </span>
                ))}
                {payload.columns.map((a) => (
                  <span key={`payload:${a.attribute}`} className="truncate" title={`${payloadLinkLabel(a)} — ${a.attribute}`}>
                    {payloadLinkLabel(a)}
                  </span>
                ))}
                <span></span>
                <span></span>
              </>
            }
            renderRow={(r) => {
              const sev = delayedSeverity.get(r.trace_id);
              const wasDelayed = !sev && deliveredWithDelay.has(r.trace_id);
              // Combined status: a real error span ALWAYS wins
              // (errors are unambiguous); otherwise a critical-
              // severity firing escalates to err, warning stays
              // warn, info falls back to ok-styled (info is more
              // informational than a status downgrade).
              // "delivered with delay" stays ok-pip — the trace
              // is fine NOW, the badge tells you it wasn't.
              const pipKind: "err" | "warn" | "ok" = r.has_error
                ? "err"
                : sev === "critical"
                  ? "err"
                  : sev === "warning"
                    ? "warn"
                    : "ok";
              const badgeClass =
                sev === "critical"
                  ? "badge sev-critical"
                  : sev
                    ? "badge sev-warning"
                    : "badge sev-info";
              const badgeLabel = sev ? "delayed" : "delivered with delay";
              const badgeTitle = sev
                ? `This trace exceeded its completion SLA (${sev}) — see Settings → Trace completion rules`
                : "This trace eventually delivered but breached its completion SLA on the way — see Settings → Trace completion rules";
              const showBadge = Boolean(sev) || wasDelayed;
              return (
              <>
                {/* The pip and the timestamp are not columns: they are
                    fixed chrome, so no configuration can remove them. */}
                <StatusPip kind={pipKind} />
                <span className="font-mono text-xs text-muted">
                  {formatDateTime(r.trace_start)}
                </span>
                {columns.map((c) => {
                  if (c.kind === "builtin") {
                    switch (c.key) {
                      case "msg_id":
                        return r.trace_id ? (
                          <span key={c.key} className="truncate font-mono text-xs" style={{ color: "var(--primary)" }}>
                            {r.trace_id.slice(0, 16)}…
                          </span>
                        ) : (
                          <span
                            key={c.key}
                            className="truncate font-mono text-xs text-muted"
                            title="This span was ingested without a trace ID, so the full trace can't be opened. Set trace_id / span_id on the producer's OpenTelemetry spans."
                          >
                            no trace ID — can&rsquo;t open
                          </span>
                        );
                      case "service":
                        return (
                          <span key={c.key} className="truncate text-xs" title={r.matched_service}>
                            {r.matched_service}
                          </span>
                        );
                      case "step":
                        return (
                          <span key={c.key} className="truncate text-xs text-muted" title={r.matched_span_name}>
                            {r.matched_span_name}
                          </span>
                        );
                      case "duration":
                        return (
                          <span key={c.key} className="text-right font-mono text-xs text-muted">
                            {formatDurationMs(r.duration_ms)}
                          </span>
                        );
                      case "completion":
                        return <CompletionCell key={c.key} statuses={completion[r.trace_id]} loading={!(r.trace_id in completion)} />;
                      default:
                        return <span key={c.key} />;
                    }
                  }
                  const v = r.promoted?.[c.key];
                  // A dash for "this message never carried it", not a
                  // blank: an empty cell in a table reads as a rendering
                  // failure, and the distinction between "absent" and
                  // "broken" is the whole reason the column stays rather
                  // than collapsing.
                  return (
                    <span
                      key={`attr:${c.key}`}
                      className="truncate font-mono text-xs"
                      style={{ color: v ? "var(--ink)" : "var(--muted)" }}
                      title={v ? `${c.key} = ${v}` : `${c.key} — not set on this message`}
                    >
                      {v || "–"}
                    </span>
                  );
                })}
                {payload.columns.map((a) => (
                  <PayloadLinkCell
                    key={`payload:${a.attribute}`}
                    links={payload.links[r.trace_id]?.[a.attribute]}
                    loading={!(r.trace_id in payload.links)}
                  />
                ))}
                {/* The delayed badge rides in its own cell rather than
                    inside the service column, which the user can now
                    remove — a badge that disappears with an unrelated
                    column would hide a real status. */}
                <span style={{ display: "flex", alignItems: "center", gap: 4, minWidth: 0 }}>
                  {/* What failed (#42), in the same cell as the delayed
                      badge for the same reason: no column configuration
                      may hide a status. The message is on hover. */}
                  {r.exception_type && (
                    <span
                      className="truncate font-mono text-xs"
                      style={{ color: "var(--err-ink)", maxWidth: 240 }}
                      title={r.exception_message ? `${r.exception_type}: ${r.exception_message}` : r.exception_type}
                    >
                      {shortExceptionType(r.exception_type)}
                    </span>
                  )}
                  {showBadge && (
                    <span
                      className={badgeClass}
                      style={{ flexShrink: 0, fontSize: 10, padding: "1px 6px" }}
                      title={badgeTitle}
                    >
                      {badgeLabel}
                    </span>
                  )}
                </span>
                {delayedOnly && sev && canWrite ? (
                  // In delayed-only mode the trailing cell becomes the
                  // "mark handled" action (acks all open firings on the
                  // trace) — replacing the firings table that used to
                  // live on the Settings tab. stopPropagation keeps the
                  // row click (open drawer) from also firing.
                  <button
                    type="button"
                    className="text-right text-xs hover:underline"
                    style={{ color: "var(--warn)" }}
                    title="Mark this delayed message as handled (e.g. it was resent). It stops counting as delayed."
                    onClick={(e) => {
                      e.stopPropagation();
                      void markTraceHandled(r.trace_id);
                    }}
                  >
                    handle
                  </button>
                ) : (
                  <span
                    className="text-right text-xs"
                    style={{ color: "var(--primary)" }}
                  >
                    open ›
                  </span>
                )}
              </>
              );
            }}
          />
        </div>

        <footer
          className="flex items-center justify-between border-t px-4 py-2 text-xs text-muted"
          style={{ borderColor: "var(--border)" }}
        >
          <span>
            {hasResults
              ? `${loadedLabel} loaded · scope: ${integrationName} only`
              : "Set up filters above to run a search."}
          </span>
          <div className="flex items-center gap-3">
            <button
              type="button"
              className="hover:underline"
              title={
                activeView
                  ? `Choose the columns for the view "${activeView.name}"`
                  : "Choose this integration's default columns"
              }
              onClick={() => setShowColumns((v) => !v)}
            >
              {showColumns ? "hide columns" : "columns"}
            </button>
            <button
              type="button"
              className="hover:underline disabled:opacity-50"
              disabled={!hasResults || exporting}
              title={hasResults ? "Download the filtered results as CSV" : "Run a search first"}
              onClick={onExportCsv}
            >
              {exporting ? "exporting…" : "export CSV"}
            </button>
            <label className="inline-flex cursor-pointer items-center gap-1.5">
              <input
                type="checkbox"
                checked={streamLive}
                onChange={(e) => setStreamLive(e.target.checked)}
              />
              stream live
            </label>
          </div>
        </footer>
      </section>

      <SaveAsViewDialog
        open={showSaveDialog}
        filters={composedFilters}
        scope={{ integrationId: id, integrationName }}
        onClose={() => setShowSaveDialog(false)}
        onSubmit={onSaveAsView}
      />

      <TraceDrawer
        traceId={openTraceId}
        matchedSpanIds={openMatchedSpans}
        onClose={() => {
          setOpenTraceId(null);
          setOpenMatchedSpans(undefined);
        }}
        integrationContextId={id}
      />
    </div>
  );
}

// OpenSavedMenu — the "open saved ▾" dropdown in the page header.
// Shows scoped views first (marked "· here") then global ones.
interface OpenSavedMenuProps {
  open: boolean;
  onToggle: () => void;
  onClose: () => void;
  scopedViews: SavedView[];
  globalViews: SavedView[];
  onSelect: (v: SavedView) => void;
}

function OpenSavedMenu({
  open,
  onToggle,
  onClose,
  scopedViews,
  globalViews,
  onSelect,
}: OpenSavedMenuProps) {
  // Close on Escape or outside click.
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [open, onClose]);

  return (
    <div className="relative">
      <button
        type="button"
        className="btn"
        onClick={onToggle}
        aria-haspopup="menu"
        aria-expanded={open}
      >
        open saved ▾
      </button>
      {open && (
        <div
          role="menu"
          className="absolute right-0 top-full z-30 mt-1 w-72 rounded-lg border bg-surface-2 p-2 text-sm shadow-lg"
          style={{ borderColor: "var(--border)" }}
        >
          {scopedViews.length === 0 && globalViews.length === 0 && (
            <div className="px-2 py-3 text-muted">No saved views yet.</div>
          )}

          {scopedViews.length > 0 && (
            <>
              <div className="px-2 py-1 text-[10px] uppercase tracking-wide text-muted">
                on this integration
              </div>
              {scopedViews.map((v) => (
                <button
                  key={v.id}
                  type="button"
                  className="block w-full rounded px-2 py-1.5 text-left hover:bg-surface-3"
                  onClick={() => onSelect(v)}
                  role="menuitem"
                >
                  <span className="font-medium">{v.name}</span>
                  <span className="ml-2 text-xs text-muted">· {visibilityLabel(v)}</span>
                </button>
              ))}
            </>
          )}

          {globalViews.length > 0 && (
            <>
              <div className="mt-2 px-2 py-1 text-[10px] uppercase tracking-wide text-muted">
                global views
              </div>
              {globalViews.map((v) => (
                <button
                  key={v.id}
                  type="button"
                  className="block w-full rounded px-2 py-1.5 text-left hover:bg-surface-3"
                  onClick={() => onSelect(v)}
                  role="menuitem"
                >
                  <span className="font-medium">{v.name}</span>
                  <span className="ml-2 text-xs text-muted">· {visibilityLabel(v)}</span>
                </button>
              ))}
            </>
          )}
        </div>
      )}
    </div>
  );
}

function filtersEqual(a: Filter[], b: Filter[]): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    const x = a[i];
    const y = b[i];
    if (
      x.field !== y.field ||
      x.fieldPath !== y.fieldPath ||
      x.op !== y.op ||
      x.value !== y.value
    ) {
      return false;
    }
  }
  return true;
}

