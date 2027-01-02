-- The images of a docker proxy repository, read from the keys of its cached
-- manifests ("<image>/manifests/<tag or digest>"). Both queries use
-- idx_proxy_cache_docker_image. A reference "sha256:<hex>" is a digest, and
-- "sha256-<hex>..." the tag under which clients store signatures and
-- attestations of that digest: neither counts as a tag of the image.

-- name: ListProxyImages :many
-- One page of images, with the number of images that match. pulled_at is when one
-- of the manifests was last served, size_bytes the cached layers and configs.
-- q_pattern is an ILIKE pattern for the image name or one of its tags ("" = all).
WITH manifests AS (
    SELECT substring(e.cache_key FROM '^(.+)/manifests/[^/]+$')::text AS image,
           substring(e.cache_key FROM '[^/]+$')::text AS ref,
           COALESCE(e.last_downloaded_at, e.updated_at) AS pulled_at
    FROM proxy_cache_entries e
    WHERE e.repository_id = sqlc.arg(repo_id)::uuid AND e.status_code = 200 AND e.blob_key IS NOT NULL
      AND substring(e.cache_key FROM '^(.+)/manifests/[^/]+$') IS NOT NULL
), images AS (
    SELECT m.image, count(*) FILTER (WHERE m.ref !~ '^sha256[:-][0-9a-f]{64}') AS tag_count, max(m.pulled_at) AS pulled_at
    FROM manifests m
    GROUP BY m.image
    HAVING sqlc.arg(q_pattern)::text = '' OR m.image ILIKE sqlc.arg(q_pattern)::text
        OR bool_or(m.ref !~ '^sha256[:-][0-9a-f]{64}' AND m.ref ILIKE sqlc.arg(q_pattern)::text)
), page AS (
    SELECT i.image, i.tag_count, i.pulled_at, count(*) OVER () AS total
    FROM images i
    ORDER BY CASE WHEN sqlc.arg(by_pulled)::bool AND sqlc.arg(descending)::bool THEN i.pulled_at END DESC,
             CASE WHEN sqlc.arg(by_pulled)::bool AND NOT sqlc.arg(descending)::bool THEN i.pulled_at END,
             CASE WHEN NOT sqlc.arg(by_pulled)::bool AND sqlc.arg(descending)::bool THEN i.image END DESC,
             i.image
    LIMIT sqlc.arg(page_limit)::int OFFSET sqlc.arg(page_offset)::int
)
SELECT p.image::text AS image, p.tag_count::bigint AS tag_count, p.pulled_at::timestamptz AS pulled_at, p.total::bigint AS total,
       -- the range is every key that starts with "<image>/blobs/" ('0' follows '/')
       (SELECT COALESCE(sum(b.size_bytes), 0) FROM proxy_cache_entries b
        WHERE b.repository_id = sqlc.arg(repo_id)::uuid AND b.status_code = 200 AND b.blob_key IS NOT NULL
          AND b.cache_key ~>=~ (p.image || '/blobs/') AND b.cache_key ~<~ (p.image || '/blobs0'))::bigint AS size_bytes
FROM page p
ORDER BY CASE WHEN sqlc.arg(by_pulled)::bool AND sqlc.arg(descending)::bool THEN p.pulled_at END DESC,
         CASE WHEN sqlc.arg(by_pulled)::bool AND NOT sqlc.arg(descending)::bool THEN p.pulled_at END,
         CASE WHEN NOT sqlc.arg(by_pulled)::bool AND sqlc.arg(descending)::bool THEN p.image END DESC,
         p.image;

-- name: ListProxyImageManifests :many
-- The cached manifests of some images, at most per_image of each: its tags, last
-- pulled first, then what is cached by digest only, a multi-platform index before
-- the platforms in it.
SELECT r.id::uuid AS id, r.image::text AS image, r.ref::text AS ref, r.is_tag::bool AS is_tag, r.blob_key::text AS blob_key,
       r.media_type::text AS media_type, r.pulled_at::timestamptz AS pulled_at
FROM (
    SELECT m.*, row_number() OVER (
               PARTITION BY m.image
               ORDER BY m.is_tag DESC, NOT m.is_tag AND m.media_type NOT LIKE '%.index.%' AND m.media_type NOT LIKE '%.list.%',
                        m.pulled_at DESC, m.ref
           ) AS position
    FROM (
        SELECT e.id, substring(e.cache_key FROM '^(.+)/manifests/[^/]+$') AS image, substring(e.cache_key FROM '[^/]+$') AS ref,
               substring(e.cache_key FROM '[^/]+$') !~ '^sha256[:-][0-9a-f]{64}' AS is_tag,
               e.blob_key, COALESCE(e.content_type, '') AS media_type, COALESCE(e.last_downloaded_at, e.updated_at) AS pulled_at
        FROM proxy_cache_entries e
        WHERE e.repository_id = sqlc.arg(repo_id)::uuid AND e.status_code = 200 AND e.blob_key IS NOT NULL
          AND substring(e.cache_key FROM '^(.+)/manifests/[^/]+$') = ANY(sqlc.arg(images)::text[])
    ) m
) r
WHERE r.position <= sqlc.arg(per_image)::int
ORDER BY r.image, r.position;
