-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- The open-error stats of each finished day, per service, as the Errors
-- page and the error notifier read them over their thirty-day lookback.
--
-- Whole days before yesterday no longer change, so cell-api kept them in
-- memory; every restart, and every new day, read the month of error spans
-- again to rebuild them: about 6 GiB on a 2-CPU cell at 120M stored spans.
-- Kept here per day, a restart reads nothing it already has and a new day
-- reads one day. filter_key is the telemetry filter the stats were read
-- under (organization and environments), as in the in-memory cache.
-- open_error_days_read records the days that were read, including those
-- with no errors, which have no rows of their own.

CREATE TABLE IF NOT EXISTS open_error_days (
    filter_key   TEXT NOT NULL,
    day          DATE NOT NULL,
    service_name TEXT NOT NULL,
    errors       BIGINT NOT NULL,
    first_at     TIMESTAMPTZ NOT NULL,
    last_at      TIMESTAMPTZ NOT NULL,
    sample_trace TEXT NOT NULL,
    PRIMARY KEY (filter_key, day, service_name)
);

CREATE TABLE IF NOT EXISTS open_error_days_read (
    filter_key TEXT NOT NULL,
    day        DATE NOT NULL,
    read_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (filter_key, day)
);
