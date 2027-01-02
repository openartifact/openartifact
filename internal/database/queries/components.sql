-- Repository package listing across every format (backs
-- GET /api/v1/repositories/{name}/packages). One generic branch reads the
-- listed live files of package_files (every format but docker) and maps them
-- onto the shared models.Component shape; two pseudo-branches add the docker
-- tags and the proxy cache entries. Columns with no equivalent default to ''/0.
-- Where the shape comes from (see the format specs for the keys):
--   name = packages.name, version = package_versions.version, format =
--   packages.format, arch = package_files.arch, filename = package_files.filename;
--   release, epoch, build_time, archive_size, installed_size = package_files.attrs
--   keys of that name; package_size = COALESCE(size_bytes, blob size, 0).
-- A file the plugin marks unlisted (go .mod, conan binaries) never shows.
-- Keep ListRepoComponents, ListRepoComponentsByName and CountRepoComponents in
-- sync (same branches, same filters). name_filter is an exact match on the
-- listed name; q is a case-insensitive substring match on the listed name or
-- version (on the name only for proxy cache entries).
--
-- ListRepoComponents also pages by keyset: after_at/after_id are the
-- (created_at, id) of the last row of the previous page; with no cursor they
-- are a far-future timestamp and the zero uuid, which every row is before. after_at
-- is a typed timestamptz parameter, so the per-row filter compares timestamps
-- instead of parsing a text. Every branch keeps only the rows strictly after the
-- cursor in the listing order.
-- The condition is sargable on idx_package_files_listing and its siblings, so a
-- deep page starts at the cursor instead of walking page_offset rows.
--
-- CountRepoComponents takes count_cap: with a value above zero every branch stops
-- counting after that many rows, so the result is at most six times the cap
-- (a lower bound once it exceeds it) and a broad q on a huge repository reads
-- cap rows instead of every match; zero counts exactly.
--
-- ListRepoComponentsByName is ListRepoComponents in (name, version, id) order
-- instead of newest first: its stage 1 sorts the repository's files by that
-- order, so it backs the browser's "sort by name" but not the default listing.
--
-- The listing is built in two stages so that no row outside the requested page
-- ever touches the versions, packages or blobs tables: every branch first picks
-- its own top (page_limit + page_offset) rows in the final (created_at DESC, id)
-- order and carries the raw file columns; for the generic branch that is an
-- ordered scan of idx_package_files_listing that stops at the limit. With none
-- of format_filter, name_filter and q stage 1 reads package_files alone; the
-- other two generic branches, with versions and packages joined for those
-- predicates, are switched on only when one of them is set (a one-time filter
-- skips the others): one for name_filter, whose equality lets the planner start
-- from packages, one for format_filter and q, which walk the listing index. The union is sorted and cut to the page, and only then are the name,
-- version and format (versions/packages by primary key), the attrs columns and
-- the blob sha256/size resolved. pref_size/fb_size carry the size rules
-- (package_size = COALESCE(pref_size, blob size, fb_size, 0)); blob_id or
-- blob_key (proxy cache, resolved by sha256) locate the blob. The by-name
-- variant needs the name to sort, so its stage 1 always joins and carries it.
--
-- q_pattern is q as an ILIKE pattern ('%' || q with \, % and _ escaped || '%';
-- containsPattern in catalog_rollup_sql.go), so that the trigram indexes on
-- packages.name and package_versions.version can serve it. The qm CTE says
-- whether q matches at most 2000 versions of the repository (a bounded probe of
-- those indexes): then the files come from the matching versions, which is a
-- handful of index lookups for a rare term; otherwise the planner's estimate for
-- a pattern cannot be trusted (a term that is in every name matches everything),
-- and the listing index is walked with q as a filter, which stops at the first
-- page. A q under 3 characters has no trigram: the probe would read a whole
-- index, so qm is false for it without probing. A format_filter the repository
-- has no package of skips the walk.
-- name: ListRepoComponents :many
WITH qm AS MATERIALIZED (
    SELECT CASE WHEN char_length(sqlc.arg(q)::text) >= 3 THEN (SELECT count(*) <= 2000 FROM (SELECT 1 FROM (SELECT v2.id FROM package_versions v2 WHERE v2.repository_id = sqlc.arg(repo_id)::uuid AND v2.deleted_at IS NULL AND v2.version ILIKE sqlc.arg(q_pattern)::text UNION ALL SELECT v3.id FROM packages pk3 JOIN package_versions v3 ON v3.package_id = pk3.id AND v3.deleted_at IS NULL WHERE pk3.repository_id = sqlc.arg(repo_id)::uuid AND pk3.name ILIKE sqlc.arg(q_pattern)::text) m LIMIT 2001) c) ELSE false END AS narrow
)
SELECT p.id::uuid AS id, p.repository_id::uuid AS repository_id, COALESCE(p.name, pk.name)::text AS name, COALESCE(p.version, v.version)::text AS version,
       COALESCE(p.format, pk.format)::text AS format, p.arch::text AS arch,
       COALESCE(COALESCE(bi.sha256, bs.sha256), '')::text AS sha256,
       COALESCE(p.attrs->>'release', '')::text AS release, COALESCE((p.attrs->>'epoch')::int, 0)::int AS epoch,
       COALESCE((p.attrs->>'build_time')::bigint, 0)::bigint AS build_time,
       COALESCE((p.attrs->>'archive_size')::bigint, 0)::bigint AS archive_size,
       COALESCE(p.pref_size, bi.size_bytes, bs.size_bytes, p.fb_size, 0)::bigint AS package_size,
       COALESCE((p.attrs->>'installed_size')::bigint, 0)::bigint AS installed_size, p.filename::text AS filename,
       p.created_at::timestamptz AS created_at, p.updated_at::timestamptz AS updated_at
