// SPDX-License-Identifier: Apache-2.0
//
// Schemas from telemetry (issue #52): an admin names the span attribute
// that carries a message's type, and the schema appears in the catalogue
// with the service that sends it. A deleted one stays away until it is
// brought back.
//
// The setting is the organization's, so what was there is put back.
import { test, expect } from "@playwright/test";
import { logIn } from "./fixtures";
import { encodeTraceExport } from "./otlp";

const INGEST = process.env.E2E_INGEST_URL || "http://localhost:4318";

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
    await page.getByPlaceholder("Type an attribute key…").fill(key);
    await page.getByText(`Use “${key}”`).click();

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
    await api.put("/api/v1/settings/schema-discovery", { data: { attributes: before.attributes, aliases: before.aliases } });
  }
});
