-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
DROP TABLE IF EXISTS integration_attribute_key_days;
DROP TABLE IF EXISTS service_attribute_key_days;
DELETE FROM background_watermarks WHERE pass LIKE 'attribute_keys:%';
