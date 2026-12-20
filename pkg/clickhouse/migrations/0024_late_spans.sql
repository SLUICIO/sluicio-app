-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- Which minutes received spans late, per service: one row per insert for
-- every minute it reached more than eight minutes back.
--
-- The rollups behind the message counts are written as time passes and only
-- the newest ten minutes are written again. Telemetry that came later than
-- that (a collector replaying its buffer after an outage, a job exporting
-- its spans when it ends) was stored and searchable but never counted, so
-- an integration's card stayed too low for good. The rollup job reads this
-- table each tick and rolls the minutes and hours it names again.
--
-- A view on the insert, because the table itself cannot say it: part
-- metadata knows the day a late span landed in, not the minute, and a merge
-- forgets even that. Spans on time cost one comparison and write nothing.
CREATE TABLE IF NOT EXISTS late_spans
(
    OrganizationId LowCardinality(String),
    ArrivedAt      DateTime64(3, 'UTC'),
    ServiceName    LowCardinality(String),
    Minute         DateTime('UTC')
)
ENGINE = MergeTree
PARTITION BY toDate(ArrivedAt)
ORDER BY (OrganizationId, ArrivedAt, ServiceName, Minute)
TTL toDateTime(ArrivedAt) + INTERVAL 7 DAY
SETTINGS index_granularity = 1024;

CREATE MATERIALIZED VIEW IF NOT EXISTS late_spans_view TO late_spans AS
SELECT OrganizationId, now64(3, 'UTC') AS ArrivedAt, ServiceName, toStartOfMinute(toDateTime(Timestamp, 'UTC')) AS Minute
FROM traces
WHERE Timestamp < now() - INTERVAL 8 MINUTE
GROUP BY OrganizationId, ServiceName, Minute;
