-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Robot accounts, team groups and permission targets of the Quay-compatible API
-- go with their repository. Remove the ones left without a Quay record. Only
-- objects that carry both the name and the shape the API gives them qualify.
SET LOCAL lock_timeout = '10s';

DELETE FROM public.permission_targets pt
WHERE pt.name ~ '^quay-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}-(read|write)$'
  AND NOT EXISTS (SELECT 1 FROM public.quay_repositories q WHERE q.read_target_id = pt.id OR q.write_target_id = pt.id);

WITH orphans AS (
    DELETE FROM public.auth_users u
    WHERE u.kind = 'service_account'
      AND u.username ~ '^quay-robot-[0-9a-f]{12}$'
      AND u.full_name LIKE 'Quay robot account %'
      AND NOT EXISTS (SELECT 1 FROM public.quay_robots r WHERE r.user_id = u.id)
    RETURNING u.id
)
DELETE FROM public.permission_assignments
WHERE principal_type = 'user' AND principal_id IN (SELECT id FROM orphans);

WITH orphans AS (
    DELETE FROM public.auth_groups g
    WHERE g.name ~ '^quay-team-[0-9a-f]{12}$'
      AND g.description LIKE 'Quay team %'
      AND NOT EXISTS (SELECT 1 FROM public.quay_teams t WHERE t.group_id = g.id)
    RETURNING g.id
)
DELETE FROM public.permission_assignments
WHERE principal_type = 'group' AND principal_id IN (SELECT id FROM orphans);
