// SPDX-License-Identifier: Apache-2.0
//
// Schemas from telemetry (issue #52): an admin names the span attribute
// that carries a message's type, and the schema appears in the catalogue
// with the service that sends it. A deleted one stays away until it is
// brought back. Where a trace stops and the schema turns up in another
// service, the topology assumes a dependency that a person answers (#53).
//
// The setting is the organization's, so what was there is put back.
import crypto from "node:crypto";
import { test, expect } from "@playwright/test";
import { logIn } from "./fixtures";
import { encodeTraceExport } from "./otlp";

const INGEST = process.env.E2E_INGEST_URL || "http://localhost:4318";

// Both change that one setting, so never at the same time.
test.describe.configure({ mode: "serial" });

// What the setting is, without what it reports.
const setting = (s: { attributes?: unknown; aliases?: unknown; assume_within_hours?: number }) => ({
  attributes: s.attributes ?? [],
  aliases: s.aliases ?? {},
  assume_within_hours: s.assume_within_hours,
});

test("a message type in the telemetry becomes a schema", async ({ page, request }) => {
  test.setTimeout(180_000); // the catalogue and the job each run on a timer
  const run = Date.now().toString(36);
  const service = `e2e-schema-${run}`;
  const key = `e2e.${run}.type`;
  const type = `order.created.${run}`;
  const resp = await request.post(`${INGEST}/v1/traces`, {
    headers: { "Content-Type": "application/x-protobuf" },
    data: encodeTraceExport(service, [
      { name: "publish", kind: "producer", attrs: { [key]: type } },
      { name: "SELECT", kind: "client", attrs: { [key]: `not-a-message-${run}` } },
    ]),
  });
  expect(resp.ok(), `ingest: ${resp.status()}`).toBeTruthy();

  await logIn(page);
  const api = page.request;
  const before = await (await api.get("/api/v1/settings/schema-discovery")).json();
  // A schema's services are the catalogued ones, so wait for the service.
  await expect
    .poll(async () => (await (await api.get("/api/v1/services?range=1h")).text()).includes(service), { timeout: 60_000 })
    .toBeTruthy();

  try {
    await page.goto("/settings?tab=system&sub=schemas");
    const settings = page.getByTestId("schema-discovery-settings");
    await settings.getByRole("button", { name: "Add an attribute" }).click();
    const row = settings.getByTestId("schema-attribute-row").last();
    await row.getByText(/^(Pick an attribute…|cloudevents\.event_type)$/).click();
    // Enter takes the first entry: the key when the telemetry's keys have
    // loaded by now, or the offer to use what was typed.
    await page.getByPlaceholder("Type an attribute key…").fill(key);
    await page.getByPlaceholder("Type an attribute key…").press("Enter");
    await expect(row.getByRole("button", { name: `Remove ${key}` })).toBeVisible();

    await settings.getByRole("button", { name: "Show what it finds" }).click();
    const preview = page.getByTestId("schema-preview");
    await expect(preview.getByText(type)).toBeVisible();
    await expect(preview.getByText(`not-a-message-${run}`)).toHaveCount(0);
    await settings.getByRole("button", { name: "Save", exact: true }).click();
    await expect(settings.getByText(/^Saved\./)).toBeVisible();

    await expect
      .poll(async () => (await (await api.get(`/api/v1/schemas?q=${type}`)).json()).schemas.length, { timeout: 60_000 })
      .toBe(1);
    await page.getByRole("link", { name: "Schemas", exact: true }).first().click();
    await page.getByLabel("Filter schemas").fill(type);
    const schema = page.getByRole("row").filter({ hasText: type });
    await expect(schema).toContainText(key);
    await expect(schema.getByRole("link", { name: service })).toHaveAttribute("title", /sends it/);

    page.once("dialog", (d) => d.accept());
    await schema.getByRole("button", { name: "Delete" }).click();
    await expect(schema).toHaveCount(0);

    await page.goto("/settings?tab=system&sub=schemas");
    await page.getByRole("button", { name: `Bring back ${type}` }).click();
    await expect
      .poll(async () => (await (await api.get(`/api/v1/schemas?q=${type}`)).json()).schemas.length, { timeout: 60_000 })
      .toBe(1);
  } finally {
    await api.put("/api/v1/settings/schema-discovery", { data: setting(before) });
  }
});

