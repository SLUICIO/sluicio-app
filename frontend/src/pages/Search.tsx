// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Message search — Saved view + friendly inline editor (variant A
// from the Sluicio handoff). Left rail of saved views; right column
// shows the active view's header (name + meta + dirty indicator),
// the role/scope banner, the sentence-style filter editor, and the
// results table.
//
// Saved views and the search query both go through the persisted
// cell-api endpoints:
//   GET    /api/v1/message-views
//   POST   /api/v1/message-views
//   PUT    /api/v1/message-views/{id}
//   DELETE /api/v1/message-views/{id}
//   POST   /api/v1/messages/search
//
// The page seeds an empty "untitled view" when the server returns no
// rows so the editor always has something to bind to.

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api } from "../api/client";
import MessageSchemaCell from "../components/MessageSchemaCell";
import PayloadLinkCell from "../components/PayloadLinkCell";
import { useMessageSchemaFill } from "../lib/messageSchemas";
import { payloadLinkLabel, usePayloadLinkFill } from "../lib/payloadLinks";
import TraceDrawer from "../components/TraceDrawer";
import FilterEditor, { type Filter } from "../components/search/FilterEditor";
import SaveAsViewDialog, { type SaveAsViewValues } from "../components/search/SaveAsViewDialog";
import { visibilityLabel } from "../components/search/viewVisibility";
import SavedViewsRail from "../components/search/SavedViewsRail";
import SharePermalinkButton from "../components/search/SharePermalinkButton";
import type { SavedView } from "../components/search/types";
import { StatusPip } from "../components/primitives";
import VirtualInfiniteList from "../components/VirtualInfiniteList";
import type {
  Integration,
  MessageCursor,
  MessageFieldDescriptor,
  MessageFilter,
  MessageView,
  TraceSearchResult,
  UpdateMessageViewRequest,
} from "../api/types";
import { formatDateTime, formatDurationMs, formatRelative } from "../lib/format";
import { hydrateFiltersFromUrl } from "../lib/messageFilterUrl";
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
import { useInEnvironments } from "../lib/activeEnvironment";

// ── view ↔ wire conversion ───────────────────────────────────────────
// SavedView (UI) <-> MessageView (wire). The shapes are nearly
// identical — Filter on the UI carries an "id" + "removable" used by
// the editor's per-row state, neither of which the server needs.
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
    messageColumns: v.messageColumns,
    scope:
      v.scope?.integrationId || v.scope?.serviceId
        ? { integrationId: v.scope.integrationId, serviceId: v.scope.serviceId }
        : undefined,
    // Drop any legacy time filter — the time range is controlled by the
    // page-wide header selector, not an in-search row.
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

// updateBody is a view's full replacement with new filters and name.
// The update replaces every field, so the ones this page does not edit
// (description, scope, columns) are sent back as they are, or saving a
// scoped view here would unpin it.
function updateBody(v: SavedView, name: string, filters: Filter[]): UpdateMessageViewRequest {
  return {
    name,
    description: v.description,
    pinned: v.pinned,
    filters: filtersToWire(filters),
    scope: v.scope ? { integrationId: v.scope.integrationId, serviceId: v.scope.serviceId } : undefined,
    messageColumns: v.messageColumns,
  };
}

function filtersToWire(filters: Filter[]): MessageFilter[] {
  // Time is controlled by the page-wide header selector, not an
  // in-search row, so any stray time filter is dropped here.
  return filters
    .filter((f) => f.field !== "time")
    .map((f) => ({
      field: f.field,
      fieldPath: f.fieldPath,
      op: f.op,
      value: f.value,
      removable: f.removable,
      locked: f.locked,
      includeDescendants: f.includeDescendants,
      optional: f.optional,
    }));
}

// The empty-state placeholder shown when the user hits "new view"
// before saving. Lives only in memory until save fires.
function blankView(): SavedView {
  return {
    id: `draft-${uid()}`,
    name: "untitled view",
    mine: true,
    pinned: false,
    visibility: "private",
    canManage: true,
    filters: [],
  };
}

