// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// ServiceFlowCard: the integration's flow drawn as a card. ServiceFlowPanel
// puts the inspector beside it.

import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import type { FlowResponse, ServiceStatus } from "../api/types";
import type { traceStatesByService } from "../lib/traceNodeVisual";
import type { SchemaGraph } from "../lib/schemaTopology";
import { useOpenSchema } from "../lib/schemaViewer";
import IntegrationFlow from "./IntegrationFlow";
import SchemaFlow from "./SchemaFlow";

interface Props {
  // null while it loads.
  flow: FlowResponse | null;
  onShowHistorical: () => void;
  selected?: string | null;
  onSelect: (service: string) => void;
  statusByService: Record<string, ServiceStatus>;
  traceStates?: ReturnType<typeof traceStatesByService>;
  // Shown over the whole window, and how to get in and out of that.
  full: boolean;
  onFull: (full: boolean) => void;
  // The same flow as schemas and the services between them, once it is asked
  // for and read. Offered when the integration has any.
  schemaMap: boolean;
  onSchemaMap: (on: boolean) => void;
  schemaGraph: SchemaGraph | null;
  schemaError: string | null;
  // Said between the header and the graph: where one message got to.
  children?: ReactNode;
}

export default function ServiceFlowCard({ flow, onShowHistorical, selected, onSelect, statusByService, traceStates, full, onFull, schemaMap, onSchemaMap, schemaGraph, schemaError, children }: Props) {
  const openSchema = useOpenSchema();
  // One message's path is drawn over the services, so it has no schema map.
  const canMap = Boolean(flow?.service_schemas) && !flow?.trace;
  const mapped = schemaMap && canMap;
  return (
    <section
      className={`overflow-hidden rounded-lg border bg-surface-2 ${full ? "flex min-h-0 flex-1 flex-col" : ""}`}
      style={{ borderColor: "var(--border)" }}
    >
      <div className="flex items-start justify-between gap-4 border-b border-border px-4 py-3">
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
            {mapped
              ? "Click a schema to read it, a service to inspect. Dashed: no trace shows it. Dotted: sender or cause unknown."
              : flow?.trace
              ? "Showing where one message got to. Node colour is that message's path, not service health."
              : flow?.historical
                ? "No traces in the selected range: showing services and hops discovered historically."
                : "Click a service to inspect. Red borders mean a service is unhealthy (a failing health check)."}
          </p>
          {!flow?.trace && !flow?.historical && flow?.edges.some((e) => e.remembered) && (
            <p className="text-xs text-muted">
              Dotted hops are remembered from earlier traffic: nothing crossed them in this range.
            </p>
          )}
        </div>
        <div className="flex flex-none items-center gap-3 text-xs text-muted">
          {flow ? flowSummary(flow) : ""}
          {canMap && (
            <button
              type="button"
              className="btn btn--sm"
              title={mapped ? "Back to the services and the calls between them" : "Draw each schema between the services that send and receive it"}
              onClick={() => onSchemaMap(!mapped)}
            >
              {mapped ? "Show services only" : "Show schemas in map"}
            </button>
          )}
          <button
            type="button"
            className="btn btn--sm"
            title={full ? "Back to the page (Esc)" : "Show the flow and the service details over the whole window"}
            onClick={() => onFull(!full)}
          >
            {full ? "Exit full screen" : "Full screen"}
          </button>
        </div>
      </div>
      {children}
      <div style={full ? { flex: 1, minHeight: 0 } : { height: 360 }}>
        {flow && mapped ? (
          schemaError ? (
            <div className="alert alert--error m-4" role="alert">{schemaError}</div>
          ) : !schemaGraph ? (
            <div className="p-6 text-sm text-muted">Loading schemas…</div>
          ) : schemaGraph.nodes.length === 0 ? (
            <div className="p-6 text-sm text-muted">These services handle schemas, but none is known to receive or send one.</div>
          ) : (
            <SchemaFlow
              graph={schemaGraph}
              selected={schemaGraph.nodes.filter((n) => n.kind === "service" && n.label === selected).map((n) => n.id)}
              onSelect={(n) =>
                n?.kind === "schema" ? openSchema({ id: n.schemaId!, name: n.label, version: n.version }) : onSelect(n?.label ?? "")
              }
              whole
              fitKey={full}
            />
          )
        ) : flow ? (
          <IntegrationFlow
            nodes={flow.nodes}
            edges={flow.edges}
            selected={selected}
            onSelect={onSelect}
            serviceSchemas={flow.service_schemas}
            maps={flow.maps}
            statusByService={statusByService}
            traceStates={traceStates}
            fitKey={full}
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
