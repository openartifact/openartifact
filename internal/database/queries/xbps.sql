-- Xbps packages on the generic tables (see pkg_xbps.go for the mapping): the
-- package is the pkgname, the props.plist fields are package_versions.metadata.
-- Reads hide trashed files.

-- The live .xbps of a file name. uq_package_files_path serves it.
-- name: GetXbpsPackageFile :one
SELECT f.id, f.repository_id, p.name, v.version, f.arch, f.filename, v.metadata,
       b.blob_key, b.sha256 AS blob_sha256, b.size_bytes, f.download_count, f.created_at, f.updated_at
FROM package_files f
JOIN package_versions v ON v.id = f.version_id
JOIN packages p ON p.id = v.package_id
JOIN blobs b ON b.id = f.blob_id
WHERE f.repository_id = $1 AND f.path = $2 AND f.deleted_at IS NULL;

-- name: ListXbpsPackages :many
SELECT f.id, f.repository_id, p.name, v.version, f.arch, f.filename, v.metadata,
       b.blob_key, b.sha256 AS blob_sha256, b.size_bytes, f.download_count, f.created_at, f.updated_at
FROM package_files f
JOIN package_versions v ON v.id = f.version_id
JOIN packages p ON p.id = v.package_id
JOIN blobs b ON b.id = f.blob_id
WHERE f.repository_id = $1 AND f.deleted_at IS NULL
ORDER BY f.arch, p.name, f.filename;

-- name: GetXbpsSigningKey :one
SELECT repository_id, fingerprint, public_key, private_key, created_by, created_at, updated_at
FROM xbps_signing_keys WHERE repository_id = $1;

-- name: CreateXbpsSigningKeyIfAbsent :execrows
INSERT INTO xbps_signing_keys (repository_id, fingerprint, public_key, private_key, created_by)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (repository_id) DO NOTHING;
