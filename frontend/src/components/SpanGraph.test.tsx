// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { SpanSummary } from "../api/types";

vi.mock("../lib/useProductName", () => ({ useProductName: () => "Sluicio" }));
const { default: SpanGraph } = await import("./SpanGraph");

const span = (span_id: string, span_name: string, o: Partial<SpanSummary> = {}): SpanSummary => ({
  timestamp: "2026-08-09T12:00:00.000Z",
  trace_id: "t",
  span_id,
  span_name,
  service_name: "orders-documentation-transfer",
  span_kind: "Internal",
  status_code: "Unset",
  duration_ms: 10,
  ...o,
});
// Every text of the boxes, as read on screen.
const texts = (c: HTMLElement) => [...c.querySelectorAll("svg g text")].map((t) => t.textContent);

describe("SpanGraph", () => {
  // Reported: every box repeated the same shortened service name, and the
  // step's own name was cut to make room.
  it("says a single service once, and the steps' names in full", () => {
    const long = "Pipeline.orders-documentation-transfer.Outbound";
    const { container } = render(<SpanGraph spans={[span("a", long), span("b", "Step.Enqueue", { parent_span_id: "a" })]} />);
    expect(screen.getByText("orders-documentation-transfer")).toBeTruthy();
    expect(texts(container)).toEqual([long, "10 ms", "Step.Enqueue", "10 ms"]);
  });

  it("names the service where it changes", () => {
    const { container } = render(
      <SpanGraph
        spans={[
          span("a", "receive"),
          span("b", "send", { parent_span_id: "a" }),
          span("c", "store", { parent_span_id: "b", service_name: "archive", status_code: "Error" }),
        ]}
      />,
    );
    expect(texts(container)).toEqual([
      "receive",
      "in orders-documentation-transfer · 10 ms",
      "send",
      "10 ms",
      "store",
      "failed · in archive · 10 ms",
    ]);
  });

  it("names another message and which way it went", () => {
    const head = { trace_id: "t2", service_name: "billing", span_name: "invoice", started_at: "", span_count: 3, has_error: false };
    const { container } = render(<SpanGraph spans={[span("a", "receive")]} continuedInto={[{ ...head, from_span_id: "a" }]} />);
    expect(texts(container)).toContain("went on to billing ▶");
    expect(container.querySelectorAll("path[stroke-dasharray]")).toHaveLength(1);
  });
});
