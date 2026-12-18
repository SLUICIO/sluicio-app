// SPDX-License-Identifier: Apache-2.0
//
// One environment choice for the whole app (issue #49): production chosen
// once, in the top bar, is what every page shows after it, whichever way
// you get there.
//
//   E2E_INGEST_URL  OTLP/HTTP base of cell-ingest (default http://localhost:4318)
import { test, expect, type Page } from "@playwright/test";
import { logIn } from "./fixtures";
import { encodeTraceExport } from "./otlp";

const INGEST_URL = process.env.E2E_INGEST_URL || "http://localhost:4318";

const choose = async (page: Page, name: string) => {
  const menu = page.getByTestId("environment-menu");
  await menu.getByRole("button", { name: /^Environment:/ }).click();
  await menu.getByRole("dialog").getByRole("button", { name, exact: false }).first().click();
};

test("production chosen once is what every page shows", async ({ page }) => {
  test.setTimeout(240_000);
  const run = Date.now().toString(36);
  // Each fails in one environment only, with a check that fires for it.
  const flows = [
    { env: "production", service: `e2e-env-live-${run}`, name: `E2E live ${run}` },
    { env: "test", service: `e2e-env-trial-${run}`, name: `E2E trial ${run}` },
  ];
  const [live, trial] = flows;
  await logIn(page);
  const admin = page.request;
  const integrations: string[] = [];
  const rules: string[] = [];
  try {
    const key = (await (await admin.post("/api/v1/ingest-keys", { data: { name: `e2e-env-${run}` } })).json()).key;
    for (const f of flows) {
      const mk = await admin.post("/api/v1/integrations", {
        data: { slug: f.service, name: f.name, matchers: [{ operator: "equals", value: f.service }] },
      });
      expect(mk.ok(), await mk.text()).toBeTruthy();
      integrations.push((await mk.json()).integration.id);
      const sent = await admin.post(`${INGEST_URL}/v1/traces`, {
        headers: { Authorization: `Bearer ${key}`, "Content-Type": "application/x-protobuf" },
        data: encodeTraceExport(f.service, [{ name: "POST /e2e/fail", error: true }], { "deployment.environment.name": f.env }),
        failOnStatusCode: false,
      });
      test.skip(!sent.ok(), `cell-ingest not reachable at ${INGEST_URL}`);
      const rule = await admin.post("/api/v1/alert-rules", {
        data: {
          name: `${f.name} fails`,
          severity: "critical",
          enabled: true,
          signal: "trace",
          integration_id: integrations[integrations.length - 1],
          evaluation_seconds: 30,
          trace_error_spec: { threshold: 1, window_seconds: 900 },
        },
      });
      expect(rule.status(), await rule.text()).toBe(201);
      const r = await rule.json();
      rules.push(r.id ?? r.rule?.id);
    }
    // Both fire, each for its environment.
    await expect
      .poll(
        async () => {
          const r = await (await admin.get("/api/v1/alert-instances?limit=200")).json();
          return (r.instances ?? [])
            .filter((i: { rule_name: string; state: string }) => i.state === "firing" && i.rule_name.includes(run))
            .map((i: { environment?: string }) => i.environment)
            .sort();
        },
        { timeout: 120_000, intervals: [2000] },
      )
      .toEqual(["production", "test"]);

    const menu = page.getByTestId("environment-menu");
    const card = (name: string) => page.locator("main").getByText(name, { exact: true }).first();
    const nav = page.getByRole("navigation");
    const alertEnvironments = page.locator("main").getByTestId("alert-environment");

    // Everything, until somebody chooses.
    await page.goto("/stuck");
    await expect(menu.getByRole("button")).toHaveText("All environments");
    await expect(page.locator("main").getByText(trial.service).first()).toBeVisible();

    await choose(page, "All production environments");
    await expect(page).toHaveURL(/\?env=%40production$/);
    await expect(page.locator("main").getByText(live.service).first()).toBeVisible();
    await expect(page.locator("main").getByText(trial.service)).toHaveCount(0);

    // Through the menu, which links to plain paths.
    await nav.getByRole("link", { name: "Alerts" }).click();
    await expect(page).toHaveURL(/\/alerts\?env=%40production$/);
    await expect(alertEnvironments.filter({ hasText: "production" }).first()).toBeVisible();
    await expect(alertEnvironments.filter({ hasText: "test" })).toHaveCount(0);

    await nav.getByRole("link", { name: "Dashboard" }).click();
    await expect(page).toHaveURL(/\/health\?env=%40production$/);
    await expect(card(live.name)).toBeVisible();
    const read = await page.waitForResponse((r) => r.url().includes("/api/v1/integrations?"), { timeout: 20_000 });
    // The role by its token, or the environments that have it.
    const envs = new URL(read.url()).searchParams.getAll("env");
    expect(envs.length).toBeGreaterThan(0);
    for (const env of envs) expect(env).toMatch(/^@?production$/);

    // The next visit, in a tab of its own, starts there too.
    const next = await page.context().newPage();
    await next.goto("/alerts");
    await expect(next.getByTestId("environment-menu").getByRole("button")).toHaveText("Production");
    await expect(next).toHaveURL(/\?env=%40production$/);
    await next.close();

    // The search finds what runs here and says what does not.
    const search = page.getByRole("combobox", { name: "Search everything" });
    await search.fill(`e2e-env-`);
    await search.fill(run);
    await expect(page.getByRole("option").filter({ hasText: live.name })).toBeVisible({ timeout: 60_000 });
    await expect(page.getByRole("option").filter({ hasText: trial.name })).toHaveCount(0);
    await expect(page.getByTestId("search-elsewhere")).toBeVisible();
    await search.press("Escape");

    // An integration that does not run in production says where it does.
    await page.goto(`/integrations/${integrations[1]}`);
    const notice = page.getByTestId("environment-notice");
    await expect(notice).toContainText("No traffic in production in the last 7 days. Seen in test.");
    await notice.getByRole("button", { name: "test" }).click();
    await expect(page).toHaveURL(/\?env=test$/);
    await expect(notice).toHaveCount(0);

    // And back to everything.
    await choose(page, "All environments");
    await expect(page).not.toHaveURL(/env=/);
    await nav.getByRole("link", { name: "Alerts" }).click();
    await expect(alertEnvironments.filter({ hasText: "test" }).first()).toBeVisible();
  } finally {
    for (const id of rules) await admin.delete(`/api/v1/alert-rules/${id}`);
    for (const id of integrations) await admin.delete(`/api/v1/integrations/${id}`);
  }
});
