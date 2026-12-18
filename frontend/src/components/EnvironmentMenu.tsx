// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The app's one environment picker (issue #49), beside the time range in the
// top bar. Built like TimeWindowPicker: a button that says what is read, and
// a popover. A click on a name reads that one; its tick box adds it to what
// is already read.

import { useEffect, useRef, useState } from "react";
import { api } from "../api/client";
import { PRODUCTION_TOKEN, environmentLabel, useEnvironmentChoice } from "../lib/activeEnvironment";

interface Known {
  environments: string[];
  production: string[];
}

function buttonLabel(envs: string[] | null): string {
  if (envs === null) return "All environments";
  const names = envs.map((e) => (e === PRODUCTION_TOKEN ? "Production" : environmentLabel(e)));
  return names.length > 2 ? `${names.length} environments` : names.join(", ");
}

export default function EnvironmentMenu() {
  const { envs, choose } = useEnvironmentChoice();
  const [open, setOpen] = useState(false);
  const [known, setKnown] = useState<Known | null>(null);
  const ref = useRef<HTMLDivElement>(null);

  // Read when opened: which environments there are changes when something is
  // deployed, and the button does not need it.
  useEffect(() => {
    if (!open) return;
    let cancelled = false;
    api
      .listEnvironments("30d")
      .then((r) => !cancelled && setKnown({ environments: r.environments ?? [], production: r.production ?? [] }))
      .catch(() => !cancelled && setKnown((k) => k ?? { environments: [], production: [] }));
    const onPointer = (e: MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("mousedown", onPointer);
    document.addEventListener("keydown", onKey);
    return () => {
      cancelled = true;
      document.removeEventListener("mousedown", onPointer);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  const chosen = envs ?? [];
  // A link can name environments nothing was seen in lately.
  const names = [...new Set([...(known?.environments ?? []), ...chosen.filter((e) => e !== PRODUCTION_TOKEN)])].sort((a, b) =>
    // "(no environment)" last.
    a === "" ? 1 : b === "" ? -1 : a.localeCompare(b),
  );
  const production = known?.production ?? [];
  const only = (next: string[] | null) => {
    choose(next);
    setOpen(false);
  };
  const toggle = (e: string) => {
    const next = chosen.includes(e) ? chosen.filter((x) => x !== e) : [...chosen, e];
    choose(next.length === 0 ? null : next);
  };

  const rowClass = (on: boolean) =>
    "min-w-0 flex-1 rounded-md px-2 py-1.5 text-left text-sm transition-colors " +
    (on ? "bg-surface-elevated text-foreground" : "text-muted hover:bg-surface-elevated hover:text-foreground");
  const row = (e: string, label: string, hint?: string) => (
    <div key={e} className="flex items-center gap-1">
      <input
        type="checkbox"
        className="mx-2"
        checked={chosen.includes(e)}
        onChange={() => toggle(e)}
        aria-label={`Include ${label}`}
      />
      <button type="button" onClick={() => only([e])} className={rowClass(chosen.includes(e))}>
        <span className="block truncate">{label}</span>
        {hint && <span className="block truncate text-xs text-muted">{hint}</span>}
      </button>
    </div>
  );

  return (
    <div ref={ref} className="relative" data-testid="environment-menu">
      <button
        type="button"
        onClick={() => setOpen((o) => !o)}
        className="inline-flex items-center gap-2 rounded-md border border-border bg-surface-2 px-3 py-1.5 text-sm text-foreground hover:bg-surface-3"
        // Narrowed, what is missing from a page may be in another
        // environment: the frame says so on every one of them.
        style={envs !== null ? { borderColor: "var(--primary)" } : undefined}
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-label={`Environment: ${buttonLabel(envs)}`}
        title={envs === null ? "Every page reads all environments" : `Every page reads ${envs.map(environmentLabel).join(", ")}`}
      >
        <LayersIcon />
        <span className="max-w-[180px] truncate">{buttonLabel(envs)}</span>
        <CaretIcon />
      </button>
      {open && (
        <div
          role="dialog"
          aria-label="Environment"
          className="absolute right-0 top-full z-20 mt-2 w-72 rounded-lg border border-border bg-surface-2 p-2 shadow"
        >
          <div className="px-2 py-1 text-xs font-medium uppercase tracking-wider text-muted">Environment</div>
          <div className="flex">
            <button type="button" onClick={() => only(null)} className={rowClass(envs === null)}>
              All environments
            </button>
          </div>
          <div className="my-2 border-t border-border" />
          {known === null ? (
            <div className="px-2 py-1.5 text-sm text-muted">Loading…</div>
          ) : (
            <div className="flex max-h-[50vh] flex-col gap-1 overflow-auto">
              {(production.length > 0 || chosen.includes(PRODUCTION_TOKEN)) &&
                row(PRODUCTION_TOKEN, "All production environments", production.length > 0 ? production.join(", ") : "No environment has this role")}
              {names.map((n) => row(n, environmentLabel(n)))}
              {names.length === 0 && (
                <div className="px-2 py-1.5 text-sm text-muted">No telemetry in the last 30 days carries an environment.</div>
              )}
            </div>
          )}
          {names.length > 1 && <div className="px-2 pb-1 pt-2 text-xs text-muted">Tick several to read them together.</div>}
        </div>
      )}
    </div>
  );
}

// --- icons ------------------------------------------------------------

function LayersIcon() {
  return (
    <svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinejoin="round" aria-hidden>
      <path d="M8 2l6 3-6 3-6-3 6-3z" />
      <path d="M2 8l6 3 6-3M2 11l6 3 6-3" />
    </svg>
  );
}

function CaretIcon() {
  return (
    <svg
      width="10"
      height="10"
      viewBox="0 0 10 10"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.5"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden
    >
      <path d="M2 3.5l3 3 3-3" />
    </svg>
  );
}
