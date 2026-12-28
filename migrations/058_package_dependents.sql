-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Transitive and cross-repository dependents of Maven packages (on top of the
-- direct edges of migration 041):
--   * each pom that was read keeps its model (parent, properties,
--     dependencyManagement, declarations), so that it can be resolved against the
--     parents and BOMs stored on this server, and resolved again when one of them
--     arrives or changes;
--   * maven_pulled_in holds what hosted packages pull in, precomputed for the
--     findings inbox.
-- Rows written before have parser = 1 and are read again by the pom dependencies
-- worker. Everything here is derived from the stored poms. The indexes are built
-- by migration 059.
SET LOCAL lock_timeout = '5s';

ALTER TABLE public.package_dependency_sources
    ADD COLUMN parser            integer NOT NULL DEFAULT 1,
    ADD COLUMN model             jsonb,
    ADD COLUMN refs              text[]  NOT NULL DEFAULT '{}',
    ADD COLUMN found_refs        text[]  NOT NULL DEFAULT '{}',
    ADD COLUMN revision          bigint  NOT NULL DEFAULT 1,
    ADD COLUMN resolved_revision bigint  NOT NULL DEFAULT 1,
    ADD COLUMN announced         boolean NOT NULL DEFAULT true;

COMMENT ON COLUMN public.package_dependency_sources.parser IS 'Version of the pom reader that wrote the row; a row of an older version is read again.';
COMMENT ON COLUMN public.package_dependency_sources.refs IS 'group:artifact:version of the parents and imported BOMs the resolution of this pom looks for, found or not.';
COMMENT ON COLUMN public.package_dependency_sources.found_refs IS 'The refs whose pom the last resolution found; it is redone when one disappears or comes back.';
COMMENT ON COLUMN public.package_dependency_sources.revision IS 'Raised when the edges must be resolved again; resolved_revision is the one they were resolved at.';
COMMENT ON COLUMN public.package_dependency_sources.announced IS 'False until the poms that refer to this one (refs) were marked to be resolved again.';

ALTER TABLE public.package_dependencies
    ADD COLUMN resolved_version text    NOT NULL DEFAULT '',
    ADD COLUMN optional         boolean NOT NULL DEFAULT false,
    ADD COLUMN via              uuid[]  NOT NULL DEFAULT '{}',
    ADD COLUMN own              boolean NOT NULL DEFAULT true,
    ADD COLUMN own_declared     text    NOT NULL DEFAULT '',
    ADD COLUMN own_scope        text    NOT NULL DEFAULT 'compile',
    ADD COLUMN own_optional     boolean NOT NULL DEFAULT false;

COMMENT ON COLUMN public.package_dependencies.resolved_version IS 'The exact version declared, after properties, parents and BOMs stored here; empty when unresolved (a range, or a missing pom).';
COMMENT ON COLUMN public.package_dependencies.via IS 'Repositories other than the pom''s own whose poms this row was derived from; a caller who cannot read all of them sees only the own_* values.';
COMMENT ON COLUMN public.package_dependencies.own IS 'The pom declares the dependency itself, resolvable without any other pom.';

-- The dependencies of a pom as a reader may see them: as resolved, which needs
-- the repositories in needs, and, where resolving used another repository but
-- the pom alone already states the version, as the pom states it.
CREATE VIEW public.maven_dependency_edges AS
SELECT e.source_id, e.dependency_name, e.resolved_version AS version, e.scope, e.optional, e.via AS needs
FROM public.package_dependencies e
UNION ALL
SELECT e.source_id, e.dependency_name, e.own_declared, e.own_scope, e.own_optional, '{}'::uuid[]
FROM public.package_dependencies e
WHERE e.own AND e.via <> '{}' AND e.own_declared <> '' AND e.own_declared !~ '[][(),]';

