// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { describe, expect, it } from "vitest";
import { groupByIntegration, NOT_IN_INTEGRATION } from "./usageGrouping";

describe("groupByIntegration", () => {
  const services = [
    { service_name: "hub", rows: 100, est_bytes: 1000, covered: true },
    { service_name: "erp", rows: 10, est_bytes: 300, covered: false },
    { service_name: "stray", rows: 5, est_bytes: 50, covered: false },
  ];

  it("sums members, counts a shared service in each integration, and keeps the rest apart", () => {
    const rows = groupByIntegration(services, [
      { name: "Orders", services: ["hub", "erp", "quiet"] },
      { name: "Stock", services: ["hub"] },
      { name: "Empty", services: ["quiet"] },
    ]);
    expect(rows).toEqual([
      { group: "Orders", services: 2, rows: 110, est_bytes: 1300, covered: 1 },
      { group: "Stock", services: 1, rows: 100, est_bytes: 1000, covered: 1 },
      { group: NOT_IN_INTEGRATION, services: 1, rows: 5, est_bytes: 50, covered: 0 },
    ]);
  });

  it("has no unassigned row when every service belongs somewhere", () => {
    const rows = groupByIntegration(services.slice(0, 2), [{ name: "Orders", services: ["hub", "erp"] }]);
    expect(rows.map((r) => r.group)).toEqual(["Orders"]);
  });
});
