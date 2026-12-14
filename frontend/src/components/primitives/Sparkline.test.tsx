// SPDX-License-Identifier: FSL-1.1-Apache-2.0
import { describe, it, expect } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import Sparkline from "./Sparkline";
import { SparklineCursorContext, createSparklineCursor } from "../../lib/sparklineCursor";

// jsdom lays nothing out: give the hovered line a width to point into.
function giveWidth(el: Element, width: number) {
  el.getBoundingClientRect = () => ({ left: 0, top: 100, width, height: 40, right: width, bottom: 140, x: 0, y: 100, toJSON: () => ({}) });
}

describe("Sparkline", () => {
  it("names the hovered bucket and marks the same time on the other lines", () => {
    const cursor = createSparklineCursor();
    const { container } = render(
      <SparklineCursorContext.Provider value={cursor}>
        <Sparkline data={[1, 2, 3, 4, 5]} start="2026-12-14T10:00:00Z" stepSeconds={300} unit="messages" />
        <Sparkline data={[40, 50, 60]} start="2026-12-14T10:05:00Z" stepSeconds={300} unit="messages" />
      </SparklineCursorContext.Provider>,
    );
    const [first] = container.querySelectorAll(".sparkline");
    giveWidth(first, 400);
    // Three quarters along five points is the fourth: 10:15.
    fireEvent.mouseMove(first, { clientX: 300 });

    expect(container.querySelectorAll(".sparkline__marker")).toHaveLength(2);
    const tips = screen.getAllByRole("tooltip");
    expect(tips).toHaveLength(1);
    expect(tips[0].textContent).toContain("4 messages");

    fireEvent.mouseLeave(first);
    expect(container.querySelectorAll(".sparkline__marker")).toHaveLength(0);
    expect(screen.queryByRole("tooltip")).toBeNull();
  });

  it("stays a picture without times", () => {
    const { container } = render(<Sparkline data={[1, 2, 3]} />);
    expect(container.querySelector(".sparkline")).toBeNull();
    expect(container.querySelector("svg")).not.toBeNull();
  });
});
