// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The time under the pointer, shared by a page's sparklines. Hovering one
// card's line draws a marker at the same time on every other card, the way
// Grafana links the panels of a dashboard, and the hovered one names the
// time and the value. A store rather than React state on the page, so a
// pointer move re-renders the sparklines and not the whole dashboard.

import { createContext, useContext, useSyncExternalStore } from "react";

export interface SparklineCursor {
  get(): number | null;
  set(t: number | null): void;
  subscribe(listener: () => void): () => void;
}

export function createSparklineCursor(): SparklineCursor {
  let at: number | null = null;
  const listeners = new Set<() => void>();
  return {
    get: () => at,
    set(t) {
      if (t === at) return;
      at = t;
      for (const l of listeners) l();
    },
    subscribe(listener) {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
  };
}

export const SparklineCursorContext = createContext<SparklineCursor | null>(null);

const noCursor: SparklineCursor = {
  get: () => null,
  set: () => {},
  subscribe: () => () => {},
};

/** The page's shared cursor and the time it is at (ms), or a private one. */
export function useSparklineCursor(): [SparklineCursor, number | null] {
  const cursor = useContext(SparklineCursorContext) ?? noCursor;
  const at = useSyncExternalStore(cursor.subscribe, cursor.get, cursor.get);
  return [cursor, at];
}

/** A series placed in time: values[i] is the bucket from start + i*step. */
export interface TimedSeries {
  start: number; // ms
  step: number; // ms
  values: number[];
}

/** The bucket t falls in, or null when t is outside the series. */
export function bucketAt(s: TimedSeries, t: number): number | null {
  if (s.step <= 0 || t < s.start) return null;
  const i = Math.floor((t - s.start) / s.step);
  return i < s.values.length ? i : null;
}

/**
 * Sums series bucket by bucket in time, not by position: two cards read a
 * few seconds apart can start a bucket apart. Series on another step are
 * left out rather than smeared across buckets.
 */
export function sumByTime(series: TimedSeries[]): TimedSeries | null {
  if (series.length === 0) return null;
  const step = series[0].step;
  const same = series.filter((s) => s.step === step && s.values.length > 0);
  if (same.length === 0) return null;
  const start = Math.min(...same.map((s) => s.start));
  const end = Math.max(...same.map((s) => s.start + s.values.length * step));
  const values = new Array<number>(Math.round((end - start) / step)).fill(0);
  for (const s of same) {
    const offset = Math.round((s.start - start) / step);
    s.values.forEach((v, i) => {
      values[offset + i] += v;
    });
  }
  return { start, step, values };
}

/**
 * Names a bucket: "10:05–10:10", with the day in front when buckets are an
 * hour or more (the window then spans days). In the viewer's own time zone.
 */
export function formatBucket(start: number, step: number): string {
  const clock = (t: number) =>
    new Date(t).toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit", hour12: false });
  const range = `${clock(start)}–${clock(start + step)}`;
  if (step < 60 * 60 * 1000) return range;
  const day = new Date(start).toLocaleDateString(undefined, { weekday: "short", day: "numeric", month: "short" });
  return `${day}, ${range}`;
}
