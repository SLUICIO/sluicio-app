-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- Which hours of an integration's traffic the rollup job has written to
-- ClickHouse's integration_hourly, and for which definition (a hash of its
-- members, conditions and the environment key). Readers use the rollups
-- only for a definition and hours recorded here; a changed definition
-- starts the coverage over and the job rebuilds it in the background.
-- Hours with no traffic write no rows, which is why the coverage cannot be
-- read back from ClickHouse itself.

CREATE TABLE IF NOT EXISTS integration_rollup_state (
    integration_id  UUID PRIMARY KEY REFERENCES integrations(id) ON DELETE CASCADE,
    definition      TEXT NOT NULL,
    covered_from    TIMESTAMPTZ NOT NULL,
    covered_until   TIMESTAMPTZ NOT NULL,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