FROM (
    SELECT * FROM (
    -- generic files (every format but docker): stage 1 cuts the top rows of the repository's listed live files
    -- from package_files (plus versions/packages only when the filters need them); name, version and format are
    -- resolved for the page rows only (here only when the sort needs them).
    SELECT f.id AS id, f.repository_id AS repository_id, f.version_id AS version_id, f.pname AS name, f.pversion AS version, f.pformat AS format,
           f.arch AS arch, f.attrs AS attrs, f.size_bytes AS pref_size, NULL::bigint AS fb_size,
           f.filename AS filename, f.blob_id AS blob_id, NULL::text AS blob_key, f.created_at AS created_at, f.updated_at AS updated_at
    FROM (
        (SELECT f.id, f.repository_id, f.version_id, f.filename, f.arch, f.attrs, f.size_bytes, f.blob_id, f.created_at, f.updated_at, NULL::text AS pname, NULL::text AS pversion, NULL::text AS pformat FROM package_files f
         WHERE f.repository_id = sqlc.arg(repo_id)::uuid AND f.deleted_at IS NULL AND f.listed AND f.created_at <= sqlc.arg(after_at)::timestamptz AND (f.created_at < sqlc.arg(after_at)::timestamptz OR f.id > sqlc.arg(after_id)::uuid) AND sqlc.arg(format_filter)::text = '' AND sqlc.arg(name_filter)::text = '' AND sqlc.arg(q)::text = ''
         ORDER BY f.created_at DESC, f.id LIMIT (sqlc.arg(page_limit)::int + sqlc.arg(page_offset)::int))
        UNION ALL
        (SELECT f.id, f.repository_id, f.version_id, f.filename, f.arch, f.attrs, f.size_bytes, f.blob_id, f.created_at, f.updated_at, NULL::text, NULL::text, NULL::text FROM package_files f JOIN package_versions v ON v.id = f.version_id JOIN packages pk ON pk.id = v.package_id
         WHERE f.repository_id = sqlc.arg(repo_id)::uuid AND f.deleted_at IS NULL AND f.listed AND f.created_at <= sqlc.arg(after_at)::timestamptz AND (f.created_at < sqlc.arg(after_at)::timestamptz OR f.id > sqlc.arg(after_id)::uuid) AND sqlc.arg(name_filter)::text <> '' AND (sqlc.arg(format_filter)::text = '' OR pk.format = sqlc.arg(format_filter)::text) AND pk.name = sqlc.arg(name_filter)::text AND (sqlc.arg(q)::text = '' OR pk.name ILIKE sqlc.arg(q_pattern)::text OR v.version ILIKE sqlc.arg(q_pattern)::text)
         ORDER BY f.created_at DESC, f.id LIMIT (sqlc.arg(page_limit)::int + sqlc.arg(page_offset)::int))
        UNION ALL
        -- a narrow q (at most 2000 matching versions, see qm): start from the trigram indexes of the version and the package name
        (SELECT f.id, f.repository_id, f.version_id, f.filename, f.arch, f.attrs, f.size_bytes, f.blob_id, f.created_at, f.updated_at, NULL::text, NULL::text, NULL::text FROM package_files f JOIN package_versions v ON v.id = f.version_id JOIN packages pk ON pk.id = v.package_id
         WHERE f.repository_id = sqlc.arg(repo_id)::uuid AND f.deleted_at IS NULL AND f.listed AND f.created_at <= sqlc.arg(after_at)::timestamptz AND (f.created_at < sqlc.arg(after_at)::timestamptz OR f.id > sqlc.arg(after_id)::uuid) AND sqlc.arg(name_filter)::text = '' AND sqlc.arg(q)::text <> '' AND (SELECT narrow FROM qm) AND (sqlc.arg(format_filter)::text = '' OR pk.format = sqlc.arg(format_filter)::text)
           AND f.version_id IN (SELECT v2.id FROM package_versions v2 WHERE v2.repository_id = sqlc.arg(repo_id)::uuid AND v2.deleted_at IS NULL AND v2.version ILIKE sqlc.arg(q_pattern)::text UNION ALL SELECT v3.id FROM packages pk3 JOIN package_versions v3 ON v3.package_id = pk3.id AND v3.deleted_at IS NULL WHERE pk3.repository_id = sqlc.arg(repo_id)::uuid AND pk3.name ILIKE sqlc.arg(q_pattern)::text)
         ORDER BY f.created_at DESC, f.id LIMIT (sqlc.arg(page_limit)::int + sqlc.arg(page_offset)::int))
        UNION ALL
        -- a format filter, or a broad q: walk the listing index and filter (a format the repository has no package of is skipped by the EXISTS)
        (SELECT f.id, f.repository_id, f.version_id, f.filename, f.arch, f.attrs, f.size_bytes, f.blob_id, f.created_at, f.updated_at, NULL::text, NULL::text, NULL::text FROM package_files f JOIN package_versions v ON v.id = f.version_id JOIN packages pk ON pk.id = v.package_id
         WHERE f.repository_id = sqlc.arg(repo_id)::uuid AND f.deleted_at IS NULL AND f.listed AND f.created_at <= sqlc.arg(after_at)::timestamptz AND (f.created_at < sqlc.arg(after_at)::timestamptz OR f.id > sqlc.arg(after_id)::uuid) AND sqlc.arg(name_filter)::text = '' AND (sqlc.arg(format_filter)::text <> '' OR sqlc.arg(q)::text <> '') AND (sqlc.arg(q)::text = '' OR NOT (SELECT narrow FROM qm)) AND (sqlc.arg(format_filter)::text = '' OR EXISTS (SELECT 1 FROM packages pg WHERE pg.repository_id = sqlc.arg(repo_id)::uuid AND pg.format = sqlc.arg(format_filter)::text)) AND (sqlc.arg(format_filter)::text = '' OR pk.format = sqlc.arg(format_filter)::text) AND (sqlc.arg(q)::text = '' OR pk.name ILIKE sqlc.arg(q_pattern)::text OR v.version ILIKE sqlc.arg(q_pattern)::text)
         ORDER BY f.created_at DESC, f.id LIMIT (sqlc.arg(page_limit)::int + sqlc.arg(page_offset)::int))
    ) f
    UNION ALL
    -- proxy cache: one row per cached upstream file of a proxy repository (any format); name = filename = upstream-relative path; the blob is resolved by sha256 and wins over the recorded size.
    SELECT t.id::uuid, t.repository_id::uuid, NULL::uuid, t.cache_key::text, ''::text, t.repo_format::text,
           ''::text, NULL::jsonb, NULL::bigint, t.size_bytes::bigint,
           t.cache_key::text, NULL::uuid, t.blob_key::text, t.created_at::timestamptz, t.updated_at::timestamptz
    FROM (SELECT t.*, r.format AS repo_format FROM proxy_cache_entries t JOIN repositories r ON r.id = t.repository_id WHERE r.deleted_at IS NULL AND t.created_at <= sqlc.arg(after_at)::timestamptz AND (t.created_at < sqlc.arg(after_at)::timestamptz OR t.id > sqlc.arg(after_id)::uuid) AND t.repository_id = sqlc.arg(repo_id)::uuid AND t.status_code = 200 AND t.blob_key IS NOT NULL AND (sqlc.arg(format_filter)::text = '' OR sqlc.arg(format_filter)::text = r.format) AND (sqlc.arg(name_filter)::text = '' OR t.cache_key = sqlc.arg(name_filter)::text) AND (sqlc.arg(q)::text = '' OR strpos(lower(t.cache_key), lower(sqlc.arg(q)::text)) > 0) ORDER BY t.created_at DESC, t.id LIMIT (sqlc.arg(page_limit)::int + sqlc.arg(page_offset)::int)) t
    UNION ALL
    -- docker: one row per tag (the registry image name is the repository name, plus the image path inside it); size = manifest size, blob = manifest blob, filename = manifest digest.
    SELECT t.id::uuid, t.repository_id::uuid, NULL::uuid, (CASE WHEN t.image = '' THEN r.name ELSE r.name || '/' || t.image END)::text, t.name::text, 'docker'::text,
           ''::text, NULL::jsonb, COALESCE(dm.size, 0)::bigint, NULL::bigint,
           t.manifest_digest::text, dm.blob_id::uuid, NULL::text, t.created_at::timestamptz, t.updated_at::timestamptz
    FROM (SELECT t.* FROM docker_tags t WHERE t.deleted_at IS NULL AND t.repository_id = sqlc.arg(repo_id)::uuid AND t.created_at <= sqlc.arg(after_at)::timestamptz AND (t.created_at < sqlc.arg(after_at)::timestamptz OR t.id > sqlc.arg(after_id)::uuid) AND (sqlc.arg(format_filter)::text = '' OR sqlc.arg(format_filter)::text = 'docker') AND (sqlc.arg(name_filter)::text = '' OR (CASE WHEN t.image = '' THEN (SELECT r.name FROM repositories r WHERE r.id = t.repository_id) ELSE (SELECT r.name FROM repositories r WHERE r.id = t.repository_id) || '/' || t.image END) = sqlc.arg(name_filter)::text) AND (sqlc.arg(q)::text = '' OR strpos(lower((CASE WHEN t.image = '' THEN (SELECT r.name FROM repositories r WHERE r.id = t.repository_id) ELSE (SELECT r.name FROM repositories r WHERE r.id = t.repository_id) || '/' || t.image END)), lower(sqlc.arg(q)::text)) > 0 OR strpos(lower(t.name), lower(sqlc.arg(q)::text)) > 0) ORDER BY t.created_at DESC, t.id LIMIT (sqlc.arg(page_limit)::int + sqlc.arg(page_offset)::int)) t
    JOIN repositories r ON r.id = t.repository_id AND r.deleted_at IS NULL
    LEFT JOIN docker_manifests dm ON dm.repository_id = t.repository_id AND dm.image = t.image AND dm.digest = t.manifest_digest AND dm.deleted_at IS NULL
    ) AS u
    ORDER BY u.created_at DESC, u.id
    LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int
) AS p
LEFT JOIN package_versions v ON v.id = p.version_id
LEFT JOIN packages pk ON pk.id = v.package_id
LEFT JOIN LATERAL (SELECT sha256, size_bytes FROM blobs WHERE id = p.blob_id) AS bi ON true
LEFT JOIN LATERAL (SELECT sha256, size_bytes FROM blobs WHERE sha256 = p.blob_key) AS bs ON true
ORDER BY p.created_at DESC, p.id;

