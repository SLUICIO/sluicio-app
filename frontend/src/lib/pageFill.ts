// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Columns of a message list that are fetched after the list has rendered
// (payload links, schemas), so showing them never makes the list slower.

import { useCallback, useEffect, useRef, useState } from "react";
import type { TraceSearchResult } from "../api/types";

/** The earliest start on a page: the read's lower time bound. */
function earliest(rows: TraceSearchResult[]): string {
  return rows.reduce((min, r) => (r.trace_start < min ? r.trace_start : min), rows[0].trace_start);
}

/**
 * What `fetch` answers for each message on the page, keyed by trace id.
 * Each message is asked for once; one being fetched is absent, and one
 * without an answer gets `none`, so a cell can tell loading from empty.
 *
 * Call `reset` where a new search replaces the results, so they are read
 * afresh. `fetch` and `none` must be stable between renders.
 */
export function usePageFill<T>(
  results: TraceSearchResult[],
  enabled: boolean,
  fetch: (ids: string[], from: string) => Promise<Record<string, T>>,
  none: T,
) {
  const [byTrace, setByTrace] = useState<Record<string, T>>({});
  const asked = useRef(new Set<string>());
  const reset = useCallback(() => {
    asked.current = new Set();
    setByTrace({});
  }, []);

  useEffect(() => {
    if (!enabled) return;
    const todo = results.filter((r) => r.trace_id && !asked.current.has(r.trace_id));
    if (todo.length === 0) return;
    todo.forEach((r) => asked.current.add(r.trace_id));
    const ids = todo.map((r) => r.trace_id);
    const settle = (found: Record<string, T>) =>
      setByTrace((prev) => {
        const next = { ...prev };
        for (const id of ids) next[id] = found[id] ?? none;
        return next;
      });
    fetch(ids, earliest(todo))
      .then(settle)
      .catch(() => settle({}));
  }, [results, enabled, fetch, none]);

  return { byTrace, reset };
}
