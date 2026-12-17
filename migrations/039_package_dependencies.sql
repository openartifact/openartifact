-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Reverse dependencies of Maven packages: which stored or cached poms declare a
-- dependency on a package. Two tables:
--   * package_dependency_sources: one row per pom that was read (a hosted file,
--     or the cache entry of a proxy repository), with the package and version it
--     describes and the sha256 it was read at. A pom without dependencies has a
--     row too, which is how the backfill tells "read" from "not read yet";
--   * package_dependencies: the direct dependencies the pom declares (the edges),
--     indexed by dependency name for the reverse lookup.
-- Both are derived from the stored poms and rebuilt by the backfill worker; they
-- are not journaled for disaster recovery. A source goes with its file or cache
-- entry (ON DELETE CASCADE), and its edges with the source.
SET LOCAL lock_timeout = '5s';

CREATE TABLE public.package_dependency_sources (
    id                uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    repository_id     uuid        NOT NULL REFERENCES public.repositories (id) ON DELETE CASCADE,
    file_id           uuid        REFERENCES public.package_files (id) ON DELETE CASCADE,
    cache_entry_id    uuid        REFERENCES public.proxy_cache_entries (id) ON DELETE CASCADE,
    dependent_name    text        NOT NULL,
    dependent_version text        NOT NULL,
    pom_sha256        text        NOT NULL,
    incomplete        boolean     NOT NULL DEFAULT false,
    scanned_at        timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT package_dependency_sources_one_origin CHECK (num_nonnulls(file_id, cache_entry_id) = 1)
);

COMMENT ON TABLE public.package_dependency_sources IS 'A pom read for its declared dependencies: a hosted package file or a proxy cache entry, with the package version it describes.';
COMMENT ON COLUMN public.package_dependency_sources.dependent_name IS 'group:artifact of the package the pom describes.';
COMMENT ON COLUMN public.package_dependency_sources.pom_sha256 IS 'sha256 of the pom that was read; an unchanged pom is not read again, a pom whose content differs is read again.';
COMMENT ON COLUMN public.package_dependency_sources.incomplete IS 'The pom could not be read completely (malformed, or its references or dependencies exceeded a limit): its edges are none or a part.';

CREATE UNIQUE INDEX idx_package_dependency_sources_file ON public.package_dependency_sources (file_id) WHERE file_id IS NOT NULL;
CREATE UNIQUE INDEX idx_package_dependency_sources_cache_entry ON public.package_dependency_sources (cache_entry_id) WHERE cache_entry_id IS NOT NULL;
CREATE INDEX idx_package_dependency_sources_repository ON public.package_dependency_sources (repository_id);
CREATE INDEX idx_package_dependency_sources_incomplete ON public.package_dependency_sources (repository_id) WHERE incomplete;

CREATE TABLE public.package_dependencies (
    source_id        uuid NOT NULL REFERENCES public.package_dependency_sources (id) ON DELETE CASCADE,
    repository_id    uuid NOT NULL REFERENCES public.repositories (id) ON DELETE CASCADE,
    dependency_name  text NOT NULL,
    declared_version text NOT NULL DEFAULT '',
    scope            text NOT NULL DEFAULT 'compile',
    PRIMARY KEY (source_id, dependency_name, scope)
);

COMMENT ON TABLE public.package_dependencies IS 'Direct dependencies a pom declares, as written in the pom (properties of the same pom substituted); dependencyManagement entries are not dependencies.';
COMMENT ON COLUMN public.package_dependencies.dependency_name IS 'group:artifact of the dependency.';
COMMENT ON COLUMN public.package_dependencies.declared_version IS 'The declared version or version range; empty when the pom names none that could be resolved from itself.';

CREATE INDEX idx_package_dependencies_reverse ON public.package_dependencies (repository_id, dependency_name, declared_version);
