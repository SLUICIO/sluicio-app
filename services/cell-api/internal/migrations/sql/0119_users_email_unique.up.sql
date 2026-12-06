-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- One account per email address, for real this time.
--
-- 0066 meant to make users.email unique and never did. 0017 had already
-- created a plain index under the same name, idx_users_email, so 0066's
-- CREATE UNIQUE INDEX IF NOT EXISTS found the name taken and did
-- nothing. Its dedupe ran once and the hole stayed open: two concurrent
-- "add member" requests for one address still mint two users.
--
-- Twins are not harmless. Sign-in resolves the address to whichever row
-- Postgres returns first, while a team membership or a share sits on
-- the row it was granted to, so a person can be attached to a team and
-- see nothing, or lose access the next time the planner picks the other
-- row.
--
-- 0066 deleted the later twins outright. A twin can now carry months of
-- real grants, so they are merged instead: the account kept is the one
-- the person actually signs in as (most recent sign-in, then the oldest
-- row), and it receives the union of every twin's access, at the highest
-- role any of them held, as access grants union everywhere else. What
-- a twin owns moves to it too. Sessions, MFA enrolment, password reset
-- tokens and preferences of the twins go with them: they belong to an
-- account nobody will sign in as again. The audit log is left alone; its
-- rows are hash-chained and carry the actor's email as written.
CREATE TEMP TABLE user_twins ON COMMIT DROP AS
SELECT id AS twin, keeper
FROM (
    SELECT id,
           first_value(id) OVER (
               PARTITION BY lower(email)
               ORDER BY last_login_at DESC NULLS LAST, created_at, id
           ) AS keeper
    FROM users
) u
WHERE id <> keeper;

INSERT INTO org_members (user_id, org_id, role, joined_at)
SELECT DISTINCT ON (t.keeper, m.org_id) t.keeper, m.org_id, m.role, m.joined_at
FROM org_members m
JOIN user_twins t ON t.twin = m.user_id
ORDER BY t.keeper, m.org_id,
         CASE m.role WHEN 'admin' THEN 3 WHEN 'editor' THEN 2 ELSE 1 END DESC
ON CONFLICT (user_id, org_id) DO UPDATE SET role = EXCLUDED.role
WHERE CASE EXCLUDED.role WHEN 'admin' THEN 3 WHEN 'editor' THEN 2 ELSE 1 END
    > CASE org_members.role WHEN 'admin' THEN 3 WHEN 'editor' THEN 2 ELSE 1 END;

INSERT INTO group_members (user_id, group_id, role, joined_at)
SELECT DISTINCT ON (t.keeper, m.group_id) t.keeper, m.group_id, m.role, m.joined_at
FROM group_members m
JOIN user_twins t ON t.twin = m.user_id
ORDER BY t.keeper, m.group_id,
         CASE m.role WHEN 'admin' THEN 3 WHEN 'editor' THEN 2 ELSE 1 END DESC
ON CONFLICT (user_id, group_id) DO UPDATE SET role = EXCLUDED.role
WHERE CASE EXCLUDED.role WHEN 'admin' THEN 3 WHEN 'editor' THEN 2 ELSE 1 END
    > CASE group_members.role WHEN 'admin' THEN 3 WHEN 'editor' THEN 2 ELSE 1 END;

-- Shares name their grantee without a foreign key, so they are moved by
-- hand and the twins' copies removed.
INSERT INTO resource_shares (org_id, resource_kind, resource_id, grantee_kind, grantee_id, created_by, created_at, grant_services)
SELECT DISTINCT ON (s.org_id, s.resource_kind, s.resource_id, t.keeper)
       s.org_id, s.resource_kind, s.resource_id, 'user', t.keeper, s.created_by, s.created_at, s.grant_services
FROM resource_shares s
JOIN user_twins t ON s.grantee_kind = 'user' AND s.grantee_id = t.twin
ORDER BY s.org_id, s.resource_kind, s.resource_id, t.keeper, s.grant_services DESC
ON CONFLICT (org_id, resource_kind, resource_id, grantee_kind, grantee_id)
DO UPDATE SET grant_services = resource_shares.grant_services OR EXCLUDED.grant_services;

DELETE FROM resource_shares s
USING user_twins t
WHERE s.grantee_kind = 'user' AND s.grantee_id = t.twin;

UPDATE users u SET is_operator = true
FROM user_twins t JOIN users twin ON twin.id = t.twin
WHERE u.id = t.keeper AND twin.is_operator;

-- Ownership and attribution. None of these columns is unique, so a
-- plain re-point cannot collide.
UPDATE api_tokens x SET owner_id = t.keeper FROM user_twins t WHERE x.owner_id = t.twin;
UPDATE dashboards x SET owner_user_id = t.keeper FROM user_twins t WHERE x.owner_user_id = t.twin;
UPDATE message_views x SET owner_user_id = t.keeper FROM user_twins t WHERE x.owner_user_id = t.twin;
UPDATE oidc_subjects x SET user_id = t.keeper FROM user_twins t WHERE x.user_id = t.twin;
UPDATE oauth_auth_codes x SET user_id = t.keeper FROM user_twins t WHERE x.user_id = t.twin;
UPDATE service_accounts x SET created_by = t.keeper FROM user_twins t WHERE x.created_by = t.twin;
UPDATE ingest_keys x SET created_by = t.keeper FROM user_twins t WHERE x.created_by = t.twin;
UPDATE resource_shares x SET created_by = t.keeper FROM user_twins t WHERE x.created_by = t.twin;
UPDATE announcements x SET created_by = t.keeper FROM user_twins t WHERE x.created_by = t.twin;
UPDATE maintenance_windows x SET created_by = t.keeper FROM user_twins t WHERE x.created_by = t.twin;
UPDATE maintenance_schedules x SET created_by = t.keeper FROM user_twins t WHERE x.created_by = t.twin;
UPDATE event_subscriptions x SET created_by = t.keeper FROM user_twins t WHERE x.created_by = t.twin;
UPDATE proposals x SET decided_by = t.keeper FROM user_twins t WHERE x.decided_by = t.twin;
UPDATE proposals x SET proposed_by_id = t.keeper FROM user_twins t WHERE x.proposed_by_id = t.twin;
UPDATE advisor_suggestions x SET decided_by = t.keeper FROM user_twins t WHERE x.decided_by = t.twin;
UPDATE alert_instances x SET suppressed_by = t.keeper FROM user_twins t WHERE x.suppressed_by = t.twin;
UPDATE service_error_acks x SET acknowledged_by = t.keeper FROM user_twins t WHERE x.acknowledged_by = t.twin;

DELETE FROM users u USING user_twins t WHERE u.id = t.twin;

-- Replace 0017's plain index rather than add a second one beside it.
DROP INDEX IF EXISTS idx_users_email;
CREATE UNIQUE INDEX idx_users_email ON users (lower(email));
