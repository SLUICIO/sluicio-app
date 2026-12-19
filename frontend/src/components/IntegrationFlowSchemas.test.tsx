// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// A schema named in a service's box opens the schema, and the rest of the box
// still selects the service. The lines are drawn only where the browser has
// measured the boxes, so their labels are tried in e2e/tests/schemas.spec.ts.

import { fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { beforeAll, describe, expect, it, vi } from "vitest";
import IntegrationFlow from "./IntegrationFlow";
import type { FlowSchemaRef } from "../api/types";
import { SchemaViewerContext } from "../lib/schemaViewer";

describe("schemas in a service's box", () => {
  beforeAll(() => {
    vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  });

  it("opens the schema, and counts the ones there is no room for", () => {
    const schemas: FlowSchemaRef[] = ["A", "B", "C", "D", "E"].map((name) => ({ schema_id: `id-${name}`, name, version: "2", direction: "out" }));
    const open = vi.fn();
    const select = vi.fn();
    render(
      <MemoryRouter>
        <SchemaViewerContext.Provider value={open}>
          <IntegrationFlow nodes={[{ service_name: "shop", trace_count: 3, error_trace_count: 0 }]} edges={[]} serviceSchemas={{ shop: schemas }} onSelect={select} />
        </SchemaViewerContext.Provider>
      </MemoryRouter>,
    );
    fireEvent.click(screen.getByTitle("Open the outgoing schema A · 2"));
    expect(open).toHaveBeenLastCalledWith({ id: "id-A", name: "A", version: "2" });

    fireEvent.click(screen.getByText("+2"));
    const list = screen.getByRole("dialog", { name: "Schemas of shop" });
    expect(list.textContent).toBe("A · 2sendsB · 2sendsC · 2sendsD · 2sendsE · 2sends");
    fireEvent.click(screen.getByRole("button", { name: "E · 2" }));
    expect(open).toHaveBeenLastCalledWith({ id: "id-E", name: "E", version: "2" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(select).not.toHaveBeenCalled();

    fireEvent.click(screen.getByText("shop"));
    expect(select).toHaveBeenCalledWith("shop");
  });
});
