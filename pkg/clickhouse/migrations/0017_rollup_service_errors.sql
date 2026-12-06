-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- Each rollup row also keeps, per member service, the newest error the
-- integration's slice had in that hour or minute.
--
-- The integration page asks whether a member carries an unacknowledged
-- error inside the integration's own slice, over the whole open-error
-- lookback (thirty days). That was a scan of every error span of the
-- members over the month, with the slice's conditions walked per trace: on
-- a 2-CPU ClickHouse at 120M stored spans it read up to 46 GiB, passed the
-- 30 s limit, and so never filled its cache and ran again on every view.
-- The rollup job reads every span of the slice anyway; keeping the newest
-- error per service costs it nothing, and the page then reads a month of
-- hourly rows instead. Acknowledgements are per service, so the newest
-- error per service is all the answer needs.
--
-- Rows written before this column read as no errors, so cell-api records
-- from which hour on the hourly rows carry it (integration_rollup_state.
-- errors_from, since 0116 complete_from) and rebuilds the older hours in
-- the background.
ALTER TABLE integration_hourly
    ADD COLUMN IF NOT EXISTS ServiceErrors Map(String, DateTime64(9, 'UTC')) DEFAULT CAST(map(), 'Map(String, DateTime64(9, \'UTC\'))') AFTER Spans;

ALTER TABLE integration_minutely
    ADD COLUMN IF NOT EXISTS ServiceErrors Map(String, DateTime64(9, 'UTC')) DEFAULT CAST(map(), 'Map(String, DateTime64(9, \'UTC\'))') AFTER Spans;