test("a trace that stops leaves a dependency to confirm", async ({ page, request }) => {
  test.setTimeout(180_000);
  const run = Date.now().toString(36);
  const [planner, gateway, tester] = [`e2e-plan-${run}`, `e2e-gate-${run}`, `e2e-tester-${run}`];
  const key = `e2e.${run}.type`;
  const [planned, booked] = [`planned.${run}`, `booked.${run}`];
  const queue = { "messaging.destination.name": `booked-${run}` };
  const send = async (service: string, env: string, spans: Parameters<typeof encodeTraceExport>[1]) => {
    const resp = await request.post(`${INGEST}/v1/traces`, {
      headers: { "Content-Type": "application/x-protobuf" },
      data: encodeTraceExport(service, spans, { "deployment.environment.name": env }),
    });
    expect(resp.ok(), `ingest: ${resp.status()}`).toBeTruthy();
  };
  const traceId = crypto.randomBytes(16).toString("hex");
  const root = crypto.randomBytes(8).toString("hex");
  const at = Date.now();
  await send(planner, "production", [
    { name: "planned process", kind: "consumer", traceId, spanId: root, atMs: at - 4000, attrs: { [key]: planned } },
    { name: "booked publish", kind: "producer", traceId, parentSpanId: root, atMs: at - 3000, attrs: { [key]: booked, ...queue } },
  ]);
  // The same schema in a trace of its own, in production and in test.
  await send(gateway, "production", [{ name: "booked process", kind: "consumer", atMs: at - 1000, attrs: { [key]: booked, ...queue } }]);
  await send(tester, "test", [{ name: "booked process", kind: "consumer", atMs: at - 1000, attrs: { [key]: booked, ...queue } }]);

  await logIn(page);
  const api = page.request;
  const before = await (await api.get("/api/v1/settings/schema-discovery")).json();
  for (const service of [planner, gateway, tester]) {
    await expect
      .poll(async () => (await (await api.get("/api/v1/services?range=1h")).text()).includes(service), { timeout: 60_000 })
      .toBeTruthy();
  }

  try {
    const saved = await api.put("/api/v1/settings/schema-discovery", {
      data: { attributes: [...(before.attributes ?? []), { key, kinds: ["consumer", "producer"] }], aliases: before.aliases ?? {} },
    });
    expect(saved.ok(), await saved.text()).toBeTruthy();
    const topology = async (query = "") => (await api.get(`/api/v1/schema-topology?range=24h${query}`)).json();
    await expect
      .poll(async () => (await topology()).dependencies.filter((d: { source: string }) => d.source === planner).length, { timeout: 90_000 })
      .toBe(1);
    const found = await topology();
    const id = found.schemas.find((s: { name: string }) => s.name === booked).id;
    expect(found.steps.filter((s: { service: string }) => s.service === planner)).toMatchObject([{ to_schema_id: id, count: 1 }]);
    // Test and production are never joined, and one environment is one.
    expect(found.dependencies.filter((d: { target: string }) => d.target === tester)).toEqual([]);
    expect((await topology("&env=test")).dependencies.filter((d: { source: string }) => d.source === planner)).toEqual([]);

    await page.goto(`/topology?view=schemas&schema=${id}`);
    const card = page.getByTestId("schema-dependency").filter({ hasText: planner });
    await expect(card).toContainText("Assumed");
    await expect(card).toContainText("No trace joins them");
    await card.getByRole("button", { name: `Confirm: ${planner} to ${gateway}` }).click();
    await expect(card).toContainText("Confirmed");
    // Confirmed, it belongs in the service topology too.
    const edges = (await (await api.get("/api/v1/topology?range=1h")).json()).edges as { source: string; target: string; kind?: string }[];
    expect(edges.filter((e) => e.source === planner)).toMatchObject([{ target: gateway, kind: "confirmed" }]);

    await card.getByRole("button", { name: /^Take back/ }).click();
    await expect(card).toContainText("Assumed");
    await card.getByRole("button", { name: /^Dismiss/ }).click();
    await expect(card).toContainText("Dismissed");
    expect((await topology()).dependencies.filter((d: { source: string }) => d.source === planner)).toEqual([]);
  } finally {
    await api.put("/api/v1/settings/schema-discovery", { data: setting(before) });
  }
});

