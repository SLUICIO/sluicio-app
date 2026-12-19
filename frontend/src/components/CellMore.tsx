// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// "+N" in a list's cell: the rest of what the cell holds, in a popover.

import { useEffect, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";

export default function CellMore({ count, title, label, children }: { count: number; title: string; label: string; children: ReactNode | ((close: () => void) => ReactNode) }) {
  const [open, setOpen] = useState(false);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const popoverRef = useRef<HTMLDivElement>(null);
  const [pos, setPos] = useState<{ top: number; left: number } | null>(null);

  useEffect(() => {
    if (!open) return;
    const onDoc = (e: MouseEvent) => {
      const t = e.target as Node;
      if (triggerRef.current?.contains(t) || popoverRef.current?.contains(t)) return;
      setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && setOpen(false);
    // Caught on the way down: the flow's canvas keeps the press to itself.
    document.addEventListener("mousedown", onDoc, true);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDoc, true);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  // Portaled and placed from the trigger, so the list's overflow does not
  // clip it; it opens upwards when there is no room below.
  useLayoutEffect(() => {
    if (!open) {
      setPos(null);
      return;
    }
    const place = () => {
      const r = triggerRef.current?.getBoundingClientRect();
      if (!r) return;
      const width = 420;
      const left = Math.max(8, Math.min(r.left, window.innerWidth - width - 8));
      const below = window.innerHeight - r.bottom;
      const height = popoverRef.current?.offsetHeight ?? 240;
      setPos({ top: below < height + 16 ? Math.max(8, r.top - height - 6) : r.bottom + 6, left });
    };
    place();
    // A flow moves under the wheel without scrolling anything.
    const onWheel = () => requestAnimationFrame(place);
    window.addEventListener("wheel", onWheel, { capture: true, passive: true });
    window.addEventListener("scroll", place, true);
    window.addEventListener("resize", place);
    return () => {
      window.removeEventListener("wheel", onWheel, true);
      window.removeEventListener("scroll", place, true);
      window.removeEventListener("resize", place);
    };
  }, [open]);

  return (
    <>
      <button
        ref={triggerRef}
        type="button"
        className="badge shrink-0"
        style={{ cursor: "pointer", fontSize: 11, padding: "0 6px" }}
        title={title}
        aria-expanded={open}
        onClick={(e) => {
          e.stopPropagation();
          setOpen((o) => !o);
        }}
      >
        +{count}
      </button>
      {open &&
        createPortal(
          <div
            ref={popoverRef}
            role="dialog"
            aria-label={label}
            onClick={(e) => e.stopPropagation()}
            style={{
              position: "fixed",
              top: pos?.top ?? -9999,
              left: pos?.left ?? -9999,
              zIndex: 1000,
              width: 420,
              maxHeight: 360,
              overflowY: "auto",
              background: "var(--surface-2)",
              border: "1px solid var(--border)",
              borderRadius: 8,
              boxShadow: "0 10px 24px rgba(0,0,0,0.14)",
              padding: 8,
              fontSize: 12,
            }}
          >
            {typeof children === "function" ? children(() => setOpen(false)) : children}
          </div>,
          document.body,
        )}
    </>
  );
}
