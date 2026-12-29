// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/openartifact/openartifact/internal/database/dbsqlc"
	"github.com/openartifact/openartifact/internal/database/models"
)

// PackageDependencyStore owns the reverse dependencies of Maven packages: the
// poms that were read and the direct dependencies each declares (migrations 041
// and 058).
type PackageDependencyStore struct{ *core }

// ReplacePackageDependencies records the dependencies a pom declares, replacing
// those recorded for the same file or cache entry before. A pom that was
// already read at the same sha256 is left alone, and so is a file or cache entry
// that no longer holds src.SHA256 (a newer pom replaced it, whose own recording
// is the one that counts). A pom read by an older reader is read again. A pom without dependencies is recorded too, so it is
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
			PomSha256: src.SHA256, Incomplete: src.Incomplete, Parser: models.MavenPOMReader, Model: src.Model,
			Refs: src.Refs, Unresolved: src.Unresolved,
		})
	} else {
		sourceID, err = q.UpsertPackageDependencySourceCacheEntry(ctx, dbsqlc.UpsertPackageDependencySourceCacheEntryParams{
			CacheEntryID: src.CacheEntryID, DependentName: src.DependentName, DependentVersion: src.DependentVersion,
			PomSha256: src.SHA256, Incomplete: src.Incomplete, Parser: models.MavenPOMReader, Model: src.Model,
			Refs: src.Refs, Unresolved: src.Unresolved,
		})
	}

	if errors.Is(err, pgx.ErrNoRows) {
		return nil // the same pom was read before, or the file no longer holds this one
	}

	if err != nil {
		return fmt.Errorf("record package dependency source: %w", err)
	}

	if err := replaceDependencies(ctx, q, sourceID, src.RepositoryID, deps); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit package dependencies write: %w", err)
	}

	return nil
}

// replaceDependencies writes deps as the dependencies of a source.
func replaceDependencies(
	ctx context.Context, q *dbsqlc.Queries, sourceID, repoID string, deps []models.PackageDependency,
) error {
	if err := q.DeletePackageDependencies(ctx, sourceID); err != nil {
		return fmt.Errorf("clear package dependencies: %w", err)
	}

	if len(deps) == 0 {
		return nil
	}

	type row struct {
		models.PackageDependency

		// Via is the uuid[] literal.
		Via string `json:"via"`
	}

	rows := make([]row, len(deps))
	for i, d := range deps {
		rows[i] = row{PackageDependency: d, Via: "{" + strings.Join(d.Via, ",") + "}"}
	}

	raw, err := json.Marshal(rows)
	if err != nil {
		return fmt.Errorf("encode package dependencies: %w", err)
	}

	if err := q.InsertPackageDependencies(ctx, dbsqlc.InsertPackageDependenciesParams{
		SourceID: sourceID, RepositoryID: repoID, Dependencies: raw,
	}); err != nil {
		return fmt.Errorf("insert package dependencies: %w", err)
	}

	return nil
}

// ListPackageDependents lists the package versions whose poms declare a
// dependency on opts.Name in the repositories opts.Readable, ordered by name,
// version, repository and declared version. At most opts.Limit rows are
// returned, after opts.Offset.
func (p *PackageDependencyStore) ListPackageDependents(
	ctx context.Context, opts models.PackageDependentsOptions,
) ([]models.PackageDependent, error) {
	rows, err := p.q.ListPackageDependents(ctx, dbsqlc.ListPackageDependentsParams{
		Readable: nonNil(opts.Readable), DependencyName: opts.Name, Version: opts.Version,
		MaxRows: int32(opts.Limit), SkipRows: int32(opts.Offset), //nolint:gosec // G115: the handler bounds both
	})
	if err != nil {
		return nil, fmt.Errorf("list package dependents: %w", err)
	}

	out := make([]models.PackageDependent, len(rows))
	for i, r := range rows {
		out[i] = models.PackageDependent{
			ID: r.ID, Repository: r.RepositoryName, RepositoryType: r.RepositoryType, Name: r.DependentName,
			Version: r.DependentVersion, DeclaredVersion: r.DeclaredVersion, ResolvedVersion: r.ResolvedVersion,
			Scope: r.Scope, Optional: r.Optional, CachePath: r.CacheKey,
		}
	}

	return out, nil
}

