// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// IntegrationMetadata — the Metadata tab on an integration detail page,
// mounted at /integrations/:id/metadata. Shows the integration's
// user-defined metadata (Contact Person, Handles GDPR data?, …) and lets a
// contributor edit it. The schema (which fields apply) lives at
// /metadata-fields. Moved off the Overview tab, which stays operational.

import { api } from "../api/client";
import MetadataPanel from "../components/MetadataPanel";
import { useIntegrationPage } from "../lib/integrationPage";
import { usePageTitle } from "../lib/usePageTitle";

export default function IntegrationMetadata() {
  const { id, detail: data, reload } = useIntegrationPage();
  usePageTitle(`${data.integration.name} · Metadata`);

  return (
    <MetadataPanel
      fields={data.metadata_fields ?? []}
      values={data.metadata_values ?? {}}
      onSave={async (next) => {
        await api.setIntegrationMetadata(id, next);
        reload(true);
      }}
    />
  );
}
