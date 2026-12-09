// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Right-side blade for editing a system — opened from the System detail
// "Edit" button. Consolidates what used to be scattered across window.prompt
// dialogs and separate cards: edit name / type / description, toggle the
// public status badge, and attach a member service. Uses the shared
// EditDrawer primitive (portal, backdrop, Esc, unsaved-changes guard).

import { useState } from "react";
import { api } from "../api/client";
import type { ExternalLink, System } from "../api/types";
import EditDrawer from "./primitives/EditDrawer";
import SearchableSelect from "./SearchableSelect";
import SystemTypePicker from "./SystemTypePicker";
import PublicBadgeControl from "./PublicBadgeControl";
import LinksEditor from "./links/LinksEditor";
import { cleanLinks, linksChanged } from "../lib/externalLinks";

interface Props {
  system: System;
  /** The system's own external links. */
  links: ExternalLink[];
  /** How many links its member services bring, edited on each service. */
  memberLinkCount: number;
  /** Services not yet members — the attach picker's options. */
  attachable: string[];
  canWrite: boolean;
  onClose: () => void;
  /** Called after any successful mutation so the page can refresh. */
  onSaved: () => void;
}

export default function SystemEditDrawer({ system, links, memberLinkCount, attachable, canWrite, onClose, onSaved }: Props) {
  const [name, setName] = useState(system.name);
  const [typeKey, setTypeKey] = useState(system.type_key);
  const [description, setDescription] = useState(system.description ?? "");
  const [linkRows, setLinkRows] = useState<ExternalLink[]>(links);
  const [linkProblems, setLinkProblems] = useState<Record<number, string>>({});
  const [attachName, setAttachName] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const dirty =
    name !== system.name ||
    typeKey !== system.type_key ||
    description !== (system.description ?? "");
  const linksDirty = linksChanged(linkRows, links);

  const saveDetails = async () => {
    const cleaned = cleanLinks(linkRows);
    setLinkProblems(cleaned.problems);
    if (Object.keys(cleaned.problems).length > 0) return;
    setBusy(true);
    setError(null);
    try {
      if (dirty) {
        await api.updateSystem(system.id, {
          name: name.trim() || system.name,
          type_key: typeKey.trim().toLowerCase(),
          description: description.trim(),
        });
      }
      if (linksDirty) await api.putSystemLinks(system.id, cleaned.links);
      onSaved();
      onClose();
    } catch (e) {
      setError(String((e as Error).message ?? e));
    } finally {
      setBusy(false);
    }
  };

  const attach = async () => {
    const svc = attachName.trim();
    if (!svc) return;
    setBusy(true);
    setError(null);
    try {
      await api.attachSystemService(system.id, svc);
      setAttachName("");
      onSaved();
    } catch (e) {
      setError(String((e as Error).message ?? e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <EditDrawer title={`Edit system · ${system.name}`} width="medium" onClose={onClose} dirty={dirty || linksDirty}>
      <div style={{ display: "flex", flexDirection: "column", gap: 20 }}>
        {error && <div className="alert alert--error">{error}</div>}

        <section style={{ display: "flex", flexDirection: "column", gap: 10 }}>
          <div className="drawer__section-title">Details</div>
          <label style={{ display: "flex", flexDirection: "column", gap: 4, fontSize: 13 }}>
            Name
            <input className="svc-input" value={name} onChange={(e) => setName(e.target.value)} disabled={!canWrite} />
          </label>
          {/* Was a free-text key. type_key is stored verbatim and never
              checked against the catalog, so a near-miss ("RabbitMQ",
              "rabbit") silently matched no type and the system quietly
              got no starter checks or template. */}
          <SystemTypePicker label="Type" value={typeKey} onChange={setTypeKey} disabled={!canWrite} />
          <label style={{ display: "flex", flexDirection: "column", gap: 4, fontSize: 13 }}>
            Description
            <textarea
              className="svc-textarea"
              value={description}
              onChange={(e) => setDescription(e.target.value)}
              rows={3}
              placeholder="What this system is and who owns it"
              disabled={!canWrite}
            />
          </label>
          <div style={{ display: "flex", flexDirection: "column", gap: 4, fontSize: 13 }}>
            Links
            <span className="muted" style={{ fontSize: 12 }}>
              The runbook, the vendor console, support. They open from the Links button on the system.
              {memberLinkCount > 0 && <> The {memberLinkCount} link{memberLinkCount === 1 ? "" : "s"} of member services are edited on each service.</>}
            </span>
            <LinksEditor rows={linkRows} onChange={setLinkRows} problems={linkProblems} disabled={!canWrite} inputClass="svc-input" />
          </div>
          {canWrite && (
            <button
              className="btn primary"
              onClick={saveDetails}
              disabled={busy || !(dirty || linksDirty)}
              style={{ alignSelf: "flex-start" }}
            >
              {busy ? "Saving…" : "Save changes"}
            </button>
          )}
        </section>

        {canWrite && (
          <section style={{ display: "flex", flexDirection: "column", gap: 8 }}>
            <div className="drawer__section-title">Add member service</div>
            {attachable.length === 0 ? (
              <span className="muted" style={{ fontSize: 12 }}>Every service is already a member.</span>
            ) : (
              <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
                <div style={{ minWidth: 240, flex: 1 }}>
                  <SearchableSelect
                    value={attachName}
                    onChange={setAttachName}
                    options={attachable}
                    placeholder="Search services…"
                    allLabel="— select a service —"
                  />
                </div>
                <button className="btn primary" onClick={attach} disabled={busy || !attachName.trim()}>
                  Attach
                </button>
              </div>
            )}
          </section>
        )}

        <section style={{ display: "flex", flexDirection: "column", gap: 8 }}>
          <div className="drawer__section-title">Public status badge</div>
          <PublicBadgeControl
            kind="system"
            id={system.id}
            enabled={system.badge_public ?? false}
            canManage={canWrite}
            onChange={() => onSaved()}
          />
        </section>
      </div>
    </EditDrawer>
  );
}
