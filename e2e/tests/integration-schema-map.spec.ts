// SPDX-License-Identifier: Apache-2.0
//
// An integration's service flow can be drawn with the schemas between the
// services: what one sends, the next receives and turns into another.
import crypto from "node:crypto";
import { test, expect } from "@playwright/test";
import { logIn } from "./fixtures";
import { encodeTraceExport } from "./otlp";

const INGEST = process.env.E2E_INGEST_URL || "http://localhost:4318";

test("the service flow shows the schemas in the map", async ({ page, request }) => {
  const run = Date.now().toString(36);
  const [shop, erp] = [`e2e-map-shop-${run}`, `e2e-map-erp-${run}`];
  const [order, invoice] = [`order-${run}`, `invoice-${run}`];
  const traceId = crypto.randomBytes(16).toString("hex");
  const spanId = crypto.randomBytes(8).toString("hex");
  const at = Date.now();
  const send = async (service: string, span: Parameters<typeof encodeTraceExport>[1][number]) => {
    const resp = await request.post(`${INGEST}/v1/traces`, {
      headers: { "Content-Type": "application/x-protobuf" },
      data: encodeTraceExport(service, [span], {}),
    });
    expect(resp.ok(), `ingest: ${resp.status()}`).toBeTruthy();
  };
  await send(shop, { name: "send order", kind: "producer", traceId, spanId, atMs: at - 4000 });
  await send(erp, { name: "book order", kind: "consumer", traceId, parentSpanId: spanId, atMs: at - 3000 });

  await logIn(page);
  const api = page.request;
  const schema = async (name: string) =>
    (await (
      await api.post("/api/v1/schemas", { data: { name, kind: "schema", version: "1", description: "", format: "json", content: `{"title":"${name}"}` } })
    ).json()).id as string;
  const ids = [await schema(order), await schema(invoice)];
  const made = await (
    await api.post("/api/v1/integrations", {
      data: { slug: `map-${run}`, name: `Map ${run}`, matchers: [shop, erp].map((value, match_group) => ({ operator: "equals", value, match_group })) },
    })
  ).json();
  const id = made.integration?.id ?? made.id;
  try {
    const flow = async () => (await api.get(`/api/v1/integrations/${id}/flow?range=1h`)).json();
    await expect.poll(async () => (await flow()).edges?.length ?? 0, { timeout: 60_000 }).toBeGreaterThan(0);

    // Nothing to draw before a service has a schema.
    const show = page.getByRole("button", { name: "Show schemas in map" });
    await page.goto(`/integrations/${id}?range=1h`);
    await expect(page.locator(".react-flow__node")).toHaveCount(2);
    await expect(show).toHaveCount(0);

    for (const [service, links] of [
      [shop, { in_schema_ids: [], out_schema_ids: [ids[0]] }],
      [erp, { in_schema_ids: [ids[0]], out_schema_ids: [ids[1]] }],
    ] as const) {
      const saved = await api.put(`/api/v1/services/${service}/schemas`, { data: links });
      expect(saved.ok(), await saved.text()).toBeTruthy();
    }

    const box = (text: string) => page.locator(".react-flow__node").filter({ hasText: text });
    const details = page.locator("aside").filter({ hasText: "selected service" });
    for (const tab of ["", "/services"]) {
      await page.goto(`/integrations/${id}${tab}?range=1h`);
      await show.click();
      await expect(page.locator(".react-flow__node")).toHaveCount(4);
      await page.locator(".react-flow").scrollIntoViewIfNeeded();
      // From left to right, as the messages go.
      const x: number[] = [];
      for (const name of [shop, order, erp, invoice]) {
        await expect(box(name)).toBeInViewport({ ratio: 0.99 });
        x.push((await box(name).boundingBox())!.x);
      }
      expect(x).toEqual([...x].sort((a, b) => a - b));

      await box(erp).click();
      await expect(details).toContainText(erp);
      // A schema opens beside the page, also over the full screen, and Esc
      // closes that first.
      await page.getByRole("button", { name: "Full screen" }).click();
      await box(invoice).click();
      const drawer = page.locator(".edit-drawer-root");
      await expect(drawer).toContainText(invoice);
      await expect(drawer.getByText(`"title"`).first()).toBeInViewport();
      await page.keyboard.press("Escape");
      await expect(drawer).toHaveCount(0);
      await expect(details).toContainText(erp);
      await page.getByRole("button", { name: "Exit full screen" }).click();

      await page.getByRole("button", { name: "Show services only" }).click();
      await expect(page.locator(".react-flow__node")).toHaveCount(2);
    }
  } finally {
    await api.delete(`/api/v1/integrations/${id}`);
    for (const s of ids) await api.delete(`/api/v1/schemas/${s}`);
  }
});
