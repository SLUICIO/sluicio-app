-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- An integration's traffic per minute, so the windows under a day (the
-- dashboard's and the integration page's hour above all) read sixty rows
-- per integration and environment instead of every span.
--
-- integration_hourly took the day and the week off the spans; the hour
-- stayed live, and it was what grew with the data: on a 2-CPU ClickHouse
-- at 34-40M stored spans the busiest integrations' 1h cards read 360-530
-- MiB each, every refresh, and the dashboard and the integration page were
-- the first limits to break. Same shape and rules as integration_hourly
-- (definition, raw environment, ReplacingMergeTree for minutes rolled
-- again); readers use only the minutes the job reports as covered, which
-- reach back a day. The TTL bounds storage to a little more than that.
--
-- Unlike the hours, a minute also keeps its newest error (when, which
-- service, which trace), so the hour's cards and the integration page can
-- show open errors from these rows alone whenever no acknowledgement falls
-- inside the window, instead of walking the window's spans for them.
CREATE TABLE IF NOT EXISTS integration_minutely
(
    OrganizationId LowCardinality(String),
    IntegrationId  String,
    Definition     String,
    Environment    LowCardinality(String),
    Minute         DateTime('UTC'),
    Traces         AggregateFunction(uniq, String),
    ErrorTraces    AggregateFunction(uniq, String),
    Durations      AggregateFunction(quantileTDigest(0.95), UInt64),
    Spans          UInt64,
    LastErrorAt    DateTime64(9, 'UTC') DEFAULT toDateTime64(0, 9, 'UTC'),
    LastError      AggregateFunction(argMax, Tuple(String, String), DateTime64(9, 'UTC')),
    BuiltAt        DateTime64(3, 'UTC')
)
ENGINE = ReplacingMergeTree(BuiltAt)
PARTITION BY toYYYYMMDD(Minute)
ORDER BY (OrganizationId, IntegrationId, Definition, Minute, Environment)
TTL toDateTime(Minute) + INTERVAL 2 DAY;
