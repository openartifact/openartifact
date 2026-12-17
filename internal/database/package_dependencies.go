// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/openartifact/openartifact/internal/database/dbsqlc"
	"github.com/openartifact/openartifact/internal/database/models"
)

// PackageDependencyStore owns the reverse dependencies of Maven packages: the
// poms that were read and the direct dependencies each declares (migration 039).
type PackageDependencyStore struct{ *core }

// ReplacePackageDependencies records the dependencies a pom declares, replacing
// those recorded for the same file or cache entry before. A pom that was
// already read at the same sha256 is left alone, and so is a file or cache entry
// that no longer holds src.SHA256 (a newer pom replaced it, whose own recording
// is the one that counts). A pom without dependencies is recorded too, so it is
// not read again.
func (p *PackageDependencyStore) ReplacePackageDependencies(
	ctx context.Context, src *models.PackageDependencySource, deps []models.PackageDependency,
) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin package dependencies write: %w", err)
	}

	defer func() { _ = tx.Rollback(ctx) }()

	q := p.q.WithTx(tx)

	var sourceID string

	if src.FileID != "" {
		sourceID, err = q.UpsertPackageDependencySourceFile(ctx, dbsqlc.UpsertPackageDependencySourceFileParams{
			FileID: src.FileID, DependentName: src.DependentName, DependentVersion: src.DependentVersion,
			PomSha256: src.SHA256, Incomplete: src.Incomplete,
		})
	} else {
		sourceID, err = q.UpsertPackageDependencySourceCacheEntry(ctx, dbsqlc.UpsertPackageDependencySourceCacheEntryParams{
			CacheEntryID: src.CacheEntryID, DependentName: src.DependentName, DependentVersion: src.DependentVersion,
			PomSha256: src.SHA256, Incomplete: src.Incomplete,
		})
	}

	if errors.Is(err, pgx.ErrNoRows) {
		return nil // the same pom was read before, or the file no longer holds this one
	}

	if err != nil {
		return fmt.Errorf("record package dependency source: %w", err)
	}

	if err := q.DeletePackageDependencies(ctx, sourceID); err != nil {
		return fmt.Errorf("clear package dependencies: %w", err)
	}

	if len(deps) > 0 {
		names, versions, scopes := make([]string, len(deps)), make([]string, len(deps)), make([]string, len(deps))
		for i, d := range deps {
			names[i], versions[i], scopes[i] = d.Name, d.DeclaredVersion, d.Scope
		}

		if err := q.InsertPackageDependencies(ctx, dbsqlc.InsertPackageDependenciesParams{
			SourceID: sourceID, RepositoryID: src.RepositoryID, Names: names, Versions: versions, Scopes: scopes,
		}); err != nil {
			return fmt.Errorf("insert package dependencies: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit package dependencies write: %w", err)
	}

	return nil
}

// ListPackageDependents lists the package versions of a repository whose poms
// declare a dependency on opts.Name, ordered by name, version and declared
// version. At most opts.Limit rows are returned, after opts.Offset.
func (p *PackageDependencyStore) ListPackageDependents(
	ctx context.Context, opts models.PackageDependentsOptions,
) ([]models.PackageDependent, error) {
	rows, err := p.q.ListPackageDependents(ctx, dbsqlc.ListPackageDependentsParams{
		RepositoryID: opts.RepoID, DependencyName: opts.Name, Version: opts.Version,
		MaxRows: int32(opts.Limit), SkipRows: int32(opts.Offset), //nolint:gosec // G115: the handler bounds both
	})
	if err != nil {
		return nil, fmt.Errorf("list package dependents: %w", err)
	}

	out := make([]models.PackageDependent, len(rows))
	for i, r := range rows {
		out[i] = models.PackageDependent{
			ID: r.ID, Name: r.DependentName, Version: r.DependentVersion, DeclaredVersion: r.DeclaredVersion, Scope: r.Scope,
			CachePath: r.CacheKey,
		}
	}

	return out, nil
}

// CountIncompletePackageDependencySources counts the poms of a repository that
// were read incompletely (see PackageDependencySource.Incomplete).
func (p *PackageDependencyStore) CountIncompletePackageDependencySources(ctx context.Context, repoID string) (int, error) {
	n, err := p.q.CountIncompletePackageDependencySources(ctx, repoID)
	if err != nil {
		return 0, fmt.Errorf("count incomplete package dependency sources: %w", err)
	}

	return int(n), nil
}

// ListHostedPOMsWithoutDependencies lists up to limit stored poms of hosted
// maven repositories that were not read yet or were read at another digest, in
// id order after afterID ("" starts from the beginning).
func (p *PackageDependencyStore) ListHostedPOMsWithoutDependencies(
	ctx context.Context, afterID string, limit int,
) ([]models.PendingHostedPOM, error) {
	rows, err := p.q.ListHostedPOMsWithoutDependencies(ctx, dbsqlc.ListHostedPOMsWithoutDependenciesParams{
		AfterID: afterOrFirst(afterID), MaxRows: int32(limit), //nolint:gosec // G115: the worker's batch size is a small constant
	})
	if err != nil {
		return nil, fmt.Errorf("list hosted poms without dependencies: %w", err)
	}

	out := make([]models.PendingHostedPOM, len(rows))
	for i, r := range rows {
		out[i] = models.PendingHostedPOM{
			FileID: r.FileID, RepositoryID: r.RepositoryID, DependentName: r.DependentName,
			DependentVersion: r.DependentVersion, SHA256: r.Sha256,
		}
	}

	return out, nil
}

// ListCachedPOMsWithoutDependencies lists up to limit cached poms of maven proxy
// repositories that were not read yet or were read at another digest, in id
// order after afterID.
func (p *PackageDependencyStore) ListCachedPOMsWithoutDependencies(
	ctx context.Context, afterID string, limit int,
) ([]models.PendingCachedPOM, error) {
	rows, err := p.q.ListCachedPOMsWithoutDependencies(ctx, dbsqlc.ListCachedPOMsWithoutDependenciesParams{
		AfterID: afterOrFirst(afterID), MaxRows: int32(limit), //nolint:gosec // G115: the worker's batch size is a small constant
	})
	if err != nil {
		return nil, fmt.Errorf("list cached poms without dependencies: %w", err)
	}

	out := make([]models.PendingCachedPOM, len(rows))
	for i, r := range rows {
		out[i] = models.PendingCachedPOM{CacheEntryID: r.CacheEntryID, RepositoryID: r.RepositoryID, CacheKey: r.CacheKey, SHA256: r.Sha256}
	}

	return out, nil
}

// afterOrFirst is the keyset position of a listing that starts after id, or at
// the beginning for "": the nil UUID sorts before every other.
func afterOrFirst(id string) string {
	if id == "" {
		return "00000000-0000-0000-0000-000000000000"
	}

	return id
}
