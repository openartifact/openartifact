-- name: CreateDockerBlob :one
-- Re-pushing a blob the repository already holds is a no-op, not an error.
-- inserted tells a new row (which the caller has reserved quota for) from the
-- refresh of an existing one: xmax is 0 only on a row this statement inserted.
INSERT INTO docker_blobs (repository_id, digest, blob_id, size_bytes)
VALUES ($1, $2, $3, $4)
ON CONFLICT (repository_id, digest) DO UPDATE SET blob_id = EXCLUDED.blob_id, last_used_at = now(),
    size_bytes = COALESCE(docker_blobs.size_bytes, EXCLUDED.size_bytes)
RETURNING id, created_at, (xmax = 0) AS inserted;

-- name: GetDockerBlob :one
SELECT dbb.id, dbb.repository_id, dbb.digest, b.media_type, COALESCE(dbb.size_bytes, b.size_bytes)::bigint AS size, b.sha256 AS blob_sha256, dbb.created_at
FROM docker_blobs dbb
JOIN blobs b ON b.id = dbb.blob_id
WHERE dbb.repository_id = $1 AND dbb.digest = $2;

-- name: DeleteDockerBlob :execrows
-- Removes the repository's record of the blob. Only the delete of a blob
-- nothing else holds may use it (see DockerBlobStillHeld).
DELETE FROM docker_blobs WHERE repository_id = $1 AND digest = $2;

-- name: DockerImageReferencesBlob :one
-- Whether a live manifest of the image references the blob (config or layer).
-- A live manifest of the image that is not indexed yet has unknown references,
-- so it counts as one that may reference it.
SELECT (
    EXISTS (
        SELECT 1 FROM docker_manifest_refs r
        JOIN docker_manifests dm ON dm.id = r.manifest_id
        WHERE r.repository_id = sqlc.arg(repository_id)::uuid AND r.image = sqlc.arg(image)::text
          AND r.kind = 'blob' AND r.digest = sqlc.arg(digest)::text AND dm.deleted_at IS NULL
    ) OR EXISTS (
        SELECT 1 FROM docker_manifests dm
        WHERE dm.repository_id = sqlc.arg(repository_id)::uuid AND dm.image = sqlc.arg(image)::text AND dm.deleted_at IS NULL
          AND NOT EXISTS (SELECT 1 FROM docker_manifest_refs x WHERE x.manifest_id = dm.id AND x.kind = 'indexed')
    )
)::boolean AS referenced;

-- name: DeleteDockerBlobImageLink :execrows
DELETE FROM docker_blob_images
WHERE repository_id = sqlc.arg(repository_id)::uuid AND image = sqlc.arg(image)::text AND digest = sqlc.arg(digest)::text;

-- name: DockerBlobStillHeld :one
-- Whether anything besides the caller's image link keeps the blob record: a
-- link of another image, a manifest (trashed ones included, a restore must not
-- dangle) that references it, or a manifest not indexed yet whose references
-- are unknown. Same rule as registry GC.
SELECT (
    EXISTS (
        SELECT 1 FROM docker_blob_images i
        WHERE i.repository_id = sqlc.arg(repository_id)::uuid AND i.digest = sqlc.arg(digest)::text
    ) OR EXISTS (
        SELECT 1 FROM docker_manifest_refs r
        WHERE r.repository_id = sqlc.arg(repository_id)::uuid AND r.kind = 'blob' AND r.digest = sqlc.arg(digest)::text
    ) OR EXISTS (
        SELECT 1 FROM docker_manifests dm
        WHERE dm.repository_id = sqlc.arg(repository_id)::uuid
          AND NOT EXISTS (SELECT 1 FROM docker_manifest_refs x WHERE x.manifest_id = dm.id AND x.kind = 'indexed')
    )
)::boolean AS held;

-- name: ListDockerBlobs :many
SELECT dbb.id, dbb.repository_id, dbb.digest, b.media_type, COALESCE(dbb.size_bytes, b.size_bytes)::bigint AS size, b.sha256 AS blob_sha256, dbb.created_at
FROM docker_blobs dbb
JOIN blobs b ON b.id = dbb.blob_id
WHERE dbb.repository_id = $1
ORDER BY dbb.created_at DESC;

-- name: CreateDockerUpload :one
INSERT INTO docker_uploads (repository_id, image, upload_uuid, "offset")
VALUES ($1, sqlc.arg(image)::text, $2, $3)
RETURNING id, created_at, updated_at;

-- name: GetDockerUpload :one
-- A session belongs to the image it was started for: asked through another
-- image, or for a session that predates the image column (NULL), it is not
-- found.
SELECT id, repository_id, upload_uuid, "offset", created_at, updated_at, hash_state, stage_state, lease_token, lease_until, image
FROM docker_uploads
WHERE repository_id = $1 AND image = sqlc.arg(image)::text AND upload_uuid = $2;

-- name: AcquireDockerUploadLease :one
-- Takes the session's lease for one request and returns the session as it is
-- now (offset, hash state and stage state included), so the holder never works
-- from a position another request has already moved. No row means the session
-- does not exist (for this image) or a live lease holds it; a lease whose holder died is taken
-- over once lease_until has passed.
UPDATE docker_uploads
SET lease_token = sqlc.arg(token)::uuid, lease_until = now() + make_interval(secs => sqlc.arg(ttl_seconds)::float8)
WHERE repository_id = sqlc.arg(repository_id) AND image = sqlc.arg(image)::text AND upload_uuid = sqlc.arg(upload_uuid)
  AND (lease_until IS NULL OR lease_until < now())
RETURNING id, repository_id, upload_uuid, "offset", created_at, updated_at, hash_state, stage_state, lease_token, lease_until, image;

