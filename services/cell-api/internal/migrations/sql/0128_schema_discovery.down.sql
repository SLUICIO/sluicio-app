-- SPDX-License-Identifier: FSL-1.1-Apache-2.0

DROP TABLE IF EXISTS schema_ignored_names;
DROP TABLE IF EXISTS org_schema_discovery;
DROP TABLE IF EXISTS integration_schema_sightings;
DROP TABLE IF EXISTS schema_sightings;

DELETE FROM background_watermarks WHERE pass = 'schemas' OR pass LIKE 'schema_slice:%';

-- One link per service and direction again: the most recently set one stays.
DELETE FROM service_schemas a USING service_schemas b
 WHERE a.organization_id = b.organization_id AND a.service_name = b.service_name AND a.direction = b.direction
   AND (a.updated_at, a.schema_id) < (b.updated_at, b.schema_id);
ALTER TABLE service_schemas DROP CONSTRAINT service_schemas_pkey;
ALTER TABLE service_schemas ADD PRIMARY KEY (organization_id, service_name, direction);

DROP INDEX IF EXISTS schemas_observed_name;
ALTER TABLE schemas
    DROP COLUMN IF EXISTS last_seen_at,
    DROP COLUMN IF EXISTS first_seen_at,
    DROP COLUMN IF EXISTS observed_name,
    DROP COLUMN IF EXISTS source_attribute,
    DROP COLUMN IF EXISTS origin;
