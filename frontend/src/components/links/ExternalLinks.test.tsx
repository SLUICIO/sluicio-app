// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The header only shows links: nothing when there are none, the link
// itself when there is one, a menu with every link when there are more.
// Links open in a new tab without handing over the opener.

import { describe, it, expect } from "vitest";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import ExternalLinks from "./ExternalLinks";

const many = Array.from({ length: 7 }, (_, i) => ({ label: `Link ${i + 1}`, url: `https://example.com/${i + 1}` }));

describe("ExternalLinks", () => {
  it("renders nothing when there are no links", () => {
    const { container } = render(<ExternalLinks links={[]} />);
    expect(container).toBeEmptyDOMElement();
  });

  it("shows a single link as the link itself, opened without the opener", () => {
    render(<ExternalLinks links={[{ label: "", url: "https://www.example.com/runbook" }]} />);
    const a = screen.getByRole("link");
    expect(a).toHaveAttribute("target", "_blank");
    expect(a.getAttribute("rel")).toContain("noopener");
    expect(a.textContent).toContain("example.com");
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("is one button with a count, and the menu lists every link in order", async () => {
    render(<ExternalLinks links={many} />);
    expect(screen.queryAllByRole("link")).toHaveLength(0);
    await userEvent.click(screen.getByRole("button", { name: /Links · 7/ }));
    const menu = screen.getByRole("dialog", { name: "Links" });
    const names = within(menu).getAllByRole("link").map((a) => a.textContent);
    expect(names).toHaveLength(7);
    expect(names[0]).toContain("Link 1");
    expect(names[6]).toContain("Link 7");
  });

  it("groups a system's member links under their service", async () => {
    render(
      <ExternalLinks
        links={[{ label: "Vendor support", url: "https://support.example.com" }]}
        memberLinks={[{ service: "sap-erp", label: "SAP console", url: "https://sap.example.com" }]}
      />,
    );
    await userEvent.click(screen.getByRole("button", { name: /Links · 2/ }));
    expect(within(screen.getByRole("dialog", { name: "Links" })).getByText("From sap-erp")).toBeInTheDocument();
  });
});
