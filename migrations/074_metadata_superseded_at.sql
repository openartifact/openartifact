-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- When a generated index file was replaced by one with another name (rpm:
-- repodata/<checksum>-primary.xml.gz). The file is kept for a while, because
-- clients and caches may still hold the repomd.xml that names it. NULL: current.
ALTER TABLE repository_metadata ADD COLUMN IF NOT EXISTS superseded_at timestamptz;
