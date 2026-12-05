// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The cell's mark (issue #29).
//
// Fetched once per page load and cached in module scope, because it is
// the same answer for every user in the cell and it is needed by the
// very first thing that renders. A hook that refetched per component
// would put a request behind the logo.
//
// The server returns the Sluicio default whenever the cell is not
// entitled, whatever is stored, so nothing here checks a licence: if a
// mark comes back, it is licensed.

import { useEffect, useState } from "react";
import { api } from "../api/client";
import type { Branding } from "../api/types";
import type { ResolvedTheme } from "./useResolvedTheme";

let cached: Branding | null = null;
let inflight: Promise<Branding | null> | null = null;
const listeners = new Set<(b: Branding | null) => void>();

function load(): Promise<Branding | null> {
  if (cached) return Promise.resolve(cached);
  if (!inflight) {
    inflight = api
      .getBranding()
      .then((b) => {
        cached = b;
        listeners.forEach((fn) => fn(b));
        return b;
      })
      // A failure leaves the Sluicio lockup in place, which is the right
      // fallback: it is ours, and it is never wrong in the way a
      // half-loaded partner brand would be.
      .catch(() => null)
      .finally(() => {
        inflight = null;
      });
  }
  return inflight;
}

/** The cell's branding, or null while loading / when unbranded. */
export function useBranding(): Branding | null {
  const [b, setB] = useState<Branding | null>(cached);
  useEffect(() => {
    let live = true;
    const fn = (next: Branding | null) => {
      if (live) setB(next);
    };
    listeners.add(fn);
    load().then(fn);
    return () => {
      live = false;
      listeners.delete(fn);
    };
  }, []);
  return b;
}

/**
 * The cell's mark for a page with no session — the login screen.
 *
 * A separate cache from useBranding because it reads a separate,
 * narrower endpoint: the authenticated one carries the licence state,
 * which nobody should learn before signing in. Both return the same three
 * fields a lockup is drawn from, so the two never disagree about what to
 * paint.
 */
let publicCached: Branding | null = null;
let publicInflight: Promise<Branding | null> | null = null;
const publicListeners = new Set<(b: Branding | null) => void>();

export function useLoginBranding(): Branding | null {
  const [b, setB] = useState<Branding | null>(publicCached);
  useEffect(() => {
    let live = true;
    const fn = (next: Branding | null) => {
      if (live) setB(next);
    };
    publicListeners.add(fn);
    if (publicCached) {
      fn(publicCached);
    } else {
      if (!publicInflight) {
        publicInflight = api
          .getLoginBranding()
          .then((v) => {
            publicCached = v;
            publicListeners.forEach((l) => l(v));
            return v;
          })
          // Same fallback as the shell: the Sluicio lockup is ours and is
          // never wrong the way a half-loaded partner brand would be.
          .catch(() => null)
          .finally(() => {
            publicInflight = null;
          });
      }
      publicInflight.then(fn);
    }
    return () => {
      live = false;
      publicListeners.delete(fn);
    };
  }, []);
  return b;
}

/** Invalidate after an operator saves, so the shell repaints without a reload. */
export function refreshBranding(): void {
  cached = null;
  publicCached = null;
  load();
}

/**
 * The mark to draw for a colour scheme.
 *
 * The dark variant is optional because a mark that reads on both is
 * common, and requiring two would make the simple case harder for no
 * gain. Falls back to the light one.
 *
 * The theme is passed in, from useResolvedTheme, rather than read off the
 * page here: a read at render time kept the old mark after switching
 * between light and dark until the page was reloaded, because nothing
 * rendered the logo again.
 */
export function brandingLogoFor(b: Branding, theme: ResolvedTheme): string {
  if (!b.logo_dark) return b.logo;
  return theme === "dark" ? b.logo_dark : b.logo;
}

/**
 * Apply the favicon and the tab-title product name.
 *
 * Done imperatively against <head> rather than through a component,
 * because both live outside the React tree and there is exactly one of
 * each.
 */
export function applyBrandingToDocument(b: Branding | null): void {
  if (!b) return;
  if (b.favicon) {
    let link = document.querySelector<HTMLLinkElement>('link[rel="icon"]');
    if (!link) {
      link = document.createElement("link");
      link.rel = "icon";
      document.head.appendChild(link);
    }
    link.href = b.favicon;
  }
  // The title is NOT patched here. usePageTitle reads the wordmark
  // directly, so it writes the right name the first time instead of this
  // rewriting it a beat later — which showed the Sluicio name briefly on
  // every navigation, and missed entirely whenever a page's own title
  // happened not to end in it.
}
