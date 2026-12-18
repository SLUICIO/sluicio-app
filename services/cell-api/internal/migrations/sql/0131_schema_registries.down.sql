-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
DROP INDEX IF EXISTS schemas_registry_version;
UPDATE schemas SET origin = 'manual' WHERE origin = 'registry';
ALTER TABLE schemas DROP CONSTRAINT schemas_origin_check;
ALTER TABLE schemas
    ADD CONSTRAINT schemas_origin_check CHECK (origin IN ('manual', 'discovered')),
    DROP COLUMN registry_id,
    DROP COLUMN registry_group,
    DROP COLUMN registry_schema,
    DROP COLUMN registry_format,
    DROP COLUMN registry_url,
    DROP COLUMN registry_default,
    DROP COLUMN registry_epoch,
    DROP COLUMN registry_modified_at,
    DROP COLUMN documentation_url,
    DROP COLUMN labels,
    DROP COLUMN removed_at;
DROP TABLE IF EXISTS schema_registries;
