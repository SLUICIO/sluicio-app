// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Helpers for the external links of integrations, services and systems.
// The server checks the same rules; checking here too lets the editor
// point at the row that is wrong before anything is sent.

import type { ExternalLink } from "../api/types";

// The text a link shows: its label, or the host when it has none.
export function linkText(l: ExternalLink): string {
  if (l.label.trim()) return l.label.trim();
  try {
    return new URL(l.url).host.replace(/^www\./, "");
  } catch {
    return l.url;
  }
}

// withScheme adds https:// to an address typed without a scheme, the way
// people copy a host from a browser bar ("wiki.example.com/x"). Anything
// that already names a scheme is left as it is, so javascript: and data:
// still reach the check below and are refused.
export function withScheme(raw: string): string {
  const v = raw.trim();
  if (!v || /^[a-z][a-z0-9+.-]*:/i.test(v)) return v;
  return "https://" + v.replace(/^\/+/, "");
}

// What is wrong with a URL, or null. Only http and https: anything else
// behind a link (javascript:, data:) is a script waiting for a click.
export function linkUrlProblem(raw: string): string | null {
  const v = withScheme(raw);
  if (!v) return "Enter an address";
  let u: URL;
  try {
    u = new URL(v);
  } catch {
    return "Not a web address";
  }
  if (u.protocol !== "http:" && u.protocol !== "https:") return "Only http and https addresses";
  if (!u.host) return "The address has no host";
  return null;
}

export interface CleanedLinks {
  links: ExternalLink[];
  // Row index → what is wrong with it. Empty when the list can be saved.
  problems: Record<number, string>;
}

// cleanLinks trims the editor's rows, drops rows left wholly empty and
// reports the rows the server would refuse.
export function cleanLinks(rows: ExternalLink[]): CleanedLinks {
  const links: ExternalLink[] = [];
  const problems: Record<number, string> = {};
  rows.forEach((r, i) => {
    const label = r.label.trim();
    const url = withScheme(r.url);
    if (!label && !url) return;
    const p = linkUrlProblem(url);
    if (p) problems[i] = p;
    else links.push({ label, url });
  });
  return { links, problems };
}

// move returns rows with the row at i moved by delta, or rows unchanged
// when that would leave the list.
export function move<T>(rows: T[], i: number, delta: number): T[] {
  const j = i + delta;
  if (j < 0 || j >= rows.length) return rows;
  const next = rows.slice();
  [next[i], next[j]] = [next[j], next[i]];
  return next;
}

// linksChanged reports whether the editor's rows differ from the saved
// links. Every row with content counts, the invalid ones too: otherwise a
// bad address leaves Save disabled and the problem is never shown.
export function linksChanged(rows: ExternalLink[], saved: ExternalLink[]): boolean {
  const entered = rows.map((r) => ({ label: r.label.trim(), url: r.url.trim() })).filter((r) => r.label || r.url);
  return JSON.stringify(entered) !== JSON.stringify(saved.map((l) => ({ label: l.label, url: l.url })));
}