-- name: ListRepoComponentsByName :many
WITH qm AS MATERIALIZED (
    SELECT CASE WHEN char_length(sqlc.arg(q)::text) >= 3 THEN (SELECT count(*) <= 2000 FROM (SELECT 1 FROM (SELECT v2.id FROM package_versions v2 WHERE v2.repository_id = sqlc.arg(repo_id)::uuid AND v2.deleted_at IS NULL AND v2.version ILIKE sqlc.arg(q_pattern)::text UNION ALL SELECT v3.id FROM packages pk3 JOIN package_versions v3 ON v3.package_id = pk3.id AND v3.deleted_at IS NULL WHERE pk3.repository_id = sqlc.arg(repo_id)::uuid AND pk3.name ILIKE sqlc.arg(q_pattern)::text) m LIMIT 2001) c) ELSE false END AS narrow
)
SELECT p.id::uuid AS id, p.repository_id::uuid AS repository_id, COALESCE(p.name, pk.name)::text AS name, COALESCE(p.version, v.version)::text AS version,
       COALESCE(p.format, pk.format)::text AS format, p.arch::text AS arch,
       COALESCE(COALESCE(bi.sha256, bs.sha256), '')::text AS sha256,
       COALESCE(p.attrs->>'release', '')::text AS release, COALESCE((p.attrs->>'epoch')::int, 0)::int AS epoch,
       COALESCE((p.attrs->>'build_time')::bigint, 0)::bigint AS build_time,
       COALESCE((p.attrs->>'archive_size')::bigint, 0)::bigint AS archive_size,
       COALESCE(p.pref_size, bi.size_bytes, bs.size_bytes, p.fb_size, 0)::bigint AS package_size,
       COALESCE((p.attrs->>'installed_size')::bigint, 0)::bigint AS installed_size, p.filename::text AS filename,
       p.created_at::timestamptz AS created_at, p.updated_at::timestamptz AS updated_at
