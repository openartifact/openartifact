-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- What the cleanup criterion keep_downloaded_since_days needs.
--
-- arrived_at: when the row's content arrived on this server. created_at cannot
-- say that: an import and federation replication keep the origin's time. The
-- database stamps it, on insert and when the content changes, so no writer
-- (upload, import, replication, promotion, restore, rebuild) can backdate it.
-- Rows already here count as arriving with this migration.
--
-- download_tracking: since when downloads of a format are recorded. A restore or
-- rebuild moves it forward, since downloads made after its source are unknown. A
-- format that starts recording later adds its row in the migration of that
-- release; without a row cleanup treats recording as starting now and selects
-- nothing.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.package_files ADD COLUMN arrived_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE public.docker_tags ADD COLUMN arrived_at timestamptz NOT NULL DEFAULT now();

COMMENT ON COLUMN public.package_files.arrived_at IS 'When the file content arrived on this server, stamped by trigger';
COMMENT ON COLUMN public.docker_tags.arrived_at IS 'When the tag got its manifest on this server, stamped by trigger';

CREATE FUNCTION public.stamp_arrived_at() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    NEW.arrived_at := now();
    RETURN NEW;
END;
$$;

CREATE TRIGGER package_files_arrived BEFORE INSERT ON public.package_files
    FOR EACH ROW EXECUTE FUNCTION public.stamp_arrived_at();
CREATE TRIGGER package_files_arrived_content BEFORE UPDATE OF blob_id ON public.package_files
    FOR EACH ROW WHEN (OLD.blob_id IS DISTINCT FROM NEW.blob_id) EXECUTE FUNCTION public.stamp_arrived_at();
CREATE TRIGGER docker_tags_arrived BEFORE INSERT ON public.docker_tags
    FOR EACH ROW EXECUTE FUNCTION public.stamp_arrived_at();
CREATE TRIGGER docker_tags_arrived_content BEFORE UPDATE OF manifest_digest ON public.docker_tags
    FOR EACH ROW WHEN (OLD.manifest_digest IS DISTINCT FROM NEW.manifest_digest) EXECUTE FUNCTION public.stamp_arrived_at();

CREATE TABLE public.download_tracking (
    format     text PRIMARY KEY,
    started_at timestamptz NOT NULL
);

COMMENT ON TABLE public.download_tracking IS 'Per format, the time since which downloads are recorded';

INSERT INTO public.download_tracking (format, started_at)
SELECT f, now()
FROM unnest(ARRAY['apk', 'cargo', 'conda', 'docker', 'gitlfs', 'maven', 'nix', 'npm', 'nuget', 'pypi', 'terraform']) AS f;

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
