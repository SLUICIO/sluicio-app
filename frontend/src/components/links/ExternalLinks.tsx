// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The external links of an integration, a service or a system, as one
// button among the header's actions rather than a row of its own: the
// header stays as short as it was, so the status and the data below it
// keep their place. The header only opens links; they are edited where
// the rest of the integration, service or system is edited (LinksEditor).
//
//   - none:      nothing at all
//   - one link:  the link itself, "Runbook ↗"
//   - several:   "↗ Links · 5 ▾", a portaled list of every link with its
//                address
//
// A system also lists the links of its member services, grouped under the
// service they come from.

import { useEffect, useRef, useState, type RefObject } from "react";
import { createPortal } from "react-dom";
import type { ExternalLink, MemberLink } from "../../api/types";
import { linkText } from "../../lib/externalLinks";
import { anchorTransform, useAnchoredPosition } from "../primitives/useAnchoredPosition";

interface Props {
  links: ExternalLink[];
  memberLinks?: MemberLink[];
  // The neighbours' button class, so the button matches the row it sits
  // in ("btn" beside Clone, "btn ghost" on a service).
  buttonClass?: string;
}

type Shown = ExternalLink & { service?: string };

export default function ExternalLinks({ links, memberLinks = [], buttonClass = "btn" }: Props) {
  const [open, setOpen] = useState(false);
  const anchorRef = useRef<HTMLDivElement | null>(null);
  const all: Shown[] = [...links, ...memberLinks];
  if (all.length === 0) return null;

  if (all.length === 1) {
    const l = all[0];
    return (
      <a
        className={buttonClass}
        href={l.url}
        target="_blank"
        rel="noopener noreferrer"
        title={l.service ? `${l.url}\nfrom ${l.service}` : l.url}
        data-testid="external-links"
      >
        {linkText(l)} ↗
      </a>
    );
  }

  return (
    <div ref={anchorRef} style={{ display: "inline-flex" }} data-testid="external-links">
      <button type="button" className={buttonClass} aria-expanded={open} onClick={() => setOpen((v) => !v)}>
        ↗ Links · {all.length} ▾
      </button>
      {open && <LinksMenu anchorRef={anchorRef} all={all} onClose={() => setOpen(false)} />}
    </div>
  );
}

// LinksMenu lists every link, the subject's own first and then its
// members' grouped by service.
function LinksMenu({
  anchorRef,
  all,
  onClose,
}: {
  anchorRef: RefObject<HTMLDivElement | null>;
  all: Shown[];
  onClose: () => void;
}) {
  const popRef = useRef<HTMLDivElement | null>(null);
  // Right-aligned: the button sits at the right end of the header.
  const coords = useAnchoredPosition(anchorRef, true, { align: "right", minWidth: 280 });

  useEffect(() => {
    const onDown = (e: MouseEvent) => {
      const t = e.target as Node;
      if (popRef.current?.contains(t) || anchorRef.current?.contains(t)) return;
      onClose();
    };
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && onClose();
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey);
    };
  }, [anchorRef, onClose]);

  if (!coords) return null;
  const own = all.filter((l) => !l.service);
  const byService = new Map<string, Shown[]>();
  for (const l of all) {
    if (!l.service) continue;
    byService.set(l.service, [...(byService.get(l.service) ?? []), l]);
  }

  return createPortal(
    <div
      ref={popRef}
      role="dialog"
      aria-label="Links"
      style={{
        position: "fixed",
        top: coords.top,
        left: coords.left,
        transform: anchorTransform(coords, "right"),
        zIndex: 1000,
        width: 360,
        maxWidth: "calc(100vw - 24px)",
        maxHeight: Math.min(coords.maxHeight, 460),
        overflowY: "auto",
        background: "var(--surface-2)",
        border: "1px solid var(--border)",
        borderRadius: 8,
        boxShadow: "0 10px 24px rgba(0,0,0,0.14)",
        padding: 6,
      }}
    >
      {own.length > 0 && <LinkList links={own} />}
      {[...byService.entries()].map(([svc, ls]) => (
        <div key={svc}>
          <div className="drawer__section-title" style={{ margin: "8px 8px 2px" }}>
            From {svc}
          </div>
          <LinkList links={ls} />
        </div>
      ))}
    </div>,
    document.body,
  );
}

function LinkList({ links }: { links: ExternalLink[] }) {
  return (
    <ul style={{ listStyle: "none", margin: 0, padding: 0 }}>
      {links.map((l, i) => (
        <li key={`${i}-${l.url}`}>
          <a
            href={l.url}
            target="_blank"
            rel="noopener noreferrer"
            className="ext-link-row"
            style={{ display: "flex", flexDirection: "column", padding: "6px 8px", borderRadius: 6, textDecoration: "none" }}
          >
            <span style={{ color: "var(--text)", fontSize: 13 }}>
              {linkText(l)} <span className="muted">↗</span>
            </span>
            <span className="muted mono" style={{ fontSize: 11, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
              {l.url.replace(/^https?:\/\//, "")}
            </span>
          </a>
        </li>
      ))}
    </ul>
  );
}
