// SPDX-License-Identifier: FSL-1.1-Apache-2.0

/**
 * Puts buckets on their window: a read that leaves out the empty ones gets
 * them back, so a chart places each bucket by its time and not by its turn.
 * One busy period in a day is then one bar in a day, not the whole width.
 */
export function fillBuckets<T extends { start: string }>(
  buckets: T[],
  stepSeconds: number,
  window: { from: string; to: string },
  empty: (start: string) => T,
): T[] {
  const step = stepSeconds * 1000;
  const from = Date.parse(window.from);
  const to = Date.parse(window.to);
  if (buckets.length === 0 || !(step > 0) || !(to > from) || (to - from) / step > 2000) return buckets;
  const byStart = new Map(buckets.map((b) => [Date.parse(b.start), b]));
  // The buckets given say where the steps fall.
  const anchor = Date.parse(buckets[0].start);
  const first = Math.min(anchor, anchor + Math.floor((from - anchor) / step) * step);
  const last = Date.parse(buckets[buckets.length - 1].start);
  const out: T[] = [];
  for (let t = first; t < to || t <= last; t += step) out.push(byStart.get(t) ?? empty(new Date(t).toISOString()));
  return out;
}
