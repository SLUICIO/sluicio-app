-- SPDX-License-Identifier: FSL-1.1-Apache-2.0

ALTER TABLE integration_rollup_state
    DROP COLUMN IF EXISTS shape;

ALTER TABLE integration_rollup_state
    RENAME COLUMN complete_from TO errors_from;
