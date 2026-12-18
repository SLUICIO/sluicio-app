// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The schemas of the messages on a page. An integration shows them in its
// schema column; the lists without configurable columns show one when at
// least one message on the page carries a schema.

import { useCallback, useMemo } from "react";
import { api } from "../api/client";
import type { FlowSchemaRef, MessageSchema, MessageSchemas, TraceSearchResult } from "../api/types";
import { usePageFill } from "./pageFill";
import { DIRECTION_VERB } from "./schemaLinks";

const NONE: MessageSchemas = { schemas: [] };

export function useMessageSchemaFill(results: TraceSearchResult[], enabled: boolean, integrationId?: string) {
  const fetch = useCallback(
    (ids: string[], from: string) => api.messageSchemas(ids, from, integrationId).then((res) => res.schemas ?? {}),
    [integrationId],
  );
  const { byTrace, reset } = usePageFill<MessageSchemas>(results, enabled, fetch, NONE);
  const any = useMemo(() => Object.values(byTrace).some((m) => m.schemas.length > 0), [byTrace]);
  return { schemas: byTrace, any, reset };
}

/** The catalogue, narrowed to one schema. */
export const schemaHref = (name: string): string => `/schemas?q=${encodeURIComponent(name)}`;

/** "shop sends, erp receives" */
export const describeUses = (s: MessageSchema): string =>
  s.services.map((u) => `${u.service} ${DIRECTION_VERB[u.direction]}`).join(", ");

/** The schemas the telemetry names on some services, for a filter: one a
 *  person only set by hand is on no message. */
export function observedSchemaNames(lists: { name: string; observed?: boolean }[][]): string[] {
  return [...new Set(lists.flat().filter((s) => s.observed).map((s) => s.name))].sort((a, b) => a.localeCompare(b));
}

export const memberSchemaNames = (by?: Record<string, FlowSchemaRef[]>): string[] => observedSchemaNames(Object.values(by ?? {}));