-- name: RenewDockerUploadLease :execrows
-- Extends the lease of a long request. Zero rows: the lease was lost (it
-- expired and was taken over, or the session is gone) and the holder must stop.
UPDATE docker_uploads
SET lease_until = now() + make_interval(secs => sqlc.arg(ttl_seconds)::float8)
WHERE repository_id = sqlc.arg(repository_id) AND upload_uuid = sqlc.arg(upload_uuid)
  AND lease_token = sqlc.arg(token)::uuid;

-- name: ReleaseDockerUploadLease :exec
-- Gives the lease back when the request ends without moving the position. A
-- holder that lost the lease changes nothing.
UPDATE docker_uploads
SET lease_token = NULL, lease_until = NULL
WHERE repository_id = sqlc.arg(repository_id) AND upload_uuid = sqlc.arg(upload_uuid)
  AND lease_token = sqlc.arg(token)::uuid;

-- name: AdvanceDockerUpload :execrows
-- Compare-and-set move of the session position: offset, hash state and stage
-- state change together or not at all. Zero rows: the lease was lost, the offset
-- is not old_offset, or the session is gone; the caller must not trust what it
-- stored. updated_at marks activity for the idle sweep; lease renewals do not.
UPDATE docker_uploads
SET "offset" = sqlc.arg(new_offset)::bigint,
    hash_state = sqlc.arg(hash_state)::bytea,
    stage_state = sqlc.arg(stage_state)::text,
    updated_at = now(),
    lease_token = CASE WHEN sqlc.arg(keep_lease)::boolean THEN lease_token END,
    lease_until = CASE WHEN sqlc.arg(keep_lease)::boolean THEN now() + make_interval(secs => sqlc.arg(ttl_seconds)::float8) END
WHERE repository_id = sqlc.arg(repository_id) AND upload_uuid = sqlc.arg(upload_uuid)
  AND lease_token = sqlc.arg(token)::uuid AND "offset" = sqlc.arg(old_offset)::bigint;

-- name: ExistingDockerUploadIDs :many
-- Compared as text: upload_uuid is text and the candidates come from object
-- names, which need not be UUIDs.
SELECT upload_uuid FROM docker_uploads WHERE upload_uuid = ANY(sqlc.arg(ids)::text[]);

-- name: DeleteDockerUpload :exec
DELETE FROM docker_uploads WHERE repository_id = $1 AND upload_uuid = $2;

-- name: DeleteStaleDockerUploads :many
-- Drops upload sessions that saw no activity since the cutoff and returns their
-- UUIDs so the caller can remove the staged files. Taking, renewing and
-- releasing a lease update the row too (the updated_at trigger), so a session a
-- request is working on is never idle.
DELETE FROM docker_uploads WHERE updated_at < $1 RETURNING upload_uuid;

-- name: CreateDockerManifest :one
-- Re-pushing a manifest already stored for the image is a no-op refresh, not
-- an error (OCI distribution: manifest PUT is idempotent). A copy of the same
-- digest sitting in the trash does not conflict: the push creates a new live row.
-- expires_at is the quay.expires-after deadline (NULL: none); a re-push restarts it.
INSERT INTO docker_manifests (repository_id, image, digest, media_type, blob_id, size, subject_digest, created_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), COALESCE(sqlc.narg(created_at)::timestamptz, NOW()), sqlc.narg(expires_at)::timestamptz)
ON CONFLICT (repository_id, image, digest) WHERE deleted_at IS NULL DO UPDATE
    SET media_type = EXCLUDED.media_type, blob_id = EXCLUDED.blob_id, size = EXCLUDED.size,
        subject_digest = EXCLUDED.subject_digest, expires_at = EXCLUDED.expires_at, updated_at = now()
RETURNING id, created_at, updated_at, (xmax = 0) AS inserted;

-- name: GetDockerManifest :one
SELECT id, repository_id, image, digest, media_type, blob_id, size,
       COALESCE(subject_digest, '') AS subject_digest,
       created_at, updated_at, expires_at
FROM docker_manifests
WHERE repository_id = $1 AND image = $2 AND digest = $3 AND deleted_at IS NULL;

-- name: DockerImageExists :one
-- Whether the image holds at least one live manifest: the registry knows the
-- image (a tag listing of an unknown one is NAME_UNKNOWN).
SELECT EXISTS (
    SELECT 1 FROM docker_manifests
    WHERE repository_id = $1 AND image = $2 AND deleted_at IS NULL
);

-- name: DeleteDockerManifest :execrows
-- Permanent delete of a live manifest (retention 0 path); trashed rows are left to purge.
DELETE FROM docker_manifests WHERE repository_id = $1 AND image = $2 AND digest = $3 AND deleted_at IS NULL;

-- name: UpsertDockerTag :one
INSERT INTO docker_tags (repository_id, image, name, manifest_digest, created_at)
VALUES ($1, $2, $3, $4, COALESCE(sqlc.narg(created_at)::timestamptz, NOW()))
ON CONFLICT (repository_id, image, name) WHERE deleted_at IS NULL DO UPDATE SET manifest_digest = EXCLUDED.manifest_digest, updated_at = now()
    WHERE NOT sqlc.arg(keep_existing)::boolean OR docker_tags.manifest_digest = EXCLUDED.manifest_digest
RETURNING id, created_at, updated_at;

-- name: GetDockerTag :one
SELECT t.id, t.repository_id, t.name, t.manifest_digest, t.created_at, t.updated_at, t.image, t.deleted_at, t.deleted_by, t.arrived_at
FROM docker_tags t
WHERE t.repository_id = $1 AND t.image = $2 AND t.name = $3
  AND t.deleted_at IS NULL
  AND EXISTS (
      SELECT 1 FROM docker_manifests m
      WHERE m.repository_id = t.repository_id AND m.image = t.image
        AND m.digest = t.manifest_digest AND m.deleted_at IS NULL
  );

