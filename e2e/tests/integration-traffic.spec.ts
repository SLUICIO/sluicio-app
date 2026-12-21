// SPDX-License-Identifier: Apache-2.0
//
// The Traffic tile of an integration opens its messages over time. The
// graph says what the tile says, a bar leads to its messages and a drag
// zooms in.
import { test, expect } from "@playwright/test";
import { logIn } from "./fixtures";
import { encodeTraceExport } from "./otlp";

const INGEST = process.env.E2E_INGEST_URL || "http://localhost:4318";
const MIN = 60_000;

test("the Traffic tile opens the messages over time", async ({ page, request }) => {
  const run = Date.now().toString(36);
  const svc = `e2e-traffic-${run}`;
  // Three messages eight minutes ago, one of them failed, and two four
  // minutes ago: each group well inside one minute, and recent enough for
  // the catalog to find the new service at once.
  const minute = (ago: number) => Math.floor(Date.now() / MIN) * MIN - ago * MIN + 20_000;
  for (const [atMs, count, failed] of [[minute(8), 3, 1], [minute(4), 2, 0]] as const) {
    for (let i = 0; i < count; i++) {
      const resp = await request.post(`${INGEST}/v1/traces`, {
        headers: { "Content-Type": "application/x-protobuf" },
        data: encodeTraceExport(svc, [{ name: "handle", error: i < failed, atMs: atMs + i * 1000 }], {}),
      });
      expect(resp.ok(), `ingest: ${resp.status()}`).toBeTruthy();
    }
  }

  await logIn(page);
  const api = page.request;
  const made = await (
    await api.post("/api/v1/integrations", {
      data: { slug: `traffic-${run}`, name: `Traffic ${run}`, matchers: [{ operator: "equals", value: svc }] },
    })
  ).json();
  const id = made.integration?.id ?? made.id;
  try {
    const traffic = async () => (await api.get(`/api/v1/integrations/${id}/traffic?range=1h`)).json();
    await expect.poll(async () => (await traffic()).messages, { timeout: 60_000 }).toBe(5);
    const { failed, step_seconds, buckets } = await traffic();
    expect([failed, step_seconds]).toEqual([1, 60]);
    expect(buckets.filter((b: { messages: number }) => b.messages > 0)).toEqual([
      { start: expect.any(String), messages: 3, failed: 1 },
      { start: expect.any(String), messages: 2, failed: 0 },
    ]);

    await page.goto(`/integrations/${id}?range=1h`);
    const tile = page.getByRole("button", { name: /traffic \(window\)/i });
    await expect(tile).toContainText("5");
    await expect(tile).toHaveAttribute("aria-expanded", "false");
    await tile.click();
    await expect(tile).toHaveAttribute("aria-expanded", "true");
    const graph = page.getByRole("img", { name: "Traffic over time: 5 messages, 1 failed" });
    await expect(graph).toBeVisible();

    // The bar of the first group, by its place among the buckets.
    const at = buckets.findIndex((b: { messages: number }) => b.messages === 3);
    const box = (await graph.boundingBox())!;
    const x = (i: number) => box.x + ((i + 0.5) / buckets.length) * box.width;
    await page.mouse.move(x(at), box.y + 60);
    const tip = page.getByRole("tooltip");
    await expect(tip).toContainText("2 ok");
    await expect(tip).toContainText("1 failed");
    if (process.env.E2E_SHOTS) await page.screenshot({ path: `${process.env.E2E_SHOTS}/traffic.png` });

    // A drag over the first group leaves the second out.
    await page.mouse.move(x(at - 2), box.y + 60);
    await page.mouse.down();
    await page.mouse.move(x(at + 3), box.y + 60, { steps: 4 });
    await page.mouse.up();
    await expect(page).toHaveURL(/range=20.*traffic=1|traffic=1.*range=20/);
    await expect(tile).toContainText("3");

    await page.goBack();
    await expect(tile).toContainText("5");
    const back = (await graph.boundingBox())!;
    await page.mouse.click(back.x + ((at + 0.5) / buckets.length) * back.width, back.y + 60);
    await expect(page).toHaveURL(new RegExp(`/integrations/${id}/messages\\?.*range=20`));
    await expect(page.getByText(/^3 results loaded/)).toBeVisible();

    // The failed ones, from their own tile, over the same window.
    await page.goto(`/integrations/${id}?range=1h`);
    await page.getByRole("link", { name: /failed messages 1/i }).click();
    await expect(page).toHaveURL(new RegExp(`/integrations/${id}/messages\\?.*s=err`));
    await expect(page.getByText(/^1 results? loaded/)).toBeVisible();

    // And the service behind the Services tile.
    await page.goto(`/integrations/${id}?range=1h`);
    await page.getByRole("link", { name: /^services 1$/i }).click();
    await expect(page).toHaveURL(new RegExp(`/integrations/${id}/services\\?range=1h`));
    await expect(page.getByText(svc).first()).toBeVisible();

    // The service's own line beside the flow names the time and the count
    // under the pointer, as the dashboard's lines do. Its five-minute
    // buckets may split the groups, so the parts are added up.
    const line = page.locator("aside .sparkline");
    await expect(line).toBeVisible();
    const area = (await line.boundingBox())!;
    const seen = new Map<string, number>();
    for (let x = 1; x < area.width; x += area.width / 40) {
      await line.hover({ position: { x, y: area.height / 2 } });
      const tip = await page.getByRole("tooltip").innerText();
      const [, time, count] = /^(.+)\n\s*(\d+) traces$/.exec(tip) ?? [];
      expect(count, tip).toBeDefined();
      seen.set(time, Number(count));
    }
    expect([...seen.values()].reduce((a, b) => a + b, 0)).toBe(5);
    if (process.env.E2E_SHOTS) {
      await line.hover({ position: { x: area.width * 0.9, y: area.height / 2 } });
      await page.screenshot({ path: `${process.env.E2E_SHOTS}/inspector-hover.png` });
    }

    // The service's own page: pointing at one signal marks the time on all
    // four, and a bucket nothing ran in has no latency rather than zero.
    await page.goto(`/services/${svc}?range=1h`);
    const signal = (name: string) => page.locator(".svc-signal").filter({ hasText: name });
    const traces = signal("Traces").locator(".sparkline");
    const p95 = signal("p95 latency").locator(".sparkline");
    const width = (await p95.boundingBox())!.width;
    await p95.hover({ position: { x: 1, y: 16 } });
    await expect(page.getByRole("tooltip")).toContainText("no traces");
    await expect(page.locator(".svc-signal .sparkline__marker")).toHaveCount(4);
    const read = new Set<string>();
    for (let x = width / 2; x < width; x += width / 40) {
      await p95.hover({ position: { x, y: 16 } });
      read.add((await page.getByRole("tooltip").innerText()).split("\n").pop()!.trim());
    }
    expect([...read].some((v) => / ms$/.test(v)), [...read].join()).toBe(true);
    expect(read).not.toContain("0 ms");
    if (process.env.E2E_SHOTS) {
      await traces.hover({ position: { x: width * 0.9, y: 16 } });
      await page.screenshot({ path: `${process.env.E2E_SHOTS}/service-hover.png` });
    }
  } finally {
    await api.delete(`/api/v1/integrations/${id}`);
  }
});
