-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
-- The first-seen register: when the cell first saw each metric, log
-- stream, span attribute and span name. The telemetry advisor never
-- judges telemetry younger than its observation window (the quarantine),
-- and the telemetry tables cannot tell how old something is: their
-- retention (30 days by default) is no longer than the window, so their
-- oldest row is never older than the window's start. This table
-- remembers past retention.
--
-- AggregatingMergeTree over min and max, so writers append what they saw
-- and never read-modify-write, like the demand ledger. Signal is metric,
-- log, attribute or span. ServiceName is '' for a metric, which the
-- advisor judges by name across services. Key is the metric name, the
-- log severity band, the attribute key or the span name.
--
-- An entry goes 400 days after it was last recorded, the demand ledger's
-- horizon: telemetry gone that long is new when it comes back. Not wired
-- to the retention enforcer, for the same reason as the ledger.
CREATE TABLE IF NOT EXISTS telemetry_first_seen
(
    OrganizationId  LowCardinality(String),
    Signal          LowCardinality(String),
    ServiceName     String,
    Key             String,
    FirstSeen       SimpleAggregateFunction(min, DateTime64(9)),
    LastRecorded    SimpleAggregateFunction(max, DateTime64(9))
)
ENGINE = AggregatingMergeTree
ORDER BY (OrganizationId, Signal, ServiceName, Key)
TTL toDateTime(LastRecorded) + INTERVAL 400 DAY
SETTINGS index_granularity = 8192;
