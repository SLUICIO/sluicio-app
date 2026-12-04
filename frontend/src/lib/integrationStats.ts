// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The deferred half of an integration list: the names come from a
// Postgres read (`listIntegrations(…, { stats: "defer" })`) and the
// numbers are filled in afterwards, in batches a few at once, from
// `integrationStats`. The Integrations page and the dashboard both read
// this way, so the batching, the merge and the stale-pass rule live here
// once rather than drifting apart in two pages.

import type { Integration, IntegrationStats } from "../api/types";

/** Rows per stats request. The server caps a request at 25. */
export const STATS_BATCH = 10;

/** Fold a batch of stats into the rows they belong to, by id. */
export function mergeStats(rows: Integration[], stats: IntegrationStats[]): Integration[] {
  if (stats.length === 0) return rows;
  const byID = new Map(stats.map((s) => [s.id, s] as const));
  return rows.map((row) => {
    const s = byID.get(row.id);
    return s ? ({ ...row, ...s } as Integration) : row;
  });
}

/**
 * Keep the numbers already on screen while a refresh re-reads the names.
 *
 * A deferred row carries no stats fields at all (the server leaves them
 * out rather than sending zeroes), so spreading it over the previous row
 * replaces what Postgres knows and keeps the last counts until the new
 * ones arrive. Without this every auto-refresh would blank the cards
 * back to "···" for the length of a pass.
 */
export function carryStats(prev: Integration[] | null, rows: Integration[]): Integration[] {
  if (!prev || prev.length === 0) return rows;
  const byID = new Map(prev.map((p) => [p.id, p] as const));
  return rows.map((row) => {
    const old = byID.get(row.id);
    return old ? ({ ...old, ...row } as Integration) : row;
  });
}

/** `ids` with `first` moved to the front, in `first`'s order. */
export function prioritise(ids: string[], first: string[]): string[] {
  const all = new Set(ids);
  const head = first.filter((id) => all.has(id));
  const seen = new Set(head);
  return [...new Set(head), ...ids.filter((id) => !seen.has(id))];
}

/**
 * Batches in flight at once. One at a time made a dashboard of thirty
 * integrations wait for three answers end to end; every request at once
 * would put the whole slow read back on the cell at the same moment and
 * undo the point of splitting it. The server already reads a batch's
 * rows a few at a time, so a small number here is enough.
 */
export const STATS_CONCURRENCY = 3;

/**
 * Ask for the stats of `ids` a few batches at a time.
 *
 * Batches start in order, so the cards on screen (put first by
 * `prioritise`) are asked for first. `isCurrent` is checked after every
 * answer, so a pass that a newer one has replaced (a window change, an
 * environment switch) stops writing numbers nobody is looking at. A
 * failed batch is reported done without stats: those rows show a dash
 * rather than taking the page down.
 */
export async function fillStatsInBatches(
  ids: string[],
  fetchBatch: (batch: string[]) => Promise<IntegrationStats[]>,
  on: {
    isCurrent: () => boolean;
    stats: (stats: IntegrationStats[]) => void;
    done: (batch: string[]) => void;
  },
  batchSize: number = STATS_BATCH,
  concurrency: number = STATS_CONCURRENCY,
): Promise<void> {
  const batches: string[][] = [];
  for (let i = 0; i < ids.length; i += batchSize) batches.push(ids.slice(i, i + batchSize));
  let next = 0;
  let stopped = false;
  const worker = async () => {
    while (!stopped && next < batches.length) {
      const batch = batches[next++];
      try {
        const stats = await fetchBatch(batch);
        if (!on.isCurrent()) {
          stopped = true;
          return;
        }
        on.stats(stats);
      } catch {
        // Left without numbers; see above.
      }
      if (!on.isCurrent()) {
        stopped = true;
        return;
      }
      on.done(batch);
    }
  };
  const workers = Math.max(1, Math.min(concurrency, batches.length));
  await Promise.all(Array.from({ length: workers }, worker));
}
