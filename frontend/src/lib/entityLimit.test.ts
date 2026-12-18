// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { describe, expect, it } from "vitest";
import { nearEntityLimit } from "./entityLimit";

describe("nearEntityLimit", () => {
  it.each([
    [19, 25, false],
    [20, 25, true],
    [23, 26, false],
    [24, 26, true],
    [40, 50, false],
    [44, 50, false],
    [45, 50, true],
    [7, 10, false],
    [8, 10, true],
    [5, 0, false],
  ])("%i of %i: %s", (used, limit, near) => {
    expect(nearEntityLimit(used, limit)).toBe(near);
  });
});
