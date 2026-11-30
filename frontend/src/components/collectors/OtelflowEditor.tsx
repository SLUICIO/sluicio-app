// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// OtelflowEditor edits a collector configuration in the cell's own
// OTelFlow: the pipeline canvas, its component dialogs and its checked
// YAML, in a frame that posts each change back. The drawer around it keeps
// the text, so checking, reviewing and sending stay Sluicio's. The text
// travels into the frame in the URL fragment and back over same-origin
// messages only, so it reaches neither OTelFlow's server nor anything
// outside the cell.

import { useEffect, useRef, useState } from "react";
import {
  otelflowChange,
  otelflowEditUrl,
  otelflowPayload,
  type OtelflowChange,
} from "../../lib/otelflowEmbed";

export default function OtelflowEditor({
  base,
  initial,
  version,
  height,
  onChange,
}: {
  base: string;
  // The text the frame opens on. Read once: later changes come from the
  // frame itself, and reloading it on each would lose its selection.
  initial: string;
  version: string;
  height: number;
  onChange: (c: OtelflowChange) => void;
}) {
  const frame = useRef<HTMLIFrameElement | null>(null);
  const [payload, setPayload] = useState<string | null>(null);
  const [start] = useState(initial);
  const changed = useRef(onChange);
  changed.current = onChange;

  useEffect(() => {
    let cancelled = false;
    otelflowPayload(start, version).then((p) => !cancelled && setPayload(p));
    return () => {
      cancelled = true;
    };
  }, [start, version]);

  useEffect(() => {
    const listen = (e: MessageEvent) => {
      const c = otelflowChange(
        e,
        frame.current?.contentWindow,
        window.location.origin,
      );
      if (c) changed.current(c);
    };
    window.addEventListener("message", listen);
    return () => window.removeEventListener("message", listen);
  }, []);

  if (!payload) return <div className="placeholder">Loading OTelFlow…</div>;
  return (
    <iframe
      ref={frame}
      title="Edit the collector configuration (OTelFlow)"
      src={otelflowEditUrl(base, payload)}
      style={{
        width: "100%",
        height,
        border: "1px solid var(--border)",
        borderRadius: 8,
        background: "var(--surface)",
      }}
    />
  );
}
