-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Project tokens whose role is above what their creator holds in the project
-- are revoked, with their service accounts, as every later rights change does.
WITH held AS (
    SELECT p.id AS project_id, p.owner_id AS user_id, 4 AS r
    FROM projects p WHERE p.owner_id IS NOT NULL
    UNION ALL
    SELECT pm.project_id, pm.user_id,
           CASE pm.role WHEN 'viewer' THEN 1 WHEN 'developer' THEN 2 WHEN 'maintainer' THEN 3 WHEN 'owner' THEN 4 ELSE 0 END
    FROM project_members pm
    UNION ALL
    SELECT pg.project_id, ug.user_id,
           CASE pg.role WHEN 'viewer' THEN 1 WHEN 'developer' THEN 2 WHEN 'maintainer' THEN 3 WHEN 'owner' THEN 4 ELSE 0 END
    FROM project_groups pg JOIN auth_user_groups ug ON ug.group_id = pg.group_id
    UNION ALL
    SELECT p.id, a.user_id, 4
    FROM projects p
    CROSS JOIN (
        SELECT pa.principal_id AS user_id
        FROM permission_assignments pa JOIN permission_targets pt ON pt.id = pa.permission_target_id
        WHERE pa.principal_type = 'user' AND 'manage' = ANY(pt.actions)
          AND pt.repository_filter IN ('.*', '*') AND pt.path_pattern IN ('.*', '*')
        UNION
        SELECT ug.user_id
        FROM permission_assignments pa
        JOIN permission_targets pt ON pt.id = pa.permission_target_id
        JOIN auth_user_groups ug ON ug.group_id = pa.principal_id
        WHERE pa.principal_type = 'group' AND 'manage' = ANY(pt.actions)
          AND pt.repository_filter IN ('.*', '*') AND pt.path_pattern IN ('.*', '*')
    ) a
), revoked AS (
    UPDATE auth_tokens t SET revoked_at = now()
    WHERE t.project_id IS NOT NULL AND t.revoked_at IS NULL AND t.created_by IS NOT NULL
      AND CASE t.project_role WHEN 'viewer' THEN 1 WHEN 'developer' THEN 2 WHEN 'maintainer' THEN 3 WHEN 'owner' THEN 4 ELSE 0 END
          > COALESCE((SELECT max(h.r) FROM held h WHERE h.project_id = t.project_id AND h.user_id = t.created_by), 0)
    RETURNING user_id)
UPDATE auth_users SET disabled = true WHERE id IN (SELECT user_id FROM revoked) AND kind = 'service';

-- Secret findings keep no line hint that may quote the scanned text. Only the
-- rows with findings are rewritten.
UPDATE secret_results sr
SET findings = (
    SELECT jsonb_agg(f.value || '{"line_hint": ""}'::jsonb ORDER BY f.ord)
    FROM jsonb_array_elements(sr.findings) WITH ORDINALITY AS f(value, ord)
)
WHERE sr.finding_count > 0
  AND jsonb_typeof(sr.findings) = 'array'
  AND jsonb_path_exists(sr.findings, '$[*] ? (@.line_hint != "")');