FROM (
    SELECT * FROM (
    -- generic files (every format but docker): stage 1 cuts the top rows of the repository's listed live files
    -- from package_files (plus versions/packages only when the filters need them); name, version and format are
    -- resolved for the page rows only (here only when the sort needs them).
    SELECT f.id AS id, f.repository_id AS repository_id, f.version_id AS version_id, f.pname AS name, f.pversion AS version, f.pformat AS format,
           f.arch AS arch, f.attrs AS attrs, f.size_bytes AS pref_size, NULL::bigint AS fb_size,
           f.filename AS filename, f.blob_id AS blob_id, NULL::text AS blob_key, f.created_at AS created_at, f.updated_at AS updated_at
    FROM (
        -- a narrow q (at most 2000 matching versions, see qm): start from the trigram indexes of the version and the package name
        (SELECT f.id, f.repository_id, f.version_id, f.filename, f.arch, f.attrs, f.size_bytes, f.blob_id, f.created_at, f.updated_at, pk.name AS pname, v.version AS pversion, pk.format AS pformat FROM package_files f JOIN package_versions v ON v.id = f.version_id JOIN packages pk ON pk.id = v.package_id
         WHERE f.repository_id = sqlc.arg(repo_id)::uuid AND f.deleted_at IS NULL AND f.listed AND sqlc.arg(q)::text <> '' AND (SELECT narrow FROM qm) AND (sqlc.arg(format_filter)::text = '' OR pk.format = sqlc.arg(format_filter)::text) AND (sqlc.arg(name_filter)::text = '' OR pk.name = sqlc.arg(name_filter)::text)
           AND f.version_id IN (SELECT v2.id FROM package_versions v2 WHERE v2.repository_id = sqlc.arg(repo_id)::uuid AND v2.deleted_at IS NULL AND v2.version ILIKE sqlc.arg(q_pattern)::text UNION ALL SELECT v3.id FROM packages pk3 JOIN package_versions v3 ON v3.package_id = pk3.id AND v3.deleted_at IS NULL WHERE pk3.repository_id = sqlc.arg(repo_id)::uuid AND pk3.name ILIKE sqlc.arg(q_pattern)::text)
         ORDER BY pk.name, v.version, f.id LIMIT (sqlc.arg(page_limit)::int + sqlc.arg(page_offset)::int))
        UNION ALL
        -- no q, or a broad one: walk the repository's packages in name order (idx_packages_repo_name) and read each package's files by its version index, so the page stops at the limit instead of sorting every file. The OFFSET 0 fences keep the planner from flattening the two levels back into one hash join over the whole repository; the live-version test (a live file has a live version) lets the lateral side use idx_package_versions_pkg.
        (SELECT x.id, x.repository_id, x.version_id, x.filename, x.arch, x.attrs, x.size_bytes, x.blob_id, x.created_at, x.updated_at, p.name AS pname, x.version AS pversion, p.format AS pformat
         FROM (SELECT pk.id, pk.name, pk.format FROM packages pk WHERE pk.repository_id = sqlc.arg(repo_id)::uuid AND (sqlc.arg(q)::text = '' OR NOT (SELECT narrow FROM qm)) AND (sqlc.arg(format_filter)::text = '' OR pk.format = sqlc.arg(format_filter)::text) AND (sqlc.arg(name_filter)::text = '' OR pk.name = sqlc.arg(name_filter)::text) ORDER BY pk.name OFFSET 0) p
         CROSS JOIN LATERAL (SELECT f.id, f.repository_id, f.version_id, f.filename, f.arch, f.attrs, f.size_bytes, f.blob_id, f.created_at, f.updated_at, v.version FROM package_versions v JOIN package_files f ON f.version_id = v.id
              WHERE v.package_id = p.id AND v.deleted_at IS NULL AND f.repository_id = sqlc.arg(repo_id)::uuid AND f.deleted_at IS NULL AND f.listed
                AND (sqlc.arg(q)::text = '' OR p.name ILIKE sqlc.arg(q_pattern)::text OR v.version ILIKE sqlc.arg(q_pattern)::text) OFFSET 0) x
         ORDER BY p.name, x.version, x.id LIMIT (sqlc.arg(page_limit)::int + sqlc.arg(page_offset)::int))
    ) f
    UNION ALL
    -- proxy cache: one row per cached upstream file of a proxy repository (any format); name = filename = upstream-relative path; the blob is resolved by sha256 and wins over the recorded size.
    SELECT t.id::uuid, t.repository_id::uuid, NULL::uuid, t.cache_key::text, ''::text, t.repo_format::text,
           ''::text, NULL::jsonb, NULL::bigint, t.size_bytes::bigint,
           t.cache_key::text, NULL::uuid, t.blob_key::text, t.created_at::timestamptz, t.updated_at::timestamptz
    FROM (SELECT t.*, r.format AS repo_format FROM proxy_cache_entries t JOIN repositories r ON r.id = t.repository_id WHERE r.deleted_at IS NULL AND t.repository_id = sqlc.arg(repo_id)::uuid AND t.status_code = 200 AND t.blob_key IS NOT NULL AND (sqlc.arg(format_filter)::text = '' OR sqlc.arg(format_filter)::text = r.format) AND (sqlc.arg(name_filter)::text = '' OR t.cache_key = sqlc.arg(name_filter)::text) AND (sqlc.arg(q)::text = '' OR strpos(lower(t.cache_key), lower(sqlc.arg(q)::text)) > 0) ORDER BY t.cache_key, t.id LIMIT (sqlc.arg(page_limit)::int + sqlc.arg(page_offset)::int)) t
    UNION ALL
    -- docker: one row per tag (the registry image name is the repository name, plus the image path inside it); size = manifest size, blob = manifest blob, filename = manifest digest.
    SELECT t.id::uuid, t.repository_id::uuid, NULL::uuid, (CASE WHEN t.image = '' THEN r.name ELSE r.name || '/' || t.image END)::text, t.name::text, 'docker'::text,
           ''::text, NULL::jsonb, COALESCE(dm.size, 0)::bigint, NULL::bigint,
           t.manifest_digest::text, dm.blob_id::uuid, NULL::text, t.created_at::timestamptz, t.updated_at::timestamptz
    FROM (SELECT t.* FROM docker_tags t WHERE t.deleted_at IS NULL AND t.repository_id = sqlc.arg(repo_id)::uuid AND (sqlc.arg(format_filter)::text = '' OR sqlc.arg(format_filter)::text = 'docker') AND (sqlc.arg(name_filter)::text = '' OR (CASE WHEN t.image = '' THEN (SELECT r.name FROM repositories r WHERE r.id = t.repository_id) ELSE (SELECT r.name FROM repositories r WHERE r.id = t.repository_id) || '/' || t.image END) = sqlc.arg(name_filter)::text) AND (sqlc.arg(q)::text = '' OR strpos(lower((CASE WHEN t.image = '' THEN (SELECT r.name FROM repositories r WHERE r.id = t.repository_id) ELSE (SELECT r.name FROM repositories r WHERE r.id = t.repository_id) || '/' || t.image END)), lower(sqlc.arg(q)::text)) > 0 OR strpos(lower(t.name), lower(sqlc.arg(q)::text)) > 0) ORDER BY (CASE WHEN t.image = '' THEN (SELECT r.name FROM repositories r WHERE r.id = t.repository_id) ELSE (SELECT r.name FROM repositories r WHERE r.id = t.repository_id) || '/' || t.image END), t.name, t.id LIMIT (sqlc.arg(page_limit)::int + sqlc.arg(page_offset)::int)) t
    JOIN repositories r ON r.id = t.repository_id AND r.deleted_at IS NULL
    LEFT JOIN docker_manifests dm ON dm.repository_id = t.repository_id AND dm.image = t.image AND dm.digest = t.manifest_digest AND dm.deleted_at IS NULL
    ) AS u
    ORDER BY u.name, u.version, u.id
    LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int
) AS p
LEFT JOIN package_versions v ON v.id = p.version_id
LEFT JOIN packages pk ON pk.id = v.package_id
LEFT JOIN LATERAL (SELECT sha256, size_bytes FROM blobs WHERE id = p.blob_id) AS bi ON true
LEFT JOIN LATERAL (SELECT sha256, size_bytes FROM blobs WHERE sha256 = p.blob_key) AS bs ON true
ORDER BY p.name, p.version, p.id;

