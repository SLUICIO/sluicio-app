// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// OTLP severity helpers shared by the Logs surface. Maps the OTel
// severity_number (1–24) to the five-bucket badge used in the design:
// 1–8 → DBUG, 9–12 → INFO, 13–16 → WARN, 17–20 → ERR, 21–24 → FATAL.

export type SeverityBand = "debug" | "info" | "warn" | "err" | "fatal";

export function severityBand(num: number): SeverityBand {
  if (num >= 21) return "fatal";
  if (num >= 17) return "err";
  if (num >= 13) return "warn";
  if (num >= 9) return "info";
  return "debug";
}

export function levelBadgeLabel(num: number): string {
  switch (severityBand(num)) {
    case "fatal": return "FATAL";
    case "err": return "ERR";
    case "warn": return "WARN";
    case "info": return "INFO";
    default: return "DBUG";
  }
}

// The levels a reader can pick on the Logs page, in order. `name` is the
// API's `level` value; `floor` is the OTLP SeverityNumber the level
// starts at, as the server's ranges have it (TRACE counts as debug).
export type LogLevel = "debug" | "info" | "warn" | "error" | "fatal";

export const LOG_LEVELS: { name: LogLevel; label: string; floor: number; band: SeverityBand }[] = [
  { name: "debug", label: "Debug", floor: 1, band: "debug" },
  { name: "info", label: "Info", floor: 9, band: "info" },
  { name: "warn", label: "Warn", floor: 13, band: "warn" },
  { name: "error", label: "Error", floor: 17, band: "err" },
  { name: "fatal", label: "Fatal", floor: 21, band: "fatal" },
];

export function isLogLevel(v: string): v is LogLevel {
  return LOG_LEVELS.some((l) => l.name === v);
}

// Puts picked levels in display order and drops repeats and unknowns.
export function normalizeLevels(levels: string[]): LogLevel[] {
  return LOG_LEVELS.filter((l) => levels.includes(l.name)).map((l) => l.name);
}

// The levels an old severity floor (?logmin, a health check's
// min_severity) covers, so a deep link from before levels could be
// picked one by one still lands on the same logs. A floor inside a
// level (e.g. 14) counts that whole level in. 0 means every level.
export function levelsFromFloor(min: number): LogLevel[] {
  if (!min || min <= 0) return [];
  return LOG_LEVELS.filter((_, i) => (LOG_LEVELS[i + 1]?.floor ?? 25) > min).map((l) => l.name);
}

// A log health check matches a severity floor, not a set of levels.
// floorForLevels gives the floor a check made from the picked levels
// uses (the lowest one), and whether that floor matches exactly what is
// picked: Warn alone, or Warn and Fatal, also count the levels above.
export function floorForLevels(levels: string[]): { floor: number; exact: boolean } {
  const picked = normalizeLevels(levels);
  if (picked.length === 0) return { floor: 0, exact: true };
  const lowest = LOG_LEVELS.find((l) => l.name === picked[0])!;
  const covered = levelsFromFloor(lowest.floor);
  return { floor: lowest.floor, exact: covered.length === picked.length };
}
