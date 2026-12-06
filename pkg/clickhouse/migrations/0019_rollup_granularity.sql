-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- The rollup tables with index granules of 256 rows instead of 8192.
--
-- A rollup read names one integration, one definition and a few hours or
-- minutes: tens to hundreds of rows. With the default granularity every
-- part it touches is read a whole granule at a time, which for these
-- small tables is most of a day's rows: on a 2-CPU cell at 120M stored
-- spans a dashboard batch of ten integrations read 54k minute rows (27 MiB
-- of stored states) to merge 600, its p95 was 2.2 s, and it was a quarter
-- of ClickHouse's query time with people on the cell. A finer index costs
-- a few kilobytes of marks.
--
-- index_granularity cannot be changed on an existing table, so each is
-- created again beside the old one, filled from it, swapped in and the
-- old one dropped. Hours older than the rollup history (31 days) are never
-- read and are not copied. Rerun after a failure between the swap and the drop,
-- this leaves the old granularity with the same rows, never lost ones.
CREATE TABLE IF NOT EXISTS integration_hourly_regranulated AS integration_hourly
ENGINE = ReplacingMergeTree(BuiltAt)
PARTITION BY toYYYYMM(Hour)
ORDER BY (OrganizationId, IntegrationId, Definition, Hour, Environment)
TTL toDate(Hour) + INTERVAL 400 DAY
SETTINGS index_granularity = 256;

INSERT INTO integration_hourly_regranulated SELECT * FROM integration_hourly WHERE Hour >= now() - INTERVAL 32 DAY;

EXCHANGE TABLES integration_hourly AND integration_hourly_regranulated;

DROP TABLE IF EXISTS integration_hourly_regranulated;

CREATE TABLE IF NOT EXISTS integration_minutely_regranulated AS integration_minutely
ENGINE = ReplacingMergeTree(BuiltAt)
PARTITION BY toYYYYMMDD(Minute)
ORDER BY (OrganizationId, IntegrationId, Definition, Minute, Environment)
TTL toDateTime(Minute) + INTERVAL 2 DAY
SETTINGS index_granularity = 256;

INSERT INTO integration_minutely_regranulated SELECT * FROM integration_minutely;

EXCHANGE TABLES integration_minutely AND integration_minutely_regranulated;

DROP TABLE IF EXISTS integration_minutely_regranulated;