-- The poms that count: of a live file or cache entry of a live repository.
CREATE VIEW public.maven_dependency_sources AS
SELECT s.id, s.repository_id, r.name AS repository_name, r.repo_type AS repository_type,
       s.dependent_name, s.dependent_version, s.incomplete, s.scanned_at,
       COALESCE(s.file_id, s.cache_entry_id) AS row_id, COALESCE(c.cache_key, '') AS cache_key,
       s.model, s.parser
FROM public.package_dependency_sources s
JOIN public.repositories r ON r.id = s.repository_id AND r.deleted_at IS NULL
LEFT JOIN public.package_files f ON f.id = s.file_id
LEFT JOIN public.package_versions v ON v.id = f.version_id
LEFT JOIN public.proxy_cache_entries c ON c.id = s.cache_entry_id
WHERE (f.id IS NOT NULL AND f.deleted_at IS NULL AND v.deleted_at IS NULL)
   OR (c.id IS NOT NULL AND c.status_code = 200 AND c.blob_key IS NOT NULL);

-- What the poms of hosted repositories pull in: one row per package version
-- reached (version '' when a link names none), per set of repositories the chain
-- reads, with one example of a hosted package that starts such a chain. A caller
-- sees a row only if they can read every repository in repos.
CREATE TABLE public.maven_pulled_in (
    dependency_name  text    NOT NULL,
    version          text    NOT NULL,
    exact            boolean NOT NULL,
    repos            uuid[]  NOT NULL,
    root_repository_id uuid  NOT NULL,
    root_name        text    NOT NULL,
    root_version     text    NOT NULL,
    root_scope       text    NOT NULL,
    root_optional    boolean NOT NULL,
    PRIMARY KEY (dependency_name, version, exact, repos)
);

-- Work table of the rebuild of maven_pulled_in; empty between rebuilds.
CREATE UNLOGGED TABLE public.maven_pulled_in_build (
    dependency_name    text    NOT NULL,
    version            text    NOT NULL,
    exact              boolean NOT NULL,
    repos              uuid[]  NOT NULL,
    root_repository_id uuid    NOT NULL,
    root_name          text    NOT NULL,
    root_version       text    NOT NULL,
    root_scope         text    NOT NULL,
    root_optional      boolean NOT NULL,
    depth              integer NOT NULL,
    PRIMARY KEY (dependency_name, version, exact, repos)
);

CREATE INDEX idx_maven_pulled_in_build_depth ON public.maven_pulled_in_build (depth);

-- "group:artifact@version" of a finding of a maven repository. A finding recorded
-- against a listing row id takes the coordinates of that file or cache entry;
-- one recorded against a cached path those of the path. The inbox calls it once
-- per finding, so it is PL/pgSQL: its statements are planned once per session.
CREATE FUNCTION public.maven_finding_coordinates(repo uuid, artifact text, package_name text, package_version text)
RETURNS text
LANGUAGE plpgsql STABLE
AS $$
DECLARE
    row_id      uuid;
    coordinates text;
    path        text := artifact;
    parts       text[];
BEGIN
    IF package_name <> artifact THEN
        RETURN package_name || '@' || package_version;
    END IF;

    IF artifact ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN
        row_id := artifact::uuid;

        SELECT p.name || '@' || v.version INTO coordinates
        FROM public.package_files f
        JOIN public.package_versions v ON v.id = f.version_id
        JOIN public.packages p ON p.id = v.package_id
        WHERE f.id = row_id AND f.repository_id = repo;

        IF coordinates IS NOT NULL THEN
            RETURN coordinates;
        END IF;

        SELECT c.cache_key INTO path
        FROM public.proxy_cache_entries c
        WHERE c.id = row_id AND c.repository_id = repo;
    END IF;

    parts := regexp_match(path, '^(.+)/([^/]+)/([^/]+)/[^/]+$');

    RETURN COALESCE(replace(parts[1], '/', '.') || ':' || parts[2] || '@' || parts[3], package_name || '@' || package_version);
END
$$;