-- name: CountRepoComponents :one
WITH qm AS MATERIALIZED (
    SELECT CASE WHEN char_length(sqlc.arg(q)::text) >= 3 THEN (SELECT count(*) <= 2000 FROM (SELECT 1 FROM (SELECT v2.id FROM package_versions v2 WHERE v2.repository_id = sqlc.arg(repo_id)::uuid AND v2.deleted_at IS NULL AND v2.version ILIKE sqlc.arg(q_pattern)::text UNION ALL SELECT v3.id FROM packages pk3 JOIN package_versions v3 ON v3.package_id = pk3.id AND v3.deleted_at IS NULL WHERE pk3.repository_id = sqlc.arg(repo_id)::uuid AND pk3.name ILIKE sqlc.arg(q_pattern)::text) m LIMIT 2001) c) ELSE false END AS narrow
)
SELECT (
    -- generic files without name/q filter: package_files alone (index-only scan of idx_package_files_listing)
    (SELECT COUNT(*) FROM (SELECT 1 FROM package_files f WHERE f.repository_id = sqlc.arg(repo_id)::uuid AND f.deleted_at IS NULL AND f.listed AND sqlc.arg(format_filter)::text = '' AND sqlc.arg(name_filter)::text = '' AND sqlc.arg(q)::text = '' LIMIT NULLIF(sqlc.arg(count_cap)::int, 0)) c)
    + (SELECT COUNT(*) FROM (SELECT 1 FROM package_files f JOIN package_versions v ON v.id = f.version_id JOIN packages pk ON pk.id = v.package_id WHERE f.repository_id = sqlc.arg(repo_id)::uuid AND f.deleted_at IS NULL AND f.listed AND sqlc.arg(name_filter)::text <> '' AND (sqlc.arg(format_filter)::text = '' OR pk.format = sqlc.arg(format_filter)::text) AND pk.name = sqlc.arg(name_filter)::text AND (sqlc.arg(q)::text = '' OR pk.name ILIKE sqlc.arg(q_pattern)::text OR v.version ILIKE sqlc.arg(q_pattern)::text) LIMIT NULLIF(sqlc.arg(count_cap)::int, 0)) c)
    -- a narrow q (see qm): from the trigram indexes of the version and the package name
    + (SELECT COUNT(*) FROM (SELECT 1 FROM package_files f JOIN package_versions v ON v.id = f.version_id JOIN packages pk ON pk.id = v.package_id WHERE f.repository_id = sqlc.arg(repo_id)::uuid AND f.deleted_at IS NULL AND f.listed AND sqlc.arg(name_filter)::text = '' AND sqlc.arg(q)::text <> '' AND (SELECT narrow FROM qm) AND (sqlc.arg(format_filter)::text = '' OR pk.format = sqlc.arg(format_filter)::text) AND f.version_id IN (SELECT v2.id FROM package_versions v2 WHERE v2.repository_id = sqlc.arg(repo_id)::uuid AND v2.deleted_at IS NULL AND v2.version ILIKE sqlc.arg(q_pattern)::text UNION ALL SELECT v3.id FROM packages pk3 JOIN package_versions v3 ON v3.package_id = pk3.id AND v3.deleted_at IS NULL WHERE pk3.repository_id = sqlc.arg(repo_id)::uuid AND pk3.name ILIKE sqlc.arg(q_pattern)::text) LIMIT NULLIF(sqlc.arg(count_cap)::int, 0)) c)
    -- a format filter, or a broad q (a format the repository has no package of is skipped by the EXISTS)
    + (SELECT COUNT(*) FROM (SELECT 1 FROM package_files f JOIN package_versions v ON v.id = f.version_id JOIN packages pk ON pk.id = v.package_id WHERE f.repository_id = sqlc.arg(repo_id)::uuid AND f.deleted_at IS NULL AND f.listed AND sqlc.arg(name_filter)::text = '' AND (sqlc.arg(format_filter)::text <> '' OR sqlc.arg(q)::text <> '') AND (sqlc.arg(q)::text = '' OR NOT (SELECT narrow FROM qm)) AND (sqlc.arg(format_filter)::text = '' OR EXISTS (SELECT 1 FROM packages pg WHERE pg.repository_id = sqlc.arg(repo_id)::uuid AND pg.format = sqlc.arg(format_filter)::text)) AND (sqlc.arg(format_filter)::text = '' OR pk.format = sqlc.arg(format_filter)::text) AND (sqlc.arg(q)::text = '' OR pk.name ILIKE sqlc.arg(q_pattern)::text OR v.version ILIKE sqlc.arg(q_pattern)::text) LIMIT NULLIF(sqlc.arg(count_cap)::int, 0)) c)
    -- proxy cache
    + (SELECT COUNT(*) FROM (SELECT 1 FROM proxy_cache_entries t JOIN repositories r ON r.id = t.repository_id WHERE r.deleted_at IS NULL AND t.repository_id = sqlc.arg(repo_id)::uuid AND t.status_code = 200 AND t.blob_key IS NOT NULL AND (sqlc.arg(format_filter)::text = '' OR sqlc.arg(format_filter)::text = r.format) AND (sqlc.arg(name_filter)::text = '' OR t.cache_key = sqlc.arg(name_filter)::text) AND (sqlc.arg(q)::text = '' OR strpos(lower(t.cache_key), lower(sqlc.arg(q)::text)) > 0) LIMIT NULLIF(sqlc.arg(count_cap)::int, 0)) c)
    -- docker tags
    + (SELECT COUNT(*) FROM (SELECT 1 FROM docker_tags t WHERE t.deleted_at IS NULL AND t.repository_id = sqlc.arg(repo_id)::uuid AND (sqlc.arg(format_filter)::text = '' OR sqlc.arg(format_filter)::text = 'docker') AND (sqlc.arg(name_filter)::text = '' OR (CASE WHEN t.image = '' THEN (SELECT r.name FROM repositories r WHERE r.id = t.repository_id) ELSE (SELECT r.name FROM repositories r WHERE r.id = t.repository_id) || '/' || t.image END) = sqlc.arg(name_filter)::text) AND (sqlc.arg(q)::text = '' OR strpos(lower((CASE WHEN t.image = '' THEN (SELECT r.name FROM repositories r WHERE r.id = t.repository_id) ELSE (SELECT r.name FROM repositories r WHERE r.id = t.repository_id) || '/' || t.image END)), lower(sqlc.arg(q)::text)) > 0 OR strpos(lower(t.name), lower(sqlc.arg(q)::text)) > 0) LIMIT NULLIF(sqlc.arg(count_cap)::int, 0)) c)
)::bigint;

