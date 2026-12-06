// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The Usage page's breakdowns: the usage report's per-service rows for each
// signal (spans, metric data points, log records), per service or rolled up
// by integration. A service in several integrations counts toward each, so
// integration rows can sum above the signal's total; the total is therefore
// always the services' own sum, each service once. Services in no
// integration form one row of their own.

import type { UsageReportResponse, UsageServiceRow } from "../api/types";

export const NOT_IN_INTEGRATION = "(not in an integration)";

export type GroupBy = "service" | "integration";

export interface UsageGroupRow {
  group: string;
  services: number; // services of the group with data in the window
  rows: number;
  est_bytes: number;
  covered: number; // of those services, how many an alert rule watches
}

export interface SignalsGroupRow {
  group: string;
  services: number;
  spans: number;
  metric_points: number;
  logs: number;
  est_bytes: number;
}

interface Membership {
  name: string;
  services?: string[];
}

// groupsOf maps every service onto the groups it belongs to under groupBy.
function groupsOf(names: Iterable<string>, groupBy: GroupBy, integrations: Membership[]): Map<string, string[]> {
  const out = new Map<string, string[]>();
  if (groupBy === "service") {
    for (const n of names) out.set(n, [n]);
    return out;
  }
  for (const n of names) out.set(n, []);
  for (const integ of integrations) {
    for (const n of integ.services ?? []) out.get(n)?.push(integ.name);
  }
  for (const [n, gs] of out) if (gs.length === 0) out.set(n, [NOT_IN_INTEGRATION]);
  return out;
}

/** One signal's rows per service or per integration, largest first. */
export function groupSignal(services: UsageServiceRow[], groupBy: GroupBy, integrations: Membership[]): UsageGroupRow[] {
  const groups = groupsOf(
    services.map((s) => s.service_name),
    groupBy,
    integrations,
  );
  const by = new Map<string, UsageGroupRow>();
  for (const s of services) {
    for (const g of groups.get(s.service_name) ?? []) {
      const row = by.get(g) ?? { group: g, services: 0, rows: 0, est_bytes: 0, covered: 0 };
      row.services += 1;
      row.rows += s.rows;
      row.est_bytes += s.est_bytes;
      row.covered += s.covered ? 1 : 0;
      by.set(g, row);
    }
  }
  return [...by.values()].sort((a, b) => b.est_bytes - a.est_bytes);
}

/** Every signal side by side, per service or per integration, largest first. */
export function groupSignals(report: UsageReportResponse, groupBy: GroupBy, integrations: Membership[]): SignalsGroupRow[] {
  const perService = new Map<string, SignalsGroupRow>();
  const add = (rows: UsageServiceRow[] | undefined, key: "spans" | "metric_points" | "logs") => {
    for (const s of rows ?? []) {
      const row = perService.get(s.service_name) ?? {
        group: s.service_name,
        services: 1,
        spans: 0,
        metric_points: 0,
        logs: 0,
        est_bytes: 0,
      };
      row[key] += s.rows;
      row.est_bytes += s.est_bytes;
      perService.set(s.service_name, row);
    }
  };
  add(report.traces.services, "spans");
  add(report.metrics.services, "metric_points");
  add(report.logs.services, "logs");
  const groups = groupsOf(perService.keys(), groupBy, integrations);
  const by = new Map<string, SignalsGroupRow>();
  for (const [name, s] of perService) {
    for (const g of groups.get(name) ?? []) {
      const row = by.get(g) ?? { group: g, services: 0, spans: 0, metric_points: 0, logs: 0, est_bytes: 0 };
      row.services += 1;
      row.spans += s.spans;
      row.metric_points += s.metric_points;
      row.logs += s.logs;
      row.est_bytes += s.est_bytes;
      by.set(g, row);
    }
  }
  return [...by.values()].sort((a, b) => b.est_bytes - a.est_bytes);
}

/** A signal's total, each service once. */
export function signalTotal(services: UsageServiceRow[] | undefined): { services: number; rows: number; est_bytes: number; covered: number } {
  const list = services ?? [];
  return {
    services: list.length,
    rows: list.reduce((n, s) => n + s.rows, 0),
    est_bytes: list.reduce((n, s) => n + s.est_bytes, 0),
    covered: list.filter((s) => s.covered).length,
  };
}
