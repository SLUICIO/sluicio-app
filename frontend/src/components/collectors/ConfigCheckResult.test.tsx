// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import ConfigCheckResult, { configErrors } from "./ConfigCheckResult";

const err = (n: number) => ({
  severity: "error",
  message: `Problem ${n}.`,
  path: `receivers.r${n}`,
  line: n,
});

describe("what OTelFlow found", () => {
  it("names each error by line and path, so it can be found without OTelFlow", () => {
    render(
      <ConfigCheckResult
        validation={{
          valid: false,
          checked_version: "0.166.0",
          diagnostics: [
            {
              severity: "error",
              message: "Missing required field 'scrapers'.",
              path: "receivers.host_metrics",
              line: 42,
              hint: "Add at least one scraper.",
            },
            { severity: "warning", message: "Unused.", path: "extensions.x" },
          ],
        }}
        detailsHref="/otelflow/#share=abc"
      />,
    );
    expect(
      screen.getByText(/OTelFlow found 1 error \(collector v0\.166\.0\)/),
    ).toBeTruthy();
    const item = screen.getByRole("listitem");
    expect(item.textContent).toBe(
      "Line 42, receivers.host_metrics: Missing required field 'scrapers'. Add at least one scraper.",
    );
    // The warning stays in OTelFlow, which the link says.
    expect(screen.queryByText(/Unused/)).toBeNull();
    const link = screen.getByRole("link", { name: "Open in OTelFlow" });
    expect(link.getAttribute("href")).toBe("/otelflow/#share=abc");
    expect(link.parentElement?.textContent).toMatch(
      /1 warning beside the errors/,
    );
  });

  it("lists the first eight and counts the rest", () => {
    const diagnostics = Array.from({ length: 11 }, (_, i) => err(i + 1));
    render(<ConfigCheckResult validation={{ valid: false, diagnostics }} />);
    const items = screen.getAllByRole("listitem");
    expect(items).toHaveLength(9);
    expect(items[8].textContent).toBe("and 3 more");
    expect(configErrors({ valid: false, diagnostics })).toHaveLength(11);
  });

  it("says when there is nothing wrong", () => {
    render(
      <ConfigCheckResult validation={{ valid: true, diagnostics: null }} />,
    );
    expect(
      screen.getByText(
        /OTelFlow found no errors \(against OTelFlow's default version\)/,
      ),
    ).toBeTruthy();
    expect(screen.queryByRole("list")).toBeNull();
  });
});
