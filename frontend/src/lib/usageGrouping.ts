// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Rolls the usage report's per-service rows (logs or traces) up by
// integration, as the Usage page's storage breakdown used to. A service in
// several integrations counts toward each, so the integration rows can sum
// above the signal's total; services in no integration form one row of
// their own.

import type { UsageServiceRow } from "../api/types";

export const NOT_IN_INTEGRATION = "(not in an integration)";

export interface UsageGroupRow {
  group: string;
  services: number; // services of the group with data in the window
  rows: number;
  est_bytes: number;
  covered: number; // of those services, how many an alert rule watches
}

export function groupByIntegration(
  services: UsageServiceRow[],
  integrations: { name: string; services?: string[] }[],
): UsageGroupRow[] {
  const byName = new Map(services.map((s) => [s.service_name, s]));
  const assigned = new Set<string>();
  const out: UsageGroupRow[] = [];
  const add = (group: string, rows: UsageServiceRow[]) => {
    if (rows.length === 0) return;
    out.push({
      group,
      services: rows.length,
      rows: rows.reduce((n, r) => n + r.rows, 0),
      est_bytes: rows.reduce((n, r) => n + r.est_bytes, 0),
      covered: rows.filter((r) => r.covered).length,
    });
  };
  for (const integ of integrations) {
    const members = (integ.services ?? []).flatMap((n) => {
      assigned.add(n);
      const s = byName.get(n);
      return s ? [s] : [];
    });
    add(integ.name, members);
  }
  add(
    NOT_IN_INTEGRATION,
    services.filter((s) => !assigned.has(s.service_name)),
  );
  return out.sort((a, b) => b.est_bytes - a.est_bytes);
}
