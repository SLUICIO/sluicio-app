// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { describe, expect, it } from "vitest";
import type { SchemaRegistry } from "../api/types";
import { intervalLabel, needsSecret, registryForm, registryProblems, registryWire, syncSummary } from "./schemaRegistries";

const saved = {
  id: "1", name: "Contracts", source: "api", url: "https://registry.example/a", auth: "bearer", secret_set: true,
  groups: ["shop"], allowed_hosts: [], interval_minutes: 60, document_set: false, schemas: 0, removed: 0, syncing: false,
} as SchemaRegistry;

describe("the registry form", () => {
  it("keeps the stored key on the same server and asks for it on another", () => {
    const form = registryForm(saved);
    expect(registryProblems(form, saved)).toEqual({});
    expect(registryWire(form)).not.toHaveProperty("secret");
    expect(needsSecret({ ...form, url: "https://registry.example/b" }, saved)).toBe(false);
    expect(registryProblems({ ...form, url: "https://elsewhere.example/a" }, saved).secret).toMatch(/another server/);
  });
  it("says what is missing", () => {
    expect(Object.keys(registryProblems(registryForm(null), null))).toEqual(["name", "url"]);
    expect(Object.keys(registryProblems({ ...registryForm(null), source: "upload" }, null))).toEqual(["name", "document"]);
    expect(Object.keys(registryProblems({ ...registryForm(null), name: "x", url: "http://r", auth: "header" }, null))).toEqual(["auth_header", "secret"]);
  });
  it("sends only what the way of reading uses", () => {
    const form = { ...registryForm(saved), source: "upload" as const, document: "{}", secret: "typed" };
    expect(registryWire(form)).toMatchObject({ url: "", auth: "none", document: "{}" });
    expect(registryWire(form)).not.toHaveProperty("secret");
  });
});

it("puts a sync in words", () => {
  const result = (added: number, changed: number, removed: number) =>
    syncSummary({ ...saved, last_result: { schemas: 1, added, changed, removed, collisions: [], collision_count: 0, problems: [], problem_count: 0 } });
  expect(result(2, 0, 1)).toBe("2 added, 1 removed");
  expect(result(0, 0, 0)).toBe("nothing changed");
  expect([15, 60, 360, 1440].map(intervalLabel)).toEqual(["Every 15 minutes", "Every hour", "Every 6 hours", "Once a day"]);
});
