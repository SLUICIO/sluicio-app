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

// The words of a name, each with the separator after it.
const wordsOf = (name: string) => name.split(/(?<=[-._:/\s])(?=[^-._:/\s])|(?<=[a-z0-9])(?=[A-Z])/);
const bare = (word: string) => word.replace(/[-._:/\s]+$/, "").toLowerCase();

/** The names of one picture, each short enough and no two alike. Names that
 *  differ only in the middle (…-extractor-service-production beside
 *  …-aggregator-service-production) keep the words that tell them apart. */
export function shortNames(names: string[], fits: (s: string) => boolean): Map<string, string> {
  const short = new Map(names.map((n) => [n, shortName(n, fits)]));
  for (const clash of clashes(short)) {
    for (const name of clash) short.set(name, apart(name, clash, [...short.keys()], fits));
  }
  // Words that are too long, or the same in another order.
  for (const clash of clashes(short)) {
    for (const name of clash) short.set(name, fromDifference(name, clash, fits));
  }
  return short;
}

function clashes(short: Map<string, string>): string[][] {
  const byShort = new Map<string, string[]>();
  for (const [name, s] of short) byShort.set(s, [...(byShort.get(s) ?? []), name]);
  return [...byShort.values()].filter((g) => g.length > 1);
}

function apart(name: string, clash: string[], all: string[], fits: (s: string) => boolean): string {
  const words = wordsOf(name);
  const has = (other: string) => new Set(wordsOf(other).map(bare));
  // A word tells the name apart when a name like it goes without.
  const telling = (others: string[]) => {
    const sets = others.filter((o) => o !== name).map(has);
    return words.map((w) => sets.some((s) => !s.has(bare(w))));
  };
  const alike = all.filter((o) => {
    const s = has(o);
    return words.filter((w) => s.has(bare(w))).length * 2 >= Math.max(words.length, s.size);
  });
  for (const keep of [telling([...new Set([...alike, ...clash])]), telling(clash)]) {
    if (!keep.includes(true)) continue;
    // The beginning goes first, then the end, then what is in between.
    const [first, last] = [keep.indexOf(true), keep.lastIndexOf(true)];
    const indexes = words.map((_, i) => i);
    const order = [
      ...indexes.filter((i) => i < first),
      ...indexes.filter((i) => i > last).reverse(),
      ...indexes.filter((i) => i > first && i < last && !keep[i]),
    ];
    const gone = new Set<number>();
    for (const i of order) {
      gone.add(i);
      const short = join(words, gone);
      if (fits(short)) return short;
    }
  }
  return fromDifference(name, clash, fits);
}

function join(words: string[], gone: Set<number>): string {
  let out = "";
  words.forEach((w, i) => {
    if (!gone.has(i)) out += w;
    else if (!out.endsWith("…")) out = `${out.replace(/[-._:/\s]+$/, "")}…`;
  });
  return out;
}

// From where the name leaves the one most like it, as far as there is room.
function fromDifference(name: string, clash: string[], fits: (s: string) => boolean): string {
  let start = 0;
  for (const other of clash) {
    if (other === name) continue;
    let i = 0;
    while (i < name.length && name[i] === other[i]) i++;
    start = Math.max(start, i);
  }
  const head = start === 0 ? "" : "…";
  // One of them is the beginning of the other: the end is what differs.
  if (start >= name.length - 1) return shortName(name, fits);
  let end = name.length;
  while (end > start + 1 && !fits(`${head}${name.slice(start, end)}${end < name.length ? "…" : ""}`)) end--;
  return `${head}${name.slice(start, end)}${end < name.length ? "…" : ""}`;
}
