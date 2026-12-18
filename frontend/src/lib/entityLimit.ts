// SPDX-License-Identifier: FSL-1.1-Apache-2.0

// When to say that a limit on integrations and systems is getting close.
// 80% of a large limit still leaves many to add (10 of 50), so a warning
// there is early enough to be ignored; a small one needs the head start.
const LARGE_LIMIT = 25;

/** True from 80% of the limit, or from 90% when it is above 25. */
export function nearEntityLimit(used: number, limit: number): boolean {
  if (limit <= 0) return false;
  return used * 100 >= limit * (limit > LARGE_LIMIT ? 90 : 80);
}
