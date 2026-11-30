// SPDX-License-Identifier: FSL-1.1-Apache-2.0
// @vitest-environment node
import { describe, expect, it } from "vitest";
import { ottlEscape, regexLiteral } from "./ottl";

describe("values in OTTL", () => {
  it("doubles a backslash, which the collector otherwise refuses", () => {
    // otelcol-contrib 0.166.0 refuses IsMatch(name, "^rabbitmq\.") and
    // accepts IsMatch(name, "^rabbitmq\\.").
    expect(`"^${ottlEscape(regexLiteral("rabbitmq."))}"`).toBe('"^rabbitmq\\\\."');
    expect(ottlEscape('say "hi"')).toBe('say \\"hi\\"');
    expect(regexLiteral("a+b(c)")).toBe("a\\+b\\(c\\)");
  });
});
