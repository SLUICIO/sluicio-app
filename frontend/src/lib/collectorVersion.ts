// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Comparing collector versions in the browser (issue #16).
//
// The backend owns the naming table; this exists only so a snippet
// rendered client-side can pick the right spelling without a round trip
// per keystroke. It deliberately mirrors the Go implementation's two
// awkward rules, because a disagreement between them would produce YAML
// that the server believes is correct and the user's collector rejects:
//
//   - Compare NUMERICALLY. String comparison puts "0.9.0" above
//     "0.146.0", which is exactly the range the one rename we care about
//     lives in.
//   - An UNPARSEABLE version is not new. Guessing "recent" on something
//     we could not read would emit the newest syntax to the one customer
//     whose setting we failed to understand.

/** Parse "0.146.0", "v0.146.0" or "0.146" into comparable parts. */
function parts(v: string): [number, number, number] | null {
  const raw = v.trim().replace(/^v/, "").split(".");
  if (raw.length < 2) return null;
  const out: [number, number, number] = [0, 0, 0];
  for (let i = 0; i < 3; i++) {
    if (i >= raw.length) continue;
    const n = Number(raw[i]);
    if (!Number.isInteger(n) || n < 0) return null;
    out[i] = n;
  }
  return out;
}

/**
 * Whether `version` is at least `min`.
 *
 * Returns false for anything unparseable: an unreadable version is not
 * evidence of being new, and the older component name is the one that
 * works on a wider range of collectors.
 */
export function versionAtLeast(version: string, min: string): boolean {
  const a = parts(version);
  const b = parts(min);
  if (!a || !b) return false;
  for (let i = 0; i < 3; i++) {
    if (a[i] !== b[i]) return a[i] > b[i];
  }
  return true;
}

/** Whether a version string is well-formed enough to reason about. */
export function isValidVersion(v: string): boolean {
  return parts(v) !== null;
}

/**
 * The versions collectors report over OpAMP (their `service.version`),
 * newest first with how many run each, and the oldest of them. The
 * oldest is what generated configuration should be written for when one
 * snippet has to work on every collector: a newer component name is
 * refused by an older collector, not the other way round. Unreadable or
 * missing versions are left out rather than guessed.
 */
export function reportedVersions(collectors: { description: Record<string, string> }[]): {
  versions: { version: string; count: number }[];
  oldest: string | null;
} {
  const counts = new Map<string, number>();
  for (const c of collectors) {
    const v = (c.description["service.version"] ?? "").trim().replace(/^v/, "");
    if (!isValidVersion(v)) continue;
    counts.set(v, (counts.get(v) ?? 0) + 1);
  }
  const versions = [...counts]
    .map(([version, count]) => ({ version, count }))
    .sort((a, b) => (versionAtLeast(a.version, b.version) ? (a.version === b.version ? 0 : -1) : 1));
  return { versions, oldest: versions.length ? versions[versions.length - 1].version : null };
}
