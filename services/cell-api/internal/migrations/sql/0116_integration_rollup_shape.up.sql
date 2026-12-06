-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- errors_from becomes the general marker for rollup rows that carry every
-- column the readers use. Each new column (the newest error per service,
-- then the member traces) meant hours rolled before it read as empty, and
-- a marker per column would grow with every one. shape is the version of
-- the rows the job writes: when it is behind the job's, complete_from
-- moves to the newest hour and the older hours are rebuilt backwards, and
-- readers that need the new columns read only from complete_from on.

ALTER TABLE integration_rollup_state
    RENAME COLUMN errors_from TO complete_from;

ALTER TABLE integration_rollup_state
    ADD COLUMN IF NOT EXISTS shape SMALLINT NOT NULL DEFAULT 0;
