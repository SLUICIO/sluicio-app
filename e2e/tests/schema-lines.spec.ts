// SPDX-License-Identifier: Apache-2.0
//
// A schema's content is shown with line numbers, and number 40 stands
// beside line 40.
import { test, expect } from "@playwright/test";
import { logIn } from "./fixtures";

test("a schema's line numbers stand beside their lines", async ({ page }) => {
  const name = `lines-${Date.now().toString(36)}`;
  const properties = Object.fromEntries(Array.from({ length: 12 }, (_, i) => [`field${i}`, { type: "string" }]));
  const content = JSON.stringify({ title: name, type: "object", properties }, null, 2);
  await logIn(page);
  const made = await (
    await page.request.post("/api/v1/schemas", { data: { name, kind: "schema", version: "1", description: "", format: "json", content } })
  ).json();
  try {
    await page.goto("/schemas");
    await page.getByRole("row", { name: new RegExp(name) }).getByText(name).click();
    const lines = page.locator(".syntax__lines");
    const code = page.locator(".syntax code");
    await expect(lines).toHaveText(new RegExp(`${content.split("\n").length}$`));
    const [l, c] = [(await lines.boundingBox())!, (await code.boundingBox())!];
    expect(Math.abs(l.y - c.y)).toBeLessThan(1);
    // The code's own box is inline: measure what is in it.
    const height = await code.evaluate((e) => {
      const r = document.createRange();
      r.selectNodeContents(e);
      return r.getBoundingClientRect().height;
    });
    const numbers = await lines.evaluate((e) => {
      const r = document.createRange();
      r.selectNodeContents(e);
      return r.getBoundingClientRect().height;
    });
    // Less than a quarter of a line over all of them.
    expect(Math.abs(numbers - height)).toBeLessThan(5);
  } finally {
    await page.request.delete(`/api/v1/schemas/${made.id}`);
  }
});