-- The ids of the live tags of an image that point at a manifest: a scan of a
-- docker image is anchored on its tag row (the id the package listing shows), so
-- a pull of the manifest, by tag or by digest, is quarantined with its tags.
-- name: ListDockerTagIDsByDigest :many
SELECT t.id FROM docker_tags t
WHERE t.repository_id = $1 AND t.image = $2 AND t.manifest_digest = $3 AND t.deleted_at IS NULL;

-- name: ListDockerTagsByDigest :many
-- The live tag names of every image in a repository that point at a manifest.
SELECT id, repository_id, image, name, manifest_digest, created_at, updated_at
FROM docker_tags
WHERE repository_id = $1 AND manifest_digest = $2 AND deleted_at IS NULL
ORDER BY image, name, id;

-- name: DeleteDockerTag :exec
DELETE FROM docker_tags WHERE repository_id = $1 AND image = $2 AND name = $3 AND deleted_at IS NULL;

-- name: DeleteDockerTagsByDigest :exec
DELETE FROM docker_tags WHERE repository_id = $1 AND image = $2 AND manifest_digest = $3 AND deleted_at IS NULL;

-- name: ListDockerTags :many
SELECT t.id, t.repository_id, t.name, t.manifest_digest, t.created_at, t.updated_at, t.image, t.deleted_at, t.deleted_by, t.arrived_at
FROM docker_tags t
WHERE t.repository_id = $1 AND t.image = $2
  AND t.deleted_at IS NULL
  AND EXISTS (
      SELECT 1 FROM docker_manifests m
      WHERE m.repository_id = t.repository_id AND m.image = t.image
        AND m.digest = t.manifest_digest AND m.deleted_at IS NULL
  )
ORDER BY t.name ASC
LIMIT $3;

-- name: ListDockerTagsAfter :many
SELECT t.id, t.repository_id, t.name, t.manifest_digest, t.created_at, t.updated_at, t.image, t.deleted_at, t.deleted_by, t.arrived_at
FROM docker_tags t
WHERE t.repository_id = $1 AND t.image = $2 AND t.name > $3
  AND t.deleted_at IS NULL
  AND EXISTS (
      SELECT 1 FROM docker_manifests m
      WHERE m.repository_id = t.repository_id AND m.image = t.image
        AND m.digest = t.manifest_digest AND m.deleted_at IS NULL
  )
ORDER BY t.name ASC
LIMIT $4;

-- name: ListDockerTagsByRepo :many
SELECT t.id, t.repository_id, t.name, t.manifest_digest, t.created_at, t.updated_at, t.image, t.deleted_at, t.deleted_by, t.arrived_at
FROM docker_tags t
WHERE t.repository_id = $1
  AND t.deleted_at IS NULL
  AND EXISTS (
      SELECT 1 FROM docker_manifests m
      WHERE m.repository_id = t.repository_id AND m.image = t.image
        AND m.digest = t.manifest_digest AND m.deleted_at IS NULL
  )
ORDER BY t.image ASC, t.name ASC
LIMIT $2;

-- name: ListDockerManifestsByRepo :many
SELECT dm.id, dm.repository_id, dm.image, dm.digest, dm.media_type, b.sha256 AS blob_sha256, dm.size,
       COALESCE(dm.subject_digest, '') AS subject_digest,
       dm.created_at, dm.updated_at, dm.expires_at
FROM docker_manifests dm
JOIN blobs b ON b.id = dm.blob_id
WHERE dm.repository_id = $1 AND dm.deleted_at IS NULL
ORDER BY dm.created_at;

-- name: TouchDockerBlob :one
-- Marks a blob as just relied on by a client (HEAD probe, re-push, mount) so
-- registry GC leaves it alone for its grace period. No row means the blob has
-- been removed and the client must upload it again.
UPDATE docker_blobs SET last_used_at = now()
WHERE repository_id = $1 AND digest = $2
RETURNING id;

-- name: LinkDockerBlobImages :exec
-- Records that the image may serve and reference the blobs (see
-- docker_blob_images). Digests the repository does not hold are skipped.
INSERT INTO docker_blob_images (repository_id, image, digest)
SELECT b.repository_id, sqlc.arg(image)::text, b.digest
FROM docker_blobs b
WHERE b.repository_id = sqlc.arg(repository_id)::uuid AND b.digest = ANY(sqlc.arg(digests)::text[])
ON CONFLICT DO NOTHING;

-- name: DockerBlobVisibleToImage :one
-- Whether the image may serve and reference the blob: it is linked to the
-- image, or it predates docker_blob_images and has no link to any image.
SELECT EXISTS (
    SELECT 1 FROM docker_blob_images i
    WHERE i.repository_id = sqlc.arg(repository_id)::uuid AND i.image = sqlc.arg(image)::text AND i.digest = sqlc.arg(digest)::text
) OR NOT EXISTS (
    SELECT 1 FROM docker_blob_images i
    WHERE i.repository_id = sqlc.arg(repository_id)::uuid AND i.digest = sqlc.arg(digest)::text
) AS visible;

-- name: CountDockerBlobsVisibleToImage :one
-- How many of the digests the repository holds and the image may reference
-- (see DockerBlobVisibleToImage); also marks them as just used, so registry GC
-- keeps them for its grace period. Lock in digest order before changing
-- rows: concurrent pushes can share layers.
WITH locked AS MATERIALIZED (
    SELECT b.id FROM docker_blobs b
    WHERE b.repository_id = sqlc.arg(repository_id)::uuid AND b.digest = ANY(sqlc.arg(digests)::text[])
      AND (
          EXISTS (
              SELECT 1 FROM docker_blob_images i
              WHERE i.repository_id = b.repository_id AND i.image = sqlc.arg(image)::text AND i.digest = b.digest
          )
          OR NOT EXISTS (
              SELECT 1 FROM docker_blob_images i
              WHERE i.repository_id = b.repository_id AND i.digest = b.digest
          )
      )
    ORDER BY b.digest
    FOR NO KEY UPDATE OF b
), visible AS (
    UPDATE docker_blobs b SET last_used_at = now()
    FROM locked
    WHERE b.id = locked.id
    RETURNING b.id
)
SELECT count(*)::bigint AS n FROM visible;

