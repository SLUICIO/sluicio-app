-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- Which minutes of an integration's traffic the rollup job has written to
-- ClickHouse's integration_minutely, beside the hours it already records.
-- Windows under a day (the dashboard's and the integration page's hour)
-- read those rows instead of every span; kept here, like the hours, so a
-- restart does not send every card back to spans while the last day is
-- rolled up again. Null until the job has rolled a minute; the definition
-- is the one in the row, and a changed definition starts both over.

ALTER TABLE integration_rollup_state
    ADD COLUMN IF NOT EXISTS minutes_from  TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS minutes_until TIMESTAMPTZ;
