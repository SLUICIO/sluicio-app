// SPDX-License-Identifier: Apache-2.0
//
// A member condition on a span-only attribute must not take the member's
// own metrics away from the integration.
//
// The shape: an integration picks its service and adds `pipeline.name
// exists`, so run-level traces stay out of its messages. The service's
// spans carry pipeline.name; its metric points never do. Applied to each
// point as written, the condition matched none of them: the integration's
// metric catalog was empty and a metric check bound to it read nothing in
// every environment, with no sign of why.
//
// So this asserts both halves: the messages are still narrowed by the
// condition, and the metrics are the member's, per environment. A check on
// a metric nobody reports says why it reads nothing.
import { test, expect, type APIRequestContext } from "@playwright/test";
import { logIn } from "./fixtures";
import { encodeGaugeExport, encodeTraceExport } from "./otlp";

const INGEST_URL = process.env.E2E_INGEST_URL || "http://localhost:4318";
const METRIC = "e2e.queue.depth";
const ENVS: Record<string, number> = { production: 5, test: 700 };

async function post(admin: APIRequestContext, key: string, path: string, data: Buffer): Promise<void> {
  const res = await admin.post(`${INGEST_URL}${path}`, {
    headers: { Authorization: `Bearer ${key}`, "Content-Type": "application/x-protobuf" },
    data,
    failOnStatusCode: false,
  });
  expect(res.ok(), `ingest ${path} failed: ${res.status()}`).toBeTruthy();
}

test("a span-only member condition keeps the member's metrics, per environment", async ({ page }) => {
  test.setTimeout(180_000);
  await logIn(page);
  const admin = page.request;
  const stamp = Date.now().toString(36);
  const service = `e2e-pipesvc-${stamp}`;
  const name = `Pipeline Metrics ${stamp}`;

  const keyRes = await admin.post("/api/v1/ingest-keys", {
    data: { name: `e2e-member-metrics-${stamp}` },
    failOnStatusCode: false,
  });
  expect(keyRes.ok(), `could not mint an ingest key (${keyRes.status()}): ${await keyRes.text()}`).toBeTruthy();
  const key = (await keyRes.json()).key as string;

  for (const [env, value] of Object.entries(ENVS)) {
    const resource = { "deployment.environment": env };
    // One flow trace (it carries pipeline.name) and one run-level trace
    // (it does not), so the condition has something to keep out.
    await post(
      admin,
      key,
      "/v1/traces",
      encodeTraceExport(
        service,
        [
          { name: "flow-step", attrs: { "pipeline.name": "orders" } },
          { name: "run-level", attrs: {} },
        ],
        resource,
      ),
    );
    await post(admin, key, "/v1/metrics", encodeGaugeExport(service, [{ name: METRIC, value }], resource));
  }

  const mk = await admin.post("/api/v1/integrations", {
    data: {
      slug: `pipeline-metrics-${stamp}`,
      name,
      matchers: [
        { attribute: "service.name", operator: "equals", value: service, match_group: 0, include_descendants: true },
        { attribute: "pipeline.name", operator: "exists", value: "", match_group: 0, include_descendants: true },
      ],
    },
  });
  expect(mk.ok(), `creating the integration failed: ${mk.status()} ${await mk.text()}`).toBeTruthy();
  const integrationId = (await mk.json()).integration.id as string;

  try {
    await expect
      .poll(
        async () => {
          const d = await (await admin.get(`/api/v1/integrations/${integrationId}?range=24h`)).json();
          return (d.services ?? []).length;
        },
        { timeout: 90_000 },
      )
      .toBeGreaterThan(0);

    // The condition still narrows the messages: the flow traces, not the
    // run-level ones.
    const msgs = await (
      await admin.post("/api/v1/messages/search", {
        data: { range: "1h", limit: 50, filters: [{ field: "integration", op: "is", value: name }] },
      })
    ).json();
    expect(msgs.total, "the run-level traces reached the integration's messages").toBe(Object.keys(ENVS).length);

    // The member's metric is in the integration's catalog.
    const catalog = await (
      await admin.get(`/api/v1/metric-catalog?range=1h&integration=${encodeURIComponent(name)}`)
    ).json();
    const names = (catalog.metrics ?? []).map((m: { name: string }) => m.name);
    expect(names, "the member's metric is missing from the integration's catalog").toContain(METRIC);

    // A check bound to the integration reads it, each environment its own.
    const spec = { metric_name: METRIC, aggregation: "last", operator: "gt", threshold: 100, for_window: "15m" };
    for (const [env, value] of Object.entries(ENVS)) {
      const preview = await (
        await admin.post(`/api/v1/alert-rules/preview?env=${env}`, { data: { spec, integration_id: integrationId } })
      ).json();
      expect(preview.has_data, `the check reads nothing in ${env}`).toBe(true);
      expect(preview.value, `${env} read another environment's point`).toBe(value);
      expect(preview.breached).toBe(value > 100);
    }

    // A metric nobody in the integration reports: the check says why.
    const missing = await (
      await admin.post("/api/v1/alert-rules/preview", {
        data: { spec: { ...spec, metric_name: "e2e.never.reported" }, integration_id: integrationId },
      })
    ).json();
    expect(missing.has_data).toBe(false);
    expect(missing.no_data_reason ?? "", "a check that reads nothing should say why").toContain(
      "No member or metric source",
    );
  } finally {
    await admin.delete(`/api/v1/integrations/${integrationId}`);
  }
});
