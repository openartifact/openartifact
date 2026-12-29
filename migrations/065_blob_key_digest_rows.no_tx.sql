-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Points the blobs rows that name another key at their object, which is stored
-- under the sha256. Outside a transaction so that only the changed rows are
-- locked while the table is scanned; running it again changes nothing.
UPDATE public.blobs SET blob_key = sha256
    WHERE blob_key IS DISTINCT FROM sha256 AND sha256 ~ '^[0-9a-f]{64}$';
