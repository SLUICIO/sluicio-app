// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// IntegrationMetrics — the Metrics tab inside an integration. Renders the
// same explorer the global Metrics page and the service Metrics tab do,
// scoped to one integration.
//
// Why it exists: an integration's health pill is driven by its metric
// health checks, but nothing on the integration could show the metric
// those checks judge. The Errors tab named the failing check and its
// current reading; "what did the number do all week" meant leaving for a
// member service's Metrics tab — which means already knowing which
// service belongs to the integration, the very thing the integration is
// there to encapsulate.
//
// The scope is locked: the catalogue query carries `integration=<name>`
// and cell-api resolves it to the member services and intersects with the
// caller's metrics-signal allowlist (G5), so a user only sees metrics
// from services they have access to within that integration.
//
// Path: /integrations/:id/metrics

import MetricsExplorer from "../components/metrics/MetricsExplorer";
import { SourcesNote } from "../components/IntegrationSources";
import { useIntegrationPage } from "../lib/integrationPage";
import { usePageTitle } from "../lib/usePageTitle";

export default function IntegrationMetrics() {
  const { id, detail: data } = useIntegrationPage();
  usePageTitle(`${data.integration.name} · Metrics`);

  return (
    <div className="flex flex-col gap-6">
      {/* Metric sources (issue #43): what this tab includes beyond the
          members, and the way to add more. */}
      <SourcesNote
        integrationId={id}
        signal="metrics"
        sources={data.sources ?? []}
        canManage={Boolean(data.can_manage)}
      />
      {/* The catalogue resolves an integration by display name, the same
          form the Logs tab passes. `embedded` drops the page chrome and
          hides group-by + Trim ingestion, both org-wide concerns. */}
      <MetricsExplorer integration={data.integration.name} embedded />
    </div>
  );
}
