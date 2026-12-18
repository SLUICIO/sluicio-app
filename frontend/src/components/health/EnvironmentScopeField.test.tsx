// SPDX-License-Identifier: FSL-1.1-Apache-2.0
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

vi.mock("../../lib/useEnvironments", () => ({
  useIntegrationEnvironments: () => [{ environment: "production" }, { environment: "test" }],
}));

const { default: EnvironmentScopeField, envScopeLabel } = await import("./EnvironmentScopeField");

describe("the environments of a trace-completion rule", () => {
  it("offers all environments or some, in its own words", () => {
    const onChange = vi.fn();
    const field = (mode: "each" | "only") => (
      <EnvironmentScopeField scope="integration" integrationId="i1" value={{ mode, environments: [] }} onChange={onChange} perMessage />
    );
    const { rerender } = render(field("each"));
    expect(screen.getByLabelText("All environments")).toBeTruthy();
    expect(screen.queryByText(/Evaluated once per environment/)).toBeNull();

    fireEvent.click(screen.getByLabelText("Only these environments"));
    expect(onChange).toHaveBeenLastCalledWith({ mode: "only", environments: [] });
    rerender(field("only"));
    fireEvent.click(screen.getByLabelText("test"));
    expect(onChange).toHaveBeenLastCalledWith({ mode: "only", environments: ["test"] });
  });

  it("reads as a line in the list, and as nothing when it covers them all", () => {
    expect(envScopeLabel({ environment_mode: "only", environments: ["@production"] })).toBe("Only production environments");
    expect(envScopeLabel({ environment_mode: "only", environments: [""] })).toBe("Only (no environment)");
    expect(envScopeLabel({ environment_mode: "each", environments: [] })).toBe("");
  });
});
