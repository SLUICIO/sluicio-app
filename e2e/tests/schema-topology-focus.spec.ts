// SPDX-License-Identifier: Apache-2.0
//
// A schema picked in the list above the schema topology is brought into view,
// large enough to read. A click in the graph leaves the picture where it is.
import { test, expect } from "@playwright/test";
import { logIn } from "./fixtures";

test("picking a schema in the list moves the schema topology to it", async ({ page }) => {
  // Enough chains that the whole picture is too small to read.
  const ids = Array.from({ length: 24 }, (_, i) => `s${i}`);
  await page.route("**/api/v1/schema-topology*", (route) =>
    route.fulfill({
      json: {
        enabled: true,
        schemas: ids.map((id) => ({ id, name: `order-${id}`, senders: [`sender-${id}`], receivers: [`receiver-${id}`] })),
        steps: [],
        dependencies: [],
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

  const viewport = page.locator(".react-flow__viewport");
  const zoom = () => viewport.evaluate((e) => new DOMMatrix(getComputedStyle(e).transform).a);
  const box = (text: string) => page.locator(".react-flow__node").filter({ hasText: new RegExp(`${text}$`) });
  const list = page.getByTestId("schema-topology").getByRole("button", { name: /All schemas|order-/ }).first();
  await expect(box("order-s23")).toBeVisible();
  await expect.poll(zoom).toBeLessThan(0.5);
  const whole = await zoom();

  await list.click();
  await page.getByPlaceholder("Find a schema…").fill("order-s23");
  await page.getByRole("option", { name: "order-s23" }).click();
  await expect.poll(zoom).toBeGreaterThan(0.8);
  const canvas = (await page.locator(".react-flow").boundingBox())!;
  for (const name of ["sender-s23", "order-s23", "receiver-s23"]) {
    await expect(box(name)).toBeInViewport({ ratio: 0.99 });
  }
  const at = async () => {
    const b = (await box("order-s23").boundingBox())!;
    return Math.hypot(b.x + b.width / 2 - canvas.x - canvas.width / 2, b.y + b.height / 2 - canvas.y - canvas.height / 2);
  };
  await expect.poll(at).toBeLessThan(40);

  // In the graph: the selection changes, the picture does not.
  const before = await viewport.getAttribute("style");
  await box("sender-s23").click();
  await expect(page).toHaveURL(/service=sender-s23/);
  await page.waitForTimeout(500);
  expect(await viewport.getAttribute("style")).toBe(before);

  // A link that names the schema opens on it, and all schemas is the whole picture.
  await page.goto(page.url().replace("service=sender-s23", "schema=s2"));
  await expect(box("order-s2")).toBeInViewport({ ratio: 0.99 });
  await expect.poll(zoom).toBeGreaterThan(0.8);
  await list.click();
  await page.getByRole("option", { name: "All schemas" }).click();
  await expect.poll(zoom).toBeCloseTo(whole, 2);
});
