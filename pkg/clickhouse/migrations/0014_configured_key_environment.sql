-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- The cell's configured environment key, resolved at insert (#47).
--
-- A cell can name its own attribute to read the environment from (Settings,
-- System, Environments). It is read on the resource and then on the record,
-- and read as a map lookup it made every read with an environment selected
-- open both attribute maps of every row in the window: on a customer cell
-- 400 to 700 MiB for a one-hour read.
--
-- The key is a setting, so the expression is not known here. These columns
-- start empty, and cell-api sets their expression from the setting and
-- recomputes stored data with MATERIALIZE COLUMN whenever the key changes
-- (store.SyncEnvironmentColumns). It records the key a column holds in the
-- column's comment, and reads keep using the maps until every part holds
-- the current key.
ALTER TABLE traces
    ADD COLUMN IF NOT EXISTS KeyResourceEnvironment LowCardinality(String) MATERIALIZED CAST('', 'LowCardinality(String)') CODEC(ZSTD(1)),
    ADD COLUMN IF NOT EXISTS KeyRecordEnvironment   LowCardinality(String) MATERIALIZED CAST('', 'LowCardinality(String)') CODEC(ZSTD(1));
ALTER TABLE logs
    ADD COLUMN IF NOT EXISTS KeyResourceEnvironment LowCardinality(String) MATERIALIZED CAST('', 'LowCardinality(String)') CODEC(ZSTD(1)),
    ADD COLUMN IF NOT EXISTS KeyRecordEnvironment   LowCardinality(String) MATERIALIZED CAST('', 'LowCardinality(String)') CODEC(ZSTD(1));
ALTER TABLE metrics
    ADD COLUMN IF NOT EXISTS KeyResourceEnvironment LowCardinality(String) MATERIALIZED CAST('', 'LowCardinality(String)') CODEC(ZSTD(1)),
    ADD COLUMN IF NOT EXISTS KeyRecordEnvironment   LowCardinality(String) MATERIALIZED CAST('', 'LowCardinality(String)') CODEC(ZSTD(1));
