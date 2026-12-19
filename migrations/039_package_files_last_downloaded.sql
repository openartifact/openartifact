-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- package_files.last_downloaded_at: when the file was last downloaded. The
-- batched download counter (internal/database/download_counts.go) writes it in
-- the same UPDATE as download_count, so a download still costs no write of its
-- own. NULL: never downloaded since the column exists (earlier downloads are
-- not recoverable).
--
-- Like download_count it is volatile: a flush that changes only the counter
-- columns must not bump updated_at, queue a recovery journal sidecar or emit a
-- federation event, so the three triggers that treat download_count that way
-- learn the new column too.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.package_files ADD COLUMN last_downloaded_at timestamptz;

COMMENT ON COLUMN public.package_files.last_downloaded_at IS 'Latest counted download of the file, written with download_count; NULL when never downloaded';

DROP TRIGGER update_package_files_updated_at ON public.package_files;
-- A download-count or checksum-only update does not bump updated_at.
CREATE TRIGGER update_package_files_updated_at BEFORE UPDATE ON public.package_files
    FOR EACH ROW WHEN (old.checksums IS NOT DISTINCT FROM new.checksums
                       AND old.download_count IS NOT DISTINCT FROM new.download_count
                       AND old.last_downloaded_at IS NOT DISTINCT FROM new.last_downloaded_at)
    EXECUTE FUNCTION public.update_updated_at_column();

CREATE OR REPLACE FUNCTION public.recovery_trg_package_files() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP = 'UPDATE'
       AND OLD.download_count IS DISTINCT FROM NEW.download_count
       AND to_jsonb(OLD) - 'download_count' - 'last_downloaded_at' - 'updated_at'
           = to_jsonb(NEW) - 'download_count' - 'last_downloaded_at' - 'updated_at' THEN
        RETURN NULL;
    END IF;

    IF NOT (SELECT enabled FROM recovery_state) THEN
        RETURN NULL;
    END IF;

    IF TG_OP = 'DELETE' THEN
        PERFORM recovery_mark(TG_TABLE_NAME, OLD.id::text);
    ELSE
        PERFORM recovery_mark(TG_TABLE_NAME, NEW.id::text);

        IF TG_OP = 'UPDATE' AND OLD.id IS DISTINCT FROM NEW.id THEN
            PERFORM recovery_mark(TG_TABLE_NAME, OLD.id::text);
        END IF;
    END IF;

    RETURN NULL;
END
$$;

CREATE OR REPLACE FUNCTION public.federation_trg_package_files() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    o jsonb;
    n jsonb;
    v_repo uuid;
BEGIN
    IF TG_OP = 'DELETE' THEN v_repo := OLD.repository_id; ELSE v_repo := NEW.repository_id; END IF;

    IF NOT ((TG_OP <> 'INSERT' AND OLD.unit_key IS NOT NULL) OR (TG_OP <> 'DELETE' AND NEW.unit_key IS NOT NULL))
       OR NOT federation_active(v_repo) THEN
        RETURN NULL;
    END IF;

    IF TG_OP <> 'INSERT' THEN o := to_jsonb(OLD); END IF;
    IF TG_OP <> 'DELETE' THEN n := to_jsonb(NEW); END IF;

    PERFORM federation_capture(v_repo, TG_OP, 'artifact',
        CASE WHEN o IS NULL THEN NULL ELSE OLD.unit_key END,
        CASE WHEN n IS NULL THEN NULL ELSE NEW.unit_key END,
        o, n,
        CASE WHEN o IS NULL THEN NULL ELSE federation_blob_sha(OLD.blob_id) END,
        CASE WHEN n IS NULL THEN NULL ELSE federation_blob_sha(NEW.blob_id) END,
        '{updated_at,deleted_at,deleted_by,download_count,last_downloaded_at}'::text[]);

    RETURN NULL;
END
$$;
