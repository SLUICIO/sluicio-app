// SPDX-License-Identifier: FSL-1.1-Apache-2.0
import { describe, expect, it } from "vitest";
import type { TraceSearchResult } from "../api/types";
import { messageRowsToCsv } from "./messagesCsv";

const row = (trace_id: string, names: string[] = []): TraceSearchResult => ({
  trace_id,
  trace_start: "2026-12-18T10:00:00Z",
  duration_ms: 1,
  has_error: false,
  total_spans: 1,
  service_count: 1,
  matched_service: "shop",
  matched_span_name: "publish",
  attributes: {},
  schemas: { schemas: names.map((name) => ({ name, services: [] })) },
});

describe("messageRowsToCsv", () => {
  it("has a schemas column only where a message carried one", () => {
    expect(messageRowsToCsv([row("a")]).split("\r\n")[0]).not.toContain("schemas");
    const [header, first, second] = messageRowsToCsv([row("a", ["Order", "Shipment"]), row("b")]).split("\r\n");
    expect(header.endsWith(",attributes,schemas")).toBe(true);
    expect(first.endsWith(',"Order, Shipment"')).toBe(true);
    expect(second.split(",")).toHaveLength(header.split(",").length);
  });
});
