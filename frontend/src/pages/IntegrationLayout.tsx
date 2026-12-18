// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// IntegrationLayout - what every tab of an integration shares: the header
// (name, status, sub-line, tags, Clone, Delete, Edit)
// and the tab strip, around the tab itself (an Outlet).
//
// Each tab used to be its own page that read the integration and drew the
// header itself, so switching tabs unmounted the header, showed "Loading…"
// in place of the name and read the integration again; Overview also drew
// more buttons and an editable tag picker than the other tabs. The service
// page never did this, because its tabs live inside one page. Here the
// layout stays mounted while the tabs change under it: one read per
// integration (and per window), kept fresh on the shared refresh cadence,
// and the same header on every tab.
//
// Edit integration is a page of its own (no tab strip) and keeps its own
// header.

import { useCallback, useEffect, useRef, useState } from "react";
import { Link, Outlet, useMatch, useNavigate, useParams } from "react-router-dom";
import { api } from "../api/client";
import type { CreateTagRequest, IntegrationDetail, Tag } from "../api/types";
import EnvironmentNotice from "../components/EnvironmentNotice";
import IntegrationPageHeader from "../components/IntegrationPageHeader";
import IntegrationTabs from "../components/IntegrationTabs";
import CloneIntegrationButton from "../components/integrations/CloneIntegrationButton";
import TagChip from "../components/tags/TagChip";
import TagPicker from "../components/tags/TagPicker";
import ExternalLinks from "../components/links/ExternalLinks";
import { useAutoRefresh } from "../lib/autoRefresh";
import { useBreadcrumbLeaf } from "../lib/breadcrumb";
import { integrationDeleteConfirm } from "../lib/deleteConfirm";
import { integrationProblemCount } from "../lib/integrationHealth";
import type { IntegrationPageContext } from "../lib/integrationPage";
import { useCurrentUser } from "../lib/useCurrentUser";
import { usePageTitle } from "../lib/usePageTitle";
import { useTimeWindow } from "../lib/useTimeWindow";

export default function IntegrationLayout() {
  const { id = "" } = useParams();
  // Keyed by id: another integration starts from nothing rather than
  // showing the previous one's header while it loads.
  return <IntegrationShell key={id} id={id} />;
}