-- Download lookup for one listed package (backs
-- GET /api/v1/repositories/{name}/packages/{id}/download). Every branch
-- mirrors the same-named ListRepoComponents branch (same id and repository
-- scope), so an id the listing returns resolves here to the blob it shows. Rows
-- without a blob (a conan recipe without one) come back with an empty sha256.

-- name: GetRepoComponentBlob :one
SELECT id, format, filename, name, version, sha256, size_bytes, media_type, path, alt_id, release, epoch
FROM (
    -- generic files: the listed live file of the repository; the size is the blob's
    SELECT f.id::uuid AS id, pk.format::text AS format, COALESCE(f.filename, '')::text AS filename, pk.name::text AS name, v.version::text AS version,
           COALESCE(b.sha256, '')::text AS sha256, COALESCE(b.size_bytes, 0)::bigint AS size_bytes, COALESCE(b.media_type, '')::text AS media_type,
           f.path::text AS path, v.id::text AS alt_id,
           COALESCE(f.attrs->>'release', '')::text AS release, COALESCE((f.attrs->>'epoch')::int, 0)::int AS epoch
    FROM package_files f
    JOIN package_versions v ON v.id = f.version_id
    JOIN packages pk ON pk.id = v.package_id
    LEFT JOIN blobs b ON b.id = f.blob_id
    WHERE f.id = sqlc.arg(id)::uuid AND f.repository_id = sqlc.arg(repo_id)::uuid AND f.deleted_at IS NULL AND f.listed
    UNION ALL
    -- proxy cache: a cached upstream file; the filename is its upstream-relative path.
    SELECT t.id::uuid, r.format::text, t.cache_key::text, t.cache_key::text, ''::text,
           COALESCE(b.sha256, '')::text, COALESCE(b.size_bytes, t.size_bytes, 0)::bigint, COALESCE(NULLIF(t.content_type, ''), b.media_type, '')::text, ''::text, ''::text, ''::text, 0
    FROM proxy_cache_entries t JOIN repositories r ON r.id = t.repository_id LEFT JOIN blobs b ON b.sha256 = t.blob_key
    WHERE r.deleted_at IS NULL AND t.repository_id = sqlc.arg(repo_id)::uuid AND t.id = sqlc.arg(id)::uuid AND t.status_code = 200 AND t.blob_key IS NOT NULL
    UNION ALL
    -- docker: the manifest blob; media type is the manifest's own.
    SELECT t.id::uuid, 'docker'::text, t.manifest_digest::text, (CASE WHEN t.image = '' THEN r.name ELSE r.name || '/' || t.image END)::text, t.name::text,
           COALESCE(b.sha256, '')::text, COALESCE(b.size_bytes, 0)::bigint, COALESCE(dm.media_type, '')::text, ''::text, COALESCE(dm.id::text, '')::text, ''::text, 0
    FROM docker_tags t JOIN repositories r ON r.id = t.repository_id AND r.deleted_at IS NULL LEFT JOIN docker_manifests dm ON dm.repository_id = t.repository_id AND dm.image = t.image AND dm.digest = t.manifest_digest AND dm.deleted_at IS NULL LEFT JOIN blobs b ON b.id = dm.blob_id
    WHERE t.deleted_at IS NULL AND t.repository_id = sqlc.arg(repo_id)::uuid AND t.id = sqlc.arg(id)::uuid
) AS p
LIMIT 1;

