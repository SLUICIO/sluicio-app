// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { describe, expect, it } from "vitest";
import type { MetaGraphResponse } from "../api/types";
import { fieldUse, valueLabel } from "./metadataUse";

// Integration name → its values by field key.
function graph(integrations: Record<string, Record<string, string>>): MetaGraphResponse {
  const g: MetaGraphResponse = { nodes: [], edges: [], fields: [] };
  for (const [name, values] of Object.entries(integrations)) {
    g.nodes.push({ id: `int:${name}`, kind: "integration", label: name, integration_id: name });
    for (const [field, value] of Object.entries(values)) {
      const id = `val:${field}=${value}`;
      if (!g.nodes.some((n) => n.id === id)) g.nodes.push({ id, kind: "value", label: value, value, field });
      g.edges.push({ source: `int:${name}`, target: id });
    }
  }
  return g;
}

const summary = (u: ReturnType<typeof fieldUse>) => ({
  values: Object.fromEntries(u.values.map((v) => [v.value, v.integrations.map((i) => i.name)])),
  order: u.values.map((v) => v.value),
  unset: u.unset.map((i) => i.name),
});

describe("fieldUse", () => {
  it("lists a select field's options in their order, unused ones included", () => {
    const g = graph({ Orders: { level: "P3" }, Invoices: { level: "P1" }, Archive: { level: "P3" }, Stock: {} });
    expect(summary(fieldUse(g, { key: "level", type: "select", options: ["P1", "P2", "P3"] }))).toEqual({
      values: { P1: ["Invoices"], P2: [], P3: ["Archive", "Orders"] },
      order: ["P1", "P2", "P3"],
      unset: ["Stock"],
    });
  });

  it("keeps a value that is no longer an option, after the options", () => {
    const g = graph({ Orders: { level: "Gold" } });
    expect(summary(fieldUse(g, { key: "level", type: "select", options: ["P1"] })).order).toEqual(["P1", "Gold"]);
  });

  it("puts the most common text value first", () => {
    const g = graph({ A: { country: "Finland" }, B: { country: "Sweden" }, C: { country: "Sweden" } });
    expect(summary(fieldUse(g, { key: "country", type: "text" })).order).toEqual(["Sweden", "Finland"]);
  });

  it("does not count another field's values", () => {
    const g = graph({ Orders: { country: "P1" } });
    expect(summary(fieldUse(g, { key: "level", type: "text" }))).toEqual({ values: {}, order: [], unset: ["Orders"] });
  });
});

describe("valueLabel", () => {
  it("reads a boolean as yes or no, and leaves the rest", () => {
    expect([valueLabel("boolean", "true"), valueLabel("boolean", "false"), valueLabel("text", "true")]).toEqual(["Yes", "No", "true"]);
  });
});
