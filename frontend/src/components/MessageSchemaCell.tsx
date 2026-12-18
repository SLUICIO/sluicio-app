// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The schema cell of a message list: the first schema the message carried,
// and "+N" when it carried others on its way. Each links to the catalogue.

import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import type { MessageSchemas, SpanSchema } from "../api/types";
import { describeUses, schemaHref } from "../lib/messageSchemas";
import { DIRECTION_VERB } from "../lib/schemaLinks";
import CellMore from "./CellMore";
import { KVTable } from "./primitives";

function SchemaName({ schema, title, className }: { schema: { id?: string; name: string }; title?: string; className?: string }): ReactNode {
  if (!schema.id) {
    return (
      <span className={className} title={[title, "not in the catalogue"].filter(Boolean).join(" · ")}>
        {schema.name}
      </span>
    );
  }
  return (
    <Link
      to={schemaHref(schema.name)}
      className={`${className ?? ""} hover:underline`}
      style={{ color: "var(--primary)" }}
      title={title}
      onClick={(e) => e.stopPropagation()}
    >
      {schema.name}
    </Link>
  );
}

export default function MessageSchemaCell({ schemas, loading }: { schemas?: MessageSchemas; loading: boolean }) {
  if (loading) {
    return (
      <span className="truncate text-xs text-muted" title="Reading schemas">
        …
      </span>
    );
  }
  const list = schemas?.schemas ?? [];
  if (list.length === 0) {
    return (
      <span className="truncate text-xs text-muted" title="No schema in this message's telemetry">
        –
      </span>
    );
  }
  const others = list.length - 1 + (schemas?.more ?? 0);
  return (
    <span className="flex min-w-0 items-center gap-1">
      <SchemaName schema={list[0]} title={`${list[0].name}: ${describeUses(list[0])}`} className="truncate text-xs" />
      {others > 0 && (
        <CellMore count={others} title={`${others} more schema${others === 1 ? "" : "s"} in this message`} label="Schemas of this message">
          <ul style={{ listStyle: "none", margin: 0, padding: 0, display: "grid", gridTemplateColumns: "minmax(0, 1fr)", gap: 6 }}>
            {list.map((s) => (
              <li key={s.id ?? s.name} style={{ padding: "4px 6px", borderRadius: 6 }} className="hover:bg-surface-3">
                <SchemaName schema={s} className="block truncate text-xs" />
                {s.services.map((u) => (
                  <div key={`${u.service} ${u.direction}`} className="truncate text-xs text-muted">
                    {u.service} {DIRECTION_VERB[u.direction]}
                  </div>
                ))}
              </li>
            ))}
            {schemas?.more ? <li className="px-1.5 text-xs text-muted">and {schemas.more} more</li> : null}
          </ul>
        </CellMore>
      )}
    </span>
  );
}

/** What a step did with which schema, in its details. */
export function SpanSchemaInfo({ schema }: { schema?: SpanSchema }) {
  if (!schema) return null;
  return (
    <div className="mb-3">
      <div className="kv__section">Schema</div>
      <KVTable
        rows={[
          {
            rowKey: "schema",
            k: DIRECTION_VERB[schema.direction],
            v: (
              <>
                <SchemaName schema={schema} />
                {schema.value !== schema.name && <span className="text-muted"> · sent as {schema.value}</span>}
              </>
            ),
            copyValue: schema.name,
          },
        ]}
      />
    </div>
  );
}
