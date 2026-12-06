-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- An integration's traffic per hour, so the list and the dashboard can
-- show a day or a week without reading every span in it.
--
-- Every number on an integration's card was computed from its spans over
-- the whole range on every read; on a customer cell a week took over a
-- minute per batch of cards. cell-api's rollup job writes one row per
-- integration, environment and hour (internal/rollup): sketches of its
-- distinct and failed traces, a duration digest and a span count, merged
-- at read time. Definition is a hash of the integration's members and
-- conditions and the cell's environment key, so rows written under an old
-- definition are never read for a new one; the job rebuilds them in the
-- background. Environment is the raw value before aliases, which apply at
-- read time as everywhere else.
--
-- ReplacingMergeTree, so an hour rolled up again (late spans) replaces the
-- earlier row. The TTL only bounds storage: readers never look past the
-- hours the job reports as covered, which follow the retention.
CREATE TABLE IF NOT EXISTS integration_hourly
(
    OrganizationId LowCardinality(String),
    IntegrationId  String,
    Definition     String,
    Environment    LowCardinality(String),
    Hour           DateTime('UTC'),
    Traces         AggregateFunction(uniq, String),
    ErrorTraces    AggregateFunction(uniq, String),
    Durations      AggregateFunction(quantileTDigest(0.95), UInt64),
    Spans          UInt64,
    BuiltAt        DateTime64(3, 'UTC')
)
ENGINE = ReplacingMergeTree(BuiltAt)
PARTITION BY toYYYYMM(Hour)
ORDER BY (OrganizationId, IntegrationId, Definition, Hour, Environment)
TTL toDate(Hour) + INTERVAL 400 DAY;
