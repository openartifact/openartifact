-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- A project's activity reads the newest audit entries of the project and of each
-- of its repositories: WHERE project_id = $1 ORDER BY created_at DESC, id LIMIT n
-- for the first part. This index returns them in order, like
-- idx_audit_logs_repository_created (migration 006) does for a repository. Its
-- leading column also serves the ON DELETE SET NULL foreign key, so it replaces
-- idx_audit_logs_project_id.
DROP INDEX CONCURRENTLY IF EXISTS public.idx_audit_logs_project_created;
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_audit_logs_project_created
    ON public.audit_logs (project_id, created_at DESC, id) WHERE project_id IS NOT NULL;

DROP INDEX CONCURRENTLY IF EXISTS public.idx_audit_logs_project_id;
