// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The message list's data: the first page when the question changes, the
// next ones as the reader scrolls. One hook for the three lists (search, an
// integration's messages, a service's), which each carried a copy with the
// same faults: the first search waited out the delay meant for typing, a
// row added without a value searched again for the same thing, and an answer
// that came after the filters changed again was shown all the same.

import { useCallback, useEffect, useMemo, useRef, useState, type RefObject } from "react";
import { api } from "../api/client";
import type { MessageColumn, MessageCursor, MessageFilter, TraceSearchResult } from "../api/types";

/** The first page is small, to be on screen at once. A longer one costs the
 *  server the same, so the next ones carry more. */
export const FIRST_PAGE = 100;
export const NEXT_PAGE = 200;
/** How long typing in a filter rests before it is searched for. */
const TYPING_MS = 350;

const VALUELESS = ["exists", "not_exists"];

/** Whether a row restricts anything: one without its value does not, and
 *  the server skips it (messageviews.Build). */
export function restrictsSearch(f: MessageFilter): boolean {
  if (f.field === "payload" && !f.fieldPath?.trim()) return false;
  return VALUELESS.includes(f.op) || f.value.trim() !== "";
}

interface Options {
  range: string;
  /** Null while the scope is not known yet: nothing is searched for. */
  filters: MessageFilter[] | null;
  viewId?: string;
  /** Called when a new first page replaces the list. A ref, as what it
   *  clears (the columns filled afterwards) is made from the results. */
  onFresh?: RefObject<() => void>;
}

export function useMessageSearch({ range, filters, viewId, onFresh }: Options) {
  const [results, setResults] = useState<TraceSearchResult[]>([]);
  const [columns, setColumns] = useState<MessageColumn[]>([]);
  const [startSpans, setStartSpans] = useState<string[]>([]);
  // An integration can count only the traces with a certain step as its
  // messages. The list holds those, unless the reader asks for the rest.
  const [allTraces, setAllTraces] = useState(false);
  const [hasResults, setHasResults] = useState(false);
  const [hasMore, setHasMore] = useState(false);
  const [loading, setLoading] = useState(false);
  const [loadingMore, setLoadingMore] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // The question as text, so the same one put together anew is not asked
  // again. The view is part of it for its columns: two views can carry the
  // same filters and differ in those.
  const question = useMemo(
    () =>
      filters
        ? JSON.stringify({
            range,
            filters: filters.filter(restrictsSearch),
            viewId,
            all_traces: allTraces || undefined,
          })
        : null,
    [range, filters, viewId, allTraces],
  );
  // Raised to ask the same question again.
  const [again, setAgain] = useState(0);
  const refresh = useCallback(() => setAgain((n) => n + 1), []);
  const scope = `${range} ${viewId ?? ""} ${allTraces} ${again}`;
  const askedScope = useRef<string | null>(null);
  // Counts the questions: an answer to an earlier one is dropped.
  const turn = useRef(0);
  const cursor = useRef<MessageCursor | undefined>(undefined);
  const busy = useRef(false);

  useEffect(() => {
    if (question === null) return;
    const mine = ++turn.current;
    // The old list stays up meanwhile, but is not continued.
    cursor.current = undefined;
    busy.current = false;
    setLoadingMore(false);
    const search = () => {
      setLoading(true);
      setError(null);
      api
        .searchMessages({ ...JSON.parse(question), limit: FIRST_PAGE })
        .then((r) => {
          if (mine !== turn.current) return;
          onFresh?.current?.();
          cursor.current = r.next_cursor;
          setResults(r.results ?? []);
          setHasMore(!!r.next_cursor);
          setHasResults(true);
          // Headers come from the same response as the values, so a
          // configuration change between requests can never label a
          // column with a heading the rows were not queried under.
          setColumns(r.message_columns ?? []);
          setStartSpans(r.start_spans ?? []);
        })
        .catch((e) => mine === turn.current && setError(String(e.message ?? e)))
        .finally(() => mine === turn.current && setLoading(false));
    };
    // Only typing is waited out, not the first search, another time range
    // or another view.
    const t = window.setTimeout(() => {
      askedScope.current = scope;
      search();
    }, askedScope.current === scope ? TYPING_MS : 0);
    return () => window.clearTimeout(t);
  }, [question, scope, onFresh]);

  const loadMore = useCallback(() => {
    if (question === null || !cursor.current || busy.current) return;
    const mine = turn.current;
    busy.current = true;
    setLoadingMore(true);
    api
      .searchMessages({ ...JSON.parse(question), limit: NEXT_PAGE, cursor: cursor.current })
      .then((r) => {
        if (mine !== turn.current) return;
        cursor.current = r.next_cursor;
        setResults((prev) => [...prev, ...(r.results ?? [])]);
        setHasMore(!!r.next_cursor);
      })
      .catch((e) => mine === turn.current && setError(String(e.message ?? e)))
      .finally(() => {
        if (mine !== turn.current) return;
        busy.current = false;
        setLoadingMore(false);
      });
  }, [question]);

  return {
    results,
    columns,
    setColumns,
    startSpans,
    allTraces,
    setAllTraces,
    hasResults,
    hasMore,
    loading,
    loadingMore,
    error,
    setError,
    loadMore,
    refresh,
  };
}
