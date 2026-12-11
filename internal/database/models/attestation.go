// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package models

import "time"

// Attestation kinds of OCIAttestation.Kind.
const (
	AttestationKindSignature   = "signature"
	AttestationKindAttestation = "attestation"
	AttestationKindSBOM        = "sbom"
)

// Transparency log results of OCIAttestation.TlogStatus. The empty status means
// the repository did not check the log when it verified the attachment.
const (
	// TlogVerified: the entry's inclusion proof leads to a checkpoint the trusted log signed.
	TlogVerified = "verified"
	// TlogSignedTimestamp: only the log's signed entry timestamp verified, there is no inclusion proof.
	TlogSignedTimestamp = "signed_timestamp"
	// TlogMissing: the attachment carries no log entry.
	TlogMissing = "missing"
	// TlogInvalid: the attachment carries log entries but none verifies or records this signature.
	TlogInvalid = "invalid"
)

// OCIAttestation is one signature, in-toto attestation or SBOM attached to a
// docker image, with the outcome of verifying it against the repository's
// attestation trust configuration.
type OCIAttestation struct {
	ID           string
	RepositoryID string
	// Image is the image inside the repository ("" for the default image).
	Image string
	// SubjectDigest is the manifest digest the envelope is about.
	SubjectDigest string
	// AttestationDigest is the digest ("sha256:<hex>") of the signed envelope.
	AttestationDigest string
	// ManifestID is the docker manifest that carries the envelope.
	ManifestID     string
	PredicateType  string
	Kind           string
	SignerIdentity string
	Issuer         string
	Verified       bool
	VerifyError    string
	// PayloadBlob is the blob store key of the envelope.
	PayloadBlob string
	// TlogStatus is the outcome of checking the Rekor log entry (Tlog* constants); empty when not checked.
	TlogStatus string
	// TlogLogIndex is the global index of the verified log entry; nil unless one verified.
	TlogLogIndex *int64
	// TlogIntegratedAt is the signed time the log integrated the entry at; nil unless a signed entry timestamp verified.
	TlogIntegratedAt *time.Time
	// CreatedAt is when the envelope was first seen; on a write it is that
	// time too (an existing row keeps its own).
	CreatedAt time.Time
	UpdatedAt time.Time
}
