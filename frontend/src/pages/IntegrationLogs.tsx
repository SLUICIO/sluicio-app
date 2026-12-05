// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// IntegrationLogs — the Logs tab inside an integration. Renders the
// same filter bar / volume histogram / virtualized table the global
// Logs page does, but scoped to one integration. The scope is locked:
// every query carries `integration=<name>` and the cell-api intersects
// it with the caller's policy allowlist (G5), so a user only sees logs
// from services they have access to within that integration.
//
// Path: /integrations/:id/logs

import LogsView from "../components/logs/LogsView";
import { SourcesNote } from "../components/IntegrationSources";
import { useIntegrationPage } from "../lib/integrationPage";
import { usePageTitle } from "../lib/usePageTitle";

export default function IntegrationLogs() {
  const { id, detail: data } = useIntegrationPage();
  usePageTitle(`${data.integration.name} · Logs`);

  return (
    <div className="flex flex-col gap-6">
      {/* Log sources (issue #43): what this tab includes beyond the
          members, and the way to add more. */}
      <SourcesNote integrationId={id} signal="logs" sources={data.sources ?? []} canManage={Boolean(data.can_manage)} />
      <LogsView forcedIntegration={data.integration.name} forcedIntegrationId={id} />
    </div>
  );
}
