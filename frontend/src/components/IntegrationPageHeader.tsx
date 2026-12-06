// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// IntegrationPageHeader - the header of an integration: drawn once by
// IntegrationLayout above every tab, and by Edit integration, so the
// identity of the integration is the same wherever you are.
//
// Layout (left-aligned column):
//   - breadcrumb     "integrations / orders-team"
//   - title row      "Orders Team [status-pip]"
//   - stats line     "3 services · description · last updated 5m ago"
//   - tags           read-only chips
//   - belowStats     optional slot (the layout puts tag EDITING here,
//                    which supersedes the read-only chips)
//
// Right side (header__actions):
//   - the environment picker
//   - actions        optional slot (the layout adds Clone and Delete)
//   - "Edit integration"
//
// Tags render here because they are part of the identity this header
// exists to keep constant: which team or environment an integration
// belongs to is exactly the context you want while reading its logs or
// messages.

import { Link } from "react-router-dom";
import { useCanOpenServices } from "../lib/useNavigationReach";
import type { ReactNode } from "react";
import { StatusPip, pipForStatus } from "./primitives";
import TagChip from "./tags/TagChip";
import EnvironmentPicker from "./EnvironmentPicker";
import type { IntegrationDetail, ServiceStatus, Tag } from "../api/types";
import { formatRelative, statusLabel } from "../lib/format";
import { useBreadcrumbLeaf } from "../lib/breadcrumb";
import { useCurrentUser } from "../lib/useCurrentUser";

interface Props {
  // Source of the displayed identity. null while loading.
  detail: IntegrationDetail | null;
  // Optional right-side header slot: Clone and Delete above the tabs,
  // Clone on Edit integration. "Edit integration" is not passed in: it
  // renders here.
  actions?: ReactNode;
  // Optional slot rendered under the stats line: the layout uses it for
  // the tag EDITOR, which replaces the read-only chips below.
  belowStats?: ReactNode;
}

export default function IntegrationPageHeader({ detail, actions, belowStats }: Props) {
  const canOpenServices = useCanOpenServices();
  // The server
  // decides per integration (group editors only manage what is fully in
  // their scope), with the capability as the fallback when the field is
  // absent. Viewers see nothing.
  const { can } = useCurrentUser();
  const canEdit = detail?.can_manage ?? can("integration.write");
  // Feed the integration's name to the top-bar breadcrumb (its route
  // carries the id, not the name).
  useBreadcrumbLeaf(detail?.integration.name);
  return (
    // Wraps rather than squeezes: in a narrow window the buttons move
    // under the title instead of folding the name into a thin column.
    <header className="flex flex-wrap items-start justify-between gap-4">
      <div className="min-w-[16rem] flex-1">
        <p className="text-xs uppercase tracking-wide text-muted">
          <Link to="/integrations" className="hover:underline">integrations</Link>
          {" / "}
          {detail?.integration.slug ?? "—"}
        </p>
        <h1 className="mt-1 flex items-center gap-3 text-2xl font-semibold">
          <span>{detail?.integration.name ?? "Loading…"}</span>
          {detail?.status && (
            <StatusPip
              kind={pipForStatus(detail.status)}
              label={statusLabel(detail.status as ServiceStatus)}
            />
          )}
        </h1>
        {detail && (
          <p className="mt-1 text-sm text-muted">
            {/* The service count is dropped for a reader who cannot open
                one (issue #32). It was the third place on this page
                saying the same thing, after the KPI tile and the list
                column, and a count still describes an estate. The
                description and the timestamp are about the integration
                itself and stay. */}
            {canOpenServices && (
              <>
                {detail.services?.length ?? 0} service
                {(detail.services?.length ?? 0) === 1 ? "" : "s"}
                {" · "}
              </>
            )}
            {detail.integration.description && <>{detail.integration.description} · </>}
            <>last updated {formatRelative(detail.integration.updated_at)}</>
          </p>
        )}
        {belowStats ?? <HeaderTags tags={detail?.tags ?? []} />}
      </div>
      <div className="flex flex-wrap items-center justify-end gap-2">
        {/* Which environment every tab reads (issue #40). Hidden for an
            integration whose telemetry carries no environment. */}
        <EnvironmentPicker integrationId={detail?.integration.id} />
        {actions}
        {canEdit && detail && (
          <Link
            className="btn primary"
            to={`/integrations/${encodeURIComponent(detail.integration.id)}/settings`}
          >
            ✎ Edit integration
          </Link>
        )}
      </div>
    </header>
  );
}

// HeaderTags is the read-only strip. It renders nothing at all when
// there are no tags: an "untagged" label on every tab of every
// integration is noise, and the Overview picker is where you'd go to
// add one anyway.
function HeaderTags({ tags }: { tags: Tag[] }) {
  if (tags.length === 0) return null;
  return (
    <div className="mt-2 flex items-center gap-2 flex-wrap">
      <span
        className="muted"
        style={{ fontSize: 12, textTransform: "uppercase", letterSpacing: 0.5 }}
      >
        tags
      </span>
      <div style={{ display: "flex", flexWrap: "wrap", gap: 4 }}>
        {tags.map((t) => (
          <TagChip key={t.id} tag={t} />
        ))}
      </div>
    </div>
  );
}
