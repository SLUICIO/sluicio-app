// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { describe, expect, it } from "vitest";
import { shortName, shortNames } from "./shortName";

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

describe("shortNames", () => {
  const short = (names: string[], room: number) => [...shortNames(names, upTo(room)).values()];

  it("keeps the word in the middle that tells two names apart", () => {
    const names = ["product-consolidation-extractor-service-production-westeurope", "product-consolidation-aggregator-service-production-westeurope"];
    expect(short(names, 44)).toEqual(["…extractor-service-production-westeurope", "…aggregator-service-production-westeurope"]);
    expect(short(names, 24)).toEqual(["…extractor-service…", "…aggregator-service…"]);
  });

  it("reads the words of a type name", () => {
    expect(short(["com.example.orders.PurchaseOrderConfirmationReceivedEvent", "com.example.orders.PurchaseOrderCancellationReceivedEvent"], 28)).toEqual([
      "…ConfirmationReceivedEvent",
      "…CancellationReceivedEvent",
    ]);
  });

  it("keeps both words when names differ in two places", () => {
    const names = ["extractor", "aggregator"].flatMap((role) => ["production", "staging"].map((env) => `product-consolidation-${role}-service-${env}-westeurope`));
    expect(short(names, 28)).toEqual(["…extractor…production…", "…extractor-service-staging…", "…aggregator…production…", "…aggregator-service-staging…"]);
  });

  it("leaves the names nobody mistakes for another", () => {
    const names = ["com.example.edi.purchaseorder.issued", "com.example.edi.transportinstruction.issued", "Orders"];
    expect(short(names, 28)).toEqual(names.map((n) => shortName(n, upTo(28))));
  });

  it("tells one long word from another by its letters", () => {
    const names = ["a", "b"].map((x) => `warehousefulfilmentstock${x}levelreportedmessagecontract`);
    const got = short(names, 16);
    expect(new Set(got).size).toBe(2);
    expect(got.every((s) => s.length <= 16)).toBe(true);
  });

  it("never lets two names read the same when there is room for what differs", () => {
    const names = ["orders", "invoices"].flatMap((d) => ["reader", "writer"].flatMap((r) => ["eu", "us"].map((z) => `acme-integration-${d}-${r}-worker-service-${z}-production`)));
    const got = short(names, 30);
    expect(new Set(got).size).toBe(names.length);
    expect(got.every((s) => s.length <= 30)).toBe(true);
  });
});
