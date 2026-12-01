// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { act, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AUTO_REFRESH_MS, AutoRefreshProvider, useAutoRefresh, useAutoRefreshActive } from "./autoRefresh";

const wrapper = ({ children }: { children: ReactNode }) => <AutoRefreshProvider>{children}</AutoRefreshProvider>;

let hidden = false;
beforeEach(() => {
  vi.useFakeTimers();
  hidden = false;
  Object.defineProperty(document, "hidden", { configurable: true, get: () => hidden });
});
afterEach(() => vi.useRealTimers());

const setHidden = (h: boolean) => {
  hidden = h;
  document.dispatchEvent(new Event("visibilitychange"));
};

describe("useAutoRefresh", () => {
  it("moves once per interval while the tab is visible", () => {
    const { result } = renderHook(() => useAutoRefresh(), { wrapper });
    expect(result.current).toBe(0);
    act(() => vi.advanceTimersByTime(AUTO_REFRESH_MS * 3));
    expect(result.current).toBe(3);
  });

  // A page left open in a background tab must not read the cell for nobody.
  it("does not move while the tab is hidden, and reads at once on return", () => {
    const { result } = renderHook(() => useAutoRefresh(), { wrapper });
    act(() => setHidden(true));
    act(() => vi.advanceTimersByTime(AUTO_REFRESH_MS * 5));
    expect(result.current).toBe(0);
    act(() => setHidden(false));
    expect(result.current).toBe(1);
  });

  it("does not read twice when the tab returns before the next interval", () => {
    const { result } = renderHook(() => useAutoRefresh(), { wrapper });
    act(() => vi.advanceTimersByTime(AUTO_REFRESH_MS));
    act(() => setHidden(true));
    act(() => setHidden(false));
    expect(result.current).toBe(1);
  });
});

// The top bar says "live" only while an open page actually refreshes.
describe("useAutoRefreshActive", () => {
  it("is true only while a refreshing page is mounted", () => {
    const { result, rerender } = renderHook(
      ({ on }: { on: boolean }) => {
        useAutoRefresh(on);
        return useAutoRefreshActive();
      },
      { wrapper, initialProps: { on: false } },
    );
    expect(result.current).toBe(false);
    rerender({ on: true });
    expect(result.current).toBe(true);
    rerender({ on: false });
    expect(result.current).toBe(false);
  });
});