// ListMavenDependentEdges lists up to limit poms of the readable repositories
// that declare one of the package versions (names[i], versions[i]; "" any
// version), resolved links and hosted poms first.
func (p *PackageDependencyStore) ListMavenDependentEdges(
	ctx context.Context, readable, names, versions []string, limit int,
) ([]models.MavenDependentEdge, error) {
	rows, err := p.q.ListMavenDependentEdges(ctx, dbsqlc.ListMavenDependentEdgesParams{
		Readable: nonNil(readable), Names: names, Versions: versions,
		MaxRows: int32(limit), //nolint:gosec // G115: a small constant of the walk
	})
	if err != nil {
		return nil, fmt.Errorf("list maven dependent edges: %w", err)
	}

	out := make([]models.MavenDependentEdge, len(rows))
	for i, r := range rows {
		out[i] = models.MavenDependentEdge{
			Target: r.DependencyName, TargetVersion: r.TargetVersion,
			Dependent: models.PackageDependent{
				ID: r.ID, Repository: r.RepositoryName, RepositoryType: r.RepositoryType, Name: r.DependentName,
				Version: r.DependentVersion, DeclaredVersion: r.DeclaredVersion, ResolvedVersion: r.ResolvedVersion,
				Scope: r.Scope, Optional: r.Optional, CachePath: r.CacheKey,
			},
		}
	}

	return out, nil
}

// ListMavenDependencies lists up to limit distinct dependencies the poms of the
// package versions (names[i], versions[i]; "" any version) declare in the
// readable repositories; hostedOnly reads the poms of hosted repositories only.
func (p *PackageDependencyStore) ListMavenDependencies(
	ctx context.Context, readable, names, versions []string, hostedOnly bool, limit int,
) ([]models.MavenDependency, error) {
	rows, err := p.q.ListMavenDependencyNodes(ctx, dbsqlc.ListMavenDependencyNodesParams{
		Readable: nonNil(readable), Names: names, Versions: versions, HostedOnly: hostedOnly,
		MaxRows: int32(limit), //nolint:gosec // G115: a small constant of the walk
	})
	if err != nil {
		return nil, fmt.Errorf("list maven dependencies: %w", err)
	}

	out := make([]models.MavenDependency, len(rows))
	for i, r := range rows {
		out[i] = models.MavenDependency{Name: r.DependencyName, Version: r.ResolvedVersion, Scope: r.Scope, Optional: r.Optional}
	}

	return out, nil
}

// CountIncompletePackageDependencySources counts the poms of the repositories
// that were read incompletely (see PackageDependencySource.Incomplete).
func (p *PackageDependencyStore) CountIncompletePackageDependencySources(ctx context.Context, readable []string) (int, error) {
	n, err := p.q.CountIncompletePackageDependencySources(ctx, nonNil(readable))
	if err != nil {
		return 0, fmt.Errorf("count incomplete package dependency sources: %w", err)
	}

	return int(n), nil
}

// ListStalePOMs lists up to limit read poms that are to be resolved again, in id
// order after afterID.
func (p *PackageDependencyStore) ListStalePOMs(ctx context.Context, afterID string, limit int) ([]models.StalePOM, error) {
	rows, err := p.q.ListStalePackageDependencySources(ctx, dbsqlc.ListStalePackageDependencySourcesParams{
		AfterID: afterOrFirst(afterID), MaxRows: int32(limit), //nolint:gosec // G115: the worker's batch size is a small constant
	})
	if err != nil {
		return nil, fmt.Errorf("list stale poms: %w", err)
	}

	out := make([]models.StalePOM, len(rows))
	for i, r := range rows {
		out[i] = models.StalePOM{ID: r.ID, RepositoryID: r.RepositoryID, Revision: r.Revision, Model: r.Model}
	}

	return out, nil
}

