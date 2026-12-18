-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- Schemas from telemetry (#52). A span that says which type of message it
-- handled, in an attribute the organization chose, becomes an entry in the
-- schema catalogue with the services that send and receive it.

-- Where a schema came from. observed_name is the name the telemetry uses:
-- it stays when somebody renames the schema, so the renamed one keeps
-- being linked to what is seen instead of a second one appearing.
ALTER TABLE schemas
    ADD COLUMN origin           TEXT NOT NULL DEFAULT 'manual' CHECK (origin IN ('manual', 'discovered')),
    ADD COLUMN source_attribute TEXT NOT NULL DEFAULT '',
    ADD COLUMN observed_name    TEXT,
    ADD COLUMN first_seen_at    TIMESTAMPTZ,
    ADD COLUMN last_seen_at     TIMESTAMPTZ;
CREATE UNIQUE INDEX schemas_observed_name ON schemas (organization_id, observed_name) WHERE observed_name IS NOT NULL;

-- A service sends and receives any number of schemas. This table stays the
-- links people set by hand; what telemetry shows is in schema_sightings, so
-- discovery cannot replace or remove one.
ALTER TABLE service_schemas DROP CONSTRAINT service_schemas_pkey;
ALTER TABLE service_schemas ADD PRIMARY KEY (organization_id, service_name, direction, schema_id);

-- What the telemetry said, as it said it: the value before aliases, the
-- span kind rather than the direction, the environment as sent. Keeping the
-- facts raw is what lets a change of aliases join or separate schemas at
-- once, without reading the spans again. Bounded by the limit on schemas
-- per attribute: a value over the limit is not stored.
CREATE TABLE schema_sightings (
    organization_id UUID NOT NULL,
    attribute       TEXT NOT NULL,
    value           TEXT NOT NULL,
    service_name    TEXT NOT NULL,
    span_kind       TEXT NOT NULL,
    environment     TEXT NOT NULL,
    schema_id       UUID NOT NULL REFERENCES schemas(id) ON DELETE CASCADE,
    first_seen_at   TIMESTAMPTZ NOT NULL,
    last_seen_at    TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (organization_id, attribute, value, service_name, span_kind, environment),
    FOREIGN KEY (organization_id, service_name)
        REFERENCES services(organization_id, service_name) ON DELETE CASCADE
);
CREATE INDEX schema_sightings_schema ON schema_sightings (schema_id);
CREATE INDEX schema_sightings_service ON schema_sightings (organization_id, service_name);

-- Which of those an integration's own slice contains. Two integrations can
-- share a service, told apart by their conditions, and the service's whole
-- list would then be wrong for both. Only integrations with conditions have
-- rows; the others are their member services.
CREATE TABLE integration_schema_sightings (
    organization_id UUID NOT NULL,
    integration_id  UUID NOT NULL REFERENCES integrations(id) ON DELETE CASCADE,
    attribute       TEXT NOT NULL,
    value           TEXT NOT NULL,
    service_name    TEXT NOT NULL,
    span_kind       TEXT NOT NULL,
    environment     TEXT NOT NULL,
    last_seen_at    TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (integration_id, attribute, value, service_name, span_kind, environment),
    FOREIGN KEY (organization_id, attribute, value, service_name, span_kind, environment)
        REFERENCES schema_sightings ON DELETE CASCADE
);

-- The organization's setting: which attributes name a message type, and the
-- aliases for their values. No row means discovery is off. status is the
-- job's own report per attribute (stopped at the limit, with examples).
CREATE TABLE org_schema_discovery (
    organization_id UUID PRIMARY KEY REFERENCES orgs(id) ON DELETE CASCADE,
    config          JSONB NOT NULL DEFAULT '{}'::jsonb,
    status          JSONB NOT NULL DEFAULT '{}'::jsonb,
    last_run_at     TIMESTAMPTZ,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Names somebody deleted: "not this one". Discovery leaves them out until
-- they are brought back.
CREATE TABLE schema_ignored_names (
    organization_id UUID NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    name            TEXT NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (organization_id, name)
);
