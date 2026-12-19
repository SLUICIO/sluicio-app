// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { describe, expect, it } from "vitest";
import { shortName } from "./shortName";

const upTo = (n: number) => (s: string) => s.length <= n;

describe("shortName", () => {
  it("leaves a name that fits", () => {
    expect(shortName("OrderPlaced", upTo(11))).toBe("OrderPlaced");
  });

  it("keeps the end, where names of one family differ", () => {
    expect(shortName("com.example.edi.purchaseorder.issued", upTo(28))).toBe("…edi.purchaseorder.issued");
    expect(shortName("com.example.edi.transportinstruction.issued", upTo(28))).toBe("…transportinstruction.issued");
    expect(shortName("urn:example:finance:invoice:peppol-billing", upTo(24))).toBe("…invoice:peppol-billing");
  });

  it("shows both ends of one long word, and never only its version", () => {
    const short = shortName("warehousefulfilmentstocklevelreportedmessage.v1", upTo(20));
    expect(short).toBe("warehou…edmessage.v1");
    expect(short).toHaveLength(20);
  });

  it("spends nothing on the prefix of a long last part", () => {
    expect(shortName("com.example.orders.PurchaseOrderConfirmationReceivedEvent", upTo(24))).toBe("PurchaseO…nReceivedEvent");
  });

  it("ends when nothing fits", () => {
    expect(shortName("order", () => false)).toContain("…");
  });
});
