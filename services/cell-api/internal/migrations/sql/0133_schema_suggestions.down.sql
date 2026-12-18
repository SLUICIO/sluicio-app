-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
DELETE FROM proposals WHERE proposed_by_kind = 'cell';
ALTER TABLE proposals DROP CONSTRAINT proposals_proposed_by_kind_check;
ALTER TABLE proposals ADD CONSTRAINT proposals_proposed_by_kind_check
    CHECK (proposed_by_kind IN ('service_account', 'user'));
DROP TABLE schema_registry_messages;
