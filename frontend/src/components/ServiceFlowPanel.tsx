// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// ServiceFlowPanel: an integration's flow with the inspector beside it and
// its schemas under it. Clicking a service opens its details there. The
// Overview and the Services tab both show this, so a click means the same
// thing on either. Only for a reader who can open services (issue #32): the
// inspector would otherwise answer every click with a 404.

import { useEffect, useMemo, useState, type ReactNode } from "react";
import { api } from "../api/client";
import type {
  FlowResponse,
  IntegrationDetail,
  ServiceDetailResponse,
  ServiceStatus,
  ServiceWidgetsResponse,
  WidgetResult,
} from "../api/types";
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
  const [serviceDetail, setServiceDetail] = useState<ServiceDetailResponse | null>(null);
  const [serviceWidgets, setServiceWidgets] = useState<WidgetResult[]>([]);
  const [serviceLoading, setServiceLoading] = useState(false);
  const [serviceError, setServiceError] = useState<string | null>(null);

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

  // Fetch detail + widgets for the selected service.
  useEffect(() => {
    if (!selected) {
      setServiceDetail(null);
      setServiceWidgets([]);
      return;
    }
    let cancelled = false;
    setServiceLoading(true);
    setServiceError(null);
    Promise.all([
      api.serviceDetail(selected, window).catch((e) => {
        if (!cancelled) setServiceError(String(e.message ?? e));
        return null;
      }),
      api
        .serviceWidgets(selected, window)
        // Integration drawer flattens widgets from every facet into a
        // single list: the drawer is a quick peek, not the full
        // per-facet dashboard you get on /services/{name}.
        .then((r: ServiceWidgetsResponse) => r.facets.flatMap((f) => f.widgets))
        .catch(() => []),
    ])
      .then(([detail, widgets]) => {
        if (cancelled) return;
        setServiceDetail(detail);
        setServiceWidgets(widgets);
      })
      .finally(() => {
        if (!cancelled) setServiceLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [selected, window]);

  const member = (detail.services ?? []).find((s) => s.service_name === selected);

  return (
    <div className="grid grid-cols-1 gap-4 lg:grid-cols-[1fr_360px]">
      <div className="flex min-w-0 flex-col gap-4">
        <ServiceFlowCard
          flow={flow}
          onShowHistorical={onShowHistorical}
          selected={selected}
          onSelect={(n) => onSelect(n || null)}
          statusByService={statusByService}
          traceStates={traceStates}
        >
          {children}
        </ServiceFlowCard>
        {flow?.service_schemas && (
          <IntegrationSchemas services={flowOrder(flow.nodes, flow.edges)} schemas={flow.service_schemas} />
        )}
      </div>
      <aside className="lg:sticky lg:top-20" style={{ alignSelf: "start", minHeight: 360 }}>
        <ServiceInspector
          serviceName={selected}
          detail={serviceDetail}
          widgets={serviceWidgets}
          loading={serviceLoading}
          error={serviceError}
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
