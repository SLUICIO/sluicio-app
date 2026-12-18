// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// How a schema and a service belong together, in words, and the filter of
// the Schemas page. A link is set by a person, seen in telemetry, or both.

import type { Schema, SchemaDiscoveryConfig, SchemaDirection, SchemaLink } from "../api/types";
import { formatRelative } from "./format";

export const SCHEMA_DIRECTIONS: SchemaDirection[] = ["in", "out", "handles"];

export const DIRECTION_VERB: Record<SchemaDirection, string> = {
  in: "receives",
  out: "sends",
  handles: "handles",
};

export function describeLink(l: SchemaLink): string {
  const parts: string[] = [];
  if (l.manual) parts.push("Set by hand");
  if (l.observed) {
    const envs = (l.environments ?? []).filter(Boolean);
    const where = envs.length > 0 ? ` in ${envs.join(", ")}` : " in telemetry";
    parts.push(`${l.manual ? "seen" : "Seen"}${where}${l.last_seen_at ? ` ${formatRelative(l.last_seen_at)}` : ""}`);
  }
  return parts.join(", ");
}

export type OriginFilter = "all" | "discovered" | "manual";

// The name the telemetry uses is searched too: a renamed schema is still
// found by what its messages are called.
export function filterSchemas(rows: Schema[], query: string, origin: OriginFilter): Schema[] {
  const q = query.trim().toLowerCase();
  return rows.filter(
    (s) =>
      (origin === "all" || (s.origin ?? "manual") === origin) &&
      (q === "" ||
        [s.name, s.observed_name, s.description, ...(s.usage ?? []).map((u) => u.service_name)].some((v) =>
          (v ?? "").toLowerCase().includes(q),
        )),
  );
}

export interface AliasRow {
  value: string;
  name: string;
}

export const aliasRows = (aliases: Record<string, string>): AliasRow[] =>
  Object.entries(aliases)
    .map(([value, name]) => ({ value, name }))
    .sort((a, b) => a.name.localeCompare(b.name) || a.value.localeCompare(b.value));

// aliasProblem says what is missing in one row, or null. Values are
// compared without case, as the server does.
export function aliasProblem(rows: AliasRow[], i: number): string | null {
  const value = rows[i].value.trim().toLowerCase();
  if (!value || !rows[i].name.trim()) return "Fill in both the value and the schema it belongs to.";
  if (rows.findIndex((r) => r.value.trim().toLowerCase() === value) !== i) return "This value is listed twice.";
  return null;
}

// The times offered between sending and receiving, in hours. A value set
// through the API that is not one of them is kept as a choice.
export const windowChoices = (current: number): number[] =>
  [...new Set([1, 6, 24, 72, 168, current])].sort((a, b) => a - b);

export const windowLabel = (hours: number): string =>
  hours === 1 ? "1 hour" : hours > 24 && hours % 24 === 0 ? `${hours / 24} days` : `${hours} hours`;

export function discoveryWire(
  attributes: SchemaDiscoveryConfig["attributes"],
  aliases: AliasRow[],
  assumeWithinHours: number,
): SchemaDiscoveryConfig {
  return {
    assume_within_hours: assumeWithinHours,
    attributes: attributes.map((a) => ({
      key: a.key.trim(),
      ...(a.services?.length ? { services: a.services } : {}),
      kinds: a.kinds,
    })),
    aliases: Object.fromEntries(aliases.map((r) => [r.value.trim().toLowerCase(), r.name.trim()])),
  };
}
