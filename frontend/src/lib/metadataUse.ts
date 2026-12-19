// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// How a metadata field is used: which integrations have which value, and
// which have none. Read from the metadata graph, which already holds only
// the integrations the person may see.

import type { MetadataField, MetaGraphResponse } from "../api/types";

export interface UsedBy {
  id: string;
  name: string;
}

export interface FieldValue {
  value: string;
  integrations: UsedBy[];
}

export interface FieldUse {
  // The options of a select field in their own order, also those nobody
  // uses; anything else by how common it is.
  values: FieldValue[];
  unset: UsedBy[];
}

const byName = (a: UsedBy, b: UsedBy) => a.name.localeCompare(b.name);

export function fieldUse(graph: MetaGraphResponse, field: Pick<MetadataField, "key" | "type" | "options">): FieldUse {
  const all = new Map<string, UsedBy>();
  const valueOf = new Map<string, string>(); // value node → value
  for (const n of graph.nodes) {
    if (n.kind === "integration" && n.integration_id) all.set(n.id, { id: n.integration_id, name: n.label });
    if (n.kind === "value" && n.field === field.key) valueOf.set(n.id, n.value ?? n.label);
  }

  const listed = field.type === "select" ? field.options ?? [] : field.type === "boolean" ? ["true", "false"] : [];
  const users = new Map<string, UsedBy[]>(listed.map((v) => [v, []]));
  const unset = new Map(all);
  for (const e of graph.edges) {
    const value = valueOf.get(e.target);
    const integration = all.get(e.source);
    if (value === undefined || !integration) continue;
    users.set(value, [...(users.get(value) ?? []), integration]);
    unset.delete(e.source);
  }

  const place = (v: string) => (listed.includes(v) ? listed.indexOf(v) : listed.length);
  return {
    values: [...users]
      .map(([value, integrations]) => ({ value, integrations: integrations.sort(byName) }))
      .sort(
        (a, b) =>
          place(a.value) - place(b.value) ||
          b.integrations.length - a.integrations.length ||
          a.value.localeCompare(b.value, undefined, { numeric: true }),
      ),
    unset: [...unset.values()].sort(byName),
  };
}

/** A value as people read it. */
export function valueLabel(type: MetadataField["type"], value: string): string {
  if (type !== "boolean") return value;
  return value === "true" ? "Yes" : value === "false" ? "No" : value;
}
