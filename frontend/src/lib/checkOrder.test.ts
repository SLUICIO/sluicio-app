// SPDX-License-Identifier: FSL-1.1-Apache-2.0
import { describe, expect, it } from "vitest";
import { checkStanding, sortChecks } from "./checkOrder";

const rule = (name: string, enabled = true) => ({ id: name, name, enabled });

describe("sortChecks", () => {
  it("puts what is wrong first, then goes by name", () => {
    const rules = [rule("Zulu ok"), rule("alpha ok"), rule("Off", false), rule("Stale"), rule("Zinc down"), rule("broker down")];
    const firing = new Set(["Zinc down", "broker down"]);
    const sorted = sortChecks(rules, firing, { Stale: { state: "no_data" }, "alpha ok": { state: "ok" } });
    expect(sorted.map((r) => r.name)).toEqual(["broker down", "Zinc down", "Stale", "alpha ok", "Zulu ok", "Off"]);
    // The list it was given is left as it was.
    expect(rules[0].name).toBe("Zulu ok");
  });

  it("is alphabetical when nothing is wrong, states known or not", () => {
    expect(sortChecks([rule("b"), rule("a")], new Set()).map((r) => r.name)).toEqual(["a", "b"]);
  });
});

describe("checkStanding", () => {
  it("does not call a check passing when it is off or finds no data", () => {
    expect(checkStanding({ enabled: false }, false, { state: "disabled" })).toBe("off");
    expect(checkStanding({ enabled: true }, false, { state: "no_data" })).toBe("no_data");
    expect(checkStanding({ enabled: true }, false)).toBe("passing");
    expect(checkStanding({ enabled: true }, true, { state: "no_data" })).toBe("firing");
  });
});
