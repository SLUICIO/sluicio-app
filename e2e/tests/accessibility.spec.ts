// SPDX-License-Identifier: Apache-2.0
//
// WCAG 2.1 AA on the pages people actually live in.
//
// Automated rules catch perhaps a third of the criteria — they cannot
// judge whether a label is meaningful or a focus order is sensible — so
// passing this is a floor, not a certificate. What it does buy is that
// the failures we HAVE fixed cannot come back unnoticed, which is the
// usual way accessibility work erodes: one merged component at a time.
//
// The baseline is zero. When this fails, fix the markup rather than
// widening the exclusions — an exclusion is a decision to ship the
// barrier, and should be argued for in a comment.
import { test, expect } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { logIn } from "./fixtures";

const TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"];

const PAGES: { name: string; path: string }[] = [
  { name: "dashboard", path: "/health" },
  { name: "integrations", path: "/integrations" },
  { name: "errors", path: "/stuck" },
  { name: "services", path: "/services" },
  { name: "metrics", path: "/metrics" },
  { name: "settings", path: "/settings" },
];

for (const { name, path } of PAGES) {
  test(`${name} has no WCAG 2.1 AA violations`, async ({ page }) => {
    await logIn(page);
    await page.goto(path);
    // Content arrives asynchronously; auditing an empty shell proves
    // nothing, so wait for the page to settle before scanning.
    await page.waitForLoadState("networkidle").catch(() => {});
    await page.waitForTimeout(1500);

    const results = await new AxeBuilder({ page }).withTags(TAGS).analyze();

    // Name every rule and the element it fired on: "3 violations" sends
    // the reader back to the browser, which is where these get ignored.
    const detail = results.violations
      .map((v) => `${v.impact ?? "?"} ${v.id} (${v.nodes.length}) — ${v.help}\n    ${v.nodes.map((n) => n.target.join(" ")).slice(0, 4).join("\n    ")}`)
      .join("\n  ");
    expect(results.violations, `${name}:\n  ${detail}`).toEqual([]);
  });
}

// The results of the top-bar search exist only while it is open, so no
// page scan above ever sees them.
test("the open top-bar search has no WCAG 2.1 AA violations", async ({ page }) => {
  await logIn(page);
  await page.route("**/api/v1/global-search?*", (route) =>
    route.fulfill({
      json: {
        query: "order",
        groups: route.request().url().includes("part=names")
          ? [{ type: "integration", label: "Integrations", has_more: true, see_all_href: "/integrations", hits: Array.from({ length: 10 }, (_, i) => ({ type: "integration", label: `Orders ${i}`, sublabel: `orders-${i}`, href: `/integrations/${i}` })) }]
          : [{ type: "log", label: "Logs", has_more: false, hits: Array.from({ length: 10 }, (_, i) => ({ type: "log", label: `order ${i} timed out`, sublabel: "orders-api", href: `/logs?log=${i}`, time: new Date().toISOString() })) }],
      },
    }),
  );
  await page.getByRole("combobox", { name: "Search everything" }).fill("order");
  await expect(page.getByRole("option", { name: /order 9 timed out/ })).toBeAttached();
  const results = await new AxeBuilder({ page }).include("header").withTags(TAGS).analyze();
  expect(results.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`)).toEqual([]);
});
