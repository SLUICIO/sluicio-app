// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The environments the app reads (issue #49): one choice, made in the top
// bar, that every page follows. While a page is open the choice is in its
// address (?env=prod-eu&env=prod-us), so a shared link shows the same thing,
// and the API client stamps it onto every read it narrows. EnvironmentScope
// holds it; pages ask useEnvironmentChoice.
//
// It is remembered in this browser (localStorage), not on the server. What a
// link says comes first, and stays in the tab it was opened in: following a
// colleague's link to test does not change what the next visit opens on.
// With no choice, pages read all environments, or production when an
// operator set that.
//
// Which environments are production is a role (the settings list), not a
// name. "@production" stands for all of them, in the choice as in a
// dashboard's, a check's or a notification profile's list of environments,
// and the server replaces it, so it follows environments as they come and go.

import { createContext, useContext } from "react";

/** How ?env= asks for telemetry that carries no environment. */
export const NO_ENVIRONMENT_PARAM = "(none)";

/** How ?env= says "all environments" where its absence would mean the
 *  default one. */
export const ALL_ENVIRONMENTS_PARAM = "*";

/** "Every production environment", in a list of environments. */
export const PRODUCTION_TOKEN = "@production";

let current: string[] | null = null;
// The page on screen is configuration, or one message.
let wholePage = false;

const ENV_STORAGE_KEY = "conduit:env";

/** The ?env= values last chosen in this browser, or null when none is
 *  remembered. */
export function rememberedEnvironmentParams(): string[] | null {
  try {
    const raw = window.localStorage.getItem(ENV_STORAGE_KEY);
    if (!raw) return null;
    const v = JSON.parse(raw);
    return Array.isArray(v) && v.length > 0 && v.every((x) => typeof x === "string") ? v : null;
  } catch {
    return null;
  }
}

/** Remembers a choice as ?env= values; null forgets it. */
export function rememberEnvironmentParams(values: string[] | null): void {
  try {
    if (values === null || values.length === 0) window.localStorage.removeItem(ENV_STORAGE_KEY);
    else window.localStorage.setItem(ENV_STORAGE_KEY, JSON.stringify(values));
  } catch {
    /* private mode or storage disabled: the choice lasts as long as the tab */
  }
}

/** The environments reads are narrowed to: names, PRODUCTION_TOKEN, "" for
 *  "(no environment)", or null for all environments. */
export function getActiveEnvironments(): string[] | null {
  return current;
}

export function setActiveEnvironments(envs: string[] | null, pathname = ""): void {
  current = envs === null || envs.length === 0 ? null : envs;
  wholePage = !pageFollowsEnvironment(pathname);
}

/** How an environment reads to people. */
export function environmentLabel(env: string): string {
  if (env === PRODUCTION_TOKEN) return "production environments";
  return env === "" ? "(no environment)" : env;
}

/** A choice in a sentence: "nothing in production", "in prod-eu or test". */
export function choiceLabel(envs: string[]): string {
  const names = envs.map((e) => (e === PRODUCTION_TOKEN ? "production" : environmentLabel(e)));
  return names.length < 2 ? (names[0] ?? "") : `${names.slice(0, -1).join(", ")} or ${names[names.length - 1]}`;
}

/** ?env= values as environments; null for all. */
export function envsFromValues(raw: string[]): string[] | null {
  if (raw.length === 0 || raw.some((p) => p === "" || p === ALL_ENVIRONMENTS_PARAM)) return null;
  return [...new Set(raw)].map((p) => (p === NO_ENVIRONMENT_PARAM ? "" : p));
}

/** Every ?env= value, as environments; null for all. */
export function envsFromParams(params: URLSearchParams): string[] | null {
  return envsFromValues(params.getAll("env"));
}

/** A list of environments that may hold PRODUCTION_TOKEN, as names, given
 *  which known environments are production. */
