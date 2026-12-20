// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Ordering a list of health checks so what is wrong is read first: firing,
// then the ones that find no data (they cannot fire, so they are not
// "fine"), then passing, then switched off. By name within each, so a list
// with nothing wrong is alphabetical and stays put between refreshes.

import type { AlertRule, RuleState } from "../api/types";

export type CheckStanding = "firing" | "no_data" | "passing" | "off";

const RANK: Record<CheckStanding, number> = { firing: 0, no_data: 1, passing: 2, off: 3 };

/** Where a check stands now, as its row shows it. */
export function checkStanding(
  rule: Pick<AlertRule, "enabled">,
  isFiring: boolean,
  state?: Pick<RuleState, "state">,
): CheckStanding {
  if (isFiring) return "firing";
  if (!rule.enabled) return "off";
  return state?.state === "no_data" ? "no_data" : "passing";
}

/** The checks, worst first and then by name. Does not change the input. */
export function sortChecks<T extends Pick<AlertRule, "id" | "name" | "enabled">>(
  rules: T[],
  firing: { has(id: string): boolean },
  states: Record<string, Pick<RuleState, "state">> = {},
): T[] {
  const rank = (r: T) => RANK[checkStanding(r, firing.has(r.id), states[r.id])];
  return [...rules].sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name));
}
