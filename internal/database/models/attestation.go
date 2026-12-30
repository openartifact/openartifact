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
	// CreatedAt is when the envelope was first seen; on a write it is that
	// time too (an existing row keeps its own).
	CreatedAt time.Time
	UpdatedAt time.Time
	// SignatureSeen is when keyless signatures of the envelope were first seen,
	// keyed by signature and certificate. It is only set on writes.
	SignatureSeen map[string]time.Time
}

// OCIAttestationState is what a new judgement of an indexed attachment needs to
// know about the stored one.
type OCIAttestationState struct {
	CreatedAt time.Time
	// SignatureSeen is nil when no keyless signature was recorded.
	SignatureSeen map[string]time.Time
	// ManifestID and ManifestDigest are the manifest the row points to.
	ManifestID     string
	ManifestDigest string
	// Trashed is set when that manifest is in the trash.
	Trashed bool
	// Others are the other stored manifests that carried the envelope, newest
	// first, without those in the trash.
	Others []OCIAttestationCarrier
}

// OCIAttestationCarrier is a docker manifest that carries an attachment.
type OCIAttestationCarrier struct {
	ManifestID     string
	ManifestDigest string
}
