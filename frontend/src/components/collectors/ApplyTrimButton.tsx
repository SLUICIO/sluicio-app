// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// ApplyTrimButton sits beside Copy in the Trim ingestion panels: the
// filter conditions a panel built go to collectors Sluicio manages, in
// the drawer an Advisor suggestion uses, instead of only to the clipboard.
// Shown only where the cell manages collectors.

import { useMemo, useState } from "react";
import { api } from "../../api/client";
import type { TrimCondition } from "../../api/types";
import { useCurrentUser } from "../../lib/useCurrentUser";
import ApplyToCollectorsDrawer, { type ApplySource } from "./ApplyToCollectorsDrawer";

export function trimSource(title: string, conditions: TrimCondition[], note?: string): ApplySource {
  return {
    title,
    lead:
      "The collectors you may change. Each change adds the conditions to one filter processor, filter/sluicio-trim, in the pipelines that send to Sluicio alone, and is sent, or proposed where the collector's team requires approval." +
      (note ? ` ${note}` : ""),
    key: JSON.stringify(conditions),
    list: () => api.listTrimCollectors(conditions).then((r) => r.collectors),
    preview: (cid) => api.previewTrimCollectorChange(cid, conditions),
    send: (cid, config, message, force) => api.sendCollectorConfig(cid, { config, message, force }),
    alwaysProposed: false,
    messagePlaceholder: "e.g. drop debug logs of the orders service",
  };
}

export default function ApplyTrimButton({
  title,
  conditions,
  note,
}: {
  // What the trim drops, in a few words.
  title: string;
  conditions: TrimCondition[];
  // What the trim leaves out of the collectors (tail sampling).
  note?: string;
}) {
  const { collectorsEnabled } = useCurrentUser();
  const [open, setOpen] = useState(false);
  const source = useMemo(() => trimSource(title, conditions, note), [title, conditions, note]);
  if (!collectorsEnabled) return null;
  return (
    <>
      <button
        className="btn btn--sm"
        type="button"
        disabled={conditions.length === 0}
        onClick={() => setOpen(true)}
      >
        Apply to collectors
      </button>
      {open && <ApplyToCollectorsDrawer source={source} onClose={() => setOpen(false)} />}
    </>
  );
}