export function expandProduction(list: string[], production: string[]): string[] {
  const out: string[] = [];
  for (const e of list) {
    for (const n of e === PRODUCTION_TOKEN ? production : [e]) if (!out.includes(n)) out.push(n);
  }
  return out;
}

export function envToParam(env: string): string {
  return env === "" ? NO_ENVIRONMENT_PARAM : env;
}

/** The ?env= part of a link to one or more environments. "" for all. */
export function envQuery(env: string | string[] | null): string {
  const envs = env === null ? [] : Array.isArray(env) ? env : [env];
  return envs.length === 0 ? "" : "?" + envs.map((e) => `env=${encodeURIComponent(envToParam(e))}`).join("&");
}

/** An address with its ?env= replaced by these values (none for null). */
export function withEnvironmentParams(search: string, values: string[] | null): string {
  const p = new URLSearchParams(search);
  p.delete("env");
  for (const v of values ?? []) p.append("env", v);
  const s = p.toString();
  return s === "" ? "" : `?${s}`;
}

export interface EnvironmentChoice {
  /** What is read: names, PRODUCTION_TOKEN, "" for telemetry without one;
   *  null for all. */
  envs: string[] | null;
  /** Whether somebody chose it, here or in the link, rather than it being
   *  what the app starts on. */
  chosen: boolean;
  /** Changes when what is read does. */
  key: string;
  choose: (envs: string[] | null) => void;
}

export const EnvironmentChoiceContext = createContext<EnvironmentChoice>({
  envs: null,
  chosen: false,
  key: "",
  choose: () => undefined,
});

/** " in production", to end a sentence about finding nothing; "" when every
 *  environment is read. */
export function useInEnvironments(): string {
  const { envs } = useEnvironmentChoice();
  return envs === null ? "" : ` in ${choiceLabel(envs)}`;
}

/** The environments the app reads, and how to change them. */
export function useEnvironmentChoice(): EnvironmentChoice {
  return useContext(EnvironmentChoiceContext);
}

// Pages that are the same in every environment: configuration, and a
// message, which is shown whole wherever it ran. Choosing another
// environment leaves them alone, half-filled forms included.
const WHOLE_PAGES =
  /^\/(integrations\/new|integrations\/[^/]+\/settings|traces|monitoring-templates|proposals|system-types|developers|service-facets|tags|metadata-fields|maps|usage|settings|account|operator|setup)(\/|$)/;

/** Whether a page shows what the chosen environments narrow it to. */
export function pageFollowsEnvironment(pathname: string): boolean {
  return !WHOLE_PAGES.test(pathname);
}

// What the top bar and the menu read, which follows the choice on every
// page.
const AROUND_THE_PAGE = ["/digest", "/global-search", "/errors"];

// What follows the choice: reads of telemetry, and of the lists that are
// about where something ran or fired. Configuration (a check's rule, a
// template, the settings) is the same in every environment.
const NARROWED = [
  "/integrations",
  "/services",
  "/systems",
  "/messages/",
  "/message-schemas",
  "/logs",
  "/log-",
  "/metric-",
  "/errors",
  "/unhealthy",
  "/topology",
  "/metadata-graph",
  "/schemas",
  "/schema-topology",
  "/alert-instances",
  // The rules themselves are configuration; whether each is firing is not.
  "/alert-rules",
  "/alert-deliveries",
  "/digest",
  "/global-search",
];

// A search and the schema column of its result: reads with a body.
const READS_BY_POST = ["/messages/search", "/message-schemas"];

/** Whether a request follows the choice of environments. Writes never do: an
 *  environment narrows what is read, never what is changed. */
export function followsEnvironment(path: string, method: string): boolean {
  const reads = method === "GET" || (method === "POST" && READS_BY_POST.some((p) => path.startsWith(p)));
  if (!reads) return false;
  if (wholePage) return AROUND_THE_PAGE.some((p) => path.startsWith(p));
  return NARROWED.some((p) => path.startsWith(p)) || path.includes("integration=");
}
