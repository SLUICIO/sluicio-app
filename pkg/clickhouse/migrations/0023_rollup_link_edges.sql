-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- Each rollup row also keeps, per hand-off between two member services (a
-- span in one carrying a link to a span of the other, in another trace),
-- the consumer traces that made it, keyed by "producer\x1fconsumer", as a
-- mergeable state.
--
-- The integration's flow remembers its shape from the hourly rows when the
-- window on screen holds no traffic. Without the hand-offs that shape was
-- another graph than the one drawn with traffic: a member reached only by a
-- link lost its place in the chain. Rows written before this column hold
-- empty states and are rebuilt (cell-api's rollup shape 4).
ALTER TABLE integration_hourly
    ADD COLUMN IF NOT EXISTS LinkTraces AggregateFunction(uniqMap, Map(String, String)) AFTER EdgeErrorTraces;

ALTER TABLE integration_minutely
    ADD COLUMN IF NOT EXISTS LinkTraces AggregateFunction(uniqMap, Map(String, String)) AFTER EdgeErrorTraces;
