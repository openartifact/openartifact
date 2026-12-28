-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Indexes of migration 058 on the tables of the recorded poms.

-- The poms of a package version: parent lookups and walks down the dependencies.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_package_dependency_sources_coordinates
    ON public.package_dependency_sources (dependent_name, dependent_version);

-- The dependents of a package in every repository.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_package_dependencies_name
    ON public.package_dependencies (dependency_name, resolved_version);

-- The work of the pom dependencies worker.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_package_dependency_sources_stale
    ON public.package_dependency_sources (id) WHERE revision <> resolved_revision;

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_package_dependency_sources_unannounced
    ON public.package_dependency_sources (id) WHERE NOT announced;

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_package_dependency_sources_refs
    ON public.package_dependency_sources USING gin (refs);
