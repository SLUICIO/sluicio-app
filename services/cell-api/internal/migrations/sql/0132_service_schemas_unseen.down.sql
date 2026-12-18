-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
DELETE FROM service_schemas l
WHERE NOT EXISTS (SELECT 1 FROM services s WHERE s.organization_id = l.organization_id AND s.service_name = l.service_name);
ALTER TABLE service_schemas
    ADD CONSTRAINT service_schemas_organization_id_service_name_fkey
    FOREIGN KEY (organization_id, service_name) REFERENCES services(organization_id, service_name) ON DELETE CASCADE;
