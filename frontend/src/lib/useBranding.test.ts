// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { describe, expect, it } from "vitest";
import { brandingLogoFor } from "./useBranding";

describe("brandingLogoFor", () => {
  const both = { logo: "light.svg", logo_dark: "dark.svg", entitled: true };

  it("draws the mark for the theme it is given", () => {
    expect(brandingLogoFor(both, "light")).toBe("light.svg");
    expect(brandingLogoFor(both, "dark")).toBe("dark.svg");
  });

  it("falls back to the light mark when there is no dark one", () => {
    expect(brandingLogoFor({ logo: "light.svg", entitled: true }, "dark")).toBe("light.svg");
  });
});