-- name: InsertDockerManifestRefs :exec
-- Records the references of one kind held by a manifest body (see
-- docker_manifest_refs). Idempotent: a re-pushed manifest has the same refs.
INSERT INTO docker_manifest_refs (manifest_id, repository_id, image, kind, digest)
SELECT sqlc.arg(manifest_id)::uuid, sqlc.arg(repository_id)::uuid, sqlc.arg(image)::text, sqlc.arg(kind)::text, d
FROM unnest(sqlc.arg(digests)::text[]) AS d
ON CONFLICT (manifest_id, kind, digest) DO NOTHING;

-- name: ListUnindexedDockerManifests :many
-- Manifests whose references have not been recorded yet (pushed before
-- docker_manifest_refs existed, or restored from a backup). Trashed manifests are
-- included on purpose: their refs must be recorded so they keep their layers alive.
SELECT dm.id, dm.image, dm.digest, b.sha256 AS blob_sha256
FROM docker_manifests dm
JOIN blobs b ON b.id = dm.blob_id
WHERE dm.repository_id = sqlc.arg(repository_id)
  AND dm.id <> ALL(sqlc.arg(skip_manifest_ids)::uuid[])
  AND NOT EXISTS (SELECT 1 FROM docker_manifest_refs r WHERE r.manifest_id = dm.id AND r.kind = 'indexed')
ORDER BY dm.created_at, dm.id
LIMIT sqlc.arg(row_limit);

-- name: ListDockerGCManifests :many
-- Every live manifest of the repository (trashed ones are never GC candidates;
-- purge owns them) with what GC needs to decide its fate:
-- tagged (some tag of the same image points at it, a trashed tag included: the
-- manifest must survive until the tag is purged so a restore never dangles), young (pushed or re-pushed
-- within the grace period) and the child manifests it references (an index).
-- A live dependent tag (cosign .sig/.att/.sbom/.src, referrers tag schema:
-- dependent_tag_re, see internal/ociref) holds its manifest only while its subject
-- manifest exists outside this listing (trashed, or pinned by a release bundle):
-- one that is in the listing is judged with it (dependent_of), so the dependents of
-- a subject that is collected are collected with it.
-- A quarantined manifest is kept like a tagged one.
SELECT dm.id, dm.image, dm.digest,
       COALESCE(dm.subject_digest, '')::text AS subject_digest,
       dm.size,
       b.sha256 AS blob_sha256,
       EXISTS (
           SELECT 1 FROM docker_tags t
           WHERE t.repository_id = dm.repository_id AND t.image = dm.image AND t.manifest_digest = dm.digest
             AND (t.deleted_at IS NOT NULL OR t.name !~ sqlc.arg(dependent_tag_re)::text OR EXISTS (
                 SELECT 1 FROM docker_manifests s
                 WHERE s.repository_id = dm.repository_id AND s.image = dm.image
                   AND s.digest = 'sha256:' || substr(t.name, 8, 64)
                   AND (s.deleted_at IS NOT NULL OR EXISTS (
                       SELECT 1 FROM release_bundle_items rbi
                       JOIN blobs sb ON sb.sha256 = rbi.sha256
                       WHERE sb.id = s.blob_id))
             ))
       ) AS tagged,
       COALESCE((
           SELECT string_agg(DISTINCT 'sha256:' || substr(t.name, 8, 64), ',') FROM docker_tags t
           WHERE t.repository_id = dm.repository_id AND t.image = dm.image AND t.manifest_digest = dm.digest
             AND t.deleted_at IS NULL AND t.name ~ sqlc.arg(dependent_tag_re)::text
       ), '')::text AS dependent_of,
       (dm.updated_at > now() - make_interval(secs => sqlc.arg(grace_seconds)::float8))::boolean AS young,
       COALESCE((
           SELECT string_agg(r.digest, ',') FROM docker_manifest_refs r
           WHERE r.manifest_id = dm.id AND r.kind = 'manifest'
       ), '')::text AS children,
       ((SELECT repository_has_quarantine(sqlc.arg(repository_id)::uuid))
           AND docker_manifest_quarantined(dm.repository_id, dm.image, dm.digest))::boolean AS quarantined
FROM docker_manifests dm
JOIN blobs b ON b.id = dm.blob_id
WHERE dm.repository_id = sqlc.arg(repository_id)::uuid
  AND dm.deleted_at IS NULL
  AND NOT EXISTS (
      SELECT 1 FROM release_bundle_items rbi
      JOIN blobs mb ON mb.sha256 = rbi.sha256
      WHERE mb.id = dm.blob_id
  )
ORDER BY dm.created_at;

-- name: ListDockerGCDeleteRequirements :many
-- What deleting the candidates (the live manifests among ids, whose rows it
-- locks) depends on, against the current state: a candidate (id) may be deleted
-- only if every manifest it needs is deleted too. A candidate needs the indexes
-- that list it, its referrers, its subject and the subjects of its dependent
-- tags (dependent_tag_re); trashed ones count. The nil uuid, which is no
-- manifest, marks a candidate that must stay whatever else goes: pushed within
-- the grace period, quarantined, pinned by a release bundle or held by a tag (a
-- trashed tag included). Every candidate is listed at least once, needing itself.
-- Must run in a transaction holding the repository's exclusive docker lock so a
-- concurrent push cannot register new references before the delete.
WITH candidates AS MATERIALIZED (
    SELECT dm.id, dm.repository_id, dm.image, dm.digest, dm.subject_digest, dm.blob_id, dm.updated_at
    FROM docker_manifests dm
    WHERE dm.repository_id = sqlc.arg(repository_id)::uuid
      AND dm.id = ANY(sqlc.arg(ids)::uuid[])
      AND dm.deleted_at IS NULL
    FOR UPDATE
)
SELECT c.id::uuid AS id, c.id::uuid AS needs FROM candidates c
UNION ALL
SELECT c.id, r.manifest_id FROM candidates c
JOIN docker_manifest_refs r ON r.repository_id = c.repository_id AND r.kind = 'manifest'
    AND r.image = c.image AND r.digest = c.digest
