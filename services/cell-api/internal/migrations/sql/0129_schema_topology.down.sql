-- SPDX-License-Identifier: FSL-1.1-Apache-2.0

DROP TABLE IF EXISTS schema_dependencies;
DROP TABLE IF EXISTS schema_pairs;
DROP TABLE IF EXISTS schema_traffic;

DROP INDEX IF EXISTS schema_sightings_id;
ALTER TABLE schema_sightings DROP COLUMN IF EXISTS id;

DELETE FROM background_watermarks WHERE pass IN ('schema_flow', 'schema_ids');
