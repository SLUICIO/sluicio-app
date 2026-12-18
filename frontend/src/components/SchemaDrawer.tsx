// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// SchemaDrawer shows one schema beside the page it was opened from: what it
// is, which services use it, where it is kept, and its content.

import { useCallback, useEffect, useState, type ReactNode } from "react";
import { Link, useLocation } from "react-router-dom";
import { api } from "../api/client";
import type { Schema, SchemaUsage } from "../api/types";
import { formatRelative } from "../lib/format";
import { DIRECTION_VERB, SCHEMA_DIRECTIONS, describeLink, schemaLabel } from "../lib/schemaLinks";
import { SchemaViewerContext, type SchemaToOpen } from "../lib/schemaViewer";
import { ContentView } from "./ContentViewerDrawer";
import { EditDrawer } from "./primitives";

/** Around the pages: draws the drawer, and gives them the way to open it. */
export function SchemaViewerProvider({ children }: { children: ReactNode }) {
  const [shown, setShown] = useState<SchemaToOpen | null>(null);
  const { pathname } = useLocation();
  const close = useCallback(() => setShown(null), []);
  // It belongs to the page it was opened on.
  useEffect(close, [pathname, close]);
  return (
    <SchemaViewerContext.Provider value={setShown}>
      {children}
      {shown && <SchemaDrawer key={shown.id} schema={shown} onClose={close} />}
    </SchemaViewerContext.Provider>
  );
}

function SchemaDrawer({ schema, onClose }: { schema: SchemaToOpen; onClose: () => void }) {
  const [read, setRead] = useState<{ schema: Schema; usage: SchemaUsage[] } | null>(null);
  const [error, setError] = useState<string | null>(null);
  const { pathname } = useLocation();

  useEffect(() => {
    let current = true;
    api
      .getSchema(schema.id)
      .then((r) => current && setRead({ schema: r.schema, usage: r.usage ?? [] }))
      .catch((e) => current && setError(String(e.message ?? e)));
    return () => {
      current = false;
    };
  }, [schema.id]);

  // Opened over a message, Escape closes this and leaves the message open:
  // caught before the listeners on the document.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      e.stopPropagation();
      onClose();
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [onClose]);

  const s = read?.schema;
  return (
    <EditDrawer title={schemaLabel(s ?? schema)} width="wide" onClose={onClose}>
      {error && <div className="alert alert--error">Could not read the schema: {error}</div>}
      {!s && !error && <div className="placeholder">Loading…</div>}
      {s && (
        <ContentView
          content={s.content || ""}
          format={s.format}
          empty={s.origin === "discovered" ? "The telemetry names this schema. Nobody has added its content yet." : undefined}
          about={
            <>
              {s.description && <div style={{ fontSize: 13 }}>{s.description}</div>}
              {s.registry && <RegistryDetails schema={s} />}
              {read.usage.length > 0 && <SchemaServiceChips usage={read.usage} />}
              {pathname !== "/schemas" && (
                <Link to={`/schemas?q=${encodeURIComponent(s.name)}`} style={{ fontSize: 13, color: "var(--primary)" }}>
                  Show in the schema catalogue
                </Link>
              )}
            </>
          }
        />
      )}
    </EditDrawer>
  );
}

// RegistryDetails says where in which registry a schema comes from, and
// what the registry says about it, above its body.
function RegistryDetails({ schema }: { schema: Schema }) {
  const r = schema.registry!;
  const labels = Object.entries(schema.labels ?? {});
  const links = [
    r.url && { href: r.url, text: "In the registry" },
    schema.documentation_url && { href: schema.documentation_url, text: "Documentation" },
  ].filter((l): l is { href: string; text: string } => Boolean(l));
  return (
    <div style={{ fontSize: 13, display: "flex", flexDirection: "column", gap: 6 }}>
      <div>
        {r.name ?? "A registry that is no longer connected"} · {r.group} · <span className="mono">{r.schema}</span>
        {r.format && <span className="muted"> · {r.format}</span>}
        {r.modified_at && <span className="muted"> · changed {formatRelative(r.modified_at)}</span>}
      </div>
      {schema.removed_at && (
        <div style={{ color: "var(--warn-ink)" }}>
          No longer in the registry since {formatRelative(schema.removed_at)}. It stays until somebody deletes it.
        </div>
      )}
      {links.length > 0 && (
        <div style={{ display: "flex", gap: 14 }}>
          {links.map((l) => (
            <a key={l.text} href={l.href} target="_blank" rel="noreferrer">
              {l.text}
            </a>
          ))}
        </div>
      )}
      {labels.length > 0 && (
        <div style={{ display: "flex", flexWrap: "wrap", gap: 4 }}>
          {labels.map(([k, v]) => (
            <span key={k} className="badge">
              {v ? `${k}: ${v}` : k}
            </span>
          ))}
        </div>
      )}
    </div>
  );
}

/** The services that use a schema, receivers first. */
export function SchemaServiceChips({ usage }: { usage: SchemaUsage[] }) {
  return (
    <div style={{ display: "flex", flexWrap: "wrap", gap: 4 }}>
      {SCHEMA_DIRECTIONS.flatMap((d) => usage.filter((u) => u.direction === d)).map((u) => (
        <ServiceChip key={`${u.service_name}|${u.direction}`} usage={u} />
      ))}
    </div>
  );
}

// ServiceChip renders one (service, direction) link as a colored chip:
// green for "in" (this service consumes the schema), blue for "out" (this
// service produces it), neutral for one it handles without the span saying
// which. The title says who says so: a person, the telemetry or both.
const CHIP_TINT: Record<SchemaUsage["direction"], string> = {
  in: "var(--ok)",
  out: "var(--primary)",
  handles: "var(--muted)",
};

function ServiceChip({ usage }: { usage: SchemaUsage }) {
  const tint = CHIP_TINT[usage.direction];
  return (
    <Link
      to={`/services/${encodeURIComponent(usage.service_name)}`}
      className="badge"
      title={`${usage.service_name} ${DIRECTION_VERB[usage.direction]} it. ${describeLink(usage)}`}
      style={{
        textDecoration: "none",
        display: "inline-flex",
        alignItems: "center",
        gap: 4,
        background: `color-mix(in oklab, ${tint} 18%, transparent)`,
        borderColor: `color-mix(in oklab, ${tint} 30%, transparent)`,
      }}
    >
      <span style={{ fontSize: 10, fontWeight: 600, textTransform: "uppercase", letterSpacing: 0.4 }}>
        {usage.direction}
      </span>
      <span className="mono">{usage.service_name}</span>
    </Link>
  );
}
