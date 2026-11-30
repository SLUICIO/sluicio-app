// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Applying an Advisor suggestion to collectors (stage 3), through the
// drawer every change to collectors uses. An Advisor change is always
// proposed to the team that owns the collector: the admin applying it
// is not the person who answers for the collector.

import { useMemo, useState } from "react";
import { api } from "../../api/client";
import type { AdvisorSuggestion } from "../../api/types";
import ApplyToCollectorsDrawer, {
  type ApplySource,
} from "./ApplyToCollectorsDrawer";

export default function AdvisorCollectorDrawer({
  suggestion,
  onClose,
}: {
  suggestion: AdvisorSuggestion;
  onClose: () => void;
}) {
  // Personal data (T6): deleted by default; hashing keeps "the same value
  // twice" matching, and is pseudonymous rather than anonymous.
  const personal = suggestion.class === "T6";
  const [hash, setHash] = useState(false);
  const hashed = personal && hash;

  const source = useMemo<ApplySource>(
    () => ({
      title: suggestion.title,
      lead: "Collectors that stamp their data say how much of it came through them, and those that carry it are ticked; for the others Sluicio cannot tell. Each change goes only into pipelines that send to Sluicio alone, and to the team that owns the collector for approval.",
      options: personal ? (
        <label
          style={{
            display: "flex",
            flexDirection: "column",
            gap: 4,
            fontSize: 13,
          }}
        >
          What to do with the value
          <select
            className="search__input"
            value={hash ? "hash" : "delete"}
            onChange={(e) => setHash(e.target.value === "hash")}
          >
            <option value="delete">Delete the attribute</option>
            <option value="hash">Hash the value (SHA-256)</option>
          </select>
          {hash && (
            <span className="muted" style={{ fontSize: 12 }}>
              The same value still matches itself, but this is pseudonymisation,
              not anonymisation: an ID number or an email address can be found
              again by hashing candidates.
            </span>
          )}
        </label>
      ) : undefined,
      key: suggestion.id,
      list: () =>
        api
          .listAdvisorSuggestionCollectors(suggestion.id)
          .then((r) => r.collectors),
      preview: (cid) =>
        api.previewAdvisorCollectorChange(suggestion.id, cid, hashed),
      send: (cid, config, message, force) =>
        api.sendCollectorConfig(cid, {
          config,
          message,
          force,
          suggestion_id: suggestion.id,
          suggestion_hash: hashed,
        }),
      alwaysProposed: true,
      carried: true,
      messagePlaceholder:
        "Optional: the Advisor's finding is used when left empty",
      suggestionId: suggestion.id,
      suggestionHash: hashed,
    }),
    [suggestion, personal, hash, hashed],
  );
  return <ApplyToCollectorsDrawer source={source} onClose={onClose} />;
}
