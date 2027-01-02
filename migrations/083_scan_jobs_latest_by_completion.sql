-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- The latest job of an (artifact, scan type) was the one whose row was created
-- last, but a rescan reuses the row of its scanner: after a scan by a second
-- scanner, every later rescan by the first stayed superseded, and its findings
-- did not show. The latest job is now the one that finished last. A job that
-- failed, and one that never finished, counts only when there is no other: it
-- says nothing about the artifact and must not hide what another scanner found.
SET LOCAL lock_timeout = '5s';

COMMENT ON COLUMN public.scan_jobs.is_latest IS 'True for the job of its (artifact_ref_id, scan_type) that finished last (failed last, then completed_at DESC NULLS LAST, created_at DESC, id); kept by the scan_jobs_latest triggers.';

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
    FROM (
        SELECT id FROM public.scan_jobs
        WHERE artifact_ref_id = ref AND scan_type = typ
        ORDER BY (status = 'failed'), completed_at DESC NULLS LAST, created_at DESC, id
        LIMIT 1
    ) w
    WHERE j.artifact_ref_id = ref AND j.scan_type = typ AND j.is_latest IS DISTINCT FROM (j.id = w.id);

    RETURN NULL;
END
$$;

-- The end of a rescan. Its start keeps completed_at, so the job keeps its place
-- while it runs. The election writes is_latest only and does not fire this again.
CREATE TRIGGER scan_jobs_latest_finished AFTER UPDATE OF completed_at ON public.scan_jobs
    FOR EACH ROW WHEN (old.completed_at IS DISTINCT FROM new.completed_at)
    EXECUTE FUNCTION public.scan_jobs_elect_latest();

-- Only artifacts scanned by more than one scanner can have a wrong flag. The
-- figures of their repositories are recomputed.
WITH ranked AS (
    SELECT id, row_number() OVER (PARTITION BY artifact_ref_id, scan_type
        ORDER BY (status = 'failed'), completed_at DESC NULLS LAST, created_at DESC, id) = 1 AS latest
    FROM public.scan_jobs
    WHERE (artifact_ref_id, scan_type) IN (
        SELECT artifact_ref_id, scan_type FROM public.scan_jobs GROUP BY artifact_ref_id, scan_type HAVING count(*) > 1)
), elected AS (
    UPDATE public.scan_jobs sj SET is_latest = ranked.latest
    FROM ranked
    WHERE ranked.id = sj.id AND sj.is_latest IS DISTINCT FROM ranked.latest
    RETURNING sj.artifact_ref_id
)
INSERT INTO public.repo_stats_dirty (repository_id)
SELECT DISTINCT ref.repository_id FROM elected JOIN public.artifact_refs ref ON ref.id = elected.artifact_ref_id;
