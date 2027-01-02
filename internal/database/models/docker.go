// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package models

import "time"

// DockerRepository holds Docker-specific config for a repository.
type DockerRepository struct {
	ID           string    `db:"id"`
	RepositoryID string    `db:"repository_id"`
	CreatedAt    time.Time `db:"created_at"`
}

// DockerBlob represents a content-addressable blob (layer or config).
type DockerBlob struct {
	ID           string `db:"id"`
	RepositoryID string `db:"repository_id"`
	Digest       string `db:"digest"` // sha256:<hex>
	MediaType    string `db:"media_type"`
	Size         int64  `db:"size"`
	BlobSHA256   string `db:"blob_sha256"` // blobstore key
	// Image, when set on create, also links the blob to that image of the
	// repository ("" is the default image); nil records the repository only.
	Image     *string   `db:"-"`
	CreatedAt time.Time `db:"created_at"`
	// Inserted is set by CreateDockerBlob: true when the call created the
	// repository's row, false when the repository already held the blob. Callers
	// that meter storage quota reserve only for a row they inserted.
	Inserted bool `db:"-"`
}

// DockerUpload tracks an in-progress chunked blob upload.
type DockerUpload struct {
	ID           string `db:"id"`
	RepositoryID string `db:"repository_id"`
	// Image is the image the session was started for; every request on the
	// session must come through it.
	Image      string `db:"image"`
	UploadUUID string `db:"upload_uuid"`
	Offset     int64  `db:"offset"`
	// HashState is the marshalled sha256 state of the first Offset bytes; empty
	// while Offset is 0.
	HashState []byte `db:"hash_state"`
	// StageState is the opaque blob store token of the upload object.
	StageState string    `db:"stage_state"`
	CreatedAt  time.Time `db:"created_at"`
	UpdatedAt  time.Time `db:"updated_at"`
}

// DockerManifest stores an OCI or Docker v2 image manifest.
type DockerManifest struct {
	ID            string `db:"id"`
	RepositoryID  string `db:"repository_id"`
	Image         string `db:"image"`  // image name inside the repository; "" is the default image
	Digest        string `db:"digest"` // sha256:<hex>
	MediaType     string `db:"media_type"`
	BlobID        string `db:"blob_id"`
	Size          int64  `db:"size"`
	SubjectDigest string `db:"subject_digest"` // OCI referrers
	// BlobSHA256 is populated only by ListDockerManifestsByRepo (a JOIN with
	// blobs, used for backup export) since BlobID above is a live blobs.id
	// UUID that doesn't survive a restore into a fresh DB.
	BlobSHA256 string `db:"-"`
	// Refs, when set, is recorded together with the manifest in one
	// transaction (see CreateDockerManifest). Nil leaves the manifest
	// unindexed, to be indexed later by registry GC.
	Refs *DockerManifestRefs `db:"-"`
	// RequiredBlobs, when set together with Refs, are the config and layer
	// digests the manifest needs pushed. CreateDockerManifest verifies, under
	// the lock registry GC takes exclusively, that the repository holds each of
	// them for this image, and fails with ErrDockerBlobsMissing otherwise.
	RequiredBlobs []string  `db:"-"`
	CreatedAt     time.Time `db:"created_at"`
	UpdatedAt     time.Time `db:"updated_at"`
	// ExpiresAt is the quay.expires-after deadline the manifest declared when it
	// was pushed; nil when it declares none (or its repository does not honour it).
	ExpiresAt *time.Time `db:"expires_at"`
	// Inserted is set by CreateDockerManifest: true when the call created the
	// live row, false when it refreshed an existing one. Callers that meter
	// storage quota reserve only for a row they inserted.
	Inserted bool `db:"-"`
}

// DockerManifestRefs lists what a manifest body references: blob digests
// (config and layers) and child manifest digests (an index).
type DockerManifestRefs struct {
	Blobs     []string
	Manifests []string
}

// DockerGCManifest is a manifest as seen by registry GC.
type DockerGCManifest struct {
	ID            string
	Image         string
	Digest        string // sha256:<hex>
	SubjectDigest string
	Size          int64
	BlobSHA256    string // blob-store key of the manifest body
	// Tagged: some tag of the same image points at the manifest.
	Tagged bool
	// Young: pushed or re-pushed within the grace period.
	Young bool
	// Quarantined: a scan or license result holds the manifest or a child of it.
	Quarantined bool
	// Children are the digests of the manifests an index references.
	Children []string
	// DependentOf are the subject digests of the live dependent tags (cosign
	// .sig/.att/.sbom/.src, referrers tag schema) pointing at the manifest, when
	// those subjects are still to be judged by this GC run. Tagged is false then
	// unless some other tag holds the manifest.
	DependentOf []string
}

// DockerGCBlob is a blob record of a repository as seen by registry GC.
type DockerGCBlob struct {
	Digest     string // sha256:<hex>
	BlobSHA256 string // blob-store key
	Size       int64
}

// DockerTag is a named reference to a manifest.
type DockerTag struct {
	ID             string    `db:"id"`
	RepositoryID   string    `db:"repository_id"`
	Image          string    `db:"image"` // image name inside the repository; "" is the default image
	Name           string    `db:"name"`
	ManifestDigest string    `db:"manifest_digest"`
	CreatedAt      time.Time `db:"created_at"`
	UpdatedAt      time.Time `db:"updated_at"`
	// KeepExisting makes the store refuse, with database.ErrDuplicate, to
	// move a live tag to another digest.
	KeepExisting bool `db:"-"`
}

// DockerCatalogEntry is one name of the registry catalog: an image of a docker
// repository, "<repository>/<image>" (just the repository for its default
// image). Sources are the repositories that hold the image: the repository
// itself, or for a group its members that do.
type DockerCatalogEntry struct {
	// Name is the distribution name listed in the catalog.
	Name       string
	Repository *Repository
	Image      string
	Sources    []*Repository
}

// StoredImage is an image by the package name and version its page has; an
// image a proxy cached has no version.
type StoredImage struct {
	RepositoryID string
	Package      string
	Version      string
}
