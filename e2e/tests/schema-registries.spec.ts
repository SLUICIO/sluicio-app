// SPDX-License-Identifier: Apache-2.0
//
// A schema registry (issue #44): an admin connects one, its schemas appear
// in the catalogue read-only, a version it no longer has stays until it is
// deleted, and deleting the connection takes what nothing uses with it. The
// registry is an uploaded document, so the cell needs to reach nothing.
// What the registry says a message carries becomes a suggestion where the
// telemetry names that message, and a person decides.
import { test, expect } from "@playwright/test";
import { logIn } from "./fixtures";
import { encodeTraceExport } from "./otlp";

const INGEST = process.env.E2E_INGEST_URL || "http://localhost:4318";

const registry = (run: string, versions: string[]) =>
  Buffer.from(
    JSON.stringify({
      specversion: "1.0-rc4",
      registryid: "e2e",
      schemagroups: {
        [`shop.${run}`]: {
          schemas: {
            [`Order.${run}`]: {
              meta: { defaultversionid: versions[versions.length - 1] },
              versions: Object.fromEntries(
                versions.map((v) => [v, { versionid: v, format: "JsonSchema/draft-07", schema: { title: `order ${v}`, type: "object" } }]),
              ),
            },
          },
        },
      },
    }),
  );

test("a registry's schemas are kept in the catalogue", async ({ page }) => {
  const run = Date.now().toString(36);
  const name = `e2e registry ${run}`;
  const order = `Order.${run}`;
  await logIn(page);
  const api = page.request;
  const ours = async () =>
    ((await (await api.get("/api/v1/settings/schema-registries")).json()).registries as { id: string; name: string }[]).find((r) => r.name === name);

  try {
    await page.goto("/settings?tab=system&sub=schema-registries");
    const settings = page.getByTestId("schema-registry-settings");
    await settings.getByRole("button", { name: "Connect a registry" }).click();

    // What is missing is marked where it is missing.
    await page.getByRole("button", { name: "Connect and sync" }).click();
    await expect(page.getByLabel("Name", { exact: true })).toHaveAttribute("aria-invalid", "true");
    await expect(page.getByRole("textbox", { name: "Address" })).toHaveAttribute("aria-invalid", "true");

    await page.getByLabel("Name", { exact: true }).fill(name);
    await page.getByLabel("Read from").selectOption("upload");
    await page.getByLabel("Registry document").setInputFiles({ name: "registry.json", mimeType: "application/json", buffer: registry(run, ["1", "2"]) });
    await page.getByRole("button", { name: "Test and list groups" }).click();
    await expect(page.getByText("The registry answers: 1 group, 1 schemas.")).toBeVisible();
    await page.getByRole("button", { name: "Connect and sync" }).click();
    const card = settings.getByTestId("schema-registry").filter({ hasText: name });
    await expect(card.getByText(/2 added/)).toBeVisible({ timeout: 20_000 });

    await card.getByRole("link", { name: "2 schema versions" }).click();
    const rows = page.getByRole("row").filter({ hasText: order });
    await expect(rows).toHaveCount(2);
    await expect(rows.getByRole("button", { name: "Edit" })).toHaveCount(0);
    await expect(rows.getByRole("button", { name: "Delete" })).toHaveCount(0);
    await rows.last().getByRole("button", { name: order }).click();
    await expect(page.getByText("order 2")).toBeVisible();

    // A document without version 1: it is marked, and can now be deleted.
    await page.goto("/settings?tab=system&sub=schema-registries");
    await card.getByRole("button", { name: `Edit ${name}` }).click();
    await page.getByLabel("Registry document").setInputFiles({ name: "registry.json", mimeType: "application/json", buffer: registry(run, ["2"]) });
    await page.getByRole("button", { name: "Save and sync" }).click();
    await expect(card.getByText(/1 removed/)).toBeVisible({ timeout: 20_000 });
    await card.getByRole("link", { name: "1 no longer in the registry" }).click();
    await expect(rows).toHaveCount(1);
    page.once("dialog", (d) => d.accept());
    await rows.getByRole("button", { name: "Delete" }).click();
    await expect(rows).toHaveCount(0);

    await page.goto("/settings?tab=system&sub=schema-registries");
    page.once("dialog", (d) => d.accept());
    await card.getByRole("button", { name: `Delete ${name}` }).click();
    await expect(card).toHaveCount(0);
    expect((await (await api.get(`/api/v1/schemas?q=${order}`)).json()).schemas).toHaveLength(0);
  } finally {
    const left = await ours();
    if (left) await api.delete(`/api/v1/settings/schema-registries/${left.id}`);
  }
});

