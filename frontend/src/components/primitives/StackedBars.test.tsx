// SPDX-License-Identifier: FSL-1.1-Apache-2.0
import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import StackedBars from "./StackedBars";

const at = (m: number) => new Date(Date.UTC(2026, 11, 14, 10, m)).toISOString();
const bars = [
  { start: at(0), values: [10, 0] },
  { start: at(5), values: [7000, 1] },
  { start: at(10), values: [0, 0] },
  { start: at(15), values: [3, 2] },
];
const segments = [
  { label: "delivered", color: "var(--primary)" },
  { label: "failed", color: "var(--err)" },
];

describe("StackedBars", () => {
  beforeEach(() => {
    vi.spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue({
      left: 0, top: 0, width: 400, height: 80, right: 400, bottom: 80, x: 0, y: 0, toJSON: () => ({}),
    } as DOMRect);
  });
  const draw = () => {
    const onBrush = vi.fn();
    const onPick = vi.fn();
    render(<StackedBars bars={bars} stepSeconds={300} segments={segments} label="Traffic" onBrush={onBrush} onPick={onPick} pickHint="Click me" />);
    return { onBrush, onPick, plot: screen.getByRole("img", { name: "Traffic" }) };
  };

  it("names the bucket under the pointer and its counts", () => {
    const { plot } = draw();
    fireEvent.mouseMove(plot, { clientX: 150 });
    const tip = screen.getByRole("tooltip");
    expect(tip).toHaveTextContent("1 failed");
    expect(tip).toHaveTextContent("Click me");
    fireEvent.mouseLeave(plot);
    expect(screen.queryByRole("tooltip")).toBeNull();
  });

  it("draws one failure among thousands", () => {
    const { plot } = draw();
    const failed = plot.children[1].children[1] as HTMLElement;
    expect(failed.style.height).toMatch(/^max\(2px/);
  });

  it("takes a click as one bucket and a drag, either way, as the period it covers", () => {
    const { plot, onBrush, onPick } = draw();
    fireEvent.mouseDown(plot, { clientX: 150 });
    fireEvent.mouseUp(plot, { clientX: 160 });
    expect(onPick).toHaveBeenCalledWith(at(5), at(10));
    expect(onBrush).not.toHaveBeenCalled();
    fireEvent.mouseDown(plot, { clientX: 350 });
    fireEvent.mouseUp(plot, { clientX: 120 });
    expect(onBrush).toHaveBeenCalledWith(at(5), at(20));
    expect(onPick).toHaveBeenCalledTimes(1);
  });
});