UNION ALL
SELECT c.id, rf.id FROM candidates c
JOIN docker_manifests rf ON rf.repository_id = c.repository_id AND rf.image = c.image AND rf.subject_digest = c.digest
UNION ALL
SELECT c.id, s.id FROM candidates c
JOIN docker_manifests s ON s.repository_id = c.repository_id AND s.image = c.image AND s.digest = c.subject_digest
UNION ALL
SELECT c.id, s.id FROM candidates c
JOIN docker_tags t ON t.repository_id = c.repository_id AND t.image = c.image AND t.manifest_digest = c.digest
    AND t.deleted_at IS NULL AND t.name ~ sqlc.arg(dependent_tag_re)::text
JOIN docker_manifests s ON s.repository_id = c.repository_id AND s.image = c.image
    AND s.digest = 'sha256:' || substr(t.name, 8, 64)
UNION ALL
SELECT c.id, '00000000-0000-0000-0000-000000000000'::uuid FROM candidates c
WHERE c.updated_at > now() - make_interval(secs => sqlc.arg(grace_seconds)::float8)
   OR ((SELECT repository_has_quarantine(sqlc.arg(repository_id)::uuid))
       AND docker_manifest_quarantined(c.repository_id, c.image, c.digest))
   OR EXISTS (
       SELECT 1 FROM release_bundle_items rbi
       JOIN blobs mb ON mb.sha256 = rbi.sha256
       WHERE mb.id = c.blob_id
   )
   OR EXISTS (
       SELECT 1 FROM docker_tags t
       WHERE t.repository_id = c.repository_id AND t.image = c.image AND t.manifest_digest = c.digest
         AND (t.deleted_at IS NOT NULL OR t.name !~ sqlc.arg(dependent_tag_re)::text)
   );

-- name: DeleteDockerManifestsForGC :many
-- Deletes the given live manifests with the live tags that point at them (only
-- dependent tags, if any). The caller has established with
-- ListDockerGCDeleteRequirements, in the same transaction, that each may go.
WITH deleted AS (
    DELETE FROM docker_manifests dm
    WHERE dm.repository_id = sqlc.arg(repository_id)::uuid
      AND dm.id = ANY(sqlc.arg(ids)::uuid[])
      AND dm.deleted_at IS NULL
    RETURNING dm.id, dm.image, dm.digest, dm.size, dm.blob_id
), dropped_tags AS (
    DELETE FROM docker_tags t
    USING deleted d
    WHERE t.repository_id = sqlc.arg(repository_id)::uuid AND t.image = d.image AND t.manifest_digest = d.digest
      AND t.deleted_at IS NULL
)
SELECT d.id, d.image, d.digest, d.size, b.sha256 AS blob_sha256
FROM deleted d
JOIN blobs b ON b.id = d.blob_id;

-- name: ListDockerGCBlobs :many
-- Blob records of the repository that no manifest references any more (ignoring
-- the manifests in exclude_manifest_ids, which the caller is about to delete)
-- and that no client has used within the grace period. Returns nothing while
-- any manifest still has unrecorded references.
SELECT db.digest, b.sha256 AS blob_sha256, b.size_bytes AS size
FROM docker_blobs db
JOIN blobs b ON b.id = db.blob_id
WHERE db.repository_id = sqlc.arg(repository_id)::uuid
  AND db.last_used_at <= now() - make_interval(secs => sqlc.arg(grace_seconds)::float8)
  AND NOT EXISTS (
      SELECT 1 FROM docker_manifest_refs r
      WHERE r.repository_id = db.repository_id AND r.kind = 'blob' AND r.digest = db.digest
        AND r.manifest_id <> ALL(sqlc.arg(exclude_manifest_ids)::uuid[])
  )
  AND NOT EXISTS (
      SELECT 1 FROM docker_manifests dm
      WHERE dm.repository_id = db.repository_id
        AND dm.id <> ALL(sqlc.arg(exclude_manifest_ids)::uuid[])
        AND NOT EXISTS (SELECT 1 FROM docker_manifest_refs x WHERE x.manifest_id = dm.id AND x.kind = 'indexed')
  )
ORDER BY db.last_used_at, db.digest
LIMIT sqlc.arg(row_limit);

-- name: DeleteDockerBlobsForGC :many
-- Deletes the given blob records, re-checking against the current state that no
-- manifest references them and that they are still unused for the grace period.
-- Must run in a transaction holding the repository's exclusive docker lock.
WITH deleted AS (
DELETE FROM docker_blobs db
WHERE db.repository_id = sqlc.arg(repository_id)::uuid
  AND db.digest = ANY(sqlc.arg(digests)::text[])
  AND db.last_used_at <= now() - make_interval(secs => sqlc.arg(grace_seconds)::float8)
  AND NOT EXISTS (
      SELECT 1 FROM docker_manifest_refs r
      WHERE r.repository_id = db.repository_id AND r.kind = 'blob' AND r.digest = db.digest
  )
  AND NOT EXISTS (
      SELECT 1 FROM docker_manifests dm
      WHERE dm.repository_id = db.repository_id
        AND NOT EXISTS (SELECT 1 FROM docker_manifest_refs x WHERE x.manifest_id = dm.id AND x.kind = 'indexed')
  )
RETURNING db.digest, db.blob_id
)
SELECT d.digest, b.sha256 AS blob_sha256, b.size_bytes AS size
FROM deleted d
JOIN blobs b ON b.id = d.blob_id;

