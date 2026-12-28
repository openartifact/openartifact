-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- What the cleanup criterion keep_downloaded_since_days needs.
--
-- download_tracking: since when downloads of a format are recorded. A version
-- never counts as unused for longer than recording has run, so a fresh upgrade
-- cannot look like "nothing was ever downloaded". A format that starts counting
-- later adds its row in the migration of that release; without a row cleanup
-- treats recording as starting now and selects nothing.
SET LOCAL lock_timeout = '5s';

CREATE TABLE public.download_tracking (
    format     text PRIMARY KEY,
    started_at timestamptz NOT NULL
);

COMMENT ON TABLE public.download_tracking IS 'Per format, the time since which downloads are recorded';

-- Already counted: package_files.last_downloaded_at is written since migration 040.
INSERT INTO public.download_tracking (format, started_at)
SELECT f, COALESCE((SELECT applied_at FROM schema_migrations WHERE version = '040_package_files_last_downloaded.sql'), now())
FROM unnest(ARRAY['apk', 'cargo', 'conda', 'gitlfs', 'nix', 'nuget', 'pypi', 'terraform']) AS f;

-- Counted from this upgrade on.
INSERT INTO public.download_tracking (format, started_at)
SELECT f, now() FROM unnest(ARRAY['docker', 'maven', 'npm']) AS f;

-- Docker has no package_files rows: the latest pull of a tag name or of a
-- manifest digest of an image, written by the batched download counter. Kept
-- apart from docker_tags and docker_manifests so a pull touches neither their
-- updated_at, the recovery journal nor federation.
CREATE TABLE public.docker_downloads (
    repository_id      uuid NOT NULL REFERENCES public.repositories(id) ON DELETE CASCADE,
    image              text NOT NULL,
    reference          text NOT NULL,
    last_downloaded_at timestamptz NOT NULL,
    PRIMARY KEY (repository_id, image, reference)
);

COMMENT ON TABLE public.docker_downloads IS 'Latest manifest pull per tag name or digest (reference) of a docker image';