// GetMavenPOMModel returns the model and repository of the stored pom of a
// package version, preferring the repository preferred, and the fingerprint
// SaveResolvedPOM takes; a nil model when no pom of it is stored.
func (p *PackageDependencyStore) GetMavenPOMModel(
	ctx context.Context, name, version, preferred string,
) ([]byte, string, string, error) {
	row, err := p.q.GetMavenPOMModel(ctx, dbsqlc.GetMavenPOMModelParams{Name: name, Version: version, PreferredRepository: preferred})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", "", nil
	}

	if err != nil {
		return nil, "", "", fmt.Errorf("get maven pom model: %w", err)
	}

	return row.Model, row.RepositoryID, row.Fingerprint, nil
}

// SaveResolvedPOM replaces the dependencies of a pom with those of its
// resolution, unless the pom changed or was marked again since it was listed.
// seen holds, by "group:artifact:version", the fingerprint of each pom the
// resolution looked up, "" when there was none.
func (p *PackageDependencyStore) SaveResolvedPOM(
	ctx context.Context, pom models.StalePOM, refs []string, seen map[string]string,
	incomplete bool, deps []models.PackageDependency,
) error {
	lookedUp, err := json.Marshal(seen)
	if err != nil {
		return fmt.Errorf("encode looked up poms: %w", err)
	}

	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin resolved pom write: %w", err)
	}

	defer func() { _ = tx.Rollback(ctx) }()

	q := p.q.WithTx(tx)

	repoID, err := q.MarkPackageDependencySourceResolved(ctx, dbsqlc.MarkPackageDependencySourceResolvedParams{
		ID: pom.ID, Revision: pom.Revision, Refs: refs, Seen: lookedUp, Incomplete: incomplete,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("mark pom resolved: %w", err)
	}

	if err := replaceDependencies(ctx, q, pom.ID, repoID, deps); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit resolved pom write: %w", err)
	}

	return nil
}

// AnnouncePOMs marks the poms that refer to one of up to limit newly read poms
// to be resolved again, and returns how many newly read poms it looked at.
func (p *PackageDependencyStore) AnnouncePOMs(ctx context.Context, limit int) (int, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin pom announcement: %w", err)
	}

	defer func() { _ = tx.Rollback(ctx) }()

	q := p.q.WithTx(tx)

	ids, err := q.ListUnannouncedPackageDependencySources(ctx, int32(limit)) //nolint:gosec // G115: a small constant
	if err != nil {
		return 0, fmt.Errorf("list new poms: %w", err)
	}

	if len(ids) == 0 {
		return 0, nil
	}

	if err := q.AnnouncePackageDependencySources(ctx, ids); err != nil {
		return 0, fmt.Errorf("announce poms: %w", err)
	}

	if err := q.MarkPackageDependencySourcesReferringTo(ctx, ids); err != nil {
		return 0, fmt.Errorf("mark referring poms: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit pom announcement: %w", err)
	}

	return len(ids), nil
}

// MarkChangedPOMReferences marks the poms whose parents or BOMs disappeared or
// came back since they were resolved.
func (p *PackageDependencyStore) MarkChangedPOMReferences(ctx context.Context) (int64, error) {
	n, err := p.q.MarkPackageDependencySourcesWithChangedRefs(ctx)
	if err != nil {
		return 0, fmt.Errorf("mark changed pom references: %w", err)
	}

	return n, nil
}

const (
	// maxPulledInDepth and maxPulledInRows bound the precomputed chains of
	// maven_pulled_in.
	maxPulledInDepth = 12
	maxPulledInRows  = 2_000_000
)

