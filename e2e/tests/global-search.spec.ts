// SPDX-License-Identifier: Apache-2.0
//
// The top-bar search. Mirrors Case 8 in
// docs/testing/protocols/traces-logs-metrics.md: the shortcut, names that
// do not wait for telemetry, a message found by an attribute of its span,
// and a log hit that opens that log.
import { test, expect, type Page } from "@playwright/test";
import { logIn } from "./fixtures";
import { encodeTraceExport } from "./otlp";

const INGEST_URL = process.env.E2E_INGEST_URL || "http://localhost:4318";
const box = (page: Page) => page.getByRole("combobox", { name: "Search everything" });
const hits = (page: Page) => page.getByRole("listbox", { name: "Search results" });

test("an integration is found by the shortcut, typing and Enter, without waiting for telemetry", async ({ page }) => {
  await logIn(page);
  const stamp = Date.now();
  const name = `Playwright-search Order.Sync ${stamp}`;
  const mk = await page.request.post("/api/v1/integrations", {
    data: { slug: `pw-search-${stamp}`, name, matchers: [{ attribute: "service.name", operator: "equals", value: `pw-search-${stamp}` }] },
  });
  expect(mk.ok(), `creating the integration failed: ${mk.status()}`).toBeTruthy();
  const id = (await mk.json()).integration.id as string;
  try {
    // ClickHouse never answers here. The name must not care.
    await page.route("**/api/v1/global-search?*part=telemetry*", () => {});
    await page.keyboard.press("ControlOrMeta+k");
    await expect(box(page)).toBeFocused();
    // Joined otherwise than it is written.
    await page.keyboard.type(`order sync${stamp}`);
    await expect(hits(page).getByRole("option", { name })).toBeVisible();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(new RegExp(`/integrations/${id}`));
    await expect(box(page)).toHaveValue("");
  } finally {
    await page.request.delete(`/api/v1/integrations/${id}`);
  }
});

test("a message is found by an attribute of one of its spans", async ({ page }) => {
  await logIn(page);
  const stamp = Date.now();
  const key = await (await page.request.post("/api/v1/ingest-keys", { data: { name: `pw-search-${stamp}` } })).json();
  const order = `PWORD-${stamp}`;
  const traceId = stamp.toString(16).padStart(32, "a");
  try {
    const sent = await page.request.post(`${INGEST_URL}/v1/traces`, {
      headers: { Authorization: `Bearer ${key.key}`, "Content-Type": "application/x-protobuf" },
      data: encodeTraceExport(`pw-search-${stamp}`, [{ name: "receive order", traceId, attrs: { "order.id": order } }]),
    });
    expect(sent.ok(), `ingest failed: ${sent.status()}`).toBeTruthy();
    await expect
      .poll(async () => (await (await page.request.get(`/api/v1/global-search?part=telemetry&range=1h&q=${order}`)).json()).groups?.length, { timeout: 20_000 })
      .toBe(1);
    await box(page).fill(order);
    await hits(page).getByRole("option", { name: /receive order/ }).click();
    await expect(page).toHaveURL(new RegExp(`/traces/${traceId}`));
  } finally {
    if (key.meta?.id) await page.request.delete(`/api/v1/ingest-keys/${key.meta.id}`);
  }
});

test("a log hit opens that log on the range searched", async ({ page }) => {
  await logIn(page);
  await page.route("**/api/v1/global-search?*", (route) => {
    const telemetry = route.request().url().includes("part=telemetry");
    return route.fulfill({
      json: {
        query: "timeout",
        groups: telemetry
          ? [{ type: "log", label: "Logs", has_more: false, hits: [{ type: "log", label: "downstream timeout", sublabel: "svc", href: "/logs?log=pw-log-1&logq=timeout&range=7d", time: new Date().toISOString() }] }]
          : [],
      },
    });
  });
  const searched = page.waitForRequest((r) => /\/api\/v1\/logs\?/.test(r.url()) && r.url().includes("q=timeout"));
  await box(page).fill("timeout");
  await hits(page).getByRole("option", { name: /downstream timeout/ }).click();
  expect((await searched).url()).toContain("range=7d");
  await expect(page.getByPlaceholder("Filter logs by message text…")).toHaveValue("timeout");
});
