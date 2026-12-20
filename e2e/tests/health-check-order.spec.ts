// SPDX-License-Identifier: Apache-2.0
//
// A service's health checks are listed with what is wrong first: firing,
// then no data, passing and off, by name within each. Where each check
// stands is put into the answers, so the list is tested and not the engine.
import { test, expect } from "@playwright/test";
import { logIn } from "./fixtures";
import { encodeTraceExport } from "./otlp";

const INGEST = process.env.E2E_INGEST_URL || "http://localhost:4318";

test("a service's failing checks come first", async ({ page, request }) => {
  const svc = `e2e-order-${Date.now().toString(36)}`;
  const resp = await request.post(`${INGEST}/v1/traces`, {
    headers: { "Content-Type": "application/x-protobuf" },
    data: encodeTraceExport(svc, [{ name: "handle" }], {}),
  });
  expect(resp.ok(), `ingest: ${resp.status()}`).toBeTruthy();
  await logIn(page);
  const ids: Record<string, string> = {};
  try {
    for (const [name, enabled] of [["B passing", true], ["A passing", true], ["C off", false], ["Z failing", true], ["K stale", true], ["M failing", true]] as const) {
      const made = await page.request.post("/api/v1/alert-rules", {
        data: { name, enabled, severity: "warning", signal: "trace", service_name: svc, trace_error_spec: { threshold: 1000, window_seconds: 300 } },
      });
      expect(made.status(), await made.text()).toBe(201);
      ids[name] = (await made.json()).id;
    }
    await page.route("**/api/v1/alert-rules?**", async (route) => {
      const answer = await route.fetch();
      const body = await answer.json();
      body.states = { ...body.states, [ids["K stale"]]: { state: "no_data", firing_instances: 0 } };
      await route.fulfill({ response: answer, json: body });
    });
    await page.route("**/api/v1/alert-instances?**", (route) =>
      route.fulfill({
        json: {
          instances: ["Z failing", "M failing"].map((n) => ({
            id: ids[n], alert_rule_id: ids[n], rule_name: n, service_name: svc, severity: "warning", state: "firing", summary: "", started_at: new Date(Date.now() - 600_000).toISOString(),
          })),
        },
      }),
    );
    await page.goto(`/services/${svc}?tab=health`);
    const rows = page.locator(".svc-check");
    await expect(rows).toHaveCount(6);
    await expect(page.locator(".svc-check-name")).toHaveText([/^M failing/, /^Z failing/, /^K stale/, /^A passing/, /^B passing/, /^C off/]);
    await expect(page.locator(".svc-check-badge")).toHaveText(["Firing", "Firing", "No data", "Passing", "Passing", "Off"]);
    if (process.env.E2E_SHOTS) await page.screenshot({ path: `${process.env.E2E_SHOTS}/order.png` });

    // The same order where the checks are edited.
    await page.getByRole("button", { name: /Edit checks/ }).click();
    await expect(page.locator(".m-existing-row .m-ex-name")).toHaveText([/M failing/, /Z failing/, /K stale/, /A passing/, /B passing/, /C off/]);
  } finally {
    for (const id of Object.values(ids)) await page.request.delete(`/api/v1/alert-rules/${id}`);
  }
});
