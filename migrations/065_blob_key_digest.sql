-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- blobs rows are shared by every repository and format, and their objects are
-- stored under the content's sha256, so blob_key is that digest. The trigger
-- holds this for every writer, including servers of an earlier release during a
-- rolling upgrade and rows loaded from recovery sidecars.
-- 065_blob_key_digest_rows.no_tx.sql repairs the rows stored before.
SET LOCAL lock_timeout = '5s';

CREATE FUNCTION public.blobs_blob_key_digest() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    NEW.blob_key := NEW.sha256;
    RETURN NEW;
END;
$$;

CREATE TRIGGER blob_key_digest BEFORE INSERT OR UPDATE OF sha256, blob_key ON public.blobs
    FOR EACH ROW WHEN (NEW.blob_key IS DISTINCT FROM NEW.sha256)
    EXECUTE FUNCTION public.blobs_blob_key_digest();