-- name: BlobRowExists :one
SELECT EXISTS (SELECT 1 FROM blobs WHERE sha256 = $1);

-- name: DockerBlobHeldOnlyByTrash :one
-- Whether the blob is referenced by manifests of the repository and every one
-- of them is in the trash: it is then not served by digest until a restore.
-- The CASE keeps the cheap answers first: a blob a live manifest references
-- (the common case, a shared layer) ends at the first live row, and a blob no
-- manifest references (an upload not yet claimed) at the first lookup. The last
-- branch guards manifests that predate docker_manifest_refs and have not been
-- indexed yet: their references are unknown, so while a live one exists the
-- repository's blobs are never hidden.
SELECT (CASE
    WHEN EXISTS (
        SELECT 1 FROM docker_manifest_refs r
        JOIN docker_manifests dm ON dm.id = r.manifest_id
        WHERE r.repository_id = sqlc.arg(repository_id)::uuid AND r.kind = 'blob'
          AND r.digest = sqlc.arg(digest)::text AND dm.deleted_at IS NULL
    ) THEN false
    WHEN NOT EXISTS (
        SELECT 1 FROM docker_manifest_refs r
        JOIN docker_manifests dm ON dm.id = r.manifest_id
        WHERE r.repository_id = sqlc.arg(repository_id)::uuid AND r.kind = 'blob'
          AND r.digest = sqlc.arg(digest)::text AND dm.deleted_at IS NOT NULL
    ) THEN false
    ELSE NOT EXISTS (
        SELECT 1 FROM docker_manifests dm
        WHERE dm.repository_id = sqlc.arg(repository_id)::uuid AND dm.deleted_at IS NULL
          AND NOT EXISTS (
              SELECT 1 FROM docker_manifest_refs r
              WHERE r.manifest_id = dm.id AND r.kind = 'indexed'
          )
    )
END)::boolean AS trashed;

-- name: ListDockerCatalog :many
-- One page of the registry catalog: every image of the docker repositories,
-- ordered by distribution name ("<repository>/<image>", just "<repository>"
-- for the default image) after $1, up to $2 names. Hosted repositories list
-- their images with a live manifest (a loose index scan over the live-digest
-- index, one probe per image), proxy repositories the images with a cached
-- manifest (a loose index scan over idx_proxy_cache_docker_image, one probe
-- per image), groups the images of their members under the group's own name.
-- sources lists, per name, the repositories that hold the image (the repository
-- itself unless it is a group): the caller authorizes each of them. The
-- parallel arrays are ordered by source id.
WITH RECURSIVE hosted(repository_id, image) AS (
    SELECT r.id, (SELECT min(m.image) FROM docker_manifests m
                  WHERE m.repository_id = r.id AND m.deleted_at IS NULL)
    FROM repositories r
    WHERE r.format = 'docker' AND r.repo_type = 'hosted' AND r.deleted_at IS NULL AND NOT r.blocked
  UNION ALL
    SELECT h.repository_id, (SELECT min(m.image) FROM docker_manifests m
                             WHERE m.repository_id = h.repository_id AND m.deleted_at IS NULL
                               AND m.image > h.image)
    FROM hosted h
    WHERE h.image IS NOT NULL
),
proxied(repository_id, image) AS (
    SELECT r.id, (SELECT substring(e.cache_key FROM '^(.+)/manifests/[^/]+$') AS img
                  FROM proxy_cache_entries e
                  WHERE e.repository_id = r.id AND e.status_code = 200 AND e.blob_key IS NOT NULL
                    AND substring(e.cache_key FROM '^(.+)/manifests/[^/]+$') IS NOT NULL
                  ORDER BY img LIMIT 1)
    FROM repositories r
    WHERE r.format = 'docker' AND r.repo_type = 'proxy' AND r.deleted_at IS NULL AND NOT r.blocked
  UNION ALL
    SELECT p.repository_id, (SELECT substring(e.cache_key FROM '^(.+)/manifests/[^/]+$') AS img
                             FROM proxy_cache_entries e
                             WHERE e.repository_id = p.repository_id AND e.status_code = 200 AND e.blob_key IS NOT NULL
                               AND substring(e.cache_key FROM '^(.+)/manifests/[^/]+$') > p.image
                             ORDER BY img LIMIT 1)
    FROM proxied p
    WHERE p.image IS NOT NULL
),
held AS (
    SELECT repository_id, image FROM hosted WHERE image IS NOT NULL
    UNION
    SELECT repository_id, image FROM proxied WHERE image IS NOT NULL
),
listed AS (
    SELECT r.id AS repository_id, r.name AS repository_name, r.project_id AS repository_project_id,
           h.image, r.id AS source_id, r.name AS source_name, r.project_id AS source_project_id
    FROM held h
    JOIN repositories r ON r.id = h.repository_id
  UNION ALL
    SELECT g.id, g.name, g.project_id, h.image, mr.id, mr.name, mr.project_id
    FROM repositories g
    JOIN repository_group_members m ON m.group_repo_id = g.id
    JOIN repositories mr ON mr.id = m.member_repo_id AND mr.deleted_at IS NULL AND NOT mr.blocked
    JOIN held h ON h.repository_id = mr.id AND h.image <> ''
    WHERE g.format = 'docker' AND g.repo_type = 'group' AND g.deleted_at IS NULL
),
named AS (
    SELECT l.*,
           (CASE WHEN l.image = '' THEN l.repository_name ELSE l.repository_name || '/' || l.image END) COLLATE "C" AS full_name
    FROM listed l
)
SELECT n.full_name::text AS full_name,
       n.repository_id::uuid AS repository_id,
       n.repository_name::text AS repository_name,
       COALESCE(n.repository_project_id::text, '')::text AS repository_project_id,
       n.image::text AS image,
       array_agg(n.source_id::text ORDER BY n.source_id)::text[] AS source_ids,
       array_agg(n.source_name::text ORDER BY n.source_id)::text[] AS source_names,
       array_agg(COALESCE(n.source_project_id::text, '') ORDER BY n.source_id)::text[] AS source_project_ids
