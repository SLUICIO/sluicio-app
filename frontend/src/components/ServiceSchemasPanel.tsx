// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// ServiceSchemasPanel: the schemas a service receives, sends and handles.
// Some are set by hand, some are seen in its telemetry, and each says
// which. Editing changes only the ones set by hand: several in each
// direction, picked from the catalogue.

import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../api/client";
import SearchableSelect from "./SearchableSelect";
import type { Schema, SchemaDirection, ServiceSchemaLink } from "../api/types";
import { describeLink } from "../lib/schemaLinks";

const ROWS: { direction: SchemaDirection; label: string }[] = [
  { direction: "in", label: "In" },
  { direction: "out", label: "Out" },
  { direction: "handles", label: "Handles" },
];

interface Props {
  schemas: ServiceSchemaLink[];
  onSave: (next: { in_schema_ids: string[]; out_schema_ids: string[] }) => Promise<void>;
  title?: string;
}

const label = (s: { name: string; version?: string }) => (s.version ? `${s.name} ${s.version}` : s.name);

export default function ServiceSchemasPanel({ schemas, onSave, title = "Schemas" }: Props) {
  const [editing, setEditing] = useState(false);

  return (
    <section
      className="rounded-lg border bg-surface-2 p-4"
      style={{ borderColor: "var(--border)" }}
    >
      <div className="flex items-center justify-between mb-3">
        <div>
          <h2 className="text-base font-semibold">{title}</h2>
          <p className="text-xs text-muted">
            Data shapes this service consumes (In) and produces (Out), from{" "}
            <Link to="/schemas" className="hover:underline" style={{ color: "var(--primary)" }}>
              the schema catalogue
            </Link>
            .
          </p>
        </div>
        {!editing && (
          <button type="button" className="btn btn--link" onClick={() => setEditing(true)}>
            ✎ Edit
          </button>
        )}
      </div>

      {editing ? (
        <SchemasEditor
          schemas={schemas}
          onCancel={() => setEditing(false)}
          onSave={async (next) => {
            await onSave(next);
            setEditing(false);
          }}
        />
      ) : (
        // One row per direction, Key / Value columns, to match the
        // metadata table it sits next to on the rail.
        <table className="table">
          <thead>
            <tr>
              <th style={{ width: "25%" }}>Key</th>
              <th>Value</th>
            </tr>
          </thead>
          <tbody>
            {ROWS.map(({ direction, label: name }) => {
              const links = schemas.filter((s) => s.direction === direction);
              // "Handles" comes only from telemetry: no empty row for it.
              if (direction === "handles" && links.length === 0) return null;
              return (
                <tr key={direction}>
                  <td style={{ verticalAlign: "top" }}>{name}</td>
                  <td style={{ wordBreak: "break-word" }}>
                    {links.length === 0 ? (
                      <span className="muted">-</span>
                    ) : (
                      <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
                        {links.map((l) => (
                          <div key={l.schema_id}>
                            <Link to={`/schemas?q=${encodeURIComponent(l.name)}`} style={{ color: "var(--primary)" }}>
                              {label(l)} {l.format && <span className="muted">· {l.format}</span>}
                            </Link>
                            <div className="muted" style={{ fontSize: 12 }}>
                              {describeLink(l)}
                            </div>
                          </div>
                        ))}
                      </div>
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
    </section>
  );
}

// ── edit mode ───────────────────────────────────────────────────────────
function SchemasEditor({
  schemas,
  onCancel,
  onSave,
}: {
  schemas: ServiceSchemaLink[];
  onCancel: () => void;
  onSave: Props["onSave"];
}) {
  const setByHand = (d: SchemaDirection) => schemas.filter((s) => s.manual && s.direction === d).map((s) => s.schema_id);
  const [catalog, setCatalog] = useState<Pick<Schema, "id" | "name" | "version">[]>(
    schemas.map((s) => ({ id: s.schema_id, name: s.name, version: s.version ?? "" })),
  );
  const [loadErr, setLoadErr] = useState<string | null>(null);
  const [inIds, setInIds] = useState<string[]>(() => setByHand("in"));
  const [outIds, setOutIds] = useState<string[]>(() => setByHand("out"));
  const [saving, setSaving] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  useEffect(() => {
    api
      .listSchemaNames()
      .then((r) => setCatalog(r.schemas ?? []))
      .catch((e) => setLoadErr(String(e.message ?? e)));
  }, []);

  const labelFor = (id: string) => {
    const s = catalog.find((x) => x.id === id);
    return s ? label(s) : id;
  };

  const submit = async () => {
    setErr(null);
    setSaving(true);
    try {
      await onSave({ in_schema_ids: inIds, out_schema_ids: outIds });
    } catch (e) {
      setErr(String((e as Error).message ?? e));
      setSaving(false);
    }
  };

  const picker = (name: string, ids: string[], set: (ids: string[]) => void) => (
    <div className="flex flex-col gap-1">
      <span className="text-sm font-medium">{name}</span>
      <span style={{ display: "inline-flex", flexWrap: "wrap", gap: 4, alignItems: "center" }}>
        {ids.map((id) => (
          <span key={id} className="pill" style={{ display: "inline-flex", gap: 4, alignItems: "center" }}>
            {labelFor(id)}
            <button
              type="button"
              className="btn btn--sm"
              style={{ padding: "0 4px", lineHeight: 1 }}
              aria-label={`Remove ${labelFor(id)} from ${name}`}
              onClick={() => set(ids.filter((x) => x !== id))}
            >
              ×
            </button>
          </span>
        ))}
        <SearchableSelect
          value=""
          onChange={(id) => id && set([...ids, id])}
          options={catalog.map((s) => s.id).filter((id) => !ids.includes(id))}
          labelFor={labelFor}
          withoutAll
          allLabel={ids.length > 0 ? "Add another…" : "Pick a schema…"}
          placeholder="Filter schemas…"
        />
      </span>
    </div>
  );

  return (
    <div className="flex flex-col gap-3">
      {loadErr && <div className="alert alert--error">Couldn't load catalogue: {loadErr}</div>}
      {err && <div className="alert alert--error">{err}</div>}
      {picker("In", inIds, setInIds)}
      {picker("Out", outIds, setOutIds)}
      {schemas.some((s) => s.observed) && (
        <p className="text-xs text-muted">Schemas seen in the telemetry stay on the list whatever you set here.</p>
      )}
      <div className="flex items-center justify-end gap-2">
        <button type="button" className="btn" onClick={onCancel} disabled={saving}>
          Cancel
        </button>
        <button type="button" className="btn btn--primary" onClick={submit} disabled={saving}>
          {saving ? "Saving…" : "Save"}
        </button>
      </div>
    </div>
  );
}
