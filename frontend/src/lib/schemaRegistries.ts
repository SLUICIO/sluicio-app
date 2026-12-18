// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The schema registry form: what is missing, what is sent, and the result
// of a sync in words.

import type { SchemaRegistry, SchemaRegistryInput, SchemaRegistrySource } from "../api/types";

export interface RegistryForm {
  name: string;
  source: SchemaRegistrySource;
  url: string;
  auth: SchemaRegistry["auth"];
  auth_header: string;
  secret: string;
  groups: string[];
  allowed_hosts: string[];
  interval_minutes: number;
  // The file somebody picked, and what is in it.
  fileName: string;
  document: string;
}

export const registryForm = (r: SchemaRegistry | null): RegistryForm => ({
  name: r?.name ?? "",
  source: r?.source ?? "api",
  url: r?.url ?? "",
  auth: r?.auth ?? "none",
  auth_header: r?.auth_header ?? "",
  secret: "",
  groups: r?.groups ?? [],
  allowed_hosts: r?.allowed_hosts ?? [],
  interval_minutes: r?.interval_minutes ?? 60,
  fileName: "",
  document: "",
});

const origin = (url: string): string => {
  try {
    return new URL(url.trim()).origin;
  } catch {
    return "";
  }
};

// needsSecret says whether the credential has to be typed: the stored one
// is kept, but is never sent to another server than the one it was for.
export const needsSecret = (f: RegistryForm, r: SchemaRegistry | null): boolean =>
  f.auth !== "none" && f.source !== "upload" && !(r?.secret_set && origin(r.url) === origin(f.url));

export type RegistryProblems = Partial<Record<"name" | "url" | "document" | "auth_header" | "secret", string>>;

export function registryProblems(f: RegistryForm, r: SchemaRegistry | null): RegistryProblems {
  const out: RegistryProblems = {};
  if (!f.name.trim()) out.name = "Give the registry a name.";
  if (f.source === "upload") {
    if (!f.document && !r?.document_set) out.document = "Choose the document.";
    return out;
  }
  if (!/^https?:\/\/[^/]/i.test(f.url.trim())) out.url = "Enter the full address, starting with https:// or http://.";
  if (f.auth === "header" && !f.auth_header.trim()) out.auth_header = "Enter the name of the header.";
  if (needsSecret(f, r) && !f.secret.trim())
    out.secret = r?.secret_set ? "The address is on another server, so enter the key again." : "Enter the key.";
  return out;
}

export function registryWire(f: RegistryForm): SchemaRegistryInput {
  const upload = f.source === "upload";
  return {
    name: f.name.trim(),
    source: f.source,
    url: upload ? "" : f.url.trim(),
    auth: upload ? "none" : f.auth,
    auth_header: !upload && f.auth === "header" ? f.auth_header.trim() : "",
    groups: f.groups,
    allowed_hosts: f.allowed_hosts,
    interval_minutes: f.interval_minutes,
    ...(!upload && f.auth !== "none" && f.secret.trim() ? { secret: f.secret.trim() } : {}),
    ...(upload && f.document ? { document: f.document } : {}),
  };
}

const count = (n: number, word: string) => `${n} ${word}`;

// syncSummary is what the last sync changed, in one line.
export function syncSummary(r: SchemaRegistry): string {
  const x = r.last_result;
  if (!x) return "";
  const parts = [x.added && count(x.added, "added"), x.changed && count(x.changed, "changed"), x.removed && count(x.removed, "removed")].filter(Boolean);
  return parts.length > 0 ? parts.join(", ") : "nothing changed";
}

const INTERVALS = [15, 60, 360, 1440];

// One set through the API that is not among the usual ones stays a choice.
export const intervalChoices = (current: number): number[] => [...new Set([...INTERVALS, current])].sort((a, b) => a - b);

export function intervalLabel(minutes: number): string {
  if (minutes === 1440) return "Once a day";
  if (minutes === 60) return "Every hour";
  return minutes % 60 === 0 ? `Every ${minutes / 60} hours` : `Every ${minutes} minutes`;
}
