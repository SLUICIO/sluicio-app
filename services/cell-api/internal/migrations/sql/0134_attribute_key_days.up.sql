-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- Which attribute keys the spans carried, per day. An integration's
-- Messages tab and its settings offer its attribute keys to filter and add
-- columns by, and each open read them from every span of the period: a week
-- of a busy integration was ten million rows and over ten seconds on a small
-- cell, for a list that changes when somebody deploys. A background job now
-- reads what arrived since its last pass and keeps the answer here.
--
-- Per day, so a period reads the days it covers, and with a span count so
-- the keys used most come first. Per environment as sent (aliases are
-- applied when read), so a page narrowed to one environment offers its keys.
-- Pruned past the oldest period the pages ask for.

-- Every service's own keys: an integration without conditions is all of its
-- members' traffic, and reads these.
CREATE TABLE service_attribute_key_days (
    organization_id UUID NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    service_name    TEXT NOT NULL,
    environment     TEXT NOT NULL,
    day             DATE NOT NULL,
    source          TEXT NOT NULL, -- 'span' | 'resource': which map carried the key
    attr_key        TEXT NOT NULL,
    spans           BIGINT NOT NULL DEFAULT 0,
    last_seen_at    TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (organization_id, service_name, day, environment, source, attr_key)
);
CREATE INDEX service_attribute_key_days_day ON service_attribute_key_days (organization_id, day);

-- An integration with conditions selects part of its members' traffic, and
-- two of them can share a service: its keys are read from its own spans.
-- Only those integrations have rows here.
CREATE TABLE integration_attribute_key_days (
    organization_id UUID NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    integration_id  UUID NOT NULL REFERENCES integrations(id) ON DELETE CASCADE,
    service_name    TEXT NOT NULL,
    environment     TEXT NOT NULL,
    day             DATE NOT NULL,
    source          TEXT NOT NULL,
    attr_key        TEXT NOT NULL,
    spans           BIGINT NOT NULL DEFAULT 0,
    last_seen_at    TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (integration_id, day, service_name, environment, source, attr_key)
);
CREATE INDEX integration_attribute_key_days_day ON integration_attribute_key_days (organization_id, day);
