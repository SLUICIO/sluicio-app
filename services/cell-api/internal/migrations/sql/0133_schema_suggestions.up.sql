-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- Suggested schemas (#44, step two). A registry's message definitions say
-- which schema a message carries, and spans carry the same names: the
-- CloudEvents type, the queue or topic. Where the two meet, the cell files a
-- proposal for a person to decide.

-- The definitions as the last sync read them, replaced whole by the next.
-- Kept so that comparing them with the telemetry needs no reading of the
-- registry. The schema is named as the registry names it, not by id: it may
-- be in a group that is not read, and then nothing is suggested.
CREATE TABLE schema_registry_messages (
    registry_id     UUID NOT NULL REFERENCES schema_registries(id) ON DELETE CASCADE,
    message_group   TEXT NOT NULL,
    message         TEXT NOT NULL,
    name            TEXT NOT NULL DEFAULT '',
    -- The CloudEvents type; empty when the definition has none.
    event_type      TEXT NOT NULL DEFAULT '',
    destinations    TEXT[] NOT NULL DEFAULT '{}',
    registry_group  TEXT NOT NULL,
    registry_schema TEXT NOT NULL,
    -- Empty means the schema's default version.
    version         TEXT NOT NULL DEFAULT ''
);
CREATE INDEX schema_registry_messages_registry ON schema_registry_messages (registry_id);

-- The cell itself files these, not a person or an agent.
ALTER TABLE proposals DROP CONSTRAINT proposals_proposed_by_kind_check;
ALTER TABLE proposals ADD CONSTRAINT proposals_proposed_by_kind_check
    CHECK (proposed_by_kind IN ('service_account', 'user', 'cell'));
