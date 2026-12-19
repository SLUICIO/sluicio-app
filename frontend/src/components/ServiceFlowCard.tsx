// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// ServiceFlowCard: the integration's flow drawn as a card, on the Overview
// and under the list on the Services tab, so the two cannot come to say
// different things about the same graph.

import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import type { FlowResponse, ServiceStatus } from "../api/types";
import type { traceStatesByService } from "../lib/traceNodeVisual";
import IntegrationFlow from "./IntegrationFlow";

interface Props {
  // null while it loads.
  flow: FlowResponse | null;
  // What a click on a service does here.
  hint: string;
  onShowHistorical: () => void;
  selected?: string | null;
  onSelect: (service: string) => void;
  statusByService: Record<string, ServiceStatus>;
  traceStates?: ReturnType<typeof traceStatesByService>;
  // Said between the header and the graph: where one message got to.
  children?: ReactNode;
}

export default function ServiceFlowCard({ flow, hint, onShowHistorical, selected, onSelect, statusByService, traceStates, children }: Props) {
  return (
    <section
      className="overflow-hidden rounded-lg border bg-surface-2"
      style={{ borderColor: "var(--border)" }}
    >
      <div className="flex items-baseline justify-between border-b border-border px-4 py-3">
        <div>
          <h2 className="text-base font-semibold flex items-center gap-2">
            Service flow
            {flow?.historical_available && !flow?.historical && (
              <button
                type="button"
                className="btn btn--link"
                style={{ padding: 0, fontSize: 11 }}
                title="Nothing flowed between these services in the selected range. Look back over 90 days to draw the shape they usually take: this reads a lot of history, so it is not done automatically."
                onClick={onShowHistorical}
              >
                show historical shape
              </button>
            )}
            {flow?.historical && (
              <span
                className="rounded-full border px-2 py-0.5 text-[10px] font-medium uppercase tracking-wide"
                style={{
                  background: "var(--surface-3)",
                  color: "var(--ink-2)",
                  borderColor: "var(--border)",
                }}
                title="No traces in the selected range: showing services and hops discovered historically."
              >
                historical
              </span>
            )}
          </h2>
          <p className="text-xs text-muted">
            {flow?.trace
              ? "Showing where one message got to. Node colour is that message's path, not service health."
              : flow?.historical
                ? "No traces in the selected range: showing services and hops discovered historically."
                : `${hint} Red borders mean a service is unhealthy (a failing health check).`}
          </p>
          {!flow?.trace && !flow?.historical && flow?.edges.some((e) => e.remembered) && (
            <p className="text-xs text-muted">
              Dotted hops are remembered from earlier traffic: nothing crossed them in this range.
            </p>
          )}
        </div>
        <div className="text-xs text-muted">
          {flow ? flowSummary(flow) : ""}
        </div>
      </div>
      {children}
      <div style={{ height: 360 }}>
        {flow ? (
          <IntegrationFlow
            nodes={flow.nodes}
            edges={flow.edges}
            selected={selected}
            onSelect={onSelect}
            serviceSchemas={flow.service_schemas}
            maps={flow.maps}
            statusByService={statusByService}
            traceStates={traceStates}
          />
        ) : (
          <div className="p-6 text-sm text-muted">
            Loading flow…
          </div>
        )}
      </div>
      {flow?.maps && flow.maps.length > 0 && (
        <div
          className="border-t border-border px-4 py-3"
          style={{ background: "var(--surface)" }}
        >
          <div className="text-[10px] uppercase tracking-wide text-muted">
            Data shapes · maps
          </div>
          <div className="mt-1.5 flex flex-wrap gap-1.5">
            {flow.maps.map((m) => (
              <Link
                key={m.id}
                to="/maps"
                className="rounded border px-2 py-0.5 text-xs hover:bg-surface-elevated"
                style={{
                  borderColor: "var(--border)",
                  color: "var(--ink-2)",
                }}
                title={`Map "${m.name}"${
                  m.from_schema || m.to_schema
                    ? `: ${m.from_schema ?? "?"} → ${m.to_schema ?? "?"}`
                    : ""
                }`}
              >
                <span className="font-medium">{m.name}</span>
                {(m.from_schema || m.to_schema) && (
                  <span className="text-muted">
                    {" "}
                    · {m.from_schema ?? "?"} →{" "}
                    {m.to_schema ?? "?"}
                  </span>
                )}
              </Link>
            ))}
          </div>
        </div>
      )}
    </section>
  );
}

// flowSummary counts the hops the range holds apart from the ones only
// remembered, so "3 hops" never claims traffic the range did not have.
function flowSummary(flow: FlowResponse): string {
  const remembered = flow.edges.filter((e) => e.remembered).length;
  const live = flow.edges.length - remembered;
  return `${flow.nodes.length} services · ${live} hops` + (remembered ? ` · ${remembered} remembered` : "");
}
