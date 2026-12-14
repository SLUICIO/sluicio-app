// SPDX-License-Identifier: FSL-1.1-Apache-2.0
import { describe, expect, it, vi } from "vitest";
import { bucketAt, createSparklineCursor, formatBucket, sumByTime } from "./sparklineCursor";

const MIN = 60_000;
const t0 = Date.UTC(2026, 11, 14, 10, 0);

describe("bucketAt", () => {
  const s = { start: t0, step: 5 * MIN, values: [1, 2, 3] };
  it("finds the bucket a time falls in", () => {
    expect(bucketAt(s, t0)).toBe(0);
    expect(bucketAt(s, t0 + 4 * MIN)).toBe(0);
    expect(bucketAt(s, t0 + 5 * MIN)).toBe(1);
    expect(bucketAt(s, t0 + 14 * MIN)).toBe(2);
  });
  it("has none outside the series", () => {
    expect(bucketAt(s, t0 - 1)).toBeNull();
    expect(bucketAt(s, t0 + 15 * MIN)).toBeNull();
  });
});

describe("sumByTime", () => {
  it("adds buckets that fall at the same time, not at the same position", () => {
    // The second card was read after the window moved one bucket on.
    const a = { start: t0, step: 5 * MIN, values: [1, 2, 3] };
    const b = { start: t0 + 5 * MIN, step: 5 * MIN, values: [10, 20, 30] };
    expect(sumByTime([a, b])).toEqual({ start: t0, step: 5 * MIN, values: [1, 12, 23, 30] });
  });
  it("leaves out a series on another step", () => {
    const a = { start: t0, step: 5 * MIN, values: [1, 2] };
    const b = { start: t0, step: MIN, values: [7, 7, 7] };
    expect(sumByTime([a, b])).toEqual({ start: t0, step: 5 * MIN, values: [1, 2] });
  });
  it("has nothing to sum without series", () => {
    expect(sumByTime([])).toBeNull();
  });
});

describe("formatBucket", () => {
  it("names a bucket below an hour by its clock times", () => {
    const label = formatBucket(t0, 5 * MIN);
    expect(label).toMatch(/^\d\d:\d\d–\d\d:\d\d$/);
    expect(label).not.toMatch(/:\d\d:\d\d/); // no seconds
  });
  it("puts the day in front of hour buckets", () => {
    expect(formatBucket(t0, 60 * MIN)).toMatch(/14.*, \d\d:\d\d–\d\d:\d\d$/);
  });
});

describe("createSparklineCursor", () => {
  it("tells every listener when the time changes, and only then", () => {
    const c = createSparklineCursor();
    const seen = vi.fn();
    const stop = c.subscribe(seen);
    c.set(t0);
    c.set(t0);
    c.set(null);
    expect(seen).toHaveBeenCalledTimes(2);
    expect(c.get()).toBeNull();
    stop();
    c.set(t0);
    expect(seen).toHaveBeenCalledTimes(2);
  });
});
