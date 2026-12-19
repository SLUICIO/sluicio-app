// SPDX-License-Identifier: Apache-2.0
//
// The Services tab lists an integration's services and, under the list,
// draws how they hang together: the same flow as on the Overview.
import crypto from "node:crypto";
import { test, expect } from "@playwright/test";
import { logIn } from "./fixtures";
import { encodeTraceExport } from "./otlp";

const INGEST = process.env.E2E_INGEST_URL || "http://localhost:4318";

test("the Services tab draws the flow under the list", async ({ page, request }) => {
  const run = Date.now().toString(36);
  const [shop, erp] = [`e2e-flow-shop-${run}`, `e2e-flow-erp-${run}`];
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
  const made = await (
    await page.request.post("/api/v1/integrations", {
      data: { slug: `flow-${run}`, name: `Flow ${run}`, matchers: [shop, erp].map((value, match_group) => ({ operator: "equals", value, match_group })) },
    })
  ).json();
  const id = made.integration?.id ?? made.id;
  try {
    await expect
      .poll(async () => (await (await page.request.get(`/api/v1/integrations/${id}/flow?range=1h`)).json()).edges?.length ?? 0, { timeout: 60_000 })
      .toBeGreaterThan(0);

    await page.goto(`/integrations/${id}/services?range=1h`);
    const list = page.getByRole("heading", { name: "Services in this integration (2)" });
    const flow = page.getByRole("heading", { name: "Service flow" });
    await expect(list).toBeVisible();
    await expect(flow).toBeVisible();
    expect((await flow.boundingBox())!.y).toBeGreaterThan((await list.boundingBox())!.y);

    // A click opens the service's details beside the flow, as on the
    // Overview, and stays on the page.
    const details = page.locator("aside").filter({ hasText: "selected service" });
    for (const tab of ["/services", ""]) {
      await page.goto(`/integrations/${id}${tab}?range=1h`);
      await expect(details).toHaveCount(0);
      for (const service of [erp, shop]) {
        await page.locator(".react-flow__node").filter({ hasText: service }).click();
        await expect(details).toContainText(service);
      }
      await expect(page).toHaveURL(new RegExp(`/integrations/${id}`));

      // Full screen: the flow and the details over the whole window, with the
      // same service selected. Esc goes back.
      const canvas = page.locator(".react-flow");
      const before = (await canvas.boundingBox())!;
      await page.getByRole("button", { name: "Full screen" }).click();
      await expect.poll(async () => (await canvas.boundingBox())!.height).toBeGreaterThan(before.height + 100);
      await expect(details).toContainText(shop);
      await expect(details).toBeInViewport();
      await expect(page.locator(".react-flow__node").first()).toBeInViewport();
      await page.keyboard.press("Escape");
      await expect.poll(async () => (await canvas.boundingBox())!.height).toBe(before.height);
    }

    // In the topology a click opens the same details first, and they lead to
    // the service's page. Back returns to the same picture.
    await page.goto("/topology?range=1h");
    await page.locator(".react-flow__node").filter({ hasText: erp }).click();
    await expect(details).toContainText(erp);
    await expect(page).toHaveURL(/\/topology/);
    await details.getByRole("link", { name: "Open service" }).click();
    await expect(page).toHaveURL(new RegExp(`/services/${erp}`));
    await page.goBack();
    await expect(details).toContainText(erp);

    // Also where services stand under an integration.
    await page.getByRole("tab", { name: "Integrations" }).click();
    await expect(details).toHaveCount(0);
    const node = page.locator(".react-flow__node");
    await node.filter({ hasText: `Flow ${run}` }).getByRole("button", { name: "Expand" }).click();
    await node.getByText(shop, { exact: true }).click();
    await expect(details).toContainText(shop);
  } finally {
    await page.request.delete(`/api/v1/integrations/${id}`);
  }
});
