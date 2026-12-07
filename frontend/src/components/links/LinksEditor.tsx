// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The rows of an external-links list: label, address, reorder, remove,
// and "+ Add link". Controlled, so it sits inside the form that edits
// the rest of the integration, service or system and is saved by that
// form's own Save. The header only shows the links (ExternalLinks).

import { useEffect, useRef } from "react";
import type { ExternalLink } from "../../api/types";
import { move } from "../../lib/externalLinks";

interface Props {
  rows: ExternalLink[];
  onChange: (rows: ExternalLink[]) => void;
  // Row index → what is wrong with it, from cleanLinks at save time.
  problems?: Record<number, string>;
  disabled?: boolean;
  // The form's own input class, so the rows match the fields around
  // them ("search__input" on integration settings, "svc-input" on a
  // service).
  inputClass?: string;
}

const GRID = "minmax(0,2fr) minmax(0,3fr) auto";

export default function LinksEditor({ rows, onChange, problems = {}, disabled = false, inputClass = "search__input" }: Props) {
  const lastUrlRef = useRef<HTMLInputElement | null>(null);
  const focusLast = useRef(false);
  useEffect(() => {
    if (focusLast.current) {
      lastUrlRef.current?.focus();
      focusLast.current = false;
    }
  }, [rows.length]);

  const set = (i: number, patch: Partial<ExternalLink>) => onChange(rows.map((r, j) => (j === i ? { ...r, ...patch } : r)));
  const add = () => {
    focusLast.current = true;
    onChange([...rows, { label: "", url: "" }]);
  };

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 8 }} data-testid="links-editor">
      {rows.length > 0 && (
        <div className="drawer__section-title" style={{ display: "grid", gridTemplateColumns: GRID, gap: 8, margin: 0 }}>
          <span>Label</span>
          <span>Address</span>
          <span style={{ width: 92 }} />
        </div>
      )}
      {rows.map((r, i) => (
        <div key={i} style={{ display: "flex", flexDirection: "column", gap: 2 }}>
          <div style={{ display: "grid", gridTemplateColumns: GRID, gap: 8, alignItems: "center" }}>
            <input
              className={inputClass}
              value={r.label}
              placeholder={i === 0 ? "Runbook" : "Optional"}
              aria-label={`Label of link ${i + 1}`}
              maxLength={120}
              disabled={disabled}
              onChange={(e) => set(i, { label: e.target.value })}
            />
            <input
              ref={i === rows.length - 1 ? lastUrlRef : undefined}
              className={inputClass}
              value={r.url}
              placeholder="https://…"
              aria-label={`Address of link ${i + 1}`}
              aria-invalid={!!problems[i]}
              inputMode="url"
              disabled={disabled}
              onChange={(e) => set(i, { url: e.target.value })}
              style={problems[i] ? { borderColor: "var(--err)" } : undefined}
            />
            <div style={{ display: "flex", gap: 2, width: 92 }}>
              <button type="button" className="btn ghost btn--sm" aria-label="Move up" title="Move up" disabled={disabled || i === 0} onClick={() => onChange(move(rows, i, -1))}>
                ↑
              </button>
              <button
                type="button"
                className="btn ghost btn--sm"
                aria-label="Move down"
                title="Move down"
                disabled={disabled || i === rows.length - 1}
                onClick={() => onChange(move(rows, i, 1))}
              >
                ↓
              </button>
              <button
                type="button"
                className="btn ghost btn--sm"
                aria-label={`Remove link ${i + 1}`}
                title="Remove"
                disabled={disabled}
                onClick={() => onChange(rows.filter((_, j) => j !== i))}
              >
                ×
              </button>
            </div>
          </div>
          {problems[i] && <span style={{ color: "var(--err-ink)", fontSize: 12, marginLeft: "calc(40% + 4px)" }}>{problems[i]}</span>}
        </div>
      ))}
      {!disabled && (
        <div>
          <button type="button" className="btn btn--sm" onClick={add}>
            + Add link
          </button>
        </div>
      )}
    </div>
  );
}
