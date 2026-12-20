// SPDX-License-Identifier: FSL-1.1-Apache-2.0
import { describe, expect, it } from "vitest";
import { fillBuckets } from "./fillBuckets";

const at = (m: number, s = 0) => new Date(Date.UTC(2026, 11, 20, 10, m, s)).toISOString();
const empty = (start: string) => ({ start, n: 0 });

describe("fillBuckets", () => {
  it("gives an empty bucket back its place", () => {
    const got = fillBuckets([{ start: at(5), n: 4 }, { start: at(15), n: 1 }], 300, { from: at(2, 30), to: at(22, 30) }, empty);
    expect(got).toEqual([
      { start: at(0), n: 0 },
      { start: at(5), n: 4 },
      { start: at(10), n: 0 },
      { start: at(15), n: 1 },
      { start: at(20), n: 0 },
    ]);
  });

  it("drops nothing it was given, and leaves an empty answer empty", () => {
    const outside = [{ start: at(0), n: 1 }, { start: at(30), n: 2 }];
    expect(fillBuckets(outside, 300, { from: at(10), to: at(20) }, empty).filter((b) => b.n > 0)).toEqual(outside);
    expect(fillBuckets([], 300, { from: at(0), to: at(20) }, empty)).toEqual([]);
  });
});
