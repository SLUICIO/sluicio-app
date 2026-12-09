// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// ConfigCheckResult says what OTelFlow found in a collector configuration,
// each error with its line and path, so the reader sees what is wrong
// without opening OTelFlow. One component for the drawer that reviews a
// change and the Configuration tab, so both say it the same way.

import type { CollectorValidation } from "../../api/types";

// Enough to act on; the rest is one click away in OTelFlow.
const SHOWN = 8;

export function configErrors(v: CollectorValidation | null | undefined) {
  return (v?.diagnostics ?? []).filter((d) => d.severity === "error");
}

export default function ConfigCheckResult({
  validation,
  detailsHref,
}: {
  validation: CollectorValidation;
  // Where the full view is: OTelFlow with the lines highlighted and the
  // warnings too. Without it the list is all there is to see.
  detailsHref?: string;
}) {
  const errors = configErrors(validation);
  const warnings = (validation.diagnostics ?? []).filter(
    (d) => d.severity === "warning",
  ).length;
  return (
    <div
      className={`alert ${errors.length ? "alert--error" : "alert--info"}`}
      style={{ margin: 0 }}
    >
      {errors.length
        ? `OTelFlow found ${errors.length} error${errors.length === 1 ? "" : "s"}`
        : "OTelFlow found no errors"}
      {validation.checked_version
        ? ` (collector v${validation.checked_version})`
        : " (against OTelFlow's default version)"}
      .
      {errors.length > 0 && (
        <ul style={{ margin: "6px 0 0", paddingLeft: 18 }}>
          {errors.slice(0, SHOWN).map((d, i) => (
            <li key={i}>
              {d.line ? `Line ${d.line}` : ""}
              {d.line && d.path ? ", " : ""}
              {d.path ? <code>{d.path}</code> : null}
              {d.line || d.path ? ": " : ""}
              {d.message}
              {d.hint ? ` ${d.hint}` : ""}
            </li>
          ))}
          {errors.length > SHOWN && <li>and {errors.length - SHOWN} more</li>}
        </ul>
      )}
      {detailsHref && (
        <div style={{ marginTop: 6 }}>
          <a href={detailsHref} target="_blank" rel="noopener">
            Open in OTelFlow
          </a>{" "}
          for a more detailed view
          {warnings > 0
            ? `, with the lines marked and ${warnings} warning${warnings === 1 ? "" : "s"} beside the errors`
            : ", with the lines marked"}
          .
        </div>
      )}
    </div>
  );
}
