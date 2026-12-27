-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Which artifacts a repository pushes to Dependency-Track automatically. NULL
-- and '' inherit the global setting, so existing overrides filter nothing new.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.repository_dependency_track
    ADD COLUMN releases_only boolean,
    ADD COLUMN name_pattern text NOT NULL DEFAULT '',
    ADD COLUMN version_pattern text NOT NULL DEFAULT '';
