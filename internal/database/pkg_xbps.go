// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/openartifact/openartifact/internal/database/dbsqlc"
	"github.com/openartifact/openartifact/internal/database/models"
)

// XbpsStore owns the XBPS (Void Linux) packages and the signing key.
//
// An xbps package lives on the generic package tables (packages P, package_versions
// V, package_files F); there is no side table: the props.plist fields are small, read
// as a whole by the repodata generation and ride in V.metadata. Grain 1:1: one
// <pkgver>.<arch>.xbps is one V and one F, and every version of a pkgname is under
// one P. The mapping:
//
//	P  name, name_key = pkgname; attrs = {}
//	V  version        = version_revision (the part of the pkgver after the name)
//	   version_key    = version_revision|arch
//	   metadata       = the props.plist dictionary as a JSON object (pkgname, pkgver,
//	                    version, architecture, short_desc, run_depends, shlib-provides...)
//	F  path           = filename = <pkgver>.<arch>.xbps
//	   arch           = the package's architecture (noarch included)
//	   blob_id        = the .xbps blob; size_bytes = NULL
//	   part           = ''; checksums = {}; attrs = {}
//	   download_count = the download counter
//
// The .sig2 of a package is not stored: it signs the SHA-256 digest of the file, which
// the blob row holds, so it is computed from the repository key when it is asked for.
type XbpsStore struct{ *core }

// xbpsMediaType is the media type of a stored .xbps.
const xbpsMediaType = "application/octet-stream"

// xbpsPackageRow lists the sqlc row types xbpsPackageFromRow converts; they share the columns of GetXbpsPackageFileRow.
type xbpsPackageRow interface {
	dbsqlc.GetXbpsPackageFileRow | dbsqlc.ListXbpsPackagesRow
}

func xbpsPackageFromRow[R xbpsPackageRow](in R) *models.XbpsPackage {
	row := dbsqlc.GetXbpsPackageFileRow(in)

	return &models.XbpsPackage{
		ID:            row.ID,
		RepositoryID:  row.RepositoryID,
		Name:          row.Name,
		Version:       row.Version,
		Arch:          row.Arch,
		Filename:      row.Filename,
		Props:         row.Metadata,
		BlobKey:       row.BlobKey,
		BlobSHA256:    row.BlobSha256,
		SizeBytes:     row.SizeBytes,
		DownloadCount: row.DownloadCount,
		CreatedAt:     row.CreatedAt,
		UpdatedAt:     row.UpdatedAt,
	}
}

// CreateXbpsPackage stores one .xbps. A live row with the same pkgver and
// architecture is ErrDuplicate.
func (p *XbpsStore) CreateXbpsPackage(ctx context.Context, pkg *models.XbpsPackage) error {
	written, err := p.writePackage(ctx, &PackageWrite{
		RepoID: pkg.RepositoryID,
		Format: "xbps",
		Name:   pkg.Name, NameKey: pkg.Name,
		Version: pkg.Version, VersionKey: pkg.Version + "|" + pkg.Arch,
		VersionMeta: json.RawMessage(pkg.Props),
		Exclusive:   true,
		CreatedAt:   pkg.CreatedAt,
		Files: []FileWrite{{
			Path:     pkg.Filename,
			Filename: pkg.Filename,
			Blob:     BlobWrite{SHA256: pkg.BlobSHA256, Key: pkg.BlobKey, MediaType: xbpsMediaType, Size: pkg.SizeBytes},
			Arch:     pkg.Arch,
		}},
	})
	if err != nil {
		return err
	}

	pkg.ID, pkg.CreatedAt, pkg.UpdatedAt = written.Files[0].ID, written.Files[0].CreatedAt, written.Files[0].UpdatedAt

	return nil
}

// GetXbpsPackageByFilename returns the live package file, or (nil, nil).
func (p *XbpsStore) GetXbpsPackageByFilename(ctx context.Context, repoID, filename string) (*models.XbpsPackage, error) {
	row, err := p.q.GetXbpsPackageFile(ctx, dbsqlc.GetXbpsPackageFileParams{RepositoryID: repoID, Path: filename})

	return mapRow(row, err, "get xbps package", xbpsPackageFromRow)
}

// ListXbpsPackages returns every live package of the repository ordered by
// architecture, name and file name.
func (p *XbpsStore) ListXbpsPackages(ctx context.Context, repoID string) ([]*models.XbpsPackage, error) {
	rows, err := p.q.ListXbpsPackages(ctx, repoID)

	return mapRows(rows, err, "list xbps packages", xbpsPackageFromRow)
}

// DeleteXbpsPackage removes one live package row (and its version and package
// when nothing else holds them). ErrTrashNotFound means no live row was left to
// remove: a concurrent delete has it, and has given its quota back.
func (p *XbpsStore) DeleteXbpsPackage(ctx context.Context, repoID, id string) error {
	n, err := p.deleteLiveFiles(ctx, repoID, nil, []string{id})
	if err != nil {
		return fmt.Errorf("failed to delete xbps package: %w", err)
	}

	if n == 0 {
		return ErrTrashNotFound
	}

	return nil
}

// GetXbpsSigningKey returns the repository's signing key, or (nil, nil).
func (p *XbpsStore) GetXbpsSigningKey(ctx context.Context, repoID string) (*models.XbpsSigningKey, error) {
	row, err := p.q.GetXbpsSigningKey(ctx, repoID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil //nolint:nilnil // standard Go not-found pattern: nil pointer with nil error
	}

	if err != nil {
		return nil, fmt.Errorf("failed to get xbps signing key: %w", err)
	}

	return &models.XbpsSigningKey{
		RepositoryID:  row.RepositoryID,
		Fingerprint:   row.Fingerprint,
		PublicKeyPEM:  row.PublicKey,
		PrivateKeyEnc: row.PrivateKey,
		CreatedBy:     row.CreatedBy,
		CreatedAt:     row.CreatedAt,
		UpdatedAt:     row.UpdatedAt,
	}, nil
}

// CreateXbpsSigningKeyIfAbsent stores the key unless the repository has one;
// created reports whether it did.
func (p *XbpsStore) CreateXbpsSigningKeyIfAbsent(ctx context.Context, k *models.XbpsSigningKey) (bool, error) {
	n, err := p.q.CreateXbpsSigningKeyIfAbsent(ctx, dbsqlc.CreateXbpsSigningKeyIfAbsentParams{
		RepositoryID: k.RepositoryID, Fingerprint: k.Fingerprint,
		PublicKey: k.PublicKeyPEM, PrivateKey: k.PrivateKeyEnc, CreatedBy: k.CreatedBy,
	})

	return rowInserted(n, err, "create xbps signing key")
}
