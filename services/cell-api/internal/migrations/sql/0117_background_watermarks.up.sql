-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- How far each of the catalog's background passes has read (discovery, the
-- attribute snapshot, the facet pass, and when each last read its whole
-- window).
--
-- The passes read only what arrived since the previous one, but kept that
-- in memory, so every restart of cell-api (an upgrade, a configuration
-- change, a crash) began with full passes: ninety days of discovery and a
-- fortnight's facet profile, at the moment people reopen their pages. With
-- the marks here a restart carries on where it stopped.

CREATE TABLE IF NOT EXISTS background_watermarks (
    organization_id UUID NOT NULL REFERENCES orgs(id) ON DELETE CASCADE,
    pass            TEXT NOT NULL,
    read_until      TIMESTAMPTZ NOT NULL,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (organization_id, pass)
);
