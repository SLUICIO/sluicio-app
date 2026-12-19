// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Names of message types and services share their beginning and differ at
// the end: com.example.orders.order.created beside
// com.example.orders.order.cancelled. Cut at the end, as a browser does it,
// they read the same.

/** The name, or as much of its end as fits says there is room for. */
export function shortName(name: string, fits: (s: string) => boolean): string {
  if (fits(name)) return name;
  let room = name.length - 1;
  while (room > 1 && !fits(`…${name.slice(-room)}`)) room--;
  // At the start of a part when that keeps most of what there is room for.
  let word = name;
  for (const part of name.matchAll(/[.:/]/g)) {
    const rest = name.length - part.index - 1;
    if (rest > room) word = name.slice(-rest);
    else if (rest >= room * 0.6) return `…${name.slice(-rest)}`;
  }
  // The last part is too long by itself: some of both its ends.
  for (let end = Math.ceil(room * 0.6), start = room - end; ; start > 1 ? start-- : end--) {
    const short = `${word.slice(0, start)}…${word.slice(-end)}`;
    if (fits(short) || end <= 1) return short;
  }
}
