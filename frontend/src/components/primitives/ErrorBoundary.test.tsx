// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import ErrorBoundary from "./ErrorBoundary";

let fail = true;
function Flaky() {
  if (fail) throw new Error("chunk failed");
  return <div>loaded</div>;
}

describe("ErrorBoundary", () => {
  it("shows the fallback instead of blanking, and retries", () => {
    const spy = vi.spyOn(console, "error").mockImplementation(() => {});
    render(
      <div>
        <span>page</span>
        <ErrorBoundary fallback={(retry, err) => <button onClick={retry}>retry {err.message}</button>}>
          <Flaky />
        </ErrorBoundary>
      </div>,
    );
    expect(screen.getByText("page")).toBeTruthy();
    fail = false;
    fireEvent.click(screen.getByText("retry chunk failed"));
    expect(screen.getByText("loaded")).toBeTruthy();
    spy.mockRestore();
  });
});
