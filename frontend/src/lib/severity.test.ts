// SPDX-License-Identifier: FSL-1.1-Apache-2.0
import { describe, it, expect } from "vitest";
import { severityBand, levelBadgeLabel, normalizeLevels, levelsFromFloor, floorForLevels } from "./severity";

describe("severityBand", () => {
  // The contract is the OTel severity_number → 5-bucket mapping:
  // 1–8 debug, 9–12 info, 13–16 warn, 17–20 err, 21–24 fatal.
  it.each([
    [1, "debug"],
    [8, "debug"],
    [9, "info"],
    [12, "info"],
    [13, "warn"],
    [16, "warn"],
    [17, "err"],
    [20, "err"],
    [21, "fatal"],
    [24, "fatal"],
  ] as const)("maps severity %i → %s", (num, band) => {
    expect(severityBand(num)).toBe(band);
  });

  it("clamps below-range numbers to debug", () => {
    expect(severityBand(0)).toBe("debug");
  });
});

describe("levelBadgeLabel", () => {
  it.each([
    [5, "DBUG"],
    [10, "INFO"],
    [14, "WARN"],
    [18, "ERR"],
    [22, "FATAL"],
  ] as const)("labels severity %i as %s", (num, label) => {
    expect(levelBadgeLabel(num)).toBe(label);
  });
});

describe("log levels", () => {
  it("keeps picked levels in display order, without repeats or unknowns", () => {
    expect(normalizeLevels(["fatal", "warn", "bogus", "warn"])).toEqual(["warn", "fatal"]);
  });

  // An old ?logmin link or a health check's floor lands on the same logs.
  it.each([
    [0, []],
    [13, ["warn", "error", "fatal"]],
    [14, ["warn", "error", "fatal"]],
    [17, ["error", "fatal"]],
    [21, ["fatal"]],
    [5, ["debug", "info", "warn", "error", "fatal"]],
  ] as const)("reads floor %i as %j", (min, want) => {
    expect(levelsFromFloor(min)).toEqual(want);
  });

  it("gives a health check the lowest picked level as its floor", () => {
    expect(floorForLevels(["error", "fatal"])).toEqual({ floor: 17, exact: true });
    expect(floorForLevels(["fatal", "warn"])).toEqual({ floor: 13, exact: false });
    expect(floorForLevels(["warn"])).toEqual({ floor: 13, exact: false });
    expect(floorForLevels([])).toEqual({ floor: 0, exact: true });
  });
});
