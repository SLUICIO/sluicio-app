// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// IntegrationSchemas: what each service of an integration receives and
// sends, beside the flow that draws the same thing. The flow has room for
// names; here are the versions, who is on the other end, and how Sluicio
// knows.

import { Link } from "react-router-dom";
import type { FlowSchemaRef, SchemaDirection } from "../api/types";
import { otherEnd, schemaLabel } from "../lib/schemaLinks";
import SchemaLink from "./SchemaLink";

const COLUMNS: { direction: SchemaDirection; title: string; other: string }[] = [
  { direction: "in", title: "In", other: "from" },
  { direction: "out", title: "Out", other: "to" },
  { direction: "handles", title: "Handles", other: "" },
];

interface Props {
  // In the order the flow draws them.
  services: string[];
  schemas: Record<string, FlowSchemaRef[]>;
}

const source = (s: FlowSchemaRef) =>
  [how(s), s.registry && `kept by ${s.registry}`, s.removed && "no longer in the registry"].filter(Boolean).join(" · ");

const how = (s: FlowSchemaRef) =>
  s.manual && s.observed ? "set by hand, seen in telemetry" : s.observed ? "seen in telemetry" : "set by hand";

export default function IntegrationSchemas({ services, schemas }: Props) {
  const rows = services.filter((s) => schemas[s]?.length);
  if (rows.length === 0) return null;
  const columns = COLUMNS.filter((c) => c.direction !== "handles" || rows.some((r) => schemas[r].some((s) => s.direction === "handles")));
  return (
    <section
      className="overflow-hidden rounded-lg border bg-surface-2"
      style={{ borderColor: "var(--border)" }}
      data-testid="integration-schemas"
    >
      <div className="border-b border-border px-4 py-3">
        <h2 className="text-base font-semibold">Schemas</h2>
        <p className="text-xs text-muted">What each service receives (In) and sends (Out).</p>
      </div>
      <table className="table">
        <thead>
          <tr>
            <th>Service</th>
            {columns.map((c) => (
              <th key={c.direction}>{c.title}</th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((service) => (
            <tr key={service}>
              <td style={{ verticalAlign: "top" }}>
                <Link to={`/services/${encodeURIComponent(service)}`}>{service}</Link>
              </td>
              {columns.map((c) => {
                const list = schemas[service].filter((s) => s.direction === c.direction);
                return (
                  <td key={c.direction} style={{ verticalAlign: "top", wordBreak: "break-word" }}>
                    {list.length === 0 ? (
                      <span className="muted">-</span>
                    ) : (
                      <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
                        {list.map((s) => {
                          const others = c.other ? otherEnd(schemas, service, s) : [];
                          return (
                            <div key={s.schema_id}>
                              <SchemaLink schema={{ id: s.schema_id, name: s.name, version: s.version }}>
                                {schemaLabel(s)} {s.format && <span className="muted">· {s.format}</span>}
                              </SchemaLink>
                              <div className="muted" style={{ fontSize: 12 }}>
                                {[others.length > 0 && `${c.other} ${others.join(", ")}`, source(s)].filter(Boolean).join(" · ")}
                              </div>
                            </div>
                          );
                        })}
                      </div>
                    )}
                  </td>
                );
              })}
            </tr>
          ))}
        </tbody>
      </table>
    </section>
  );
}
