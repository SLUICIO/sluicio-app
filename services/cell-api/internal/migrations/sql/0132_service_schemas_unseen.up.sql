-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- A schema set by hand on a service no longer needs the service to have
-- been seen. Configuration transfer brings these links to an instance whose
-- services have not sent anything yet, and the reference to the catalog
-- refused the whole import. A service's description, tags and links were
-- never tied to the catalog, for the same reason.
ALTER TABLE service_schemas DROP CONSTRAINT service_schemas_organization_id_service_name_fkey;
