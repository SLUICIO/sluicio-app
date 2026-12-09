-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- External links: the runbook, the vendor console, the repository or the
-- ticket queue that belongs to an integration, a service or a system, so
-- the way from a red status to the place where it gets fixed is one click.
--
-- One table for all three subjects rather than three tables: the shape is
-- the same and the editor, the export and the MCP output treat them alike.
-- Exactly one subject column is set. Services are not rows of their own
-- (they live in ClickHouse), so a service link is keyed by
-- (organization_id, service_name) like service_tags. Integration and
-- system links go with their row when it is deleted.
--
-- A system's page also shows the links of its member services, read
-- through services.system_id rather than copied, so a service marked as a
-- system brings its links along and takes them back when it is unmarked.
CREATE TABLE external_links (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    organization_id UUID NOT NULL,
    integration_id  UUID REFERENCES integrations(id) ON DELETE CASCADE,
    system_id       UUID REFERENCES systems(id) ON DELETE CASCADE,
    service_name    TEXT,
    label           TEXT NOT NULL DEFAULT '',
    url             TEXT NOT NULL,
    position        INT NOT NULL DEFAULT 0,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT external_links_one_subject CHECK (num_nonnulls(integration_id, system_id, service_name) = 1),
    -- Only web links: a javascript: or data: URL rendered as a link is an
    -- XSS waiting for a click.
    CONSTRAINT external_links_http CHECK (url ~* '^https?://')
);
CREATE INDEX external_links_integration_idx ON external_links (integration_id, position) WHERE integration_id IS NOT NULL;
CREATE INDEX external_links_system_idx ON external_links (system_id, position) WHERE system_id IS NOT NULL;
CREATE INDEX external_links_service_idx ON external_links (organization_id, service_name, position) WHERE service_name IS NOT NULL;
