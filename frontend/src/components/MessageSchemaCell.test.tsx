// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The schema cell names the first schema of a message and counts the
// others; a type that is not in the catalogue is text, never a link.

import { fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it, vi } from "vitest";
import MessageSchemaCell, { SpanSchemaInfo } from "./MessageSchemaCell";
import type { MessageSchemas } from "../api/types";

const order: MessageSchemas = {
  schemas: [
    { id: "1", name: "Order placed", services: [{ service: "shop", direction: "out" }, { service: "erp", direction: "in" }] },
    { name: "shipment.booked", services: [{ service: "erp", direction: "out" }] },
  ],
  more: 2,
};

describe("MessageSchemaCell", () => {
  it("links the first schema and lists who did what with each", () => {
    const onRow = vi.fn();
    render(
      <MemoryRouter>
        <div onClick={onRow}>
          <MessageSchemaCell schemas={order} loading={false} />
        </div>
      </MemoryRouter>,
    );
    const first = screen.getByRole("link", { name: "Order placed" });
    expect(first.getAttribute("href")).toBe("/schemas?q=Order%20placed");
    expect(first.title).toBe("Order placed: shop sends, erp receives");

    fireEvent.click(screen.getByRole("button", { name: "+3" }));
    expect(onRow).not.toHaveBeenCalled();
    const text = screen.getByRole("dialog", { name: "Schemas of this message" }).textContent;
    expect(text).toBe("Order placedshop sendserp receivesshipment.bookederp sendsand 2 more");
    expect(screen.queryByRole("link", { name: "shipment.booked" })).toBeNull();
  });

  it("tells loading from a message without one", () => {
    const { rerender } = render(<MessageSchemaCell loading />);
    expect(screen.getByText("…")).toBeTruthy();
    rerender(<MessageSchemaCell schemas={{ schemas: [] }} loading={false} />);
    expect(screen.getByTitle("No schema in this message's telemetry")).toBeTruthy();
  });

  it("says what a step sent it as when the catalogue calls it something else", () => {
    render(
      <MemoryRouter>
        <SpanSchemaInfo schema={{ id: "1", name: "Order placed", direction: "in", value: "order.placed.v1" }} />
      </MemoryRouter>,
    );
    expect(screen.getByText("receives")).toBeTruthy();
    expect(screen.getByText("· sent as order.placed.v1")).toBeTruthy();
  });
});
