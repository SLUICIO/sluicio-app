// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Shared rendering helpers for alert_rules. The Alerts page (the single
// management surface) and the per-integration Settings page both list
// rules, so a rule's condition + signal badge read identically wherever
// it shows up.

import type { AlertRule, AlertRuleInput } from "../api/types";

const OP_GLYPH: Record<string, string> = { gt: ">", gte: "≥", lt: "<", lte: "≤", eq: "=", neq: "≠" };

// logSevLabel maps an OTLP SeverityNumber floor to a human label.
export function logSevLabel(n: number): string {
  if (n >= 21) return "fatal";
  if (n >= 17) return "error";
  if (n >= 13) return "warn";
  return n > 0 ? `≥${n}` : "any";
}

// fmtWindow renders a trailing-window second-count compactly (e.g. "5m").
//
// Days come first because windows now run to 45d: without that branch a
// monthly check reads "720h", which is a number the reader has to divide
// before it means anything.
export function fmtWindow(seconds: number): string {
  if (seconds % 86400 === 0) return `${seconds / 86400}d`;
  if (seconds % 3600 === 0) return `${seconds / 3600}h`;
  if (seconds % 60 === 0) return `${seconds / 60}m`;
  return `${seconds}s`;
}

// alertCondition renders a rule's trigger condition, branching on signal
// (metric threshold vs log match/count vs failed traces).
export function alertCondition(rule: AlertRule): string {
  if (rule.signal === "trace" && rule.trace_latency_spec) {
    const s = rule.trace_latency_spec;
    const agg = s.aggregation === "max" ? "max" : "p95";
    return `${agg} response time ≥${s.threshold_ms}ms · ${fmtWindow(s.window_seconds)}`;
  }
  if (rule.signal === "trace" && rule.trace_volume_spec) {
    const s = rule.trace_volume_spec;
    return `fewer than ${s.threshold} trace${s.threshold === 1 ? "" : "s"} · ${fmtWindow(s.window_seconds)}`;
  }
  if (rule.signal === "trace" && rule.trace_attribute_spec) {
    const s = rule.trace_attribute_spec;
    // Says "matching", never "failed": these traces have usually
    // succeeded, and the condition is the attribute test, so the
    // predicates are the part the reader needs to see.
    const attrs = (s.attrs ?? []).map((a) => `${a.key} ${a.op} ${a.value}`).join(", ");
    const n = `≥${s.threshold} matching trace${s.threshold === 1 ? "" : "s"}`;
    return `${n}${attrs ? ` [${attrs}]` : ""} · ${fmtWindow(s.window_seconds)}`;
  }
  if (rule.signal === "trace" && rule.trace_error_spec) {
    const s = rule.trace_error_spec;
    return `≥${s.threshold} failed trace${s.threshold === 1 ? "" : "s"} · ${fmtWindow(s.window_seconds)}`;
  }
  if (rule.signal === "log" && rule.log_spec) {
    const s = rule.log_spec;
    // Direction-aware: "fewer than N" (drought) vs the default "≥ N" (flood).
    const below = s.comparison === "fewer_than";
    const parts = [below ? `fewer than ${s.threshold} logs` : `≥${s.threshold} logs`, `sev ${logSevLabel(s.min_severity)}`];
    if (s.body_contains) parts.push(`contains "${s.body_contains}"`);
    for (const a of s.attrs ?? []) parts.push(`${a.key} ${a.op} ${a.value}`);
    parts.push(fmtWindow(s.window_seconds));
    return parts.join(" · ");
  }
  const sp = rule.spec;
  const op = OP_GLYPH[sp.operator] ?? sp.operator;
  // Pushed checks carry no metric/aggregation — the value is fed in
  // externally and only the operator + threshold define a breach.
  if (rule.source === "pushed") {
    return `pushed value ${op} ${sp.threshold}${rule.unit ? ` ${rule.unit}` : ""}`;
  }
  const scope = (sp.attrs ?? []).length
    ? ` · ${(sp.attrs ?? []).map((a) => `${a.key}=${a.value}`).join(", ")}`
    : "";
  return `${sp.aggregation} ${sp.metric_name} ${op} ${sp.threshold} · ${sp.for_window}${scope}`;
}

// alertSignalLabel is the short badge shown next to a rule's condition.
// Metric rules carry no badge — they're the default signal.
export function alertSignalLabel(signal: string): string | null {
  if (signal === "log") return "log";
  if (signal === "trace") return "trace";
  return null;
}

// alertRuleInput is a rule as it is, in the shape PUT /alert-rules takes.
// That route replaces the whole rule rather than merging, so a field left
// out of the request is cleared: a switch that only turns a check off has
// to send everything else back. Spread it and override what changes.
export function alertRuleInput(rule: AlertRule): AlertRuleInput {
  const signal = rule.signal === "log" ? "log" : rule.signal === "trace" ? "trace" : "metric";
  return {
    name: rule.name,
    description: rule.description,
    runbook: rule.runbook,
    severity: rule.severity,
    enabled: rule.enabled,
    channel_ids: rule.channel_ids,
    signal,
    // Only the spec of its own signal: another would be validated too.
    spec: signal === "metric" ? rule.spec : undefined,
    log_spec: signal === "log" ? rule.log_spec : undefined,
    trace_error_spec: signal === "trace" ? rule.trace_error_spec : undefined,
    trace_latency_spec: signal === "trace" ? rule.trace_latency_spec : undefined,
    trace_volume_spec: signal === "trace" ? rule.trace_volume_spec : undefined,
    trace_attribute_spec: signal === "trace" ? rule.trace_attribute_spec : undefined,
    service_name: rule.service_name,
    integration_id: rule.integration_id,
    system_id: rule.system_id,
    group_id: rule.group_id,
    title_template: rule.title_template,
    body_template: rule.body_template,
    notification_config: rule.notification_config,
    source: rule.source,
    display_on_service: rule.display_on_service,
    unit: rule.unit,
    resolve_mode: rule.resolve_mode,
    environment_mode: rule.environment_mode,
    environments: rule.environments,
  };
}
