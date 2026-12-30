// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package models

import (
	"encoding/json"
	"time"
)

type BundleState string

const (
	BundleStateDraft    BundleState = "draft"
	BundleStateSealed   BundleState = "sealed"
	BundleStateArchived BundleState = "archived"
)

type PromotionStatus string

const (
	PromotionStatusInProgress PromotionStatus = "in_progress"
	PromotionStatusSuccess    PromotionStatus = "success"
	PromotionStatusFailed     PromotionStatus = "failed"
)

// PipelineStage is one element in a PromotionPipeline.Stages slice.
type PipelineStage struct {
	Name         string `json:"name"`
	RepositoryID string `json:"repo_id"`
	// RequiredChecks names the external checks (BundleCheck) that must all be
	// a live success before a bundle is promoted into the stage.
	RequiredChecks []string `json:"required_checks"`
}

type PromotionPipeline struct {
	ID          string          `db:"id"`
	Name        string          `db:"name"`
	Description string          `db:"description"`
	Stages      []PipelineStage `db:"-"`
	StagesRaw   json.RawMessage `db:"stages"`
	CreatedBy   string          `db:"created_by"`
	CreatedAt   time.Time       `db:"created_at"`
	UpdatedAt   time.Time       `db:"updated_at"`
}

type ReleaseBundle struct {
	ID           string      `db:"id"`
	Name         string      `db:"name"`
	Version      string      `db:"version"`
	Description  string      `db:"description"`
	State        BundleState `db:"state"`
	PipelineID   *string     `db:"pipeline_id"`
	CurrentStage *string     `db:"current_stage"`
	CreatedBy    string      `db:"created_by"`
	// CreatorID is the id of the user who created the bundle; empty when that
	// user was deleted. Ownership is decided on it, never on the username.
	CreatorID    string     `db:"creator_id"`
	SealedAt     *time.Time `db:"sealed_at"`
	SealedBy     *string    `db:"sealed_by"`
	ArchivedAt   *time.Time `db:"archived_at"`
	ArchivedBy   *string    `db:"archived_by"`
	GPGKeyID     *string    `db:"gpg_key_id"`
	GPGSignature *string    `db:"gpg_signature"`
	// SignedManifest holds the bytes GPGSignature covers when they cannot be
	// rendered from the bundle's rows (restored bundles); nil otherwise.
	SignedManifest *string `db:"signed_manifest"`
	// RestoreLineage maps each repository id named in SignedManifest to the
	// ids restores have since given that repository, oldest first.
	RestoreLineage map[string][]string `db:"restore_lineage"`
	CreatedAt      time.Time           `db:"created_at"`
	UpdatedAt      time.Time           `db:"updated_at"`
	// BOM is the CycloneDX document attached to the bundle, nil when none is.
	BOM *BundleBOM `db:"-" json:"-"`
}

// BOMSHA256 is the digest of the attached BOM, "" without one.
func (b *ReleaseBundle) BOMSHA256() string {
	if b.BOM == nil {
		return ""
	}

	return b.BOM.SHA256
}

// BundleBOM is the CycloneDX JSON document attached to a release bundle. Its
// bytes are the blob with SHA256; it cannot change once the bundle is sealed.
type BundleBOM struct {
	ID          string    `json:"id"`
	BundleID    string    `json:"bundle_id"`
	SHA256      string    `json:"sha256"`
	SizeBytes   int64     `json:"size_bytes"`
	SpecVersion string    `json:"spec_version"`
	Components  int       `json:"components"`
	UploadedBy  string    `json:"uploaded_by"`
	UploadedAt  time.Time `json:"uploaded_at"`
}

// BundleDependencyTrackPush is the last push of a release bundle to
// Dependency-Track. State is one of the DTrackPush* values.
type BundleDependencyTrackPush struct {
	BundleID       string
	State          string
	Detail         string
	ProjectUUID    string
	ProjectName    string
	ProjectVersion string
	Components     int
	// Latest is whether the push asked for the project to be marked as the
	// latest version.
	Latest      bool
	BOMPushedAt *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// IsMutable returns true only for draft bundles.
func (b *ReleaseBundle) IsMutable() bool { return b.State == BundleStateDraft }

type ReleaseBundleItem struct {
	ID           string    `db:"id"`
	BundleID     string    `db:"bundle_id"`
	SourceRepoID string    `db:"source_repo_id"`
	ComponentID  *string   `db:"component_id"`
	SHA256       string    `db:"sha256"`
	ArtifactPath string    `db:"artifact_path"`
	Format       string    `db:"format"`
	SizeBytes    int64     `db:"size_bytes"`
	AddedBy      string    `db:"added_by"`
	AddedAt      time.Time `db:"added_at"`
}

type BundlePromotion struct {
	ID           string          `db:"id"`
	BundleID     string          `db:"bundle_id"`
	FromStage    *string         `db:"from_stage"`
	ToStage      string          `db:"to_stage"`
	TargetRepoID string          `db:"target_repo_id"`
	Status       PromotionStatus `db:"status"`
	PromotedBy   string          `db:"promoted_by"`
	Notes        string          `db:"notes"`
	ErrorMessage *string         `db:"error_message"`
	ItemCount    int             `db:"item_count"`
	StartedAt    time.Time       `db:"started_at"`
	CompletedAt  *time.Time      `db:"completed_at"`
}

// BundleSignature is the GPG signature a bundle is sealed with. ItemIDs (the
// ids of the items the signed manifest was built from, sorted) pin the item
// set: sealing fails when it changed meanwhile.
type BundleSignature struct {
	KeyFingerprint string
	Signature      string
	ItemIDs        []string
	// BOMSHA256 is the digest of the attached BOM the manifest names, "" for
	// none.
	BOMSHA256 string
}

// BundleItemArtifact is the stored artifact a bundle item names.
type BundleItemArtifact struct {
	// ArtifactID is what SBOMs, scans and properties of the artifact are kept
	// under: "name@version", or "repository[/image]@tag" (else the manifest
	// digest) for a docker image.
	ArtifactID string
	Name       string
	Version    string
	// Filename is the stored file name of a package file.
	Filename string
	// Files are the files of the package version the pinned file belongs to.
	Files []BundleArtifactFile
	// Digest is the manifest digest ("sha256:...") of a docker image, "" else.
	Digest string
}

// BundleArtifactFile is one stored file of a package version.
type BundleArtifactFile struct {
	Format, Filename, SHA256 string
}
