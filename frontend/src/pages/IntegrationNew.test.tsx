// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// A stopped "Create integration" marks every empty required field, not
// only names one of them at the top of the page.

import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { beforeEach, describe, expect, it, vi } from "vitest";

const server = vi.hoisted(() => ({ created: 0 }));
vi.mock("../api/client", () => ({
  api: {
    listTags: () => Promise.resolve({ tags: [] }),
    listMetadataFields: () =>
      Promise.resolve({
        fields: [
          { id: "1", key: "owner", label: "Owner", type: "text", description: "", applies_to_integration: true, required: true },
          { id: "2", key: "tier", label: "Tier", type: "select", options: ["gold"], description: "", applies_to_integration: true, required: true },
          { id: "3", key: "note", label: "Note", type: "text", description: "", applies_to_integration: true, required: false },
        ],
      }),
    createIntegration: () => {
      server.created++;
      return Promise.resolve({ integration: { id: "i1" } });
    },
    setIntegrationMetadata: () => Promise.resolve({}),
  },
}));
vi.mock("../lib/useCurrentUser", () => ({ useCurrentUser: () => ({ can: () => true }) }));
vi.mock("../lib/usePageTitle", () => ({ usePageTitle: () => {} }));
vi.mock("../components/matcher/MembershipEditor", () => ({ default: () => null }));

const { default: IntegrationNew } = await import("./IntegrationNew");

const field = (name: RegExp) => screen.getByLabelText(name);
const marked = (name: RegExp) => field(name).getAttribute("aria-invalid") === "true";
const create = () => fireEvent.click(screen.getByRole("button", { name: "Create integration" }));

describe("New integration", () => {
  beforeEach(async () => {
    server.created = 0;
    render(
      <MemoryRouter>
        <IntegrationNew />
      </MemoryRouter>,
    );
    await screen.findByLabelText(/^Owner/);
  });

  it("marks nothing before the first try", () => {
    expect(document.querySelector('[aria-invalid="true"]')).toBeNull();
  });

  it("marks every empty required field and focuses the first", async () => {
    create();
    for (const name of [/^Name/, /^Slug/, /^Owner/, /^Tier/]) expect(marked(name)).toBe(true);
    expect(marked(/^Note/)).toBe(false);
    expect(screen.getByText('"Owner" is required.').id).toBe(field(/^Owner/).getAttribute("aria-describedby"));
    await waitFor(() => expect(document.activeElement).toBe(field(/^Name/)));
    expect(server.created).toBe(0);
  });

  it("drops a mark when its field is filled in, and then creates", async () => {
    create();
    fireEvent.change(field(/^Name/), { target: { value: "Order Sync" } });
    expect(marked(/^Name/)).toBe(false);
    expect(marked(/^Slug/)).toBe(false); // follows the name
    expect(marked(/^Owner/)).toBe(true);
    fireEvent.change(field(/^Owner/), { target: { value: "Ada" } });
    create();
    await waitFor(() => expect(document.activeElement).toBe(field(/^Tier/)));
    fireEvent.change(field(/^Tier/), { target: { value: "gold" } });
    create();
    await waitFor(() => expect(server.created).toBe(1));
  });

  it("says what is wrong with a slug that has other characters", () => {
    fireEvent.change(field(/^Name/), { target: { value: "Order Sync" } });
    fireEvent.change(field(/^Slug/), { target: { value: "Order Sync" } });
    create();
    expect(marked(/^Slug/)).toBe(true);
    expect(screen.getByText("Use lowercase letters, digits and dashes only.")).toBeTruthy();
  });
});
