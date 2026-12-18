// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The top bar's "search everything" box (#28). Two requests per query:
// names (integrations, services, systems, the catalog) come from Postgres
// and are on screen at once, messages, logs and metrics follow below them
// when ClickHouse has answered. Neither waits for the other, and what
// arrives late is appended, so the row under the pointer does not move.
//
// Ctrl+K, or ⌘K on a Mac, puts the cursor here from any page.

import { useEffect, useMemo, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";
import { api } from "../api/client";
import type { GlobalSearchGroup, GlobalSearchType } from "../api/types";
import { useEnvironmentChoice } from "../lib/activeEnvironment";
import { formatRelative } from "../lib/format";
import { isMac, isSearchShortcut } from "../lib/shortcut";

// A finder should reach back further than the page's current selector, so
// telemetry is searched over a fixed wide window.
const WINDOW = "7d";
// Names are cheap and follow the typing. Telemetry waits for a pause, and
// for more than one letter, which is in every message there is.
const NAMES_DELAY_MS = 120;
const TELEMETRY_DELAY_MS = 350;
const TELEMETRY_MIN_CHARS = 2;

const SOURCE_NAMES: Partial<Record<GlobalSearchType, string>> = {
  integration: "integrations",
  service: "services",
  system: "systems",
  message: "messages",
  log: "logs",
  metric: "metrics",
};

interface Half {
  // The query these groups answer; another one means still searching.
  term: string;
  groups: GlobalSearchGroup[];
  unavailable: GlobalSearchType[];
  error?: string;
}
const NOTHING: Half = { term: "", groups: [], unavailable: [] };

// environments is what the API client narrows the search to; another choice is
// another search.
function useHalf(term: string, part: "names" | "telemetry", delay: number, minChars: number, environments: string): Half {
  const [half, setHalf] = useState<Half>(NOTHING);
  useEffect(() => {
    if (term.length < minChars) {
      setHalf({ ...NOTHING, term });
      return;
    }
    // One controller per query: an answer to an earlier one can never
    // land on top of a later one.
    const ctl = new AbortController();
    const t = window.setTimeout(() => {
      api
        .globalSearch(term, WINDOW, part, ctl.signal)
        .then((r) => {
          if (!ctl.signal.aborted) setHalf({ term, groups: r.groups ?? [], unavailable: r.unavailable ?? [] });
        })
        .catch((e) => {
          if (!ctl.signal.aborted) setHalf({ ...NOTHING, term, error: String((e as Error)?.message ?? e) });
        });
    }, delay);
    return () => {
      window.clearTimeout(t);
      ctl.abort();
    };
  }, [term, part, delay, minChars, environments]);
  return half;
}

export default function TopSearch() {
  const navigate = useNavigate();
  const location = useLocation();
  const [q, setQ] = useState("");
  const [open, setOpen] = useState(false);
  const [active, setActive] = useState(0);
  // Enter pressed before the answer to what was typed: open its first hit
  // when it comes, never the first hit of the query before it.
  const [enterWaits, setEnterWaits] = useState(false);
  const wrapRef = useRef<HTMLDivElement | null>(null);
  const inputRef = useRef<HTMLInputElement | null>(null);
  const activeRef = useRef<HTMLAnchorElement | null>(null);

  const term = q.trim();
  const { key: environments } = useEnvironmentChoice();
  const names = useHalf(term, "names", NAMES_DELAY_MS, 1, environments);
  const telemetry = useHalf(term, "telemetry", TELEMETRY_DELAY_MS, TELEMETRY_MIN_CHARS, environments);
  const namesReady = names.term === term;
  const telemetryReady = telemetry.term === term;

  // The previous names stay up until the next ones are here, so the list
  // does not blink at every letter. Telemetry is dropped: it is the half
  // that can be seconds behind.
  const groups = useMemo(
    () => [...names.groups, ...(telemetryReady ? telemetry.groups : [])].filter((g) => g.hits.length > 0),
    [names, telemetry, telemetryReady],
  );
  const links = useMemo(
    () => groups.flatMap((g) => [...g.hits.map((h) => h.href), ...(g.has_more && g.see_all_href ? [g.see_all_href] : [])]),
    [groups],
  );

  const go = (href: string) => {
    setOpen(false);
    setQ("");
    setEnterWaits(false);
    inputRef.current?.blur();
    // The logs and metrics pages read their filters from the address once,
    // when they open. Already on one, it has to open again.
    const path = href.split("?")[0];
    if (path === location.pathname && (path === "/logs" || path === "/metrics")) window.location.assign(href);
    else navigate(href);
  };

  // A new query starts at its first hit, and forgets a waiting Enter.
  useEffect(() => {
    setActive(0);
    setEnterWaits(false);
  }, [term]);
  useEffect(() => {
    if (!enterWaits || !namesReady) return;
    if (links.length > 0) go(links[0]);
    else if (telemetryReady) setEnterWaits(false);
    // go is rebuilt on every render and reads nothing that can be stale here.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [enterWaits, namesReady, telemetryReady, links]);
  useEffect(() => {
    activeRef.current?.scrollIntoView?.({ block: "nearest" });
  }, [active]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (!isSearchShortcut(e)) return;
      // Ctrl+K is the browser's own search field on Windows and Linux.
      e.preventDefault();
      inputRef.current?.focus();
      inputRef.current?.select();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => {
      if (wrapRef.current && !wrapRef.current.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, [open]);

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (e.nativeEvent.isComposing) return;
    if (e.key === "Escape") {
      setOpen(false);
      setEnterWaits(false);
      inputRef.current?.blur();
    } else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      if (!term) return;
      e.preventDefault();
      setOpen(true);
      const step = e.key === "ArrowDown" ? 1 : -1;
      setActive((a) => Math.max(0, Math.min(links.length - 1, a + step)));
    } else if (e.key === "Enter" && term) {
      e.preventDefault();
      if (namesReady && links[active]) go(links[active]);
      else if (!namesReady || !telemetryReady) setEnterWaits(true);
    }
  };

  const elsewhere = names.groups.reduce((n, g) => n + (g.in_other_environments ?? 0), 0);
  const error = (namesReady && names.error) || (telemetryReady && telemetry.error) || "";
  const silent = [...(namesReady ? names.unavailable : []), ...(telemetryReady ? telemetry.unavailable : [])];
  const done = namesReady && telemetryReady;
  let index = -1;
  const option = (href: string) => {
    index += 1;
    const i = index;
    const on = i === active;
    return {
      id: `top-search-${i}`,
      href,
      role: "option" as const,
      "aria-selected": on,
      tabIndex: -1,
      ref: on ? activeRef : undefined,
      style: { textDecoration: "none", background: on ? "var(--surface-3)" : undefined },
      onMouseMove: () => setActive(i),
      onClick: (e: React.MouseEvent) => {
        // A new tab or window is the browser's to open.
        if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
        e.preventDefault();
        go(href);
      },
    };
  };

  return (
    <div ref={wrapRef} className="relative ml-4 max-w-[320px] flex-1">
      <div
        className="flex h-8 items-center gap-2 rounded-lg border px-2.5 text-xs focus-within:shadow-focus"
        style={{ background: "var(--surface-3)", borderColor: "var(--border)" }}
      >
        <span aria-hidden style={{ color: "var(--muted)" }}>
          ⌕
        </span>
        <input
          ref={inputRef}
          type="search"
          role="combobox"
          aria-label="Search everything"
          aria-expanded={open && term !== ""}
          aria-controls="top-search-results"
          aria-autocomplete="list"
          aria-activedescendant={open && links.length > 0 ? `top-search-${active}` : undefined}
          value={q}
          onChange={(e) => {
            setQ(e.target.value);
            setOpen(e.target.value.trim() !== "");
          }}
          onFocus={() => term && setOpen(true)}
          onKeyDown={onKeyDown}
          placeholder="Search integrations, services, messages…"
          className="min-w-0 flex-1 bg-transparent text-xs outline-none"
          // The box around it carries the focus ring.
          style={{ color: "var(--ink)", outline: "none", boxShadow: "none" }}
        />
        <kbd
          className="hidden flex-none items-center whitespace-nowrap rounded border px-1.5 py-0.5 text-[10px] sm:inline-flex"
          style={{
            background: "var(--surface-2)",
            borderColor: "var(--border)",
            color: "var(--muted)",
            fontFamily: "'JetBrains Mono', ui-monospace, monospace",
          }}
          title={term ? "Press Enter to open the marked result" : `Press ${isMac() ? "⌘K" : "Ctrl+K"} to search from any page`}
        >
          {term ? "⏎" : isMac() ? "⌘K" : "Ctrl K"}
        </kbd>
      </div>

      {open && term && (
        <div
          className="absolute left-0 top-full z-40 mt-1 w-[420px] rounded-lg border p-1 text-sm shadow-lg"
          style={{ background: "var(--surface-2)", borderColor: "var(--border)" }}
        >
          {/* Only the hits scroll, so what is still being searched stays in
              view. Focusable, which is what lets a keyboard scroll it. */}
          <div
            id="top-search-results"
            role="listbox"
            aria-label="Search results"
            tabIndex={0}
            onKeyDown={onKeyDown}
            className="max-h-[65vh] overflow-auto rounded"
          >
            {groups.map((g) => (
              <div key={g.type} role="group" aria-label={g.label} className="mb-1">
                <div aria-hidden className="px-2 py-1 text-[10px] uppercase tracking-wide text-muted">
                  {g.label}
                </div>
                {g.hits.map((hit, i) => (
                  <a
                    key={`${i}-${hit.href}`}
                    {...option(hit.href)}
                    className="flex w-full items-baseline gap-2 rounded px-2 py-1.5"
                  >
                    <span className="min-w-0 truncate font-medium" style={{ color: "var(--ink)" }}>
                      {hit.label || "—"}
                    </span>
                    {hit.sublabel && <span className="min-w-0 truncate text-xs text-muted">{hit.sublabel}</span>}
                    {hit.time && (
                      <span className="ml-auto flex-none whitespace-nowrap text-xs text-muted">{formatRelative(hit.time)}</span>
                    )}
                  </a>
                ))}
                {g.has_more && g.see_all_href && (
                  <a
                    {...option(g.see_all_href)}
                    className="block w-full rounded px-2 py-1 text-xs"
                    data-see-all={g.type}
                  >
                    See all {g.label.toLowerCase()} →
                  </a>
                )}
              </div>
            ))}
          </div>
          <div role="status" className="text-xs text-muted">
            {error ? (
              <div className="px-2 py-1.5" style={{ color: "var(--err-ink)" }}>
                Search failed: {error}
              </div>
            ) : !namesReady && groups.length === 0 ? (
              <div className="px-2 py-1.5">Searching…</div>
            ) : namesReady && !telemetryReady ? (
              <div className="px-2 py-1.5">Searching messages, logs and metrics…</div>
            ) : done && groups.length === 0 && silent.length === 0 ? (
              <div className="px-2 py-1.5">No matches for “{term}”. Messages, logs and metrics are searched 7 days back.</div>
            ) : null}
            {namesReady && elsewhere > 0 && (
              <div className="px-2 py-1.5" data-testid="search-elsewhere">
                {elsewhere} more {elsewhere === 1 ? "name matches" : "names match"} in other environments.
              </div>
            )}
            {silent.length > 0 && (
              <div className="px-2 py-1.5" style={{ color: "var(--warn-ink)" }}>
                No answer in time for {silent.map((t) => SOURCE_NAMES[t] ?? t).join(", ")}. Open the page to search there.
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  );
}
