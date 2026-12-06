// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// IntegrationServices — the Services tab on an integration detail page,
// mounted at /integrations/:id/services. Lists every service that
// currently matches this integration's matchers (the "Services in this
// integration" table that used to live on the Overview tab). Click a row
// to drill into the service. Matcher configuration lives on the Settings
// tab.

import IntegrationServicesGuide from "../components/IntegrationServicesGuide";
import ServicesTable from "../components/ServicesTable";
import { useIntegrationPage } from "../lib/integrationPage";
import { usePageTitle } from "../lib/usePageTitle";

export default function IntegrationServices() {
  // The layout reads the integration and keeps it fresh; member statuses
  // move with it.
  const { id, detail: data } = useIntegrationPage();
  usePageTitle(`${data.integration.name} · Services`);

  return (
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
  );
}
