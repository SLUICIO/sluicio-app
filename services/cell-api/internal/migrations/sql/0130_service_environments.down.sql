-- SPDX-License-Identifier: FSL-1.1-Apache-2.0

DROP TABLE IF EXISTS service_environments;

DELETE FROM background_watermarks WHERE pass LIKE 'environments:%';
