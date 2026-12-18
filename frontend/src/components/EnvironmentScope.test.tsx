// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The app's one choice of environments: where it comes from, that it follows
// every navigation, and that nothing below ever reads with another one.

import { act, cleanup, render } from "@testing-library/react";
import { StrictMode, useEffect, useState } from "react";
import { BrowserRouter, useLocation, useNavigate, useSearchParams, type NavigateFunction } from "react-router-dom";
import { beforeEach, afterEach, describe, expect, it, vi } from "vitest";
import {
  PRODUCTION_TOKEN,
  getActiveEnvironments,
  rememberEnvironmentParams,
  rememberedEnvironmentParams,
  useEnvironmentChoice,
  type EnvironmentChoice,
} from "../lib/activeEnvironment";
import { memoryStorage } from "../test/memoryStorage";
import EnvironmentScope from "./EnvironmentScope";

let choice: EnvironmentChoice;
let navigate: NavigateFunction;
// What each mounted or re-keyed page read with.
let reads: Array<string[] | null>;

function Page() {
  const { key } = choice;
  useEffect(() => {
    reads.push(getActiveEnvironments());
  }, [key]);
  return null;
}

// A page that writes its own filter into the address when it opens, from the
// address it rendered with.
function FilterPage() {
  const [, setParams] = useSearchParams();
  const { pathname } = useLocation();
  const [done, setDone] = useState(false);
  useEffect(() => {
    if (pathname !== "/logs" || done) return;
    setDone(true);
    setParams((p) => (p.set("level", "error"), p), { replace: true });
  }, [pathname, done, setParams]);
  return null;
}

function Inside() {
  choice = useEnvironmentChoice();
  navigate = useNavigate();
  return (
    <>
      <Page />
      <FilterPage />
    </>
  );
}

const settle = () => act(async () => void (await new Promise((r) => setTimeout(r, 20))));
const search = () => decodeURIComponent(window.location.search);

async function open(url: string, startsOn?: "all" | "production") {
  window.history.pushState(null, "", url);
  const view = render(
    <StrictMode>
      <BrowserRouter>
        <EnvironmentScope startsOn={startsOn}>
          <Inside />
        </EnvironmentScope>
      </BrowserRouter>
    </StrictMode>,
  );
  await settle();
  return view;
}
async function go(to: string) {
  await act(async () => void navigate(to));
  await settle();
}
async function choose(envs: string[] | null) {
  await act(async () => choice.choose(envs));
  await settle();
}
async function back() {
  await act(async () => {
    window.history.back();
    await new Promise((r) => setTimeout(r, 30));
  });
  await settle();
}

beforeEach(() => {
  reads = [];
  vi.stubGlobal("localStorage", memoryStorage());
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("EnvironmentScope", () => {
  it("reads the address, through StrictMode's remount, and clears when it goes", async () => {
    const view = await open("/integrations/i1/metrics?env=prod");
    expect(reads.length).toBeGreaterThan(0);
    for (const envs of reads) expect(envs).toEqual(["prod"]);
    view.unmount();
    await settle();
    expect(getActiveEnvironments()).toBeNull();
  });

  it("follows every navigation and is written into each address", async () => {
    await open("/health");
    expect(choice.envs).toBeNull();
    expect(search()).toBe("");
    await choose([PRODUCTION_TOKEN]);
    expect(search()).toBe("?env=@production");
    reads = [];
    await go("/stuck?range=7d");
    expect(search()).toBe("?range=7d&env=@production");
    expect(choice.envs).toEqual([PRODUCTION_TOKEN]);
    // The same choice is not read twice.
    expect(reads).toEqual([]);
    expect(rememberedEnvironmentParams()).toEqual([PRODUCTION_TOKEN]);
  });

  it("is there on the next visit, before anything is read", async () => {
    rememberEnvironmentParams(["test"]);
    await open("/alerts");
    for (const envs of reads) expect(envs).toEqual(["test"]);
    expect(search()).toBe("?env=test");
  });

  it("lets a link win in its tab without changing what is remembered", async () => {
    rememberEnvironmentParams(["prod-eu"]);
    await open("/alerts?env=test");
    await go("/errors");
    expect(choice.envs).toEqual(["test"]);
    expect(search()).toBe("?env=test");
    expect(rememberedEnvironmentParams()).toEqual(["prod-eu"]);
  });

  it("goes back to what was read before, all environments included", async () => {
    await open("/alerts");
    await choose(["test"]);
    await choose(["prod-eu"]);
    await back();
    expect(choice.envs).toEqual(["test"]);
    await back();
    expect(choice.envs).toBeNull();
    expect(search()).toBe("");
  });

  it("drops the choice when all environments are chosen", async () => {
    await open("/alerts?env=test");
    await choose(null);
    expect(search()).toBe("");
    expect(choice.envs).toBeNull();
    expect(choice.chosen).toBe(false);
    expect(rememberedEnvironmentParams()).toBeNull();
    await go("/errors");
    expect(choice.envs).toBeNull();
  });

  it("starts on production where an operator set that, and all is then a choice", async () => {
    await open("/health", "production");
    expect(choice.envs).toEqual([PRODUCTION_TOKEN]);
    expect(choice.chosen).toBe(false);
    for (const envs of reads) expect(envs).toEqual([PRODUCTION_TOKEN]);
    await choose(null);
    expect(search()).toBe("?env=*");
    expect(choice.envs).toBeNull();
    expect(choice.chosen).toBe(true);
    await go("/errors");
    expect(choice.envs).toBeNull();
    expect(search()).toBe("?env=*");
    await choose([PRODUCTION_TOKEN]);
    expect(choice.chosen).toBe(false);
    expect(search()).toBe("");
  });

  it("keeps the filters a page writes into the address as it opens", async () => {
    rememberEnvironmentParams(["test"]);
    await open("/health");
    await go("/logs?q=timeout");
    expect(search()).toContain("level=error");
    expect(search()).toContain("env=test");
    expect(search()).toContain("q=timeout");
  });
});
