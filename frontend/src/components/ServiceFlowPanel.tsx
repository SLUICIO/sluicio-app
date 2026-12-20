// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// ServiceFlowPanel: an integration's flow with the inspector beside it and
// its schemas under it. Clicking a service opens its details there. The
// Overview and the Services tab both show this, so a click means the same
// thing on either. Only for a reader who can open services (issue #32): the
// inspector would otherwise answer every click with a 404.

import { useEffect, useMemo, useState, type ReactNode } from "react";
import { api } from "../api/client";
import type { FlowResponse, IntegrationDetail, SchemaTopology, ServiceStatus } from "../api/types";
import { integrationSchemaGraph } from "../lib/schemaTopology";
import type { traceStatesByService } from "../lib/traceNodeVisual";
import { flowOrder } from "./IntegrationFlow";
import IntegrationSchemas from "./IntegrationSchemas";
import ServiceFlowCard from "./ServiceFlowCard";
import ServiceInspector from "./ServiceInspector";

interface Props {
  detail: IntegrationDetail;
  // null while it loads.
  flow: FlowResponse | null;
  window: string;
  onShowHistorical: () => void;
  selected: string | null;
  // A state setter: it is an effect's dependency, so it must be stable.
  onSelect: (service: string | null) => void;
  traceStates?: ReturnType<typeof traceStatesByService>;
  // Said between the flow's header and the graph.
  children?: ReactNode;
}

export default function ServiceFlowPanel({ detail, flow, window, onShowHistorical, selected, onSelect, traceStates, children }: Props) {
  // Covers the app, details included. Only classes change, so the graph and
  // the selection stay as they were.
  const [full, setFull] = useState(false);

  // What leads to what is read once somebody asks for the schema map, and
  // again with the flow.
  const [schemaMap, setSchemaMap] = useState(false);
  const [topo, setTopo] = useState<SchemaTopology | null>(null);
  const [schemaError, setSchemaError] = useState<string | null>(null);
  useEffect(() => {
    if (!schemaMap) return;
    let live = true;
    api
      .getSchemaTopology(window)
      .then((t) => {
        if (!live) return;
        setTopo(t);
        setSchemaError(null);
      })
      .catch((e) => live && setSchemaError(String((e as Error).message ?? e)));
    return () => {
      live = false;
    };
  }, [schemaMap, window, flow]);
  const schemaGraph = useMemo(
    () => (topo && flow?.service_schemas ? integrationSchemaGraph(flow.service_schemas, flow.edges, topo) : null),
    [topo, flow],
  );

  // Preselect the highest-error service so the inspector opens with
  // something useful on first load.
  useEffect(() => {
    if (selected) return;
    const top = (detail.services ?? [])
      .slice()
      .sort((a, b) => b.error_trace_count - a.error_trace_count)[0];
    if (top && top.error_trace_count > 0) onSelect(top.service_name);
  }, [detail, selected, onSelect]);

  // Real health per member service (firing checks + open errors), so the
  // flow nodes read unhealthy even with no error traces in the window.
  const statusByService = useMemo(() => {
    const m: Record<string, ServiceStatus> = {};
    for (const s of detail.services ?? []) m[s.service_name] = s.status;
    return m;
  }, [detail]);

  // Esc leaves the full view, unless it is meant for a drawer opened on top.
  // Listened for on the way down, while the drawer is still there to be seen.
  useEffect(() => {
    if (!full) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !document.querySelector(".edit-drawer-root")) setFull(false);
    };
    document.addEventListener("keydown", onKey, true);
    const overflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    return () => {
      document.removeEventListener("keydown", onKey, true);
      document.body.style.overflow = overflow;
    };
  }, [full]);

  const member = (detail.services ?? []).find((s) => s.service_name === selected);

  return (
    <div
      className={
        full
          ? "fixed inset-0 z-[900] grid grid-cols-[minmax(0,1fr)_360px] grid-rows-[minmax(0,1fr)] gap-4 p-4"
          : "grid grid-cols-1 gap-4 lg:grid-cols-[1fr_360px]"
      }
      style={full ? { background: "var(--bg)" } : undefined}
    >
      <div className={`flex min-w-0 flex-col gap-4 ${full ? "min-h-0" : ""}`}>
        <ServiceFlowCard
          flow={flow}
          onShowHistorical={onShowHistorical}
          selected={selected}
          onSelect={(n) => onSelect(n || null)}
          statusByService={statusByService}
          traceStates={traceStates}
          full={full}
          onFull={setFull}
          schemaMap={schemaMap}
          onSchemaMap={setSchemaMap}
          schemaGraph={schemaGraph}
          schemaError={schemaError}
        >
          {children}
        </ServiceFlowCard>
        {!full && flow?.service_schemas && (
          <IntegrationSchemas services={flowOrder(flow.nodes, flow.edges)} schemas={flow.service_schemas} />
        )}
      </div>
      <aside
        className={full ? "min-h-0" : "lg:sticky lg:top-20"}
        style={full ? undefined : { alignSelf: "start", minHeight: 360 }}
      >
        <ServiceInspector
          serviceName={selected}
          window={window}
          // The member row is already scoped to this integration's slice by
          // the API, so the inspector can contrast it with the service-wide
          // figures.
          scope={
            member && {
              traceCount: member.trace_count,
              errorTraceCount: member.error_trace_count,
              label: detail.integration?.name ?? "this integration",
            }
          }
        />
      </aside>
    </div>
  );
}
