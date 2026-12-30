-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- blobs rows are shared by every repository and format, and their objects are
-- stored under the content's sha256, so a blob_key that cannot name an object
-- (it is not 64 hex digits) becomes that digest. Another 64-digit key is kept: a
-- filesystem store may hold an old object under it. The trigger holds this for
-- every writer, including servers of an earlier release during a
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
    FOR EACH ROW WHEN ((NEW.blob_key ~ '^[0-9a-f]{64}$') IS NOT TRUE)
    EXECUTE FUNCTION public.blobs_blob_key_digest();
