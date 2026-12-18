-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- Schemas from a registry (#44). An organization that keeps its message
-- contracts in an xRegistry connects it here, and its schemas are kept in
-- the catalogue beside the ones people add and the ones telemetry names.

-- One connection. source is how the registry is read: its API, a document
-- at an address, or a document somebody uploaded, which is kept so that a
-- change of groups can read it again. auth_secret is never returned by the
-- API, as with notification channels. last_* is the sync's own report.
CREATE TABLE schema_registries (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    organization_id  UUID NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    name             TEXT NOT NULL,
    source           TEXT NOT NULL CHECK (source IN ('api', 'document', 'upload')),
    url              TEXT NOT NULL DEFAULT '',
    auth             TEXT NOT NULL DEFAULT 'none' CHECK (auth IN ('none', 'bearer', 'header')),
    auth_header      TEXT NOT NULL DEFAULT '',
    auth_secret      TEXT NOT NULL DEFAULT '',
    -- Empty reads every group.
    groups           TEXT[] NOT NULL DEFAULT '{}',
    -- Other hosts a schema's document may be fetched from. Empty keeps to
    -- the registry's own.
    allowed_hosts    TEXT[] NOT NULL DEFAULT '{}',
    interval_minutes INTEGER NOT NULL DEFAULT 60 CHECK (interval_minutes >= 5),
    document         BYTEA,
    last_attempt_at  TIMESTAMPTZ,
    last_success_at  TIMESTAMPTZ,
    last_error       TEXT NOT NULL DEFAULT '',
    last_result      JSONB,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (organization_id, name)
);

-- Where a registry schema came from. The group and the schema's id are what
-- it is recognised by, not its name, which the registry may change. epoch
-- and modified_at are what the registry last said, so that only versions
-- that changed are read again. removed_at marks one the registry no longer
-- has: deleting it would take the pins on services with it.
ALTER TABLE schemas DROP CONSTRAINT schemas_origin_check;
ALTER TABLE schemas
    ADD CONSTRAINT schemas_origin_check CHECK (origin IN ('manual', 'discovered', 'registry')),
    ADD COLUMN registry_id          UUID REFERENCES schema_registries(id) ON DELETE SET NULL,
    ADD COLUMN registry_group       TEXT NOT NULL DEFAULT '',
    ADD COLUMN registry_schema      TEXT NOT NULL DEFAULT '',
    ADD COLUMN registry_format      TEXT NOT NULL DEFAULT '',
    ADD COLUMN registry_url         TEXT NOT NULL DEFAULT '',
    ADD COLUMN registry_default     BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN registry_epoch       BIGINT,
    ADD COLUMN registry_modified_at TIMESTAMPTZ,
    ADD COLUMN documentation_url    TEXT NOT NULL DEFAULT '',
    ADD COLUMN labels               JSONB NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN removed_at           TIMESTAMPTZ;
CREATE UNIQUE INDEX schemas_registry_version ON schemas (registry_id, registry_group, registry_schema, version) WHERE registry_id IS NOT NULL;
