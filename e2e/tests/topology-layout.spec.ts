// SPDX-License-Identifier: Apache-2.0
//
// The topology fills the window and no more. A long panel beside the schema
// graph used to stretch the canvas, so the graph was centred somewhere below
// the screen.
import { test, expect } from "@playwright/test";
import { logIn } from "./fixtures";

test("a long panel scrolls by itself beside the schema topology", async ({ page }) => {
  // Enough to answer, whatever the cell has seen.
  const dependencies = Array.from({ length: 20 }, (_, i) => ({
    schema_id: `s${i}`,
    source: `sender-${i}`,
    target: `receiver-${i}`,
    state: "assumed",
    joined: 0,
    sent: 10,
    received: 10,
    reason: "The only service that sends it and the only one that receives it.",
  }));
  await page.route("**/api/v1/schema-topology*", (route) =>
    route.fulfill({
      json: {
        enabled: true,
        schemas: dependencies.map((d) => ({ id: d.schema_id, name: `schema-${d.schema_id}`, senders: [d.source], receivers: [d.target] })),
        steps: [],
        dependencies,
        dismissed: [],
        environments: [],
        integrations: {},
      },
    }),
  );
  await page.setViewportSize({ width: 1440, height: 900 });
  await logIn(page);
  await page.goto("/topology");
  await page.getByRole("tab", { name: "Schemas" }).click();

  const panel = page.getByRole("complementary", { name: "Dependencies" });
  await expect(panel.getByTestId("schema-dependency")).toHaveCount(20);
  const canvas = (await page.locator(".react-flow").boundingBox())!;
  expect(canvas.y + canvas.height).toBeLessThanOrEqual(900);
  expect(canvas.height).toBeGreaterThan(480);
  expect(await page.locator("main").evaluate((m) => m.scrollHeight - m.clientHeight)).toBe(0);

  const last = panel.getByTestId("schema-dependency").last();
  await expect(last).not.toBeInViewport();
  await last.scrollIntoViewIfNeeded();
  await expect(last).toBeInViewport();

  // A service opens in the panel; a click beside the graph's boxes closes it.
  await page.getByRole("button", { name: "fit view" }).click();
  await page.locator(".react-flow__node").filter({ hasText: "sender-3" }).first().click();
  await expect(page.getByRole("complementary", { name: "sender-3" }).getByRole("link", { name: "Open service" })).toBeVisible();
  await expect(page).toHaveURL(/service=sender-3/);
  await page.locator(".react-flow__pane").click({ position: { x: 5, y: 5 } });
  await expect(panel).toBeVisible();
});
