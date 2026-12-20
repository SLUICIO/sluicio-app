// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { MessageFilter, MessageSearchRequest } from "../api/types";

type Answer = { results: { trace_id: string }[]; next_cursor?: object };
const asked: { req: MessageSearchRequest; answer: (a: Answer) => Promise<void> }[] = [];
vi.mock("../api/client", () => ({
  api: {
    searchMessages: (req: MessageSearchRequest) =>
      new Promise((resolve) => {
        asked.push({
          req,
          answer: async (a) => {
            await act(async () => resolve(a));
          },
        });
      }),
  },
}));

const { FIRST_PAGE, NEXT_PAGE, useMessageSearch } = await import("./useMessageSearch");

const row = (fieldPath: string, value: string): MessageFilter => ({ field: "payload", fieldPath, op: "equals", value });
const page = (...ids: string[]): Answer => ({
  results: ids.map((trace_id) => ({ trace_id })),
  next_cursor: { first_match_nano: "1", trace_id: ids[ids.length - 1] },
});
const wait = (ms: number) => act(async () => void vi.advanceTimersByTime(ms));
const ids = (r: { trace_id: string }[]) => r.map((x) => x.trace_id).join();

beforeEach(() => {
  asked.length = 0;
  vi.useFakeTimers();
});
afterEach(() => vi.useRealTimers());

const render = (filters: MessageFilter[] | null, range = "7d") =>
  renderHook((p: { filters: MessageFilter[] | null; range: string }) => useMessageSearch(p), {
    initialProps: { filters, range },
  });

describe("useMessageSearch", () => {
  it("searches at once, and waits only for typing", async () => {
    const { rerender } = render([]);
    await wait(0);
    expect(asked).toHaveLength(1);
    rerender({ filters: [row("order.id", "4")], range: "7d" });
    rerender({ filters: [row("order.id", "42")], range: "7d" });
    await wait(100);
    expect(asked).toHaveLength(1);
    await wait(300);
    expect(asked).toHaveLength(2);
    expect(asked[1].req.filters[0].value).toBe("42");
    rerender({ filters: [row("order.id", "42")], range: "1h" });
    await wait(0);
    expect(asked).toHaveLength(3);
  });

  // The rows an integration offers arrive without a value, right after the
  // first search: the list was read twice on every visit.
  it("does not search again for a row that has no value yet", async () => {
    const { rerender } = render([]);
    await wait(0);
    rerender({ filters: [row("order.id", ""), row("customer", " ")], range: "7d" });
    await wait(1000);
    expect(asked).toHaveLength(1);
  });

  it("waits for a scope that is not known yet", async () => {
    const { rerender } = render(null);
    await wait(1000);
    expect(asked).toHaveLength(0);
    rerender({ filters: [], range: "7d" });
    await wait(0);
    expect(asked).toHaveLength(1);
  });

  it("appends the next pages, one at a time", async () => {
    const { result } = render([]);
    await wait(0);
    await asked[0].answer(page("a", "b"));
    act(() => {
      result.current.loadMore();
      result.current.loadMore();
    });
    expect(asked.map((a) => a.req.limit)).toEqual([FIRST_PAGE, NEXT_PAGE]);
    await asked[1].answer({ results: [{ trace_id: "c" }] });
    expect(ids(result.current.results)).toBe("a,b,c");
    expect(result.current.hasMore).toBe(false);
  });

  it("drops an answer to a question that has changed since", async () => {
    const { result, rerender } = render([]);
    await wait(0);
    await asked[0].answer(page("a"));
    act(() => result.current.loadMore());
    rerender({ filters: [], range: "1h" });
    await wait(0);
    await asked[2].answer(page("new"));
    await asked[1].answer(page("old"));
    expect(ids(result.current.results)).toBe("new");
    expect(result.current.loadingMore).toBe(false);
  });
});
