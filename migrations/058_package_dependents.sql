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
    ADD COLUMN refs_state        text    NOT NULL DEFAULT '',
    ADD COLUMN revision          bigint  NOT NULL DEFAULT 1,
    ADD COLUMN resolved_revision bigint  NOT NULL DEFAULT 1,
    ADD COLUMN announced         boolean NOT NULL DEFAULT true;

COMMENT ON COLUMN public.package_dependency_sources.parser IS 'Version of the pom reader that wrote the row; a row of an older version is read again.';
COMMENT ON COLUMN public.package_dependency_sources.refs IS 'group:artifact:version of the parents and imported BOMs the resolution of this pom looks for, found or not.';
COMMENT ON COLUMN public.package_dependency_sources.refs_state IS 'maven_refs_state of refs at the last resolution; it is redone when another pom is selected for one of them.';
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

-- The dependencies of a pom as readers may see them: as resolved, which needs
-- the repositories in needs, and, where resolving used another repository, as
-- the pom alone states them. unless_repos is set when the two differ: the pom's
-- own statement holds only for a reader who cannot read all of them.
CREATE VIEW public.maven_dependency_edges AS
SELECT e.source_id, e.dependency_name, e.resolved_version AS version, e.scope, e.optional, e.via AS needs,
       '{}'::uuid[] AS unless_repos
FROM public.package_dependencies e
UNION ALL
SELECT e.source_id, e.dependency_name, o.version, e.own_scope, e.own_optional, '{}'::uuid[],
       CASE WHEN o.version = e.resolved_version AND e.own_scope = e.scope AND e.own_optional = e.optional
            THEN '{}'::uuid[] ELSE e.via END
FROM public.package_dependencies e
CROSS JOIN LATERAL (SELECT CASE WHEN e.own_declared !~ '[][(),]' THEN e.own_declared ELSE '' END AS version) AS o
WHERE e.own AND e.via <> '{}';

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

-- The source whose pom stands for a package version in each repository that
-- has it: of a snapshot the newest build.
CREATE VIEW public.maven_pom_choices AS
SELECT DISTINCT ON (s.dependent_name, s.dependent_version, s.repository_id)
       s.dependent_name, s.dependent_version, s.repository_id, s.id, p.pom_sha256
FROM public.maven_dependency_sources s
JOIN public.package_dependency_sources p ON p.id = s.id
LEFT JOIN public.maven_files m ON m.id = s.row_id
WHERE s.model IS NOT NULL
ORDER BY s.dependent_name, s.dependent_version, s.repository_id,
         m.snapshot_timestamp DESC NULLS LAST, m.snapshot_build_number DESC NULLS LAST, s.cache_key DESC, s.id;

-- The source whose pom stands for a package version: of the preferred
-- repository when it has one, else of the first that has it.
CREATE FUNCTION public.maven_pom_source(p_name text, p_version text, p_preferred uuid)
RETURNS uuid
LANGUAGE sql STABLE
AS $$
    SELECT c.id
    FROM public.maven_pom_choices c
    WHERE c.dependent_name = p_name AND c.dependent_version = p_version
    ORDER BY (c.repository_id = p_preferred) DESC, c.repository_id
    LIMIT 1
$$;

-- Which poms stand for the "group:artifact:version" refs of a pom of the
-- preferred repository; it changes when one is deleted, restored or replaced.
-- MarkPackageDependencySourcesWithChangedRefs computes the same for every pom.
CREATE FUNCTION public.maven_refs_state(p_refs text[], p_preferred uuid)
RETURNS text
LANGUAGE sql STABLE
AS $$
    SELECT COALESCE(md5(string_agg(ref || '=' || COALESCE(p.id::text || p.pom_sha256, ''), ',' ORDER BY ref)), '')
    FROM unnest(p_refs) AS ref
    LEFT JOIN public.package_dependency_sources p
      ON p.id = public.maven_pom_source(split_part(ref, ':', 1) || ':' || split_part(ref, ':', 2),
                                        split_part(ref, ':', 3), p_preferred)
$$;

-- What the poms of hosted repositories pull in: one row per package version
-- reached (version '' when a link names none), per set of repositories the chain
-- reads, with one example of a hosted package that starts such a chain. A caller
-- sees a row only if they can read every repository in repos and, when
-- unless_repos is set, not every repository in it.
CREATE TABLE public.maven_pulled_in (
    dependency_name  text    NOT NULL,
    version          text    NOT NULL,
    exact            boolean NOT NULL,
    repos            uuid[]  NOT NULL,
    unless_repos     uuid[]  NOT NULL,
    root_repository_id uuid  NOT NULL,
    root_name        text    NOT NULL,
    root_version     text    NOT NULL,
    root_scope       text    NOT NULL,
    root_optional    boolean NOT NULL,
    PRIMARY KEY (dependency_name, version, exact, repos, unless_repos)
);

-- Work table of the rebuild of maven_pulled_in; empty between rebuilds.
CREATE UNLOGGED TABLE public.maven_pulled_in_build (
    dependency_name    text    NOT NULL,
    version            text    NOT NULL,
    exact              boolean NOT NULL,
    repos              uuid[]  NOT NULL,
    unless_repos       uuid[]  NOT NULL,
    root_repository_id uuid    NOT NULL,
    root_name          text    NOT NULL,
    root_version       text    NOT NULL,
    root_scope         text    NOT NULL,
    root_optional      boolean NOT NULL,
    depth              integer NOT NULL,
    PRIMARY KEY (dependency_name, version, exact, repos, unless_repos)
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
