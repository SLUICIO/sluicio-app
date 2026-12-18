// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { memoryStorage } from "../test/memoryStorage";
import {
  NO_ENVIRONMENT_PARAM,
  PRODUCTION_TOKEN,
  choiceLabel,
  envQuery,
  envToParam,
  environmentLabel,
  envsFromParams,
  expandProduction,
  followsEnvironment,
  pageFollowsEnvironment,
  rememberEnvironmentParams,
  rememberedEnvironmentParams,
  setActiveEnvironments,
  withEnvironmentParams,
} from "./activeEnvironment";

describe("environment parameter", () => {
  it("reads repeated ?env=, the empty environment and all", () => {
    expect(envsFromParams(new URLSearchParams("env=prod-eu&env=prod-us"))).toEqual(["prod-eu", "prod-us"]);
    expect(envsFromParams(new URLSearchParams("env=prod-eu&env=prod-eu"))).toEqual(["prod-eu"]);
    expect(envsFromParams(new URLSearchParams("env=(none)"))).toEqual([""]);
    expect(envsFromParams(new URLSearchParams("env=*"))).toBeNull();
    expect(envsFromParams(new URLSearchParams("env="))).toBeNull();
    expect(envsFromParams(new URLSearchParams(""))).toBeNull();
    expect(envToParam("")).toBe(NO_ENVIRONMENT_PARAM);
    expect(envToParam("production")).toBe("production");
  });

  it("builds links", () => {
    expect(envQuery(null)).toBe("");
    expect(envQuery("prod eu")).toBe("?env=prod%20eu");
    expect(envQuery("")).toBe("?env=(none)");
    expect(envQuery(["prod-eu", "prod-us"])).toBe("?env=prod-eu&env=prod-us");
    expect(withEnvironmentParams("?range=7d&env=test", ["prod-eu", "prod-us"])).toBe("?range=7d&env=prod-eu&env=prod-us");
    expect(withEnvironmentParams("?env=test", null)).toBe("");
  });

  it("names them", () => {
    expect(environmentLabel("")).toBe("(no environment)");
    expect(choiceLabel([PRODUCTION_TOKEN])).toBe("production");
    expect(choiceLabel(["prod-eu", "prod-us", "test"])).toBe("prod-eu, prod-us or test");
  });

  it("expands production environments", () => {
    expect(expandProduction([PRODUCTION_TOKEN, "test", "prod-eu"], ["prod-eu", "prod-us"])).toEqual(["prod-eu", "prod-us", "test"]);
  });
});

describe("followsEnvironment", () => {
  afterEach(() => setActiveEnvironments(null));

  it("narrows what ran or fired somewhere", () => {
    setActiveEnvironments(["production"], "/health");
    for (const path of [
      "/integrations?range=1h",
      "/integrations/abc/flow?range=1h",
      "/services?range=1h",
      "/systems",
      "/errors?range=1h",
      "/unhealthy?range=1h",
      "/alert-instances?limit=100",
      "/alert-deliveries?range=1h",
      "/digest",
      "/global-search?q=order",
      "/topology?range=1h&view=services",
      "/schema-topology?range=7d",
      "/schemas",
      "/logs?integration=Order%20sync",
      "/metric-catalog?range=1h",
    ])
      expect(followsEnvironment(path, "GET"), path).toBe(true);
    expect(followsEnvironment("/messages/search?range=1h", "POST")).toBe(true);
    expect(followsEnvironment("/message-schemas", "POST")).toBe(true);
  });

  it("leaves writes, configuration and one message alone", () => {
    setActiveEnvironments(["production"], "/health");
    expect(followsEnvironment("/integrations/abc/declared-environments", "PUT")).toBe(false);
    expect(followsEnvironment("/integrations", "POST")).toBe(false);
    for (const path of ["/me", "/traces/abc", "/environments?range=30d", "/monitoring-templates", "/cell-settings/system"])
      expect(followsEnvironment(path, "GET"), path).toBe(false);
  });

  it("on a configuration page narrows only what surrounds it", () => {
    setActiveEnvironments(["production"], "/integrations/abc/settings");
    expect(followsEnvironment("/integrations/abc", "GET")).toBe(false);
    expect(followsEnvironment("/services?range=1h", "GET")).toBe(false);
    expect(followsEnvironment("/digest", "GET")).toBe(true);
    expect(followsEnvironment("/errors?range=1h", "GET")).toBe(true);
  });

  it("tells the pages apart", () => {
    for (const p of ["/health", "/integrations", "/integrations/abc", "/integrations/abc/errors", "/services/x", "/alerts", "/schemas"])
      expect(pageFollowsEnvironment(p), p).toBe(true);
    for (const p of ["/settings", "/integrations/new", "/integrations/abc/settings", "/traces/abc", "/service-facets/queue", "/usage"])
      expect(pageFollowsEnvironment(p), p).toBe(false);
  });
});

describe("remembered environments", () => {
  beforeEach(() => void vi.stubGlobal("localStorage", memoryStorage()));
  afterEach(() => vi.unstubAllGlobals());

  it("remembers a choice in the browser and forgets it", () => {
    rememberEnvironmentParams(["prod-eu", "prod-us"]);
    expect(window.localStorage.getItem("conduit:env")).not.toBeNull();
    expect(rememberedEnvironmentParams()).toEqual(["prod-eu", "prod-us"]);
    rememberEnvironmentParams(null);
    expect(rememberedEnvironmentParams()).toBeNull();
  });

  it("ignores what it cannot read", () => {
    window.localStorage.setItem("conduit:env", "not json");
    expect(rememberedEnvironmentParams()).toBeNull();
    window.localStorage.setItem("conduit:env", JSON.stringify([1, 2]));
    expect(rememberedEnvironmentParams()).toBeNull();
  });
});
