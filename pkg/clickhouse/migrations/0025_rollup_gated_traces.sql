-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- Each rollup row of an integration whose trace-completion rules name a
-- start span also keeps the slice's traces that are its messages (a start
-- span on a member near them) and those of them that failed, as mergeable
-- states.
--
-- Such an integration counts only the traces with a start span as its
-- messages, and that count was read from the spans on every read: the
-- window's spans grouped by trace, the attribute conditions evaluated per
-- span. On a cell at a million spans a day a week read 6.8 GiB in 12-15 s
-- per integration, for the dashboard's cards and tiles, the integration's
-- page and graph and each tick of its low-traffic check. Only rows written
-- under a definition that names the start spans fill them; the others hold
-- empty states, which read as no messages and are never read as counts.
ALTER TABLE integration_hourly
    ADD COLUMN IF NOT EXISTS GatedTraces AggregateFunction(uniq, String) AFTER LinkTraces;

ALTER TABLE integration_hourly
    ADD COLUMN IF NOT EXISTS GatedErrorTraces AggregateFunction(uniq, String) AFTER GatedTraces;

ALTER TABLE integration_minutely
    ADD COLUMN IF NOT EXISTS GatedTraces AggregateFunction(uniq, String) AFTER LinkTraces;

ALTER TABLE integration_minutely
    ADD COLUMN IF NOT EXISTS GatedErrorTraces AggregateFunction(uniq, String) AFTER GatedTraces;
