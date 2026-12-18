-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- The schema topology (#53): which schema led to which in each service, and
-- which services seem to depend on each other although no trace joins them.
-- Worked out from these rows, so opening the view reads no spans.

-- A short handle for a sighting: the tables below point at two of them per
-- row, and the key is six texts.
ALTER TABLE schema_sightings ADD COLUMN id BIGINT GENERATED ALWAYS AS IDENTITY;
CREATE UNIQUE INDEX schema_sightings_id ON schema_sightings (id);

-- How often each sighting was seen, per hour and destination. The job reads
-- whole hours and replaces them, so a span read twice is counted once. Kept
-- for 31 days, as the other hourly figures are.
CREATE TABLE schema_traffic (
    sighting_id   BIGINT NOT NULL REFERENCES schema_sightings(id) ON DELETE CASCADE,
    hour          TIMESTAMPTZ NOT NULL,
    destination   TEXT NOT NULL,
    spans         BIGINT NOT NULL,
    first_seen_at TIMESTAMPTZ NOT NULL,
    last_seen_at  TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (sighting_id, hour, destination)
);
CREATE INDEX schema_traffic_hour ON schema_traffic (hour);

-- Two sightings the spans connect, per hour:
--   step     the service sent to_id while handling from_id
--   handoff  a trace joins the service that sent from_id to the one that
--            received it as to_id
--   same_id  no trace joins them, but the same message id is on both
CREATE TABLE schema_pairs (
    relation     TEXT NOT NULL CHECK (relation IN ('step', 'handoff', 'same_id')),
    from_id      BIGINT NOT NULL REFERENCES schema_sightings(id) ON DELETE CASCADE,
    to_id        BIGINT NOT NULL REFERENCES schema_sightings(id) ON DELETE CASCADE,
    hour         TIMESTAMPTZ NOT NULL,
    spans        BIGINT NOT NULL,
    last_seen_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (from_id, to_id, relation, hour)
);
CREATE INDEX schema_pairs_to ON schema_pairs (to_id);
CREATE INDEX schema_pairs_hour ON schema_pairs (hour);

-- What a person said about an assumed dependency: target receives what
-- source sends. Assumed ones themselves are not stored. Environments are
-- left out, since the answer is about how the services are built.
CREATE TABLE schema_dependencies (
    organization_id UUID NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    schema_id       UUID NOT NULL REFERENCES schemas(id) ON DELETE CASCADE,
    source_service  TEXT NOT NULL,
    target_service  TEXT NOT NULL,
    decision        TEXT NOT NULL CHECK (decision IN ('confirmed', 'dismissed')),
    decided_by      TEXT NOT NULL DEFAULT '',
    decided_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (organization_id, schema_id, source_service, target_service)
);
