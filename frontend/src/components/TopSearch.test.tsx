// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The top-bar search: names at once and telemetry beside them, no answer
// to an earlier query on top of a later one, and Enter that opens what
// was typed rather than what was typed before it.

import { act, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

interface Call {
  q: string;
  part: string;
  signal: AbortSignal;
  resolve: (v: unknown) => void;
  reject: (e: Error) => void;
}
const calls = vi.hoisted(() => [] as unknown[]) as Call[];
vi.mock("../api/client", () => ({
  api: {
    globalSearch: (q: string, _w: string, part: string, signal: AbortSignal) =>
      new Promise((resolve, reject) => calls.push({ q, part, signal, resolve, reject })),
  },
}));
const { default: TopSearch } = await import("./TopSearch");

const group = (type: string, ...labels: string[]) => ({
  type,
  label: type,
  hits: labels.map((l) => ({ type, label: l, href: `/${type}/${l}` })),
  has_more: false,
});
const last = (q: string, part: string) => [...calls].reverse().find((c) => c.q === q && c.part === part)!;
const answer = (c: Call, ...groups: unknown[]) => act(async () => c.resolve({ query: c.q, groups }));

function Where() {
  const l = useLocation();
  return <span data-testid="at">{l.pathname + l.search}</span>;
}
const setup = () => {
  render(
    <MemoryRouter initialEntries={["/health"]}>
      <TopSearch />
      <Where />
    </MemoryRouter>,
  );
  return screen.getByRole("combobox");
};
const type = async (box: HTMLElement, v: string, wait = 400) => {
  fireEvent.change(box, { target: { value: v } });
  await act(async () => {
    vi.advanceTimersByTime(wait);
  });
};
const at = () => screen.getByTestId("at").textContent;

beforeEach(() => {
  vi.useFakeTimers();
  calls.length = 0;
});
afterEach(() => vi.useRealTimers());

describe("TopSearch", () => {
  it("shows names without waiting for telemetry, and appends telemetry below", async () => {
    const box = setup();
    await type(box, "order");
    await answer(last("order", "names"), group("integration", "Orders"));
    expect(screen.getByRole("option", { name: "Orders" })).toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveTextContent("Searching messages, logs and metrics");
    await answer(last("order", "telemetry"), group("message", "receive order"));
    expect(screen.getAllByRole("option").map((o) => o.textContent)).toEqual(["Orders", "receive order"]);
    expect(screen.getByRole("status")).toBeEmptyDOMElement();
  });

  it("asks once for a word typed in one go, and not for telemetry on one letter", async () => {
    const box = setup();
    for (const v of ["o", "or", "ord"]) await type(box, v, 50);
    await act(async () => {
      vi.advanceTimersByTime(400);
    });
    expect(calls.map((c) => `${c.part}:${c.q}`).sort()).toEqual(["names:ord", "telemetry:ord"]);
    calls.length = 0;
    await type(box, "x");
    expect(calls.map((c) => c.part)).toEqual(["names"]);
  });

  // A slow answer to "ord" used to replace the answer to "order".
  it("drops an earlier query, whatever its answer does", async () => {
    const box = setup();
    await type(box, "ord");
    const early = last("ord", "names");
    await type(box, "order");
    expect(early.signal.aborted).toBe(true);
    await answer(last("order", "names"), group("integration", "Orders"));
    await answer(early, group("integration", "Ordinary"));
    expect(screen.queryByText("Ordinary")).toBeNull();
    expect(screen.getByRole("option", { name: "Orders" })).toBeInTheDocument();
  });

  // Enter used to open the first hit of the query before.
  it("holds an early Enter until the answer to what was typed", async () => {
    const box = setup();
    await type(box, "ord");
    await answer(last("ord", "names"), group("integration", "Ordinary"));
    await type(box, "payroll", 10);
    fireEvent.keyDown(box, { key: "Enter" });
    expect(at()).toBe("/health");
    await act(async () => {
      vi.advanceTimersByTime(400);
    });
    await answer(last("payroll", "names"), group("integration", "Payroll"));
    expect(at()).toBe("/integration/Payroll");
    expect(box).toHaveValue("");
  });

  it("moves with the arrow keys and opens the marked hit", async () => {
    const box = setup();
    await type(box, "o");
    await answer(last("o", "names"), group("integration", "A", "B"), group("service", "C"));
    fireEvent.keyDown(box, { key: "ArrowDown" });
    fireEvent.keyDown(box, { key: "ArrowDown" });
    fireEvent.keyDown(box, { key: "ArrowDown" });
    expect(screen.getByRole("option", { selected: true })).toHaveTextContent("C");
    expect(box).toHaveAttribute("aria-activedescendant", screen.getByRole("option", { selected: true }).id);
    fireEvent.keyDown(box, { key: "ArrowUp" });
    fireEvent.keyDown(box, { key: "Enter" });
    expect(at()).toBe("/integration/B");
  });

  it("tells no matches, a failed search and a source without an answer apart", async () => {
    const box = setup();
    await type(box, "zzz");
    await answer(last("zzz", "names"));
    expect(screen.getByRole("status")).not.toHaveTextContent("No matches");
    await answer(last("zzz", "telemetry"));
    expect(screen.getByRole("status")).toHaveTextContent("No matches for “zzz”");

    await type(box, "slow");
    await answer(last("slow", "names"));
    await act(async () => last("slow", "telemetry").resolve({ query: "slow", groups: [], unavailable: ["message"] }));
    expect(screen.getByRole("status")).toHaveTextContent("No answer in time for messages");
    expect(screen.getByRole("status")).not.toHaveTextContent("No matches");

    await type(box, "broken");
    await act(async () => last("broken", "names").reject(new Error("500 query failed")));
    expect(screen.getByRole("status")).toHaveTextContent("Search failed: 500 query failed");
  });

  it("takes the cursor on the shortcut, from anywhere", () => {
    const box = setup();
    vi.spyOn(navigator, "platform", "get").mockReturnValue("Win32");
    expect(box).not.toHaveFocus();
    const e = new KeyboardEvent("keydown", { key: "k", ctrlKey: true, cancelable: true, bubbles: true });
    act(() => void document.body.dispatchEvent(e));
    expect(box).toHaveFocus();
    expect(e.defaultPrevented).toBe(true);
    vi.restoreAllMocks();
  });

  it("closes on Escape", async () => {
    const box = setup();
    await type(box, "o");
    await answer(last("o", "names"), group("integration", "A"));
    fireEvent.keyDown(box, { key: "Escape" });
    expect(screen.queryByRole("listbox")).toBeNull();
  });
});