FROM named n
WHERE n.full_name > sqlc.arg(after)::text COLLATE "C"
GROUP BY n.full_name, n.repository_id, n.repository_name, n.repository_project_id, n.image
ORDER BY n.full_name
LIMIT sqlc.arg(page_limit)::int;

-- name: DockerBlobQuarantined :one
-- Whether a live manifest of the repository that references the blob (config or
-- layer) is quarantined, by its own id, its digest or the id of a live tag of
-- its image that points at it (a scan of an image is anchored on its tag row).
-- One statement bounded by the blob's references (idx_docker_manifest_refs_lookup)
-- and the unique (repository_id, artifact_path) lookup per candidate key.
SELECT EXISTS (
    SELECT 1
    FROM docker_manifest_refs r
    JOIN docker_manifests m ON m.id = r.manifest_id AND m.deleted_at IS NULL
    LEFT JOIN docker_tags t ON t.repository_id = m.repository_id AND t.image = m.image
        AND t.manifest_digest = m.digest AND t.deleted_at IS NULL
    JOIN artifact_refs ar ON ar.repository_id = r.repository_id
        AND ar.artifact_path IN (m.id::text, m.digest, t.id::text, '/' || m.id::text, '/' || m.digest, '/' || t.id::text)
    JOIN scan_jobs sj ON sj.artifact_ref_id = ar.id
    WHERE r.repository_id = sqlc.arg(repository_id)::uuid AND r.kind = 'blob'
      AND r.digest = sqlc.arg(digest)::text
      AND (
          EXISTS (SELECT 1 FROM vuln_results vr WHERE vr.scan_job_id = sj.id AND vr.quarantined)
          OR EXISTS (SELECT 1 FROM secret_results sr WHERE sr.scan_job_id = sj.id AND sr.quarantined)
          OR EXISTS (SELECT 1 FROM license_results lr WHERE lr.scan_job_id = sj.id AND lr.quarantined)
      )
)::boolean AS quarantined;

-- name: ListDockerExpiredManifests :many
-- The live manifests whose quay.expires-after deadline has passed. Left out: one a
-- release bundle pins, and one that is a child of a live index that stays (an
-- index is kept when it has no deadline or a later one, or is itself pinned or
-- quarantined). A quarantined manifest does not expire.
SELECT dm.id, dm.image, dm.digest, dm.size, b.sha256 AS blob_sha256
FROM docker_manifests dm
JOIN blobs b ON b.id = dm.blob_id
WHERE dm.repository_id = $1
  AND dm.deleted_at IS NULL
  AND dm.expires_at IS NOT NULL AND dm.expires_at <= now()
  AND NOT EXISTS (SELECT 1 FROM release_bundle_items rbi WHERE rbi.sha256 = b.sha256)
  AND NOT ((SELECT repository_has_quarantine($1::uuid))
      AND docker_manifest_quarantined(dm.repository_id, dm.image, dm.digest))
  AND NOT EXISTS (
      SELECT 1 FROM docker_manifest_refs r
      JOIN docker_manifests pm ON pm.id = r.manifest_id AND pm.deleted_at IS NULL
      JOIN blobs pb ON pb.id = pm.blob_id
      WHERE r.repository_id = dm.repository_id AND r.kind = 'manifest' AND r.image = dm.image AND r.digest = dm.digest
        AND NOT (
            pm.expires_at IS NOT NULL AND pm.expires_at <= now()
            AND NOT EXISTS (SELECT 1 FROM release_bundle_items prbi WHERE prbi.sha256 = pb.sha256)
            AND NOT ((SELECT repository_has_quarantine($1::uuid))
                AND docker_manifest_quarantined(pm.repository_id, pm.image, pm.digest))
        )
  )
ORDER BY dm.created_at;

-- name: ListDockerExpiryDependents :many
-- The live manifests that go with the doomed manifests (ids): their referrers, the
-- manifests held only by their dependent tags (dependent_tag_re) and the children
-- of a doomed index that no live manifest outside ids lists. Never one a release
-- bundle pins, a quarantined one, nor one a tag of its own (trashed included)
-- holds.
SELECT DISTINCT m.id, m.image, m.digest, m.size, b.sha256 AS blob_sha256
FROM docker_manifests doomed
JOIN docker_manifests m
  ON m.repository_id = doomed.repository_id AND m.image = doomed.image
 AND m.deleted_at IS NULL AND m.id <> ALL(sqlc.arg(ids)::uuid[])
JOIN blobs b ON b.id = m.blob_id
WHERE doomed.repository_id = sqlc.arg(repository_id)::uuid
  AND doomed.id = ANY(sqlc.arg(ids)::uuid[])
  AND NOT EXISTS (SELECT 1 FROM release_bundle_items rbi WHERE rbi.sha256 = b.sha256)
  AND NOT ((SELECT repository_has_quarantine(sqlc.arg(repository_id)::uuid))
      AND docker_manifest_quarantined(m.repository_id, m.image, m.digest))
  AND NOT EXISTS (
      SELECT 1 FROM docker_tags own
      WHERE own.repository_id = m.repository_id AND own.image = m.image AND own.manifest_digest = m.digest
        AND own.name !~ sqlc.arg(dependent_tag_re)::text
  )
  AND (
      m.subject_digest = doomed.digest
      OR EXISTS (
          SELECT 1 FROM docker_tags dep
          WHERE dep.repository_id = m.repository_id AND dep.image = m.image AND dep.manifest_digest = m.digest
            AND dep.name ~ sqlc.arg(dependent_tag_re)::text
            AND 'sha256:' || substr(dep.name, 8, 64) = doomed.digest
      )
      OR (
          EXISTS (
              SELECT 1 FROM docker_manifest_refs r
              WHERE r.manifest_id = doomed.id AND r.kind = 'manifest' AND r.image = doomed.image AND r.digest = m.digest
          )
          AND NOT EXISTS (
              SELECT 1 FROM docker_manifest_refs r2
              JOIN docker_manifests pm ON pm.id = r2.manifest_id AND pm.deleted_at IS NULL
              WHERE r2.repository_id = m.repository_id AND r2.kind = 'manifest' AND r2.image = m.image AND r2.digest = m.digest
                AND pm.id <> ALL(sqlc.arg(ids)::uuid[])
          )
      )
  );

