-- SPDX-License-Identifier: FSL-1.1-Apache-2.0

-- Merged twins stay merged; only the index goes back to 0017's plain one.
DROP INDEX IF EXISTS idx_users_email;
CREATE INDEX idx_users_email ON users (lower(email));
