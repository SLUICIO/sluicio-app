// SPDX-License-Identifier: FSL-1.1-Apache-2.0
import { describe, expect, it, vi } from "vitest";

vi.mock("../CodeEditor", () => ({ default: () => null }));
const { trimConditions } = await import("./TrimIngestionPanel");

describe("a trim as collector conditions", () => {
  it("writes what the copied config writes, each in its context", () => {
    const got = trimConditions(
      ["rabbitmq.node.mem", "rabbitmq.node.disk", "jvm.gc"],
      ["rabbitmq."],
      [
        { metric: "http.server.duration", key: "http.route", value: "/health" },
        // Already dropped whole: no series condition for it.
        { metric: "jvm.gc", key: "gc", value: "young" },
      ],
      [
        { service: "orders", floor: "warn" },
        { service: "audit", floor: "all" },
      ],
      [
        { service: "noisy", mode: "drop" },
        { service: "busy", mode: "sample" },
      ],
    );
    expect(got).toEqual([
      // The backslash doubled, as OTTL reads it.
      { context: "metric", condition: 'IsMatch(name, "^rabbitmq\\\\.")' },
      { context: "metric", condition: 'name == "jvm.gc"' },
      {
        context: "datapoint",
        condition: 'metric.name == "http.server.duration" and attributes["http.route"] == "/health"',
      },
      { context: "log_record", condition: 'resource.attributes["service.name"] == "audit"' },
      {
        context: "log_record",
        condition: 'resource.attributes["service.name"] == "orders" and severity_number < SEVERITY_NUMBER_WARN',
      },
      // Sampling is a processor of its own, not a filter condition.
      { context: "span", condition: 'resource.attributes["service.name"] == "noisy"' },
    ]);
  });
});
