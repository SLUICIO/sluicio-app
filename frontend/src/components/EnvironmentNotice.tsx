// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// On an integration's or a service's page that the chosen environments leave
// empty (issue #49): it says so, and where it does run. An integration that
// only exists in test would otherwise look broken to somebody who chose
// production an hour ago on another page.

import { useEffect, useState } from "react";
import { PRODUCTION_TOKEN, choiceLabel, environmentLabel, useEnvironmentChoice } from "../lib/activeEnvironment";
import type { IntegrationEnvironment } from "../api/types";
import { environmentsOnce, type EnvironmentSubject } from "../lib/useEnvironments";
import { useTimeWindow } from "../lib/useTimeWindow";

const LOOKBACK = "7d";

const hasTelemetry = (e: IntegrationEnvironment) => e.trace_count > 0 || e.log_records > 0 || e.metric_rows > 0;

/** The environments with telemetry when none of the chosen ones has any;
 *  null when one does. */
export function seenElsewhere(chosen: string[], rows: IntegrationEnvironment[]): string[] | null {
  const isChosen = (e: IntegrationEnvironment) =>
    chosen.includes(e.environment) || (e.production && chosen.includes(PRODUCTION_TOKEN));
  const seen = rows.filter(hasTelemetry);
  return seen.some(isChosen) ? null : seen.map((e) => e.environment);
}

export default function EnvironmentNotice({ kind, id }: EnvironmentSubject) {
  const { envs, key, choose } = useEnvironmentChoice();
  const [window] = useTimeWindow();
  const [elsewhere, setElsewhere] = useState<string[] | null>(null);
  useEffect(() => {
    setElsewhere(null);
    if (envs === null || !id) return;
    let cancelled = false;
    // The page's own window first, which nearly always answers it; seven
    // days of an integration are read only when that has nothing.
    const look = async (range: string) => seenElsewhere(envs, (await environmentsOnce({ kind, id }, range)).environments ?? []);
    void (async () => {
      try {
        const found = (await look(window)) === null ? null : await look(LOOKBACK);
        if (!cancelled) setElsewhere(found);
      } catch {
        /* a hint: the page itself says what failed */
      }
    })();
    return () => {
      cancelled = true;
    };
    // key stands for envs.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [kind, id, key, window]);

  if (envs === null || elsewhere === null) return null;
  return (
    <div
      role="status"
      className="rounded-lg border bg-surface-2 px-4 py-3 text-sm"
      style={{ borderColor: "var(--border)" }}
      data-testid="environment-notice"
    >
      No traffic in {choiceLabel(envs)} in the last 7 days.
      {elsewhere.length > 0 && (
        <>
          {" "}
          Seen in{" "}
          {elsewhere.map((e, i) => (
            <span key={e}>
              {i > 0 && (i === elsewhere.length - 1 ? " and " : ", ")}
              <button type="button" className="underline" style={{ color: "var(--primary-ink)" }} onClick={() => choose([e])}>
                {environmentLabel(e)}
              </button>
            </span>
          ))}
          .
        </>
      )}
    </div>
  );
}
