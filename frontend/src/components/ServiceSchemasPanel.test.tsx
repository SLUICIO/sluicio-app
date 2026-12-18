// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// A service has several schemas in each direction, some set by hand and
// some seen in its telemetry. Editing sends only the ones set by hand.

import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { describe, expect, it, vi } from "vitest";
import ServiceSchemasPanel from "./ServiceSchemasPanel";
import type { ServiceSchemaLink } from "../api/types";

const link = (name: string, extra: Partial<ServiceSchemaLink>): ServiceSchemaLink => ({
  schema_id: `id-${name}`, name, origin: "manual", direction: "in", manual: true, observed: false, ...extra,
});

const schemas = [
  link("order.created", {}),
  link("order.changed", { origin: "discovered", manual: false, observed: true, environments: ["production"] }),
  link("invoice.sent", { direction: "out", observed: true }),
  link("audit.event", { direction: "handles", manual: false, observed: true }),
];

vi.mock("../api/client", () => ({
  api: { listSchemaNames: () => Promise.resolve({ schemas: schemas.map((s) => ({ id: s.schema_id, name: s.name, version: "" })) }) },
}));

describe("ServiceSchemasPanel", () => {
  it("lists every schema per direction and says who set it", () => {
    render(<MemoryRouter><ServiceSchemasPanel schemas={schemas} onSave={vi.fn()} /></MemoryRouter>);
    const row = (name: string) => screen.getByText(name).closest("tr")!.textContent;
    expect(row("In")).toContain("order.created Set by hand");
    expect(row("In")).toContain("order.changed Seen in production");
    expect(row("Out")).toContain("invoice.sent Set by hand, seen in telemetry");
    expect(row("Handles")).toContain("audit.event");
    expect(screen.getByRole("link", { name: "order.changed" }).getAttribute("href")).toBe("/schemas?q=order.changed");
  });

  it("has no Handles row without one, and a dash for an empty direction", () => {
    render(<MemoryRouter><ServiceSchemasPanel schemas={[]} onSave={vi.fn()} /></MemoryRouter>);
    expect(screen.queryByText("Handles")).toBeNull();
    expect(screen.getAllByText("-")).toHaveLength(2);
  });

  it("edits only what was set by hand", async () => {
    const onSave = vi.fn().mockResolvedValue(undefined);
    render(<MemoryRouter><ServiceSchemasPanel schemas={schemas} onSave={onSave} /></MemoryRouter>);
    fireEvent.click(screen.getByRole("button", { name: /Edit/ }));
    expect(screen.queryByRole("button", { name: "Remove order.changed from In" })).toBeNull();
    fireEvent.click(await screen.findByRole("button", { name: "Remove order.created from In" }));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onSave).toHaveBeenCalledWith({ in_schema_ids: [], out_schema_ids: ["id-invoice.sent"] }));
  });
});
