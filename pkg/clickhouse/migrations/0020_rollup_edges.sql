-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- Each rollup row also keeps, per call between two member services (a
-- parent span in one, its child in the other), the slice's traces that
-- made that call and those where either side failed, keyed by
-- "source\x1ftarget", as mergeable states.
--
-- The integration page's flow graph joined the members' spans to their
-- parents over the window on every view and refresh: on a 2-CPU cell at
-- 120M stored spans up to 109 MiB and 1.2 s a view. The rollup job joins
-- each hour or minute once. Rows written before this column hold empty
-- states and are rebuilt (cell-api's rollup shape 3).
ALTER TABLE integration_hourly
    ADD COLUMN IF NOT EXISTS EdgeTraces AggregateFunction(uniqMap, Map(String, String)) AFTER MemberErrorTraces;

ALTER TABLE integration_hourly
    ADD COLUMN IF NOT EXISTS EdgeErrorTraces AggregateFunction(uniqMap, Map(String, String)) AFTER EdgeTraces;

ALTER TABLE integration_minutely
    ADD COLUMN IF NOT EXISTS EdgeTraces AggregateFunction(uniqMap, Map(String, String)) AFTER MemberErrorTraces;

ALTER TABLE integration_minutely
    ADD COLUMN IF NOT EXISTS EdgeErrorTraces AggregateFunction(uniqMap, Map(String, String)) AFTER EdgeTraces;
