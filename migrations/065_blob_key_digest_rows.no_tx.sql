-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Points the blobs rows whose key cannot name an object at their object, which
-- is stored under the sha256. It commits every 1000 rows, so that uploads of the
-- same content wait briefly; running it again changes nothing.
DO $$
DECLARE
    blob record;
    changed integer := 0;
BEGIN
    FOR blob IN
        SELECT id FROM public.blobs
        WHERE (blob_key ~ '^[0-9a-f]{64}$') IS NOT TRUE AND sha256 ~ '^[0-9a-f]{64}$'
    LOOP
        UPDATE public.blobs SET blob_key = sha256 WHERE id = blob.id;
        changed := changed + 1;
        IF changed % 1000 = 0 THEN
            COMMIT;
        END IF;
    END LOOP;
END
$$;
