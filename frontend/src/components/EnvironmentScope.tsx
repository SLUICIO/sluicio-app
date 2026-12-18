// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// EnvironmentScope holds the app's one choice of environments (issue #49),
// around the top bar, the menu and every page. It hands the choice to the
// API client before anything below it fetches, and writes it into the
// address of every page that was opened without it (the menus link to plain
// paths), so a copied address always shows the same thing.
//
// Where the choice comes from, in order: ?env= in the address, what this tab
// last read, what this browser last chose, and what the app starts on.

import { useCallback, useEffect, useMemo, useState, type ReactNode } from "react";
import { useLocation, useNavigate, useNavigationType } from "react-router-dom";
import {
  ALL_ENVIRONMENTS_PARAM,
  EnvironmentChoiceContext,
  PRODUCTION_TOKEN,
  envToParam,
  envsFromValues,
  rememberEnvironmentParams,
  rememberedEnvironmentParams,
  setActiveEnvironments,
  withEnvironmentParams,
} from "../lib/activeEnvironment";

// How many EnvironmentScopes are mounted (one, or for a moment none or
// two while React remounts), so signing out clears the environments and a
// remount does not.
let mountedScopes = 0;

// In the state of an address the choice was dropped on: without it, an
// address without ?env= means "what this tab last read".
interface DroppedState {
  environmentChoiceDropped?: boolean;
}

/** ?env= values of an address; null without any. "all" in any spelling is
 *  one value, so two ways to write it are not two choices. */
function valuesIn(search: string): string[] | null {
  const raw = new URLSearchParams(search).getAll("env");
  if (raw.length === 0) return null;
  return envsFromValues(raw) === null ? [ALL_ENVIRONMENTS_PARAM] : raw;
}

const keyOf = (values: string[] | null) => (values === null ? "" : values.join("\u0000"));

export default function EnvironmentScope({
  startsOn = "all",
  children,
}: {
  /** What is read until somebody chooses. */
  startsOn?: "all" | "production";
  children: ReactNode;
}) {
  const location = useLocation();
  const navigate = useNavigate();
  const navigationType = useNavigationType();
  const inAddress = valuesIn(location.search);
  // This tab's choice as ?env= values, null for none, and the address it was
  // last settled for.
  const [tab, setTab] = useState(() => ({ at: location.key, values: inAddress ?? rememberedEnvironmentParams() }));
  const moved = location.key !== tab.at;
  let values = tab.values;
  if (inAddress !== null) values = inAddress;
  else if (
    moved &&
    // Back to an address from before anything was chosen, or the one the
    // choice was dropped on. Every other one had it written in.
    (navigationType === "POP" || (location.state as DroppedState | null)?.environmentChoiceDropped)
  )
    values = null;
  // During render, so nothing below fetches for a choice that is already
  // known to be the old one.
  if (moved || keyOf(values) !== keyOf(tab.values)) setTab({ at: location.key, values });

  const valuesKey = keyOf(values);
  const choose = useCallback(
    (next: string[] | null) => {
      const isStart =
        startsOn === "production" ? next?.length === 1 && next[0] === PRODUCTION_TOKEN : next === null || next.length === 0;
      // Choosing what the app starts on is having no choice, so it follows
      // that when an operator changes it.
      const chosen = isStart ? null : next === null || next.length === 0 ? [ALL_ENVIRONMENTS_PARAM] : next.map(envToParam);
      rememberEnvironmentParams(chosen);
      navigate(
        { pathname: location.pathname, search: withEnvironmentParams(location.search, chosen), hash: location.hash },
        { state: { ...(location.state as object | null), environmentChoiceDropped: chosen === null } },
      );
    },
    [startsOn, navigate, location],
  );
  const choice = useMemo(() => {
    const chosen = valuesKey === "" ? null : valuesKey.split("\u0000");
    const envs = chosen !== null ? envsFromValues(chosen) : startsOn === "production" ? [PRODUCTION_TOKEN] : null;
    return { envs, chosen: chosen !== null, key: envs === null ? "" : envs.join("\u0000") || "\u0000", choose };
  }, [valuesKey, startsOn, choose]);

  // During render, not in an effect: what is below fetches in its own
  // effects, which run before this component's.
  setActiveEnvironments(choice.envs, location.pathname);
  useEffect(() => {
    mountedScopes++;
    return () => {
      mountedScopes--;
      // Cleared only once no scope is left, after React has finished: in
      // StrictMode a full page load unmounts and remounts the scope at
      // once, and clearing in that cleanup left the pages' second run of
      // their effects reading every environment.
      queueMicrotask(() => {
        if (mountedScopes === 0) setActiveEnvironments(null);
      });
    };
  }, []);

  // Write the choice into an address opened without it.
  const missing = inAddress === null && values !== null;
  useEffect(() => {
    if (!missing) return;
    // After the page's own effects: one that writes its filters into the
    // address starts from the address it rendered with, and would undo this
    // (or be undone by it) when both ran at once.
    const t = window.setTimeout(() => {
      // Already on its way somewhere else.
      if (((window.history.state as { key?: string } | null)?.key ?? "default") !== location.key) return;
      navigate(
        {
          pathname: location.pathname,
          search: withEnvironmentParams(location.search, valuesKey.split("\u0000")),
          hash: location.hash,
        },
        { replace: true, state: location.state },
      );
    }, 0);
    return () => window.clearTimeout(t);
  }, [missing, valuesKey, location, navigate]);

  return <EnvironmentChoiceContext.Provider value={choice}>{children}</EnvironmentChoiceContext.Provider>;
}