test("a message says which schemas it carried", async ({ page, request, browser }) => {
  test.setTimeout(180_000);
  const run = Date.now().toString(36);
  const [shop, erp] = [`e2e-shop-${run}`, `e2e-erp-${run}`];
  const key = `e2e.${run}.type`;
  const [placed, booked] = [`placed.${run}`, `booked.${run}`];
  const send = async (service: string, spans: Parameters<typeof encodeTraceExport>[1]) => {
    const resp = await request.post(`${INGEST}/v1/traces`, {
      headers: { "Content-Type": "application/x-protobuf" },
      data: encodeTraceExport(service, spans),
    });
    expect(resp.ok(), `ingest: ${resp.status()}`).toBeTruthy();
  };
  const [both, one] = [crypto.randomBytes(16).toString("hex"), crypto.randomBytes(16).toString("hex")];
  const root = crypto.randomBytes(8).toString("hex");
  const at = Date.now();
  await send(shop, [
    { name: "publish order", kind: "producer", traceId: both, spanId: root, atMs: at - 4000, attrs: { [key]: placed } },
    { name: "publish order", kind: "producer", traceId: one, atMs: at - 4000, attrs: { [key]: placed } },
  ]);
  await send(erp, [
    { name: "consume order", kind: "consumer", traceId: both, parentSpanId: root, atMs: at - 3000, attrs: { [key]: placed } },
    { name: "publish shipment", kind: "producer", traceId: both, parentSpanId: root, atMs: at - 2000, attrs: { [key]: booked } },
  ]);

  await logIn(page);
  const api = page.request;
  const before = await (await api.get("/api/v1/settings/schema-discovery")).json();
  for (const service of [shop, erp]) {
    await expect
      .poll(async () => (await (await api.get("/api/v1/services?range=1h")).text()).includes(service), { timeout: 60_000 })
      .toBeTruthy();
  }
  let integration = "";
  let group = "";
  try {
    const saved = await api.put("/api/v1/settings/schema-discovery", {
      data: { attributes: [...(before.attributes ?? []), { key, kinds: ["consumer", "producer"] }], aliases: before.aliases ?? {} },
    });
    expect(saved.ok(), await saved.text()).toBeTruthy();
    const made = await api.post("/api/v1/integrations", {
      data: {
        name: `E2E schemas ${run}`,
        slug: `e2e-schemas-${run}`,
        rule_match: "any",
        matchers: [shop, erp].map((value, group) => ({ attribute: "service.name", operator: "equals", value, match_group: group })),
      },
    });
    expect(made.ok(), await made.text()).toBeTruthy();
    const body = await made.json();
    integration = body.integration?.id ?? body.id;
    // Nobody chose columns: the schema is among them once the telemetry names one.
    await expect
      .poll(async () => JSON.stringify((await (await api.get(`/api/v1/integrations/${integration}?range=1h`)).json()).service_schemas ?? {}), { timeout: 90_000 })
      .toContain(booked);

    // In the service flow the name opens the schema from the line and from
    // the box, and neither selects the service behind it.
    await page.goto(`/integrations/${integration}?range=1h`);
    const flow = page.locator(".react-flow");
    await flow.locator(".react-flow__edgelabel-renderer").getByRole("button", { name: placed }).click({ timeout: 30_000 });
    await expect(page.getByRole("dialog", { name: placed })).toContainText("Nobody has added its content yet");
    await page.keyboard.press("Escape");
    await flow.getByTitle(`Open the outgoing schema ${booked}`).click();
    await expect(page.getByRole("dialog", { name: booked })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog", { name: booked })).toHaveCount(0);

    await page.goto(`/integrations/${integration}/messages`);
    const rowOf = (trace: string) => page.locator("[class*=cursor-pointer]").filter({ hasText: trace.slice(0, 16) });
    const name = rowOf(one).getByRole("button", { name: placed });
    await expect(name).toBeVisible({ timeout: 30_000 });
    // The name opens the schema itself, beside the list.
    await name.click();
    const schema = page.getByRole("dialog", { name: placed });
    await expect(schema).toContainText("Nobody has added its content yet");
    await expect(schema.getByRole("link", { name: shop })).toBeVisible();
    await expect(page).toHaveURL(new RegExp(`/integrations/${integration}/messages`));
    await page.keyboard.press("Escape");
    await expect(schema).toHaveCount(0);
    await expect(rowOf(one).getByRole("button", { name: "+1" })).toHaveCount(0);
    await rowOf(both).getByRole("button", { name: "+1" }).click();
    const list = page.getByRole("dialog", { name: "Schemas of this message" });
    await expect(list).toContainText(`${shop} sends`);
    await expect(list).toContainText(`${erp} receives`);
    await list.getByRole("button", { name: booked }).click();
    await expect(list).toHaveCount(0);
    await expect(page.getByRole("dialog", { name: booked })).toBeVisible();
    await page.keyboard.press("Escape");

    await page.getByRole("button", { name: "+ add a filter" }).click();
    await page.getByRole("button", { name: /^attribute/ }).click();
    await page.getByRole("button", { name: "schema", exact: true }).click();
    await page.getByRole("button", { name: /^—/ }).click();
    await page.getByRole("button", { name: booked, exact: true }).click();
    await expect(rowOf(one)).toHaveCount(0);
    await expect(rowOf(both)).toHaveCount(1);
    await page.reload();
    await expect(rowOf(both)).toHaveCount(1);
    await expect(rowOf(one)).toHaveCount(0);

    // Each step says what it did with which.
    await rowOf(both).click();
    // In the message's own panel: the row under it says the same.
    const message = page.getByRole("dialog", { name: "Trace detail" });
    await message.getByText("publish shipment").first().click();
    await expect(page.locator(".kv__section").filter({ hasText: "Schema" })).toBeVisible();
    await page.locator(".kvtable__v").getByRole("button", { name: booked, exact: true }).first().click();
    await expect(page.getByRole("dialog", { name: booked })).toBeVisible();
    // Escape closes the schema and leaves the message open.
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog", { name: booked })).toHaveCount(0);
    await expect(message.getByText("publish shipment").first()).toBeVisible();

    await page.goto(`/search?q=${encodeURIComponent(`@schema~is:${booked}`)}`);
    await expect(rowOf(both).getByRole("button", { name: placed })).toBeVisible({ timeout: 30_000 });

    // Somebody who was granted the integration and no service finds the
    // same names in the list across integrations, and can open them.
    // The user is kept between runs, as in rbac.spec.ts.
    const reader = { email: "e2e-schema-reader@sluicio.local", password: "e2e-schema-reader-pw1" };
    const added = await api.post("/api/v1/settings/members", { data: { ...reader, name: "E2E schema reader", role: "viewer" } });
    expect(added.ok() || added.status() === 409, await added.text()).toBeTruthy();
    const members = (await (await api.get("/api/v1/settings/members")).json()).members as { user: { id: string; email: string } }[];
    const team = await api.post("/api/v1/settings/groups", { data: { slug: `e2e-schemas-${run}`, name: `E2E schemas ${run}` } });
    expect(team.ok(), await team.text()).toBeTruthy();
    group = (await team.json()).id;
    const joined = await api.post(`/api/v1/settings/groups/${group}/members`, {
      data: { user_id: members.find((m) => m.user.email === reader.email)?.user.id, role: "viewer" },
    });
    expect(joined.ok(), await joined.text()).toBeTruthy();
    expect((await api.put(`/api/v1/integrations/${integration}/groups`, { data: { group_ids: [group], grant_services: false } })).ok()).toBeTruthy();

    const theirs = await (await browser.newContext()).newPage();
    await logIn(theirs, reader.email, reader.password);
    expect((await (await theirs.request.get("/api/v1/services?range=1h")).json()).services ?? []).toEqual([]);
    await theirs.goto(`/search?q=${encodeURIComponent(`@schema~is:${booked}`)}`);
    const row = theirs.locator("[class*=cursor-pointer]").filter({ hasText: both.slice(0, 16) });
    await row.getByRole("button", { name: placed }).click({ timeout: 30_000 });
    await expect(theirs.getByRole("dialog", { name: placed })).toContainText(shop);
    await expect(theirs.getByRole("dialog", { name: placed })).toContainText(erp);
    await theirs.context().close();
  } finally {
    await api.put("/api/v1/settings/schema-discovery", { data: setting(before) });
    if (integration) await api.delete(`/api/v1/integrations/${integration}`);
    if (group) await api.delete(`/api/v1/settings/groups/${group}`);
  }
});
