-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- The latest-scan election serialises on the artifact_refs row instead of an
-- advisory lock per (artifact, scan type). A row lock is stored in the row, not
-- in the server's shared lock table, so a statement that adds or removes any
-- number of jobs (deleting a repository cascades to all of them) stays within
-- max_locks_per_transaction. A second writer of the same artifact waits for the
-- first's commit and then elects over a statement snapshot that sees it. When
-- the artifact itself is being deleted there is nothing left to elect.
CREATE OR REPLACE FUNCTION public.scan_jobs_elect_latest() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    ref uuid := COALESCE(NEW.artifact_ref_id, OLD.artifact_ref_id);
    typ text := COALESCE(NEW.scan_type, OLD.scan_type);
BEGIN
    PERFORM 1 FROM public.artifact_refs WHERE id = ref FOR NO KEY UPDATE;
    IF NOT FOUND THEN
        RETURN NULL;
    END IF;

    UPDATE public.scan_jobs j SET is_latest = (j.id = w.id)
    FROM (SELECT id FROM public.scan_jobs WHERE artifact_ref_id = ref AND scan_type = typ ORDER BY created_at DESC, id LIMIT 1) w
    WHERE j.artifact_ref_id = ref AND j.scan_type = typ AND j.is_latest IS DISTINCT FROM (j.id = w.id);

    RETURN NULL;
END
$$;
