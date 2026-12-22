// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package models

import "time"

// TrashKind names a kind of soft-deletable row. The value is the stable
// identifier used in the trash API (/api/v1/trash/{kind}/{id}) and in audit
// details. The kind of a package format is its storage.Trash.Kind descriptor
// value (one per format); only docker keeps two kinds of its own.
type TrashKind string

const (
	// TrashKindRepository is a whole repository (repositories.deleted_at).
	TrashKindRepository TrashKind = "repository"

	TrashKindMaven             TrashKind = "maven_artifact"
	TrashKindIvy               TrashKind = "ivy_artifact"
	TrashKindSBT               TrashKind = "sbt_artifact"
	TrashKindNPM               TrashKind = "npm_version"
	TrashKindPyPI              TrashKind = "pypi_package"
	TrashKindNuGet             TrashKind = "nuget_package"
	TrashKindGoMod             TrashKind = "go_module"
	TrashKindCargo             TrashKind = "cargo_crate"
	TrashKindComposer          TrashKind = "composer"
	TrashKindRubyGems          TrashKind = "rubygems_gem"
	TrashKindConda             TrashKind = "conda_package"
	TrashKindPacman            TrashKind = "pacman"
	TrashKindAnsible           TrashKind = "ansible"
	TrashKindPub               TrashKind = "pub"
	TrashKindConan             TrashKind = "conan_package"
	TrashKindTerraformModule   TrashKind = "terraform_module"
	TrashKindTerraformProvider TrashKind = "terraform_provider"
	TrashKindNix               TrashKind = "nix_path"
	TrashKindApk               TrashKind = "apk_package"
	TrashKindHelm              TrashKind = "helm_chart"
	TrashKindRaw               TrashKind = "raw_artifact"
	TrashKindDockerManifest    TrashKind = "docker_manifest"
	TrashKindDockerTag         TrashKind = "docker_tag"
	TrashKindRPM               TrashKind = "rpm_package"
	TrashKindDeb               TrashKind = "deb_package"
	TrashKindGitLFS            TrashKind = "gitlfs_object"
	TrashKindCRAN              TrashKind = "cran_package"
	TrashKindSwift             TrashKind = "swift_release"
	TrashKindXbps              TrashKind = "xbps_package"
)

// TrashItem is one entry of the trash listing: a soft-deleted repository or
// package row.
type TrashItem struct {
	// ID is the primary key of the trashed row (the repository id for
	// TrashKindRepository). Together with Kind it addresses the item.
	ID   string
	Kind TrashKind
	// RepositoryID/RepositoryName identify the owning repository (the trashed
	// repository itself for TrashKindRepository).
	RepositoryID   string
	RepositoryName string
	Format         string
	// Name is the human-readable identity of the item: package name, file
	// path, image:tag, or the repository name.
	Name string
	// Version is empty for kinds without a version (raw files, repositories).
	Version   string
	SizeBytes int64
	DeletedAt time.Time
	DeletedBy string
	// PurgeAt is when the purge worker removes the item
	// (DeletedAt + the repository's effective retention).
	PurgeAt time.Time
}

// TrashFilter selects trash listing rows.
type TrashFilter struct {
	// RepositoryID restricts the listing to one repository (its trashed items;
	// the repository itself is never listed in a per-repository view).
	RepositoryID string
	// Kind, when non-empty, restricts the listing to one kind.
	Kind TrashKind
	// IncludeRepositories adds trashed repositories to the listing (global,
	// admin-only view).
	IncludeRepositories bool
	Page                int
	Limit               int
}

// TrashPurgeResult describes a purged item so the caller can free blobs,
// release quota and report the event.
type TrashPurgeResult struct {
	Kind           TrashKind
	ID             string
	RepositoryID   string
	RepositoryName string
	Format         string
	Name           string
	Version        string
	SizeBytes      int64
	// BlobSHA256 lists every blob the purged rows referenced; the caller frees
	// them with storage.SafeDeleteBlob (which keeps blobs still referenced
	// elsewhere).
	BlobSHA256 []string
	// MetadataBlobs lists the generated-metadata blobs (repodata, dists,
	// maven-metadata.xml) of a purged repository with the sizes their rows
	// recorded. They have no blobs row, so the caller frees them with
	// storage.ReclaimMetadataBlob.
	MetadataBlobs []MetadataBlobRef
	// QuotaArtifacts is the number of quota-counted package rows removed
	// (0 for formats that do not enforce quotas); QuotaBytes their size.
	QuotaArtifacts int
	QuotaBytes     int64
}

// TrashRef identifies one expired item for the purge worker.
type TrashRef struct {
	Kind TrashKind
	ID   string
}

// FileDeletion is what a permanent delete of one live package item (listed
// file and, for a version-scoped format, the files that go with it) gives back.
type FileDeletion struct {
	// ID is the listed file id the caller asked to delete.
	ID string
	// BlobSHA256 lists the blobs the deleted files referenced; the caller frees
	// them with storage.SafeDeleteBlob (which keeps blobs still referenced
	// elsewhere).
	BlobSHA256 []string
	// QuotaArtifacts is the number of quota-counted artifacts removed (one per
	// primary file) and QuotaBytes the size of every blob the files held.
	QuotaArtifacts int
	QuotaBytes     int64
}
