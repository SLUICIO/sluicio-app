// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The environments an integration or a service runs in (issue #40), read
// across all of them whatever is chosen in the top bar.

import { useEffect, useState } from "react";
import { api } from "../api/client";
import type { IntegrationEnvironment } from "../api/types";
import { useTimeWindow } from "./useTimeWindow";

/** What a page is about: an integration (by id) or a service (by name). */
export interface EnvironmentSubject {
  kind: "integration" | "service";
  id: string;
}

interface EnvironmentsReply {
  environments: IntegrationEnvironment[];
}
const recent = new Map<string, { at: number; reply: Promise<EnvironmentsReply> }>();

/** One read of an integration's or a service's environments, shared by what
 *  mounts together. Kept briefly, and dropped if it failed. */
export function environmentsOnce(subject: EnvironmentSubject, window: string): Promise<EnvironmentsReply> {
  const key = `${subject.kind}\u0000${subject.id}\u0000${window}`;
  const hit = recent.get(key);
  if (hit && Date.now() - hit.at < 15_000) return hit.reply;
  const reply: Promise<EnvironmentsReply> =
    subject.kind === "integration"
      ? api.integrationEnvironments(subject.id, window)
      : api.serviceEnvironments(subject.id, window);
  recent.set(key, { at: Date.now(), reply });
  reply.catch(() => recent.delete(key));
  return reply;
}

/** The integration's environments with their status, all of them. */
export function useIntegrationEnvironments(integrationId: string | undefined) {
  return useEnvironments(integrationId ? { kind: "integration", id: integrationId } : undefined);
}

/** An integration's or a service's environments, all of them. */
export function useEnvironments(subject: EnvironmentSubject | undefined) {
  const [window] = useTimeWindow();
  const [envs, setEnvs] = useState<IntegrationEnvironment[] | null>(null);
  const kind = subject?.kind;
  const id = subject?.id;
  useEffect(() => {
    if (!kind || !id) return;
    let cancelled = false;
    environmentsOnce({ kind, id }, window)
      .then((r) => !cancelled && setEnvs(r.environments ?? []))
      .catch(() => !cancelled && setEnvs([]));
    return () => {
      cancelled = true;
    };
  }, [kind, id, window]);
  return envs;
}
