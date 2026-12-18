// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it } from "vitest";
import type { FlowSchemaRef } from "../api/types";
import IntegrationSchemas from "./IntegrationSchemas";

const placed = { schema_id: "1", name: "OrderPlaced", version: "1.0", format: "json" };
const schemas: Record<string, FlowSchemaRef[]> = {
  shop: [
    { schema_id: "2", name: "CheckoutRequest", direction: "in", manual: true },
    { ...placed, direction: "out", manual: true, observed: true },
  ],
  warehouse: [
    { ...placed, direction: "in", observed: true },
    { schema_id: "3", name: "OrderPlaced", version: "2.0", direction: "out", manual: true },
  ],
};
const show = (services: string[], by = schemas) =>
  render(
    <MemoryRouter>
      <IntegrationSchemas services={services} schemas={by} />
    </MemoryRouter>,
  );

describe("IntegrationSchemas", () => {
  it("says what each service receives and sends, and who is on the other end", () => {
    show(["shop", "warehouse", "quiet"]);
    const [, shop, warehouse, ...rest] = screen.getAllByRole("row");
    expect(rest).toHaveLength(0);
    const [, inCell, outCell] = within(shop).getAllByRole("cell");
    expect(inCell).toHaveTextContent(/^CheckoutRequest\s*set by hand$/);
    expect(outCell).toHaveTextContent(/^OrderPlaced · 1.0 · json\s*to warehouse · set by hand, seen in telemetry$/);
    const cells = within(warehouse).getAllByRole("cell");
    expect(cells[1]).toHaveTextContent("from shop · seen in telemetry");
    // Another version is another schema: nobody here receives it.
    expect(cells[2]).toHaveTextContent(/^OrderPlaced · 2.0\s*set by hand$/);
  });

  it("has a Handles column only when something is handled", () => {
    show(["shop"]);
    expect(screen.queryByRole("columnheader", { name: "Handles" })).toBeNull();
    show(["x"], { x: [{ schema_id: "9", name: "Audit", direction: "handles", observed: true }] });
    expect(screen.getByRole("columnheader", { name: "Handles" })).toBeInTheDocument();
  });

  it("is not there when no service has a schema", () => {
    const { container } = show(["shop"], {});
    expect(container).toBeEmptyDOMElement();
  });
});
