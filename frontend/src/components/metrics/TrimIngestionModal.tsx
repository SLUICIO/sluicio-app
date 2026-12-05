// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// TrimIngestionPanel inside an error boundary. The panel loads its code
// editor on demand; when that fails (a deploy replaced the chunk, the
// connection dropped) the page must keep working, so the modal says so and
// offers a retry instead of the whole app going white.

import type { ComponentProps } from "react";
import ErrorBoundary from "../primitives/ErrorBoundary";
import TrimIngestionPanel from "./TrimIngestionPanel";

export default function TrimIngestionModal(props: ComponentProps<typeof TrimIngestionPanel>) {
  return (
    <ErrorBoundary
      fallback={(retry) => (
        <div
          role="dialog"
          aria-modal="true"
          aria-label="Trim ingestion"
          style={{
            position: "fixed",
            inset: 0,
            background: "rgba(15,23,42,0.45)",
            display: "flex",
            alignItems: "center",
            justifyContent: "center",
            zIndex: 2050,
            padding: 24,
          }}
        >
          <div className="card" style={{ padding: "18px 20px", maxWidth: 420 }}>
            <div style={{ fontWeight: 600, marginBottom: 6 }}>Trim ingestion couldn't open</div>
            <p className="muted" style={{ fontSize: 13.5, margin: "0 0 14px" }}>
              Part of it didn't load. Check your connection and try again; after an upgrade, reloading the page helps.
            </p>
            <div style={{ display: "flex", gap: 8, justifyContent: "flex-end" }}>
              <button type="button" className="btn" onClick={props.onClose}>
                Close
              </button>
              <button type="button" className="btn btn--primary" onClick={retry}>
                Try again
              </button>
            </div>
          </div>
        </div>
      )}
    >
      <TrimIngestionPanel {...props} />
    </ErrorBoundary>
  );
}
