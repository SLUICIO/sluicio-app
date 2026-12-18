// SPDX-License-Identifier: FSL-1.1-Apache-2.0

import { describe, expect, it } from "vitest";
import { diffValue, groupProposals, isCreateProposal, proposalKindLabel, proposedRuleLines, proposerKindLabel } from "./proposalView";

describe("proposal view", () => {
  it("names each kind", () => {
    expect(proposalKindLabel("alert_rule")).toBe("Tune a check");
    expect(proposalKindLabel("new_completion_rule")).toBe("New trace-completion rule");
    expect(isCreateProposal("new_alert_rule")).toBe(true);
    expect(isCreateProposal("integration_settings")).toBe(false);
    expect(proposalKindLabel("completion_rule")).toBe("Change a completion rule");
    expect(isCreateProposal("completion_rule")).toBe(false);
    expect(proposalKindLabel("service_links")).toBe("Service links");
    expect(proposalKindLabel("system_links")).toBe("System links");
  });

  it("shows external links as links, also a service's", () => {
    const links = [{ label: "Runbook", url: "https://wiki.example.test/orders" }, { label: "", url: "https://git.example.test" }];
    expect(diffValue(links)).toEqual({ text: "Runbook: https://wiki.example.test/orders\nhttps://git.example.test", block: true });
    expect(diffValue({ service: "orders-api", links: [] })).toEqual({ text: "none", block: false });
    expect(diffValue({ service: "orders-api", links: links.slice(0, 1) }).text).toBe("Runbook: https://wiki.example.test/orders");
  });

  // A batch is reviewed together: its items sit in one group, in the
  // order the agent gave, where its newest item stood in the list.
  it("groups a batch and keeps singles on their own", () => {
    const list = [
      { id: "s1" },
      { id: "b2", batch_id: "B", batch_index: 1 },
      { id: "b1", batch_id: "B", batch_index: 0 },
      { id: "s2" },
    ];
    const groups = groupProposals(list);
    expect(groups.map((g) => g.batch)).toEqual([null, "B", null]);
    expect(groups[1].items.map((p) => p.id)).toEqual(["b1", "b2"]);
  });

  it("reads a proposed check as a check", () => {
    const lines = proposedRuleLines("new_alert_rule", {
      name: "Orders: no traffic",
      severity: "warning",
      signal: "trace",
      integration_id: "i-1",
      trace_volume_spec: { kind: "trace_volume", threshold: 1, window_seconds: 900 },
    });
    expect(lines.some((l) => l.label === "On")).toBe(false);
    expect(lines.find((l) => l.label === "Fires when")?.value).toContain("fewer than 1 trace");
    expect(lines).toContainEqual({ label: "Notifies", value: "its notification profile" });
  });

  it("names the environments a proposed rule is limited to", () => {
    const scoped = { name: "x", stages: [], environment_mode: "only", environments: ["@production", "test"] };
    expect(proposedRuleLines("new_completion_rule", scoped)).toContainEqual({
      label: "Environments",
      value: "only production environments, test",
    });
    const each = proposedRuleLines("new_completion_rule", { ...scoped, environment_mode: "each", environments: [] });
    expect(each.some((l) => l.label === "Environments")).toBe(false);
  });

  it("reads a proposed completion rule as its stages", () => {
    const lines = proposedRuleLines("new_completion_rule", {
      name: "Every receiver",
      start_span_name: "process orders",
      require: "any",
      stages: [
        { spans: [{ service: "order-publisher", span_name: "Step.Send" }], timeout_seconds: 30 },
        {
          spans: [
            { service: "erp-loader", span_name: "Step.Send" },
            { service: "wms-loader", span_name: "Step.Send" },
          ],
          require: "all",
          timeout_seconds: 60,
        },
      ],
      channel_ids: ["c-1"],
    });
    expect(lines).toContainEqual({ label: "Start span", value: "process orders" });
    expect(lines).toContainEqual({
      label: "Stage 2",
      value: "erp-loader: Step.Send + wms-loader: Step.Send (all of them) within 60s",
    });
    expect(lines).toContainEqual({ label: "Notifies", value: "1 channel" });
    const noChannels = proposedRuleLines("new_completion_rule", { name: "x", stages: [] });
    expect(noChannels).toContainEqual({ label: "Notifies", value: "its integration's notification profile" });
  });

  it("reads a suggested schema as what it says", () => {
    expect(proposalKindLabel("schema_alias")).toBe("Schema of a message type");
    expect(proposerKindLabel("cell")).toBe("Sluicio");
    expect(isCreateProposal("schema_alias") && isCreateProposal("service_schema")).toBe(true);
    expect(proposedRuleLines("schema_alias", { value: "order.created", schema_id: "x", schema: "Order" })).toEqual([
      { label: "Message type", value: "order.created" },
      { label: "Read as schema", value: "Order" },
    ]);
    const pin = { service: "erp", direction: "in", schema_id: "x", schema: "Order", version: "2" };
    expect(proposedRuleLines("service_schema", pin)).toEqual([
      { label: "Service", value: "erp" },
      { label: "Receives", value: "Order · 2" },
    ]);
    expect(proposedRuleLines("service_schema", { ...pin, direction: "out", version: undefined })[1]).toEqual({ label: "Sends", value: "Order" });
  });

  it("shows lists as blocks and scalars inline", () => {
    expect(diffValue(true)).toEqual({ text: "true", block: false });
    expect(diffValue(null)).toEqual({ text: "none", block: false });
    expect(diffValue(["production", "staging"])).toEqual({ text: "production, staging", block: false });
    expect(diffValue([])).toEqual({ text: "none", block: false });
    expect(diffValue([{ attribute: "service.name" }]).block).toBe(true);
  });
});
