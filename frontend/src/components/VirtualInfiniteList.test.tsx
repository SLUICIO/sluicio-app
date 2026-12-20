// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { useEffect } from "react";
import { render } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import VirtualInfiniteList from "./VirtualInfiniteList";

const rows = (n: number) => Array.from({ length: n }, (_, i) => `row ${i}`);

function list(items: string[], loadMore = () => {}, mounted = () => {}) {
  function Cell({ text }: { text: string }) {
    useEffect(() => mounted(), []);
    return <span>{text}</span>;
  }
  return { Cell, draw: (its = items) => (
    <VirtualInfiniteList items={its} hasMore loadingMore={false} loadMore={loadMore} gridTemplate="1fr"
      header={null} height={400} rowHeight={40} itemKey={(r) => r} renderRow={(r) => <Cell text={r} />} />
  ) };
}

describe("VirtualInfiniteList", () => {
  // The row was declared inside the list, so every render of the page
  // threw away each visible row and built it again.
  it("keeps its rows when the page around it renders", () => {
    const mounted = vi.fn();
    const { draw } = list(rows(300), () => {}, mounted);
    const { rerender } = render(draw());
    const before = mounted.mock.calls.length;
    expect(before).toBeGreaterThan(5);
    rerender(draw());
    rerender(draw());
    expect(mounted.mock.calls.length).toBe(before);
  });

  it("asks for the next page well before the end", () => {
    const loadMore = vi.fn();
    render(list(rows(300), loadMore).draw());
    expect(loadMore).not.toHaveBeenCalled();
    render(list(rows(60), loadMore).draw());
    expect(loadMore).toHaveBeenCalled();
  });

  // The visible range does not change when rows arrive below it, so the
  // list itself reports nothing.
  it("asks again when the page that came did not reach far enough", () => {
    const loadMore = vi.fn();
    const { draw } = list(rows(20), loadMore);
    const { rerender } = render(draw());
    loadMore.mockClear();
    rerender(draw(rows(40)));
    expect(loadMore).toHaveBeenCalledTimes(1);
  });
});