test("a schema is suggested where a registry's message is seen", async ({ page, request }) => {
  test.setTimeout(150_000); // the catalogue picks services up on a timer
  const run = Date.now().toString(36);
  const name = `e2e messages ${run}`;
  const [service, order, parcel] = [`e2e-suggest-${run}`, `Order.${run}`, `Parcel.${run}`];
  const resp = await request.post(`${INGEST}/v1/traces`, {
    headers: { "Content-Type": "application/x-protobuf" },
    data: encodeTraceExport(service, [
      { name: "publish", kind: "producer", attrs: { "messaging.destination.name": `orders.${run}` } },
      { name: "receive", kind: "consumer", attrs: { "messaging.destination.name": `parcels.${run}` } },
    ]),
  });
  expect(resp.ok(), `ingest: ${resp.status()}`).toBeTruthy();

  await logIn(page);
  const api = page.request;
  await expect
    .poll(async () => (await (await api.get("/api/v1/services?range=1h")).text()).includes(service), { timeout: 60_000 })
    .toBeTruthy();

  const schema = (title: string) => ({ versions: { "1": { versionid: "1", format: "JsonSchema/draft-07", schema: { title, type: "object" } } } });
  const message = (of: string) => ({ dataschemaxid: `/schemagroups/shop.${run}/schemas/${of}` });
  const endpoint = (group: string, topic: string) => ({
    usage: ["producer"],
    protocol: "KAFKA",
    protocoloptions: { topic },
    messagegroups: [`/messagegroups/${group}`],
  });
  const created = await api.post("/api/v1/settings/schema-registries", {
    data: {
      name,
      source: "upload",
      document: JSON.stringify({
        specversion: "1.0-rc4",
        registryid: "e2e",
        schemagroups: { [`shop.${run}`]: { schemas: { [order]: schema("an order"), [parcel]: schema("a parcel") } } },
        messagegroups: { o: { messages: { created: message(order) } }, p: { messages: { sent: message(parcel) } } },
        endpoints: { o: endpoint("o", `orders.${run}`), p: endpoint("p", `parcels.${run}`) },
      }),
    },
  });
  expect(created.ok(), await created.text()).toBeTruthy();
  const id = (await created.json()).id as string;

  try {
    await page.goto("/settings?tab=system&sub=schema-registries");
    const card = page.getByTestId("schema-registry").filter({ hasText: name });
    await expect(card.getByText(/2 message definitions/)).toBeVisible({ timeout: 20_000 });
    const pending = async () => (await (await api.get("/api/v1/proposals?state=pending")).text()).split(`"${service} `).length - 1;
    await expect.poll(pending, { timeout: 30_000 }).toBeGreaterThanOrEqual(2);

    // Each names the evidence. One yes, one no.
    await card.getByRole("link", { name: "Proposals" }).click();
    const suggested = (label: string) => page.locator(".prop-card").filter({ hasText: label });
    const sends = suggested(`${service} sends ${order} version 1`);
    await expect(sends.getByText(`messaging.destination.name = orders.${run}`)).toBeVisible();
    await expect(sends.getByText(`Sluicio · Schema registry ${name}`)).toBeVisible();
    const linked = async () => (await (await api.get(`/api/v1/schemas?q=${order}`)).text()).includes(service);
    expect(await linked()).toBe(false);
    await sends.getByRole("button", { name: /^Approve/ }).click();
    await expect(sends).toHaveCount(0);
    expect(await linked()).toBe(true);
    const receives = suggested(`${service} receives ${parcel} version 1`);
    await receives.getByRole("button", { name: /^Reject/ }).click();
    await expect(receives).toHaveCount(0);

    // Syncing again asks neither again.
    expect((await api.post(`/api/v1/settings/schema-registries/${id}/sync`)).ok()).toBeTruthy();
    await page.waitForTimeout(3000);
    expect(await pending()).toBe(0);
  } finally {
    await api.put(`/api/v1/services/${service}/schemas`, { data: { in_schema_ids: [], out_schema_ids: [] } });
    await api.delete(`/api/v1/settings/schema-registries/${id}`);
  }
});