-- Display names of listed package rows by id (the finding lists show a scanned
-- artifact as name and version, and scans of the package pages record the row
-- id as artifact_id). Soft-deleted rows resolve too, so a finding of a trashed
-- package keeps its name. cache_path is the listed name of a cached file of a
-- proxy repository, empty for any other row.

-- name: ResolveComponentNames :many
SELECT repository_id, id, name, version, cache_path
FROM (
    SELECT f.repository_id::uuid AS repository_id, f.id::uuid AS id, pk.name::text AS name, v.version::text AS version, ''::text AS cache_path
    FROM package_files f
    JOIN package_versions v ON v.id = f.version_id
    JOIN packages pk ON pk.id = v.package_id
    WHERE f.id = ANY(sqlc.arg(ids)::uuid[])
    UNION ALL
    SELECT t.repository_id, t.id, t.cache_key::text, ''::text, t.cache_key::text
    FROM proxy_cache_entries t WHERE t.id = ANY(sqlc.arg(ids)::uuid[])
    UNION ALL
    SELECT t.repository_id, t.id, (CASE WHEN t.image = '' THEN r.name ELSE r.name || '/' || t.image END)::text, t.name::text, ''::text
    FROM docker_tags t JOIN repositories r ON r.id = t.repository_id WHERE t.id = ANY(sqlc.arg(ids)::uuid[])
) AS p;
