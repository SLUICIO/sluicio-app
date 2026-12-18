// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Required fields that are still empty: which ones, and taking the person
// to the first of them. A message at the top of a long form says that
// something is missing but leaves the looking to the reader, so each field
// carries its own message and its own mark.

import { useCallback, useEffect, useRef, useState } from "react";
import type { MetadataField } from "../api/types";

/** The required metadata fields without a value, as key -> message. */
export function missingMetadata(fields: MetadataField[], values: Record<string, string>): Record<string, string> {
  const out: Record<string, string> = {};
  for (const f of fields) {
    if (f.required && !(values[f.key] ?? "").trim()) out[f.key] = `"${f.label}" is required.`;
  }
  return out;
}

/**
 * Moves focus to the first field marked aria-invalid inside `ref`. Call
 * the returned function when a submit was stopped; the move waits for the
 * render that puts the marks there.
 */
export function useFocusFirstInvalid<T extends HTMLElement>() {
  const ref = useRef<T>(null);
  const [asked, setAsked] = useState(0);
  useEffect(() => {
    if (asked === 0) return;
    const field = ref.current?.querySelector<HTMLElement>('[aria-invalid="true"]');
    if (!field) return;
    // Centred, so the top bar does not cover the field or its label.
    field.scrollIntoView?.({ block: "center" });
    field.focus({ preventScroll: true });
  }, [asked]);
  const focusFirstInvalid = useCallback(() => setAsked((n) => n + 1), []);
  return { ref, focusFirstInvalid };
}
