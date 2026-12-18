-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- Which environments each service ran in (#49). The app has one environment
-- choice for every page, and the picker, "production" as a role, the search
-- and the bell all need to know which environments there are and who runs in
-- them. It changes when something is deployed, so it is kept here by the
-- catalog's discovery pass instead of being read from the telemetry by every
-- page.

CREATE TABLE service_environments (
    organization_id UUID NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    service_name    TEXT NOT NULL,
    -- As sent, before the aliases, so a changed alias applies at once. '' is
    -- "(no environment)".
    environment     TEXT NOT NULL,
    first_seen_at   TIMESTAMPTZ NOT NULL,
    last_seen_at    TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (organization_id, service_name, environment)
);
