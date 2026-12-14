// SPDX-License-Identifier: FSL-1.1-Apache-2.0
import type { ReactElement } from "react";
import { Navigate, Route, Routes } from "react-router-dom";
import AppShell from "./components/AppShell";
import EnvironmentScope from "./components/EnvironmentScope";
import UserProvider from "./components/UserProvider";
import { useCurrentUser } from "./lib/useCurrentUser";
import Alerts from "./pages/Alerts";
import Collectors from "./pages/Collectors";
import CollectorDetail from "./pages/CollectorDetail";
import Health from "./pages/Health";
import IntegrationDetail from "./pages/IntegrationDetail";
import IntegrationLayout from "./pages/IntegrationLayout";
import IntegrationErrors from "./pages/IntegrationErrors";
import IntegrationMessages from "./pages/IntegrationMessages";
import IntegrationNew from "./pages/IntegrationNew";
import IntegrationLogs from "./pages/IntegrationLogs";
import IntegrationMetrics from "./pages/IntegrationMetrics";
import IntegrationMetadata from "./pages/IntegrationMetadata";
import IntegrationServices from "./pages/IntegrationServices";
import IntegrationSettings from "./pages/IntegrationSettings";
import Integrations from "./pages/Integrations";
import LogsPage from "./pages/LogsPage";
import MapsPage from "./pages/MapsPage";
import MetadataFieldsPage from "./pages/MetadataFieldsPage";
import MetricsPage from "./pages/MetricsPage";
import SchemasPage from "./pages/SchemasPage";
import Search from "./pages/Search";
import Account from "./pages/Account";
import Operator from "./pages/Operator";
import Settings from "./pages/Settings";
import ServiceDetail from "./pages/ServiceDetail";
import Services from "./pages/Services";
import Systems from "./pages/Systems";
import SystemDetail from "./pages/SystemDetail";
import MonitoringTemplates from "./pages/MonitoringTemplates";
import Proposals from "./pages/Proposals";
import SystemTypesPage from "./pages/SystemTypesPage";
import Developers from "./pages/Developers";
import ServiceTypeDetail from "./pages/ServiceTypeDetail";
import ServiceTypes from "./pages/ServiceTypes";
import StuckMessages from "./pages/StuckMessages";
import NotFound from "./pages/NotFound";
import Tags from "./pages/Tags";
import Topology from "./pages/Topology";
import TraceDetail from "./pages/TraceDetail";
import Usage from "./pages/Usage";
import ThirdPartyLicences from "./pages/ThirdPartyLicences";

// Routes behind org-admin. Viewers/operators/contributors lack
// "org.manage", so they're bounced to /health instead of seeing Settings.
function RequireOrgAdmin({ children }: { children: ReactElement }) {
  const { can } = useCurrentUser();
  return can("org.manage") ? children : <Navigate to="/health" replace />;
}

// Routes behind the cell-operator flag (super-admin above the org roles).
// Non-operators are bounced to /health.
function RequireOperator({ children }: { children: ReactElement }) {
  const { isOperator } = useCurrentUser();
  return isOperator ? children : <Navigate to="/health" replace />;
}

export default function App() {
  // The third-party licence page is in front of the sign-in gate: it is
  // owed to whoever has the software, signed in or not (issue #41).
  return (
    <Routes>
      <Route path="/third-party-licences" element={<ThirdPartyLicences />} />
      <Route path="*" element={<SignedInApp />} />
    </Routes>
  );
}

function SignedInApp() {
  // UserProvider gates everything below — on a 401 from /api/v1/me
  // it renders the Login page instead of these routes.
  return (
    <UserProvider>
      <Routes>
        <Route element={<AppShell />}>
        <Route index element={<Navigate to="/health" replace />} />
        {/* Where a setup link points (/setup#t=<token>). Signed out, any
            path shows the sign-in page, which is where the claim happens;
            this route is what the address means AFTERWARDS. Without it the
            first thing somebody saw on claiming their instance was "Page
            not found", and so was anyone opening the link again later. */}
        <Route path="/setup" element={<Navigate to="/health" replace />} />
        <Route path="/health" element={<Health />} />
        <Route path="/services" element={<Services />} />
        <Route path="/systems" element={<Systems />} />
        <Route path="/systems/:id" element={<SystemDetail />} />
        <Route path="/integrations/new" element={<IntegrationNew />} />
        {/* Read for all environments or one (issue #40): ?env= follows
            every read on these pages. */}
        <Route element={<EnvironmentScope />}>
          <Route path="/services/:name" element={<ServiceDetail />} />
          <Route path="/integrations" element={<Integrations />} />
          {/* One layout for every tab: the header and the tab strip stay
              mounted while the tab under them changes. */}
          <Route path="/integrations/:id" element={<IntegrationLayout />}>
            <Route index element={<IntegrationDetail />} />
            <Route path="messages" element={<IntegrationMessages />} />
            <Route path="logs" element={<IntegrationLogs />} />
            <Route path="metrics" element={<IntegrationMetrics />} />
            <Route path="services" element={<IntegrationServices />} />
            <Route path="metadata" element={<IntegrationMetadata />} />
            <Route path="errors" element={<IntegrationErrors />} />
          </Route>
          <Route path="/integrations/:id/settings" element={<IntegrationSettings />} />
        </Route>
        <Route path="/monitoring-templates" element={<MonitoringTemplates />} />
        <Route path="/proposals" element={<Proposals />} />
        <Route path="/system-types" element={<SystemTypesPage />} />
        <Route path="/developers" element={<Developers />} />
        <Route path="/service-facets" element={<ServiceTypes />} />
        <Route path="/service-facets/:slug" element={<ServiceTypeDetail />} />
        <Route path="/tags" element={<Tags />} />
        <Route path="/metadata-fields" element={<MetadataFieldsPage />} />
        <Route path="/schemas" element={<SchemasPage />} />
        <Route path="/maps" element={<MapsPage />} />
        <Route
          path="/usage"
          element={
            <RequireOrgAdmin>
              <Usage />
            </RequireOrgAdmin>
          }
        />
        <Route path="/traces/:traceId" element={<TraceDetail />} />
        <Route path="/search" element={<Search />} />
        <Route path="/logs" element={<LogsPage />} />
        <Route path="/metrics" element={<MetricsPage />} />
        <Route path="/topology" element={<Topology />} />
        <Route path="/stuck" element={<StuckMessages />} />
        <Route path="/alerts" element={<Alerts />} />
        <Route path="/collectors" element={<Collectors />} />
        <Route path="/collectors/:id" element={<CollectorDetail />} />
        <Route
          path="/settings"
          element={
            <RequireOrgAdmin>
              <Settings />
            </RequireOrgAdmin>
          }
        />
        <Route path="/account" element={<Account />} />
        <Route
          path="/operator"
          element={
            <RequireOperator>
              <Operator />
            </RequireOperator>
          }
        />
        {/* Catch-all. Without it an unknown path rendered the shell with
            an empty outlet: a blank page, no message, nothing logged. */}
        <Route path="*" element={<NotFound />} />
        </Route>
      </Routes>
    </UserProvider>
  );
}
