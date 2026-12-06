-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- From which hour on an integration's hourly rollups also carry the newest
-- error per member service (ClickHouse integration_hourly.ServiceErrors).
-- Hours rolled up before that column existed read as having no errors, so
-- the integration page reads them from spans until the rollup job has
-- rebuilt them, which it does backwards from here. Null until the job has
-- run once since the upgrade; a changed definition starts it over with the
-- hours.

ALTER TABLE integration_rollup_state
    ADD COLUMN IF NOT EXISTS errors_from TIMESTAMPTZ;
