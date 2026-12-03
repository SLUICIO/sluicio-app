// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Embedding OTelFlow (the Apache-2.0 collector-configuration designer) to
// draw a collector's configuration. OTelFlow's embed is a page whose URL
// fragment carries the whole configuration, in the format its README
// documents as stable: "#embed=<kind>.<base64url>", kind 1 = the JSON
// {"v": version, "c": yaml} deflate-raw compressed, kind 0 = uncompressed.
// A fragment never reaches a server, and the cell serves OTelFlow itself
// (SLUICIO_OTELFLOW_URL), so the configuration stays in the browser and
// the cell.

function toB64Url(bytes: Uint8Array): string {
  let bin = "";
  for (const b of bytes) bin += String.fromCharCode(b);
  return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

async function deflateRaw(bytes: Uint8Array): Promise<Uint8Array> {
  const body = new Response(bytes as BodyInit).body;
  if (!body) throw new Error("no stream");
  return new Uint8Array(
    await new Response(
      body.pipeThrough(new CompressionStream("deflate-raw")),
    ).arrayBuffer(),
  );
}

/** The fragment payload for a configuration and the collector version it targets. */
export async function otelflowPayload(
  yaml: string,
  version: string,
  // The collector's effective configuration rather than one as written:
  // OTelFlow then accepts the fields the collector leaves out of it and
  // labels the view.
  effective = false,
): Promise<string> {
  const raw = new TextEncoder().encode(
    JSON.stringify(
      effective ? { v: version, c: yaml, e: true } : { v: version, c: yaml },
    ),
  );
  if (typeof CompressionStream !== "undefined") {
    return "1." + toB64Url(await deflateRaw(raw));
  }
  return "0." + toB64Url(raw);
}

/**
 * The read-only embed URL. base is the cell's OTelFlow ("/otelflow/");
 * Sluicio's UI is light, so the embed is pinned to the light theme.
 */
export function otelflowEmbedUrl(
  base: string,
  payload: string,
  view: "canvas" | "config" | "both" = "canvas",
): string {
  const root = base.endsWith("/") ? base : base + "/";
  return `${root}#embed=${payload}&view=${view}&theme=light`;
}

/**
 * Height for the read-only config view, the way OTelFlow's own share
 * dialog computes it: lines at about 19px, clamped, plus its 40px bar.
 * An embed is a snapshot, so the height stays right for it.
 */
export function otelflowConfigHeight(yaml: string): number {
  const lines = yaml.split("\n").length;
  const content = Math.min(Math.max(lines * 19 + 12, 140), 700);
  return Math.ceil((content + 40 + 2) / 10) * 10;
}

/**
 * Caps an embed at what fits in the window below the app's top bar, so
 * once it is scrolled to, the whole frame is on screen, OTelFlow's bar
 * with its error count included, and a long configuration scrolls inside
 * the frame instead of the page. Never below 320, where the canvas stops
 * being readable.
 */
export function otelflowFrameHeight(content: number, viewport: number): number {
  return Math.max(320, Math.min(content, viewport - 120));
}

/**
 * The editable embed URL (OTelFlow 0.13.0 and later, which lists "edit" in
 * its meta): the full editor, which posts each change to the page that
 * embeds it. Never a configuration that the collector reported about
 * itself: a change starts from the configuration as written.
 */
export function otelflowEditUrl(base: string, payload: string): string {
  const root = base.endsWith("/") ? base : base + "/";
  return `${root}#edit=${payload}&theme=light`;
}

/** Whether this OTelFlow can edit inside Sluicio, not only show. */
export function otelflowCanEdit(meta: OtelflowMeta | null): boolean {
  return !!meta?.features?.includes("edit");
}

export interface OtelflowChange {
  yaml: string;
  // True while OTelFlow is still checking this text: valid, errors and
  // warnings are then the previous text's.
  validating?: boolean;
  valid?: boolean;
  errors?: number;
  warnings?: number;
}

/**
 * The change an OTelFlow edit frame posted, or null for any other message.
 * The frame is same-origin by design (the cell serves OTelFlow under its
 * own origin), and the text can hold a secret someone just typed, so a
 * message from another origin or another window is never read.
 */
export function otelflowChange(
  e: { origin: string; source: unknown; data: unknown },
  frame: Window | null | undefined,
  origin: string,
): OtelflowChange | null {
  if (!frame || e.source !== frame || e.origin !== origin) return null;
  const d = e.data as Record<string, unknown> | null;
  if (!d || d.type !== "otelflow:change" || typeof d.yaml !== "string") {
    return null;
  }
  const num = (v: unknown) => (typeof v === "number" ? v : undefined);
  return {
    yaml: d.yaml,
    validating: d.validating === true,
    valid: typeof d.valid === "boolean" ? d.valid : undefined,
    errors: num(d.errors),
    warnings: num(d.warnings),
  };
}

export interface OtelflowMeta {
  versions: string[];
  defaultVersion: string;
  // What this build can do beyond showing a configuration ("edit").
  features?: string[];
}

// One request per page load and base: the versions an OTelFlow build
// knows only change with a new image.
const metaCache = new Map<string, Promise<OtelflowMeta | null>>();

/** The collector versions this cell's OTelFlow can check, or null. */
export function otelflowMeta(base: string): Promise<OtelflowMeta | null> {
  const root = base.endsWith("/") ? base : base + "/";
  let p = metaCache.get(root);
  if (!p) {
    p = fetch(`${root}api/meta`)
      .then((r) => (r.ok ? (r.json() as Promise<OtelflowMeta>) : null))
      .catch(() => null);
    metaCache.set(root, p);
  }
  return p;
}

/**
 * The version OTelFlow will actually check against when it does not know
 * the reported one (it falls back to its default without saying so), or
 * null when it knows it or there is nothing to compare.
 */
export function otelflowFallbackVersion(
  meta: OtelflowMeta | null,
  reported: string,
): string | null {
  const v = reported.replace(/^v/, "");
  if (!meta || !v || meta.versions.includes(v)) return null;
  return meta.defaultVersion;
}
