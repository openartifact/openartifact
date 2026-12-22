// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package models

import "time"

// XbpsPackage is one .xbps file of a Void Linux repository.
type XbpsPackage struct {
	ID           string
	RepositoryID string
	// Name is the pkgname, Version the "version_revision" of the pkgver.
	Name    string
	Version string
	// Arch is the package's own architecture, noarch for a package that runs on every one.
	Arch string
	// Filename is "<pkgver>.<arch>.xbps".
	Filename string
	// Props is the props.plist of the package as a JSON object.
	Props         []byte
	BlobKey       string
	BlobSHA256    string
	SizeBytes     int64
	DownloadCount int64
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// XbpsSigningKey is the package signing key of one XBPS repository.
type XbpsSigningKey struct {
	RepositoryID string
	Fingerprint  string
	PublicKeyPEM string
	// PrivateKeyEnc is the internal/crypto sealed PKCS#8 PEM; it never reaches
	// API responses, backups or sidecars.
	PrivateKeyEnc []byte
	CreatedBy     string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}
