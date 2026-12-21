// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Whether the page is still reading after the time window changed.
//
// Choosing "Last 7 days" instead of "Last hour" re-reads every number on
// the page, which on a busy cell takes seconds; until then the page kept
// showing the old window's numbers with nothing to say they were about to
// change. Pages fetch on their own (there is no shared query layer), so
// the one place that sees every read is the API client: it reports each
// read here, and the top bar asks whether any read begun since the last
// window change is still open. The auto-refresh re-reads every 10 s and
// must not light this up, which is why only reads after a change count.

import { useSyncExternalStore } from "react";

/** How long a change waits for its first read before it counts as done:
 *  a page that reads nothing for the new window should not spin forever. */
export const FIRST_READ_GRACE_MS = 600;

/** How long the last read must have settled before the change counts as
 *  done: a page that reads its list and then the numbers for it would
 *  otherwise blink off between the two. */
export const SETTLE_MS = 200;

type Listener = () => void;

export interface WindowLoadingStore {
  /** A read started; call the returned function when it settles. */
  begin(): () => void;
  /** The window changed: reads from now on are the new window's. */
  markChange(): void;
  /** True while the new window's reads are open. */
  busy(): boolean;
  subscribe(l: Listener): () => void;
}

export function createWindowLoadingStore(
  now: () => number = () => Date.now(),
  schedule: (fn: () => void, ms: number) => unknown = (fn, ms) => setTimeout(fn, ms),
): WindowLoadingStore {
  let seq = 0;
  let markSeq = -1;
  let markedAt = 0;
  let sawRead = false;
  let lastEnd = 0;
  const open = new Set<number>();
  const listeners = new Set<Listener>();
  let last = false;

  const compute = () => {
    if (markSeq < 0) return false;
    for (const id of open) if (id > markSeq) return true;
    if (sawRead) return now() - lastEnd < SETTLE_MS;
    // Between the change and the page's first read nothing is open yet;
    // show it anyway, briefly, so the click answers at once.
    return !sawRead && now() - markedAt < FIRST_READ_GRACE_MS;
  };
  const emit = () => {
    const next = compute();
    if (next === last) return;
    // Once the new window has been read the episode is over: the page's
    // own refreshes after that are not this change's reads, and on a slow
    // cell they could otherwise keep it spinning for good.
    if (!next) markSeq = -1;
    last = next;
    for (const l of listeners) l();
  };

  return {
    begin() {
      const id = ++seq;
      open.add(id);
      if (markSeq >= 0 && id > markSeq) sawRead = true;
      emit();
      return () => {
        open.delete(id);
        if (markSeq >= 0 && id > markSeq) {
          lastEnd = now();
          schedule(emit, SETTLE_MS + 10);
        }
        emit();
      };
    },
    markChange() {
      markSeq = seq;
      markedAt = now();
      sawRead = false;
      emit();
      schedule(emit, FIRST_READ_GRACE_MS + 10);
    },
    busy: () => last,
    subscribe(l) {
      listeners.add(l);
      return () => listeners.delete(l);
    },
  };
}

export const windowLoading = createWindowLoadingStore();

/** True while the page is reading the time window just chosen. */
export function useWindowLoading(): boolean {
  return useSyncExternalStore(windowLoading.subscribe, windowLoading.busy, () => false);
}
