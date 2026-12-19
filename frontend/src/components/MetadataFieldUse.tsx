// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Which integrations have which value of a metadata field: the most common
// values in the table of fields, and all of them, with the integrations
// behind each, in a drawer.

import { Link } from "react-router-dom";
import type { MetadataField } from "../api/types";
import { valueLabel, type FieldUse, type UsedBy } from "../lib/metadataUse";
import { serializeFilters, type FilterOperator } from "./integrations/IntegrationFilterBar";
import { EditDrawer } from "./primitives";

const SHOWN = 3;

/** The values in use and how many integrations have each. */
export function MetadataValuesCell({ field, use, onOpen }: { field: MetadataField; use: FieldUse | null; onOpen: () => void }) {
  // Services and systems hold their values themselves; only integrations
  // are counted here.
  if (!field.applies_to_integration || !use) return <span className="muted">—</span>;
  const used = use.values.filter((v) => v.integrations.length > 0);
  if (used.length === 0) {
    return (
      <button type="button" className="btn btn--link" style={{ padding: 0 }} onClick={onOpen} aria-label={`Values of ${field.label}`}>
        Not used yet
      </button>
    );
  }
  return (
    <button
      type="button"
      onClick={onOpen}
      aria-label={`Values of ${field.label}`}
      title="Show which integrations have which value"
      className="badge-row"
      style={{ background: "none", border: "none", padding: 0, cursor: "pointer", textAlign: "left" }}
    >
      {used.slice(0, SHOWN).map((v) => (
        <span key={v.value} className="badge" style={{ maxWidth: 180, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
          {valueLabel(field.type, v.value)} <span className="muted">{v.integrations.length}</span>
        </span>
      ))}
      {used.length > SHOWN && <span className="muted" style={{ fontSize: 12 }}>+{used.length - SHOWN}</span>}
    </button>
  );
}

/** Where the integrations with one value, or with none, are listed. */
function listLink(field: MetadataField, value: string | null): string {
  const op: FilterOperator =
    value === null ? "is_empty" : field.type === "boolean" ? (value === "true" ? "is_true" : "is_false") : field.type === "number" ? "eq" : "equals";
  const filter = serializeFilters([{ id: "", field: `meta:${field.key}`, op, value: op === "equals" || op === "eq" ? value! : "" }]);
  return `/integrations?filter=${encodeURIComponent(filter)}`;
}

export function MetadataFieldUseDrawer({ field, use, onClose }: { field: MetadataField; use: FieldUse; onClose: () => void }) {
  const group = (title: string, value: string | null, integrations: UsedBy[]) => (
    <section key={value === null ? "unset" : `=${value}`} className="rounded-lg border bg-surface-2" aria-label={title}>
      <div className="border-b border-border px-4 py-3" style={{ display: "flex", gap: 8, alignItems: "baseline" }}>
        <h3 style={{ fontSize: 14, fontWeight: 600, margin: 0, overflowWrap: "anywhere" }}>{title}</h3>
        <span className="muted" style={{ fontSize: 12.5 }}>{integrations.length}</span>
        <span style={{ flex: 1 }} />
        {integrations.length > 0 && (
          <Link to={listLink(field, value)} style={{ fontSize: 12.5, flexShrink: 0 }}>
            Show in the list
          </Link>
        )}
      </div>
      <div className="px-4 py-3" style={{ display: "flex", flexDirection: "column", gap: 6, fontSize: 13 }}>
        {integrations.length === 0 ? (
          <span className="muted">No integration has this value.</span>
        ) : (
          integrations.map((i) => (
            <Link key={i.id} to={`/integrations/${i.id}`} style={{ overflowWrap: "anywhere" }}>
              {i.name}
            </Link>
          ))
        )}
      </div>
    </section>
  );
  return (
    <EditDrawer title={`Values · ${field.label}`} width="medium" onClose={onClose}>
      <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
        <p className="muted" style={{ margin: 0, fontSize: 13 }}>Which integrations have which value, in every environment.</p>
        {use.values.map((v) => group(valueLabel(field.type, v.value), v.value, v.integrations))}
        {use.unset.length > 0 && group("No value", null, use.unset)}
        {use.values.length === 0 && use.unset.length === 0 && <div className="placeholder">There are no integrations yet.</div>}
      </div>
    </EditDrawer>
  );
}
