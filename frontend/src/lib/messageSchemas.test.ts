// SPDX-License-Identifier: FSL-1.1-Apache-2.0
import { describe, expect, it } from "vitest";
import type { FlowSchemaRef } from "../api/types";
import { memberSchemaNames } from "./messageSchemas";

const ref = (name: string, observed: boolean): FlowSchemaRef => ({ schema_id: name, name, direction: "in", observed, manual: !observed });

describe("memberSchemaNames", () => {
  it("offers what telemetry names, once each: a schema only set by hand is on no message", () => {
    expect(memberSchemaNames({ shop: [ref("Order", true), ref("Checkout", false)], erp: [ref("Order", true), ref("Invoice", true)] })).toEqual([
      "Invoice",
      "Order",
    ]);
    expect(memberSchemaNames(undefined)).toEqual([]);
  });
});
