// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package federation

import "errors"

var (
	// ErrUnsupportedFormat means the repository format has no federation codec.
	ErrUnsupportedFormat = errors.New("federation does not support this repository format")
	// ErrNotFederated means the repository is not federated.
	ErrNotFederated = errors.New("repository is not federated")
	// ErrNotFound means a peer, token or unit does not exist.
	ErrNotFound = errors.New("not found")
	// ErrConflict means the request conflicts with existing state (duplicate peer name).
	ErrConflict = errors.New("conflict")
	// ErrStale means an incoming change lost against a newer local stamp; the
	// engine drops it.
	ErrStale = errors.New("stale unit")
	// ErrQuarantined means the origin refuses to serve the unit (HTTP 423).
	ErrQuarantined = errors.New("unit is quarantined at the origin")
	// ErrNotReady means the origin holds the unit but cannot serve it yet (HTTP
	// 409): a docker manifest that registry GC has not indexed.
	ErrNotReady = errors.New("unit cannot be served by the origin yet")
	// ErrInvalid means a request failed validation (message is client-safe).
	ErrInvalid = errors.New("invalid")

	errUnexpectedTransport = errors.New("federation: unexpected HTTP transport")
	errDockerNotIndexed    = errors.New("docker manifest is not indexed yet")
	errEngineNoLogger      = errors.New("federation: engine needs a logger")
	errDependencyDepth     = errors.New("dependency chain too deep")
	errDependencyDeleted   = errors.New("dependency was deleted locally")
	errDependencyMissing   = errors.New("dependency is not available at the peer")
	errBlobDigestMismatch  = errors.New("blob digest mismatch at the peer")
	errUnitKindMismatch    = errors.New("unit content kind differs from the log kind")
	errUnitKeyMismatch     = errors.New("unit key differs from the one requested")
	errPullPanic           = errors.New("federation: pull panicked")
	errPartialShort        = errors.New("partial blob is shorter than its recorded length")
	errBadContentRange     = errors.New("malformed Content-Range")
	errRangeMismatch       = errors.New("peer answered a different range than requested")
	errBlobTooShort        = errors.New("peer sent fewer bytes than the unit declares")
	errBlobTooLong         = errors.New("peer sent more bytes than the unit declares")
	errRangeUnsatisfiable  = errors.New("peer cannot satisfy the requested range")
	errPeerResponse        = errors.New("peer answered something unintelligible")
	errPeerConfig          = errors.New("peer settings are not usable")
	errStampInvalid        = errors.New("stamp is outside the bounds of the hybrid logical clock")
	errBlobSize            = errors.New("blob size is not valid")
	errBlobTooLarge        = errors.New("blob exceeds the size limit")
)
