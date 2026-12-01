// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// One refresh cadence for every page that shows live state.
//
// The top bar promised "Auto-refresh every 10s" on every page while each
// page decided for itself: the dashboard read every 10 s, an
// integration's overview every 30 s, and its Errors tab never, so an
// alert that fired while it was open did not show until a reload. A page
// that shows live state now asks for useAutoRefresh() and re-reads when
// the tick moves, and the top bar shows "live" only while such a page is
// open, so the indicator cannot claim what the page does not do.

import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from "react";

export const AUTO_REFRESH_MS = 10_000;

interface Registry {
  count: number;
  register: () => () => void;
}

const AutoRefreshContext = createContext<Registry | null>(null);

/** Wraps the app shell; tracks whether any open page refreshes. */
export function AutoRefreshProvider({ children }: { children: ReactNode }) {
  const [count, setCount] = useState(0);
  const register = useCallback(() => {
    setCount((n) => n + 1);
    return () => setCount((n) => n - 1);
  }, []);
  const value = useMemo(() => ({ count, register }), [count, register]);
  return <AutoRefreshContext.Provider value={value}>{children}</AutoRefreshContext.Provider>;
}

/** True while an open page refreshes on its own: the top bar's "live". */
export function useAutoRefreshActive(): boolean {
  return (useContext(AutoRefreshContext)?.count ?? 0) > 0;
}

/**
 * Shows "live" in the top bar while the calling page is open. For a page
 * that keeps its own refresh loop on AUTO_REFRESH_MS (the dashboard);
 * every other page uses useAutoRefresh, which calls this.
 */
export function useAutoRefreshIndicator(enabled = true): void {
  const register = useContext(AutoRefreshContext)?.register;
  useEffect(() => {
    if (!enabled || !register) return;
    return register();
  }, [enabled, register]);
}

/**
 * A counter that moves every AUTO_REFRESH_MS while the tab is visible.
 * Put it in the dependencies of the page's read and keep that re-read
 * quiet (no loading state, last data kept on failure), so a page on a
 * wall screen does not blink every ten seconds.
 *
 * A hidden tab is not read: a page left open in the background would
 * otherwise read the cell every ten seconds for nobody. Coming back to a
 * tab whose data is older than one interval reads at once.
 */
export function useAutoRefresh(enabled = true): number {
  useAutoRefreshIndicator(enabled);
  const [tick, setTick] = useState(0);

  useEffect(() => {
    if (!enabled) return;
    let last = Date.now();
    const bump = () => {
      last = Date.now();
      setTick((n) => n + 1);
    };
    const timer = window.setInterval(() => {
      if (!document.hidden) bump();
    }, AUTO_REFRESH_MS);
    const onVisible = () => {
      if (!document.hidden && Date.now() - last >= AUTO_REFRESH_MS) bump();
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [enabled]);

  return tick;
}
