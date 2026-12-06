-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- OpenTelemetry's environment attribute on the record itself (#47),
-- derived once at insert like the resource-level Environment column of
-- 0010.
--
-- A row's environment falls back to the record's own attributes when the
-- resource carries none (see store.EnvironmentExprIn). Read as map
-- lookups, that made every read with an environment selected open the
-- record's attribute map for every row in the window: ClickHouse applies
-- the environment table filter before the query's own conditions, and a
-- map is by far the largest column of a row. The open-error scan read
-- about 25 times the bytes with an environment selected as without one.
--
-- MATERIALIZE COLUMN writes it for parts written before this migration,
-- as a background mutation; until it has run those parts compute it on
-- read, which reads the map as before. Only OpenTelemetry's keys are
-- here: a cell's configured key is a setting that can change, and is
-- still read from the map.
ALTER TABLE traces
    ADD COLUMN IF NOT EXISTS RecordEnvironment LowCardinality(String)
        MATERIALIZED coalesce(nullIf(SpanAttributes['deployment.environment.name'], ''), SpanAttributes['deployment.environment'])
        CODEC(ZSTD(1));
ALTER TABLE logs
    ADD COLUMN IF NOT EXISTS RecordEnvironment LowCardinality(String)
        MATERIALIZED coalesce(nullIf(LogAttributes['deployment.environment.name'], ''), LogAttributes['deployment.environment'])
        CODEC(ZSTD(1));
ALTER TABLE metrics
    ADD COLUMN IF NOT EXISTS RecordEnvironment LowCardinality(String)
        MATERIALIZED coalesce(nullIf(MetricAttributes['deployment.environment.name'], ''), MetricAttributes['deployment.environment'])
        CODEC(ZSTD(1));
ALTER TABLE traces MATERIALIZE COLUMN RecordEnvironment;
ALTER TABLE logs MATERIALIZE COLUMN RecordEnvironment;
ALTER TABLE metrics MATERIALIZE COLUMN RecordEnvironment;
