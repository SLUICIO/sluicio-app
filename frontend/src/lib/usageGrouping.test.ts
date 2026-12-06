// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { describe, expect, it } from "vitest";
import type { UsageReportResponse } from "../api/types";
import { groupSignal, groupSignals, NOT_IN_INTEGRATION, signalTotal } from "./usageGrouping";

const logs = [
  { service_name: "hub", rows: 100, est_bytes: 1000, covered: true },
  { service_name: "erp", rows: 10, est_bytes: 300, covered: false },
  { service_name: "stray", rows: 5, est_bytes: 50, covered: false },
];
const integrations = [
  { name: "Orders", services: ["hub", "erp", "quiet"] },
  { name: "Stock", services: ["hub"] },
  { name: "Empty", services: ["quiet"] },
];

describe("groupSignal", () => {
  it("rolls services up by integration, a shared one in each, the rest apart", () => {
    expect(groupSignal(logs, "integration", integrations)).toEqual([
      { group: "Orders", services: 2, rows: 110, est_bytes: 1300, covered: 1 },
      { group: "Stock", services: 1, rows: 100, est_bytes: 1000, covered: 1 },
      { group: NOT_IN_INTEGRATION, services: 1, rows: 5, est_bytes: 50, covered: 0 },
    ]);
  });

  it("is one row per service when grouped by service", () => {
    expect(groupSignal(logs, "service", integrations).map((r) => [r.group, r.rows, r.covered])).toEqual([
      ["hub", 100, 1],
      ["erp", 10, 0],
      ["stray", 5, 0],
    ]);
  });
});

describe("groupSignals", () => {
  const report = {
    traces: { services: [{ service_name: "hub", rows: 7, est_bytes: 70, covered: false }] },
    metrics: { services: [{ service_name: "erp", rows: 40, est_bytes: 400, covered: true }] },
    logs: { services: logs },
  } as unknown as UsageReportResponse;

  it("puts every signal of a service on one row", () => {
    const hub = groupSignals(report, "service", []).find((r) => r.group === "hub");
    expect(hub).toEqual({ group: "hub", services: 1, spans: 7, metric_points: 0, logs: 100, est_bytes: 1070 });
  });

  it("adds the signals of an integration's members", () => {
    const orders = groupSignals(report, "integration", integrations).find((r) => r.group === "Orders");
    expect(orders).toEqual({ group: "Orders", services: 2, spans: 7, metric_points: 40, logs: 110, est_bytes: 1770 });
  });
});

describe("signalTotal", () => {
  it("counts each service once", () => {
    expect(signalTotal(logs)).toEqual({ services: 3, rows: 115, est_bytes: 1350, covered: 1 });
    expect(signalTotal(undefined)).toEqual({ services: 0, rows: 0, est_bytes: 0, covered: 0 });
  });
});
