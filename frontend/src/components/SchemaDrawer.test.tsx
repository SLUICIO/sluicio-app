// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// A schema opens beside the page it was opened from, and closes before what
// lies under it.

import { fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it, vi } from "vitest";
import SchemaLink from "./SchemaLink";
import { SchemaViewerProvider } from "./SchemaDrawer";

const getSchema = vi.fn();
vi.mock("../api/client", () => ({ api: { getSchema: (id: string) => getSchema(id) } }));

const page = () =>
  render(
    <MemoryRouter initialEntries={["/integrations/1/messages"]}>
      <SchemaViewerProvider>
        <SchemaLink schema={{ id: "7", name: "order.created" }} />
      </SchemaViewerProvider>
    </MemoryRouter>,
  );

describe("SchemaDrawer", () => {
  it("shows the schema, and Escape closes only it", async () => {
    getSchema.mockResolvedValue({
      schema: { id: "7", name: "order.created", version: "2", kind: "schema", description: "A new order", format: "", content: "", origin: "discovered" },
      usage: [{ schema_id: "7", service_name: "erp", direction: "in", manual: true, observed: false }],
    });
    const under = vi.fn();
    document.addEventListener("keydown", under);
    page();
    fireEvent.click(screen.getByRole("button", { name: "order.created" }));
    const drawer = await screen.findByRole("dialog", { name: "order.created · 2" });
    expect(getSchema).toHaveBeenCalledWith("7");
    expect(drawer.textContent).toContain("A new order");
    expect(drawer.textContent).toContain("Nobody has added its content yet");
    expect(screen.getByRole("link", { name: /erp/ })).toBeTruthy();
    expect(screen.getByRole("link", { name: "Show in the schema catalogue" }).getAttribute("href")).toBe("/schemas?q=order.created");
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(under).not.toHaveBeenCalled();
    document.removeEventListener("keydown", under);
  });

  it("says so when it cannot be read", async () => {
    getSchema.mockRejectedValue(new Error("schema not found"));
    page();
    fireEvent.click(screen.getByRole("button", { name: "order.created" }));
    expect(await screen.findByText("Could not read the schema: schema not found")).toBeTruthy();
  });
});