-- name: DeleteDockerExpiredManifests :many
-- Deletes the given live manifests with every tag that points at them (trashed
-- ones included), bypassing the registry GC grace period: the push declared the
-- deadline. Must run in a transaction holding the repository's exclusive docker lock.
WITH deleted AS (
    DELETE FROM docker_manifests dm
    WHERE dm.repository_id = sqlc.arg(repository_id)::uuid
      AND dm.id = ANY(sqlc.arg(ids)::uuid[])
      AND dm.deleted_at IS NULL
    RETURNING dm.id, dm.image, dm.digest, dm.size, dm.blob_id
), dropped_tags AS (
    DELETE FROM docker_tags t
    USING deleted d
    WHERE t.repository_id = sqlc.arg(repository_id)::uuid AND t.image = d.image AND t.manifest_digest = d.digest
)
SELECT d.id, d.image, d.digest, d.size, b.sha256 AS blob_sha256
FROM deleted d
JOIN blobs b ON b.id = d.blob_id;

-- name: DockerIndexesOfManifest :many
-- The live image indexes of the repository that list the manifest, newest first.
SELECT dm.digest
FROM docker_manifest_refs r
JOIN docker_manifests dm ON dm.id = r.manifest_id AND dm.deleted_at IS NULL
WHERE r.repository_id = sqlc.arg(repository_id)::uuid AND r.kind = 'manifest' AND r.digest = sqlc.arg(digest)::text
GROUP BY dm.digest
ORDER BY max(dm.created_at) DESC, dm.digest
LIMIT 5;

-- name: DockerImagesByDigest :many
-- The images of hosted and proxy repositories whose manifest has this digest: one
-- row per image, under the name and version its page has. Of its tags, the wanted
-- one wins, then the newest. A hosted image no tag points to has no page; a cached
-- one is listed under its digest. First the image the reference names
-- ("host/repo/image"), then those of the given repository.
SELECT i.repository_id::uuid AS repository_id, i.package::text AS package, i.version::text AS version
FROM (
    (SELECT DISTINCT ON (t.repository_id, t.image) t.repository_id, r.name AS repository, t.image,
            CASE WHEN t.image = '' THEN r.name ELSE r.name || '/' || t.image END AS package, t.name AS version
     FROM docker_manifests m
     JOIN docker_tags t ON t.repository_id = m.repository_id AND t.manifest_digest = m.digest AND t.image = m.image AND t.deleted_at IS NULL
     JOIN repositories r ON r.id = m.repository_id AND r.deleted_at IS NULL
     WHERE m.digest = sqlc.arg(digest)::text AND m.deleted_at IS NULL
     ORDER BY t.repository_id, t.image, t.name = sqlc.arg(tag)::text DESC, t.updated_at DESC, t.name)
    UNION ALL
    (SELECT DISTINCT ON (e.repository_id, e.image) e.repository_id, r.name AS repository, e.image, e.cache_key AS package, '' AS version
     FROM (SELECT c.repository_id, c.cache_key, c.updated_at, substring(c.cache_key FROM '^(.+)/manifests/[^/]+$') AS image,
                  substring(c.cache_key FROM '[^/]+$') AS ref
           FROM proxy_cache_entries c
           WHERE c.blob_key = substr(sqlc.arg(digest)::text, 8) AND c.status_code = 200) e
     JOIN repositories r ON r.id = e.repository_id AND r.deleted_at IS NULL AND r.format = 'docker'
     WHERE e.image IS NOT NULL
     ORDER BY e.repository_id, e.image, e.ref = sqlc.arg(tag)::text DESC, e.ref LIKE 'sha256:%', e.updated_at DESC, e.ref)
) i
ORDER BY right('/' || sqlc.arg(name)::text, length(i.repository || i.image) + CASE WHEN i.image = '' THEN 1 ELSE 2 END)
             = '/' || i.repository || CASE WHEN i.image = '' THEN '' ELSE '/' || i.image END DESC,
         i.repository_id = sqlc.arg(repository_id)::uuid DESC, i.repository, i.image
LIMIT 100;

-- name: DockerContentHeld :one
-- Whether the repository holds the content with this digest ("sha256:<hex>"): a
-- live manifest or a blob pushed to it, or a file cached from its upstream.
SELECT (EXISTS (
    SELECT 1 FROM docker_manifests m
    WHERE m.repository_id = sqlc.arg(repository_id)::uuid AND m.digest = sqlc.arg(digest)::text AND m.deleted_at IS NULL
) OR EXISTS (
    SELECT 1 FROM docker_blobs b
    WHERE b.repository_id = sqlc.arg(repository_id)::uuid AND b.digest = sqlc.arg(digest)::text
) OR EXISTS (
    SELECT 1 FROM proxy_cache_entries e
    WHERE e.repository_id = sqlc.arg(repository_id)::uuid AND e.status_code = 200
      AND e.blob_key = substr(sqlc.arg(digest)::text, 8)
))::bool AS held;