// RebuildMavenPulledIn recomputes what the hosted packages pull in
// (maven_pulled_in), level by level from what their poms declare. Readers see
// the previous content until it commits. truncated reports that a bound was hit.
func (p *PackageDependencyStore) RebuildMavenPulledIn(ctx context.Context) (bool, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin pulled in rebuild: %w", err)
	}

	defer func() { _ = tx.Rollback(ctx) }()

	q := p.q.WithTx(tx)

	if err := q.ClearMavenPulledInBuild(ctx); err != nil {
		return false, fmt.Errorf("clear pulled in build: %w", err)
	}

	truncated := false

	total, err := q.SeedMavenPulledInBuild(ctx, maxPulledInRows+1)
	if err != nil {
		return false, fmt.Errorf("seed pulled in: %w", err)
	}

	for depth, added := int32(1), total; added > 0; depth++ {
		if depth >= maxPulledInDepth || total > maxPulledInRows {
			truncated = true
			break
		}

		// The rows just written have no statistics yet.
		if _, err := tx.Exec(ctx, "ANALYZE maven_pulled_in_build"); err != nil {
			return false, fmt.Errorf("analyze pulled in build: %w", err)
		}

		if added, err = q.ExpandMavenPulledInBuild(ctx, dbsqlc.ExpandMavenPulledInBuildParams{
			Depth: depth, MaxRows: int32(maxPulledInRows + 1 - total), //nolint:gosec // G115: below the row budget
		}); err != nil {
			return false, fmt.Errorf("expand pulled in: %w", err)
		}

		total += added
	}

	if err := q.DeleteStaleMavenPulledIn(ctx); err != nil {
		return false, fmt.Errorf("delete stale pulled in: %w", err)
	}

	if err := q.UpsertMavenPulledIn(ctx); err != nil {
		return false, fmt.Errorf("write pulled in: %w", err)
	}

	if err := q.ClearMavenPulledInBuild(ctx); err != nil {
		return false, fmt.Errorf("clear pulled in build: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit pulled in rebuild: %w", err)
	}

	return truncated, nil
}

// ListFindingPulledIn returns, per index of findings, one hosted package that
// pulls in the finding's package version through readable repositories only.
func (p *PackageDependencyStore) ListFindingPulledIn(
	ctx context.Context, readable []string, findings []models.FindingCoordinates,
) (map[int]models.PulledIn, error) {
	arg := dbsqlc.ListFindingPulledInParams{Readable: nonNil(readable)}
	for _, f := range findings {
		arg.RepositoryIds = append(arg.RepositoryIds, f.RepositoryID)
		arg.ArtifactIds = append(arg.ArtifactIds, f.ArtifactID)
		arg.PackageNames = append(arg.PackageNames, f.PackageName)
		arg.PackageVersions = append(arg.PackageVersions, f.PackageVersion)
	}

	rows, err := p.q.ListFindingPulledIn(ctx, arg)
	if err != nil {
		return nil, fmt.Errorf("list finding pulled in: %w", err)
	}

	out := make(map[int]models.PulledIn, len(rows))
	for _, r := range rows {
		out[int(r.Idx)-1] = models.PulledIn{
			Repository: r.RepositoryName, Name: r.RootName, Version: r.RootVersion, Scope: r.RootScope,
			Optional: r.RootOptional, Resolved: r.Exact,
		}
	}

	return out, nil
}

// ListHostedPOMsWithoutDependencies lists up to limit stored poms of hosted
// maven repositories that were not read yet or were read at another digest, in
// id order after afterID ("" starts from the beginning).
func (p *PackageDependencyStore) ListHostedPOMsWithoutDependencies(
	ctx context.Context, afterID string, limit int,
) ([]models.PendingHostedPOM, error) {
	rows, err := p.q.ListHostedPOMsWithoutDependencies(ctx, dbsqlc.ListHostedPOMsWithoutDependenciesParams{
		AfterID: afterOrFirst(afterID), MaxRows: int32(limit), //nolint:gosec // G115: the worker's batch size is a small constant
		Parser: models.MavenPOMReader,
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
		Parser: models.MavenPOMReader,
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