function IntegrationShell({ id }: { id: string }) {
  const navigate = useNavigate();
  const [windowVal] = useTimeWindow();
  const { can } = useCurrentUser();
  const [detail, setDetail] = useState<IntegrationDetail | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [allTags, setAllTags] = useState<Tag[]>([]);
  const [tagsSaving, setTagsSaving] = useState(false);
  // The header's slot for the current tab's own buttons.
  const [tabActions, setTabActions] = useState<HTMLElement | null>(null);
  // The Messages tab bounds itself to the viewport, so the layout gives it
  // the height left under the header.
  const fill = useMatch("/integrations/:id/messages") !== null;

  // Only the newest read may land: a slow read for the previous window
  // must not overwrite a faster one for the current window.
  const seq = useRef(0);
  const reload = useCallback(
    (quiet = false) => {
      const n = ++seq.current;
      if (!quiet) setError(null);
      api
        .getIntegration(id, windowVal)
        .then((d) => n === seq.current && setDetail(d))
        .catch((e) => n === seq.current && !quiet && setError(String((e as Error).message ?? e)));
    },
    [id, windowVal],
  );
  // A new window is a new read, but the header keeps showing the old
  // numbers until it lands rather than blanking.
  useEffect(() => reload(), [reload]);
  // Live state: status and counts move while any tab is open.
  const tick = useAutoRefresh();
  useEffect(() => {
    if (tick > 0) reload(true);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tick]);
  useEffect(() => {
    api
      .listTags()
      .then((d) => setAllTags(d.tags ?? []))
      .catch(() => setAllTags([]));
  }, []);

  // Scoped manage (RBAC v2): the server says whether THIS integration is
  // manageable by the caller (org editors always; group editors only when
  // every member service is in their managed scope).
  const canWrite = detail?.can_manage ?? can("integration.write");
  const canDelete = canWrite && (can("integration.delete") || (detail?.can_manage ?? false));

  // Attach and detach only what changed, show the new chips at once, and
  // confirm with a read.
  const applyTagSelection = async (nextIds: string[]) => {
    if (!detail) return;
    const currentIds = (detail.tags ?? []).map((t) => t.id);
    const toAdd = nextIds.filter((x) => !currentIds.includes(x));
    const toRemove = currentIds.filter((x) => !nextIds.includes(x));
    setTagsSaving(true);
    try {
      await Promise.all([
        ...toAdd.map((tid) => api.attachIntegrationTag(id, tid)),
        ...toRemove.map((tid) => api.detachIntegrationTag(id, tid)),
      ]);
      setDetail({ ...detail, tags: allTags.filter((t) => nextIds.includes(t.id)) });
    } catch (e) {
      alert(String((e as Error).message ?? e));
    } finally {
      setTagsSaving(false);
      reload(true);
    }
  };

  const createTag = async (req: CreateTagRequest): Promise<Tag> => {
    const created = await api.createTag(req);
    setAllTags((curr) => [...curr, created].sort((a, b) => a.name.localeCompare(b.name)));
    return created;
  };

  const onDelete = async () => {
    // Asked at click time, not page load: checks may have been added
    // since, and the number has to match what the delete removes.
    const checks = await api
      .integrationDeleteImpact(id)
      .then((r) => r.health_checks)
      .catch(() => null);
    if (!confirm(integrationDeleteConfirm(detail?.integration.name ?? "this integration", checks))) return;
    try {
      await api.deleteIntegration(id);
      navigate("/integrations");
    } catch (e) {
      alert(String((e as Error).message ?? e));
    }
  };

  // A 404 means the integration doesn't exist OR the caller can't see it:
  // a plain not-found state, without the header and the tabs.
  if (!detail && !!error && /^404\b/.test(error)) return <NotFound />;

  const ctx: IntegrationPageContext | null = detail && { id, detail, reload, setDetail, tabActions };
  const messagesCount =
    detail && (detail.message_count ?? (detail.services ?? []).reduce((acc, s) => acc + s.trace_count, 0));

  return (
    <div className={fill ? "flex h-[calc(100vh-7rem)] flex-col gap-6" : "flex flex-col gap-6"}>
      <IntegrationPageHeader
        detail={detail}
        actions={
          detail && (
            // Runtime controls (pause/restart) intentionally omitted:
            // Sluicio is an observability tool, not a control plane.
            <div style={{ display: "flex", gap: 8 }}>
              <ExternalLinks links={detail.links ?? []} />
              {/* display: contents, so it takes no room while empty and
                  its buttons line up with the rest when a tab fills it. */}
              <div ref={setTabActions} style={{ display: "contents" }} />
              {canWrite && <CloneIntegrationButton integrationId={id} name={detail.integration.name} />}
              {canDelete && (
                <button type="button" className="btn" onClick={onDelete}>
                  Delete
                </button>
              )}
            </div>
          )
        }
        belowStats={
          detail && (
            <div className="mt-2 flex items-center gap-2 flex-wrap">
              <span className="muted" style={{ fontSize: 12, textTransform: "uppercase", letterSpacing: 0.5 }}>
                tags
              </span>
              {canWrite ? (
                <TagPicker
                  available={allTags}
                  selectedIds={(detail.tags ?? []).map((t) => t.id)}
                  onChange={applyTagSelection}
                  onCreate={createTag}
                  placeholder={(detail.tags ?? []).length === 0 ? "Add a tag…" : "+ tag"}
                />
              ) : (detail.tags ?? []).length === 0 ? (
                <span className="muted" style={{ fontSize: 13 }}>
                  none
                </span>
              ) : (
                <div style={{ display: "flex", flexWrap: "wrap", gap: 4 }}>
                  {(detail.tags ?? []).map((t) => (
                    <TagChip key={t.id} tag={t} />
                  ))}
                </div>
              )}
              {tagsSaving && (
                <span className="muted" style={{ fontSize: 12 }}>
                  saving…
                </span>
              )}
            </div>
          )
        }
      />
      <IntegrationTabs
        integrationId={id}
        messagesCount={messagesCount ?? undefined}
        errorsCount={integrationProblemCount(detail)}
      />
      {detail && <EnvironmentNotice kind="integration" id={id} />}
      {error && !detail && <div className="alert alert--error">Failed to load integration: {error}</div>}
      {!error && !detail && <div className="placeholder">Loading…</div>}
      {ctx && <Outlet context={ctx} />}
    </div>
  );
}

// The tab and the breadcrumb say "Not found" rather than the generic
// "Integration". On a found integration each tab names itself.
function NotFound() {
  usePageTitle("Not found");
  useBreadcrumbLeaf("Not found");
  return (
    <div className="placeholder" style={{ marginTop: 64, textAlign: "center" }}>
      <h2 style={{ margin: 0 }}>Integration not found</h2>
      <p className="muted" style={{ marginTop: 8 }}>
        It doesn't exist, or you don't have access to it.
      </p>
      <Link to="/integrations" className="btn" style={{ marginTop: 16, display: "inline-block" }}>
        ← All integrations
      </Link>
    </div>
  );
}
