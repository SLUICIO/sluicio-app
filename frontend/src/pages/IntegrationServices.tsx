// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// IntegrationServices — the Services tab on an integration detail page,
// mounted at /integrations/:id/services. Lists every service that
// currently matches this integration's matchers (the "Services in this
// integration" table that used to live on the Overview tab). Click a row
// to drill into the service. Under it, how they hang together: the same
// flow as on the Overview. Matcher configuration lives on the Settings tab.

import { useEffect, useMemo, useState } from "react";
import { useNavigate } from "react-router-dom";
import { api } from "../api/client";
import type { FlowResponse, ServiceStatus } from "../api/types";
import ServiceFlowCard from "../components/ServiceFlowCard";
import IntegrationServicesGuide from "../components/IntegrationServicesGuide";
import ServicesTable from "../components/ServicesTable";
import { useIntegrationPage } from "../lib/integrationPage";
import { useAutoRefresh } from "../lib/autoRefresh";
import { useCanOpenServices } from "../lib/useNavigationReach";
import { usePageTitle } from "../lib/usePageTitle";
import { useTimeWindow } from "../lib/useTimeWindow";

export default function IntegrationServices() {
  // The layout reads the integration and keeps it fresh; member statuses
  // move with it.
  const { id, detail: data } = useIntegrationPage();
  usePageTitle(`${data.integration.name} · Services`);

  const navigate = useNavigate();
  const canOpenServices = useCanOpenServices();
  const [windowVal] = useTimeWindow();
  const [flow, setFlow] = useState<FlowResponse | null>(null);
  // Asked for by hand, as on the Overview: it reads a lot of history. A new
  // window is a new question.
  const [showHistorical, setShowHistorical] = useState(false);
  useEffect(() => setShowHistorical(false), [windowVal]);

  const tick = useAutoRefresh();
  useEffect(() => {
    if (!canOpenServices) return;
    let cancelled = false;
    api
      .integrationFlow(id, windowVal, undefined, showHistorical)
      .then((f) => !cancelled && setFlow(f))
      // A failed read keeps what is on screen; the list above still stands.
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [id, windowVal, showHistorical, canOpenServices, tick]);

  const statusByService = useMemo(() => {
    const m: Record<string, ServiceStatus> = {};
    for (const s of data.services ?? []) m[s.service_name] = s.status;
    return m;
  }, [data]);

  return (
    <div className="flex flex-col gap-6">
      <section
        className="overflow-hidden rounded-lg border bg-surface-2"
        style={{ borderColor: "var(--border)" }}
      >
        <div className="flex items-baseline justify-between border-b border-border px-4 py-3">
          <h2 className="text-base font-semibold">
            Services in this integration ({data.services?.length ?? 0})
          </h2>
          <span className="text-xs text-muted">Click a row to drill into a service</span>
        </div>
        <ServicesTable
          services={data.services ?? []}
          showIntegrations={false}
          showFirstSeen={false}
          showTags={false}
          emptyState={<IntegrationServicesGuide integrationId={id} />}
        />
      </section>
      {canOpenServices && flow && flow.nodes.length > 0 && (
        <ServiceFlowCard
          flow={flow}
          hint="Click a service to drill into it."
          onShowHistorical={() => setShowHistorical(true)}
          onSelect={(name) => name && navigate(`/services/${encodeURIComponent(name)}`)}
          statusByService={statusByService}
        />
      )}
    </div>
  );
}