function isDraft(view: SavedView | undefined): boolean {
  return !!view && view.id.startsWith("draft-");
}

export default function Search() {
  // " in production" when the top bar narrows what is read.
  const where = useInEnvironments();
  usePageTitle("Messages");
  const [windowVal] = useTimeWindow();

  // Snapshot the URL once so a shared deep-link (?view=<id> or ?q/?s)
  // can be replayed after the saved views load, without re-reading a
  // location that we may later mutate.
  const initialParams = useRef(
    new URLSearchParams(window.location.search),
  ).current;

  const [views, setViews] = useState<SavedView[]>([]);
  const [activeId, setActiveId] = useState<string | null>(null);
  const [draftFilters, setDraftFilters] = useState<Filter[]>([]);
  // Whether the user has touched the filter editor yet.
  //
  // The saved-views fetch below seeds the draft when it resolves, and a
  // fetch is not instant: click "+ add a filter" before it lands and the
  // seed overwrites the row you just added, so it silently disappears.
  // A ref, not state — this must be readable inside the fetch callback
  // without re-running it, and it changes nothing that renders.
  const userEditedFilters = useRef(false);
  const changeFilters = useCallback((next: Filter[]) => {
    userEditedFilters.current = true;
    setDraftFilters(next);
  }, []);

  const [results, setResults] = useState<TraceSearchResult[]>([]);

  // Payload-link columns, filled after the list (see lib/payloadLinks).

  const payload = usePayloadLinkFill(results);

  const resetPayloadLinks = payload.reset;
  // The schema column, filled the same way and shown when any message has one.
  const schemaFill = useMessageSchemaFill(results, true);
  const resetSchemas = schemaFill.reset;
  // The clicked message opens in a right-side trace blade (like the
  // service- and integration-scoped message views), not a full-page nav.
  const [openTraceId, setOpenTraceId] = useState<string | null>(null);
  // Carried alongside the open trace so the drawer can select the span
  // that actually matched. Cleared with it — a stale list would mark
  // the wrong spans on the next trace opened.
  const [openMatchedSpans, setOpenMatchedSpans] = useState<string[] | undefined>();
  const [hasResults, setHasResults] = useState(false);
  const [nextCursor, setNextCursor] = useState<MessageCursor | undefined>(undefined);
  const [hasMore, setHasMore] = useState(false);
  const [loadingMore, setLoadingMore] = useState(false);
  const loadingRef = useRef(false);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);
  const [streamLive, setStreamLive] = useState(false);
  const [exporting, setExporting] = useState(false);
  const [saving, setSaving] = useState(false);
  const [showSaveAsNew, setShowSaveAsNew] = useState(false);

  const [integrations, setIntegrations] = useState<Integration[]>([]);
  useEffect(() => {
    api
      .listIntegrations(windowVal)
      .then((r) => setIntegrations(r.integrations ?? []))
      .catch(() => setIntegrations([]));
  }, [windowVal]);

  // Field catalog for the current window: service names (filter by name,
  // not id) + every live attribute key (each becomes a filterable field).
  const [fieldCatalog, setFieldCatalog] = useState<MessageFieldDescriptor[]>([]);
  useEffect(() => {
    api
      .messageFields(windowVal)
      .then((r) => setFieldCatalog(r.fields ?? []))
      .catch(() => setFieldCatalog([]));
  }, [windowVal]);

  // Load saved views from the cell-api. If the org has none yet, drop
  // a single draft on the rail so the editor isn't pointed at nothing.
  useEffect(() => {
    let cancelled = false;
    api
      .listMessageViews()
      .then((r) => {
        if (cancelled) return;
        const mapped = (r.views ?? []).map(viewFromWire);

        // The user got here first — their edits win. Populate the rail so
        // saved views are still reachable, but keep whatever they have
        // been typing, on a draft of its own.
        if (userEditedFilters.current) {
          // Nothing has set activeId yet — the seed below is the only
          // thing that does, and it has not run — so give their work a
          // draft to live on rather than leaving the rail pointing at
          // nothing.
          const v = blankView();
          setViews([...mapped, v]);
          setActiveId((cur) => cur ?? v.id);
          return; // draftFilters deliberately untouched
        }

        // Replay a shared deep-link, in priority order:
        //   1. ?view=<id> → open that saved view (if it still exists)
        //   2. ?q / ?s    → open a draft seeded with the URL's filters
        //   3. otherwise  → the first saved view, or a fresh draft
        const wantView = initialParams.get("view");
        const target = wantView
          ? mapped.find((v) => v.id === wantView)
          : undefined;
        const urlFilters = hydrateFiltersFromUrl(initialParams.toString());

        if (target) {
          setViews(mapped.length > 0 ? mapped : [target]);
          setActiveId(target.id);
          setDraftFilters(target.filters);
        } else if (urlFilters.length > 0) {
          const v = blankView();
          setViews([...mapped, v]);
          setActiveId(v.id);
          setDraftFilters(urlFilters);
        } else if (mapped.length === 0) {
          const v = blankView();
          setViews([v]);
          setActiveId(v.id);
          setDraftFilters(v.filters);
        } else {
          setViews(mapped);
          setActiveId(mapped[0].id);
          setDraftFilters(mapped[0].filters);
        }
      })
      .catch((e) => {
        // Network / 500 — fall back to a draft so the page is usable.
        const v = blankView();
        setViews([v]);
        setActiveId(v.id);
        setDraftFilters(v.filters);
        setError(`Could not load saved views: ${String(e.message ?? e)}`);
      });
    return () => {
      cancelled = true;
    };
  }, [initialParams]);

  const activeView = views.find((v) => v.id === activeId) ?? null;

  const isDirty = useMemo(
    () => !!activeView && !filtersEqual(draftFilters, activeView.filters),
    [draftFilters, activeView],
  );

  const PAGE = 100;

  const run = useCallback(() => {
    setLoading(true);
    setError(null);
    api
      .searchMessages({
        range: windowVal,
        filters: filtersToWire(draftFilters),
        limit: PAGE,
      })
      .then((r) => {
        resetPayloadLinks();
        resetSchemas();
        setResults(r.results ?? []);
        setNextCursor(r.next_cursor);
        setHasMore(!!r.next_cursor);
        setHasResults(true);
      })
      .catch((e) => setError(String(e.message ?? e)))
      .finally(() => setLoading(false));
  }, [draftFilters, windowVal, resetPayloadLinks, resetSchemas]);

  // Auto-run when the filter set changes; debounced so a flurry of
  // pill edits doesn't hammer the API.
  useEffect(() => {
    const t = window.setTimeout(run, 350);
    return () => window.clearTimeout(t);
  }, [run]);

  // loadMore appends the next keyset page; the ref guard stops the
  // virtualized list firing it twice before state settles.
  const loadMore = useCallback(() => {
    if (!nextCursor || loadingRef.current) return;
    loadingRef.current = true;
    setLoadingMore(true);
    api
      .searchMessages({
        range: windowVal,
        filters: filtersToWire(draftFilters),
        limit: PAGE,
        cursor: nextCursor,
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
  }, [nextCursor, draftFilters, windowVal]);

  // Export the whole filtered result set to CSV — paginates the same
  // /messages/search endpoint (up to CSV_EXPORT_CAP), not just loaded rows.
  const onExportCsv = useCallback(async () => {
    if (exporting) return;
    setExporting(true);
    setError(null);
    try {
      const { rows, capped } = await fetchAllMessages({
        range: windowVal,
        filters: filtersToWire(draftFilters),
      });
      if (rows.length === 0) {
        setError("Nothing to export for the current filters.");
        return;
      }
      downloadCsv(csvFilename("search"), messageRowsToCsv(rows, payload.attributes));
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
  }, [exporting, windowVal, draftFilters, payload.attributes]);

  const selectView = (id: string) => {
    const v = views.find((v) => v.id === id);
    if (!v) return;
    // Opening a view here applies its filters in place — including
    // integration- or service-scoped views, which used to redirect to
    // their entity's tab. The scope just becomes a normal filter on the
    // Messages page, so we unlock it (off its home page there's no fixed
    // scope) and the user can edit or remove it like any other row.
    setActiveId(id);
    setDraftFilters(
      v.filters.map((f) =>
        f.locked ? { ...f, locked: false, removable: true } : f,
      ),
    );
  };

  const onCreateView = () => {
    const v = blankView();
    setViews([...views, v]);
    setActiveId(v.id);
    setDraftFilters(v.filters);
  };

  const onReset = () => {
    if (activeView) setDraftFilters(activeView.filters);
  };

  // Delete a saved view. Drafts live only in memory (drop locally);
  // persisted views are removed server-side first. If the deleted view
  // was active, fall back to the first remaining view, or a fresh draft.
  const onDeleteView = async (id: string) => {
    const v = views.find((x) => x.id === id);
    if (!v) return;
    const apply = () => {
      const remaining = views.filter((x) => x.id !== id);
      if (remaining.length === 0) {
        const b = blankView();
        setViews([b]);
        setActiveId(b.id);
        setDraftFilters(b.filters);
        return;
      }
      setViews(remaining);
      if (activeId === id) {
        setActiveId(remaining[0].id);
        setDraftFilters(remaining[0].filters);
      }
    };
    if (isDraft(v)) {
      apply();
      return;
    }
    try {
      await api.deleteMessageView(id);
      apply();
    } catch (e) {
      setError(`Delete failed: ${String((e as Error).message ?? e)}`);
    }
  };

  // Save:
  //  - For a draft (id starts with "draft-"), POST to create — the
  //    server-issued id then replaces the local placeholder.
  //  - For a real id, PUT to update.
  const onSave = async () => {
    if (!activeView) return;
    setSaving(true);
    try {
      if (isDraft(activeView)) {
        const created = await api.createMessageView({
          name: activeView.name,
          pinned: activeView.pinned,
          visibility: "private",
          filters: filtersToWire(draftFilters),
        });
        const v = viewFromWire(created);
        setViews(views.map((x) => (x.id === activeView.id ? v : x)));
        setActiveId(v.id);
      } else {
        const updated = await api.updateMessageView(
          activeView.id,
          updateBody(activeView, activeView.name, draftFilters),
        );
        const v = viewFromWire(updated);
        setViews(views.map((x) => (x.id === v.id ? v : x)));
      }
    } catch (e) {
      setError(`Save failed: ${String((e as Error).message ?? e)}`);
    } finally {
      setSaving(false);
    }
  };

  const onSaveAsNewSubmit = async (values: SaveAsViewValues) => {
    setSaving(true);
    try {
      const created = await api.createMessageView({
        name: values.name,
        description: values.description || undefined,
        pinned: values.pinned,
        visibility: values.visibility,
        groupId: values.groupId,
        filters: filtersToWire(draftFilters),
        // Global Search page → unscoped view. Scoped views are
        // created from the IntegrationMessages page where the locked
        // filter establishes the scope.
      });
      const v = viewFromWire(created);
      setViews([...views, v]);
      setActiveId(v.id);
      setShowSaveAsNew(false);
    } catch (e) {
      setError(`Save failed: ${String((e as Error).message ?? e)}`);
    } finally {
      setSaving(false);
    }
  };

  const onRename = async () => {
    if (!activeView) return;
    const name = window.prompt("Rename view", activeView.name);
    if (!name) return;
    // Optimistic local update; persist on next save. For an
    // already-persisted view, PUT immediately so the rail sticks
    // after a reload.
    const renamed: SavedView = { ...activeView, name };
    setViews(views.map((v) => (v.id === activeView.id ? renamed : v)));
    if (!isDraft(activeView)) {
      try {
        await api.updateMessageView(activeView.id, updateBody(activeView, name, activeView.filters));
      } catch (e) {
        setError(`Rename failed: ${String((e as Error).message ?? e)}`);
      }
    }
  };

  const recentValues = useMemo(
    () =>
      Array.from(
        new Set(results.slice(0, 8).map((r) => r.trace_id.slice(0, 8))),
      ),
    [results],
  );

  const loadedLabel = `${results.length}${hasMore ? "+" : ""} result${
    results.length === 1 ? "" : "s"
  }`;

  return (
    <div className="grid h-[calc(100vh-7rem)] grid-cols-[260px_1fr] gap-4">
      <SavedViewsRail
        views={views}
        activeId={activeId}
        onSelect={selectView}
        onCreate={onCreateView}
        onDelete={onDeleteView}
        integrationNameFor={(id) =>
          integrations.find((i) => i.id === id)?.name
        }
      />

      <div className="flex min-w-0 flex-col gap-3">
        {/* View header */}
        <header className="flex items-start justify-between gap-3">
          <div className="min-w-0">
            <p className="text-xs uppercase tracking-wide text-muted">view</p>
            <h1 className="mt-1 truncate text-2xl font-semibold">
              {activeView?.name ?? "—"}
            </h1>
            <p className="mt-0.5 text-xs text-muted">
              {activeView ? visibilityLabel(activeView) : ""}
              {activeView?.lastEditedAt
                ? ` · edited ${formatRelative(activeView.lastEditedAt)}`
                : activeView
                  ? " · no edits yet"
                  : ""}
              {hasResults ? ` · ${loadedLabel}` : ""}
              {isDirty && (
                <span className="ml-2 font-medium" style={{ color: "var(--warn)" }}>
                  ● unsaved changes
                </span>
              )}
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <button
              type="button"
              className="btn"
              onClick={onRename}
              disabled={!activeView?.canManage}
            >
              ✎ rename
            </button>
            <SharePermalinkButton
              path="/search"
              filters={draftFilters}
              range={windowVal}
              viewId={activeView && !isDraft(activeView) && !isDirty ? activeView.id : undefined}
            />
            <button
              type="button"
              className="btn"
              onClick={onReset}
              disabled={!isDirty}
            >
              ↶ reset
            </button>
            <button
              type="button"
              className="btn"
              onClick={() => setShowSaveAsNew(true)}
            >
              save as new
            </button>
            <button
              type="button"
              className="btn btn--primary"
              onClick={onSave}
              disabled={!isDirty || saving || !activeView?.canManage}
              title={
                activeView && !activeView.canManage
                  ? "You can't change this view. Save as new to keep your own."
                  : undefined
              }
            >
              {saving ? "saving…" : "💾 save"}
            </button>
          </div>
        </header>

        <FilterEditor
          filters={draftFilters}
          onChange={changeFilters}
          knownIntegrations={integrations.map((i) => ({ id: i.id, name: i.name, services: i.services }))}
          recentValues={recentValues}
          fieldCatalog={fieldCatalog}
        />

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
              fill
              items={results}
              hasMore={hasMore}
              loadingMore={loadingMore}
              loadMore={loadMore}
              gridTemplate={`24px 110px 160px${schemaFill.any ? " minmax(120px,0.8fr)" : ""} 1fr 1fr${payload.columns.map(() => " minmax(120px,0.7fr)").join("")} 80px 56px`}
              rowHeight={40}
              itemKey={(r) => r.trace_id}
              onRowClick={(r) => {
                if (!r.trace_id) return;
                setOpenTraceId(r.trace_id);
                setOpenMatchedSpans(r.matched_span_ids);
              }}
              rowClassName={(r) => (r.trace_id ? "cursor-pointer hover:bg-surface-3" : "cursor-not-allowed opacity-60")}
              empty={
                <div className="px-4 py-6 text-sm text-muted">
                  {hasResults
                    ? `No messages match this view${where} in the current time window.`
                    : "Set up filters above to run a search."}
                </div>
              }
              header={
                <>
                  <span></span>
                  <span>time</span>
                  <span>msg id</span>
                  {schemaFill.any && <span>schema</span>}
                  <span>integration · service</span>
                  <span>matched fields</span>
                  {payload.columns.map((a) => (
                    <span key={`payload:${a.attribute}`} className="truncate" title={`${payloadLinkLabel(a)} — ${a.attribute}`}>
                      {payloadLinkLabel(a)}
                    </span>
                  ))}
                  <span className="text-right">duration</span>
                  <span></span>
                </>
              }
              renderRow={(r) => (
                <>
                  <StatusPip kind={r.has_error ? "err" : "ok"} />
                  <span className="font-mono text-xs text-muted">
                    {formatDateTime(r.trace_start)}
                  </span>
                  {r.trace_id ? (
                    <span className="truncate font-mono text-xs" style={{ color: "var(--primary)" }}>
                      {r.trace_id.slice(0, 16)}…
                    </span>
                  ) : (
                    <span
                      className="truncate font-mono text-xs text-muted"
                      title="This span was ingested without a trace ID, so the full trace can't be opened. Set trace_id / span_id on the producer's OpenTelemetry spans."
                    >
                      no trace ID — can't open
                    </span>
                  )}
                  {schemaFill.any && (
                    <MessageSchemaCell schemas={schemaFill.schemas[r.trace_id]} loading={!(r.trace_id in schemaFill.schemas)} />
                  )}
                  <span className="truncate">
                    {r.matched_service}
                    <span className="text-muted"> · {r.matched_span_name}</span>
                  </span>
                  <span className="truncate font-mono text-xs text-muted">
                    {r.exception_type ? (
                      // What failed (#42) says more about a failed message
                      // than any three of its attributes.
                      <span
                        style={{ color: "var(--err-ink)" }}
                        title={r.exception_message ? `${r.exception_type}: ${r.exception_message}` : r.exception_type}
                      >
                        {r.exception_type}
                        {r.exception_message ? `: ${r.exception_message}` : ""}
                      </span>
                    ) : r.attributes &&
                      Object.entries(r.attributes)
                        .slice(0, 3)
                        .map(([k, v]) => `${k}=${v}`)
                        .join(" · ")}
                  </span>
                  {payload.columns.map((a) => (
                    <PayloadLinkCell
                      key={`payload:${a.attribute}`}
                      links={payload.links[r.trace_id]?.[a.attribute]}
                      loading={!(r.trace_id in payload.links)}
                    />
                  ))}
                  <span className="text-right font-mono text-xs text-muted">
                    {formatDurationMs(r.duration_ms)}
                  </span>
                  <span
                    className="text-right text-xs"
                    style={{ color: "var(--primary)" }}
                  >
                    open ›
                  </span>
                </>
              )}
            />
          </div>

          {/* Footer */}
          <footer
            className="flex items-center justify-between border-t px-4 py-2 text-xs text-muted"
            style={{ borderColor: "var(--border)" }}
          >
            <span>
              {hasResults
                ? `${loadedLabel} loaded · scope: ${integrations.length} of ${integrations.length} integrations`
                : "Set up filters above to run a search."}
            </span>
            <div className="flex items-center gap-3">
              <button
                type="button"
                className="hover:underline disabled:opacity-50"
                disabled={loading}
                title="Re-run the current search"
                onClick={() => run()}
              >
                {loading ? "refreshing…" : "refresh"}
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
      </div>

      <SaveAsViewDialog
        open={showSaveAsNew}
        filters={draftFilters}
        suggestedName={activeView ? `${activeView.name} (copy)` : undefined}
        onClose={() => setShowSaveAsNew(false)}
        onSubmit={onSaveAsNewSubmit}
      />

      <TraceDrawer
        traceId={openTraceId}
        matchedSpanIds={openMatchedSpans}
        onClose={() => {
          setOpenTraceId(null);
          setOpenMatchedSpans(undefined);
        }}
      />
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
    )
      return false;
  }
  return true;
}
