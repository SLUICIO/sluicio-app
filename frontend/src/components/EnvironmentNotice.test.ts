// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { describe, expect, it } from "vitest";
import type { IntegrationEnvironment } from "../api/types";
import { PRODUCTION_TOKEN } from "../lib/activeEnvironment";
import { seenElsewhere } from "./EnvironmentNotice";

const env = (environment: string, production: boolean, trace_count: number, log_records = 0): IntegrationEnvironment => ({
  environment,
  production,
  trace_count,
  log_records,
  declared: false,
  status: "ok",
  error_trace_count: 0,
  metric_rows: 0,
});

describe("seenElsewhere", () => {
  it("is silent while a chosen environment has telemetry", () => {
    expect(seenElsewhere(["test"], [env("test", false, 3), env("prod-eu", true, 9)])).toBeNull();
    expect(seenElsewhere([PRODUCTION_TOKEN], [env("test", false, 3), env("prod-eu", true, 0, 12)])).toBeNull();
    expect(seenElsewhere([""], [env("", false, 1)])).toBeNull();
  });
  it("names where it runs when none does", () => {
    // Declared or long silent: a row without telemetry is not running there.
    expect(seenElsewhere([PRODUCTION_TOKEN], [env("test", false, 3), env("", false, 2), env("prod-eu", true, 0)])).toEqual(["test", ""]);
    expect(seenElsewhere(["prod-eu"], [])).toEqual([]);
  });
});
