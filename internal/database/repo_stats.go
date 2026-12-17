// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/openartifact/openartifact/internal/database/dbsqlc"
)

var _ RepoStatsReconciler = (*PostgresDB)(nil)

// proxyCacheSizeTimeout bounds measuring the proxy caches of one batch, so a slow
// measurement leaves the pass time to store the other figures.
const proxyCacheSizeTimeout = time.Minute

// ErrProxyCacheNotMeasured is returned by ReconcileRepoStats for a batch that is
// stored but for the sizes of its proxy caches.
var ErrProxyCacheNotMeasured = errors.New("proxy cache sizes not measured")

var errRepoStatsBatch = errors.New("repo stats batch must be positive")

// RepoStatsReconciler recomputes the stored per-repository figures of the
// repository list. It is implemented by *PostgresDB and found by the repo stats
// worker with a type assertion on Database.
type RepoStatsReconciler interface {
	// ReconcileRepoStats recomputes the figures of up to batch repositories
	// (marked ones first, then the ones whose figures are missing or older than
	// maxAge) and returns how many; a result below batch means nothing more is
	// waiting. When only the proxy caches could not be measured, the other figures
	// are stored and the count comes with ErrProxyCacheNotMeasured; pass
	// retryCaches false from then on, or the next batch takes the same proxies.
	ReconcileRepoStats(ctx context.Context, batch int, maxAge time.Duration, retryCaches bool) (int, error)
}

// repoStatsFigures are the figures of one repository that repo_stats stores;
// cacheSize is 0 for a repository without a proxy cache.
type repoStatsFigures struct {
	packages      int64
	cacheSize     int64
	lastPublished *time.Time
	security      dbsqlc.RepoSecurityCountsRow
}

// ReconcileRepoStats recomputes the repo_stats rows of up to batch repositories
// and returns how many it recomputed; a result below batch means nothing more
// is waiting. The repositories are the ones a write marked in repo_stats_dirty
// (the longest waiting first), then, with room left, the ones whose row is
// missing or was last computed more than maxAge ago, which repairs drift no mark
// announced. A repository deleted since is skipped.
//
// The marks are claimed in the transaction that stores the figures, so a failed
// pass leaves them for the next one, and the figures are read after the claim: a
// write that commits later leaves a new mark that the next pass takes.
//
// The proxy cache sizes are only informative, so failing to measure them does not
// hold back the other figures (the security counts among them): those are stored,
// the last known cache sizes stay, and ErrProxyCacheNotMeasured is returned together
// with the count. Their cache_measured_at then lags refreshed_at, which makes the
// proxies of the batch drifted for every call with retryCaches: a later pass takes
// them, after the repositories waiting longer.
//
// Callers must not run it concurrently for the same database (the worker holds a
// cluster lock); two passes would only recompute the same rows.
func (p *CatalogStore) ReconcileRepoStats(ctx context.Context, batch int, maxAge time.Duration, retryCaches bool) (int, error) {
	if batch < 1 {
		return 0, errRepoStatsBatch
	}

	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin repo stats pass: %w", err)
	}

	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	q := p.q.WithTx(tx)

	ids, err := q.ClaimRepoStatsMarks(ctx, int32(batch)) //nolint:gosec // batch is a small configured size
	if err != nil {
		return 0, fmt.Errorf("claim repo stats marks: %w", err)
	}

	if room := batch - len(ids); room > 0 {
		drifted, err := q.ListDriftedRepoStats(ctx, dbsqlc.ListDriftedRepoStatsParams{
			MaxAgeSeconds: maxAge.Seconds(),
			RetryCaches:   retryCaches,
			Batch:         int32(room), //nolint:gosec // room <= batch
		})
		if err != nil {
			return 0, fmt.Errorf("list drifted repo stats: %w", err)
		}

		ids = appendMissing(ids, drifted)
	}

	if len(ids) == 0 {
		return 0, nil
	}

	figures, err := p.computeRepoStats(ctx, ids)
	if err != nil {
		return 0, err
	}

	cacheErr := p.measureProxyCaches(ctx, ids, figures)

	for _, id := range ids {
		f := figures[id]
		sec := f.security

		var cacheSize *int64
		if cacheErr == nil {
			cacheSize = &f.cacheSize
		}

		if err := q.UpsertRepoStats(ctx, dbsqlc.UpsertRepoStatsParams{
			RepositoryID:      id,
			PackageCount:      f.packages,
			LastPublishedAt:   f.lastPublished,
			VulnCritical:      sec.Critical,
			VulnHigh:          sec.High,
			VulnMedium:        sec.Medium,
			VulnLow:           sec.Low,
			Secrets:           sec.Secrets,
			LicenseViolations: sec.LicenseViolations,
			Quarantined:       sec.Quarantined,
			ScannedAt:         sec.ScannedAt,
			CacheSizeBytes:    cacheSize,
		}); err != nil {
			return 0, fmt.Errorf("store repo stats: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit repo stats pass: %w", err)
	}

	return len(ids), cacheErr
}

// measureProxyCaches adds the proxy cache sizes to the figures, within
// proxyCacheSizeTimeout.
func (p *CatalogStore) measureProxyCaches(ctx context.Context, ids []string, figures map[string]repoStatsFigures) error {
	ctx, cancel := context.WithTimeout(ctx, proxyCacheSizeTimeout)
	defer cancel()

	if err := readFigure(ctx, p, proxyCacheSizeQuery(), ids, figures, func(f *repoStatsFigures, n int64) { f.cacheSize = n }); err != nil {
		return fmt.Errorf("%w: %w", ErrProxyCacheNotMeasured, err)
	}

	return nil
}

// computeRepoStats reads the figures of the repositories, all but the proxy cache
// sizes (measureProxyCaches), from the source tables,
// on the pool (not the claiming transaction), so every statement sees what was
// committed after the claim.
func (p *CatalogStore) computeRepoStats(ctx context.Context, ids []string) (map[string]repoStatsFigures, error) {
	figures := make(map[string]repoStatsFigures, len(ids))

	if err := readFigure(ctx, p, packageCountQuery(), ids, figures, func(f *repoStatsFigures, n int64) { f.packages = n }); err != nil {
		return nil, fmt.Errorf("count packages: %w", err)
	}

	if err := readFigure(
		ctx,
		p,
		lastPublishedQuery(),
		ids,
		figures,
		func(f *repoStatsFigures, at *time.Time) { f.lastPublished = at },
	); err != nil {
		return nil, fmt.Errorf("load last published times: %w", err)
	}

	security, err := p.q.RepoSecurityCounts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("load repository security counts: %w", err)
	}

	for _, s := range security {
		f := figures[s.RepositoryID]
		f.security = s
		figures[s.RepositoryID] = f
	}

	return figures, nil
}

// readFigure runs a statement that yields (repository id, value) rows for the
// repositories and stores every value in the figures of its repository.
func readFigure[T any](ctx context.Context, p *CatalogStore, query string, ids []string, figures map[string]repoStatsFigures,
	set func(*repoStatsFigures, T),
) error {
	return p.queryPairs(ctx, query, ids, func(rows pgx.Rows) error {
		var (
			id    string
			value T
		)

		if err := rows.Scan(&id, &value); err != nil {
			return fmt.Errorf("scan: %w", err)
		}

		f := figures[id]
		set(&f, value)
		figures[id] = f

		return nil
	})
}

// queryPairs runs a statement taking the repository ids as $1 and hands every
// row to scan.
func (p *CatalogStore) queryPairs(ctx context.Context, query string, ids []string, scan func(pgx.Rows) error) error {
	rows, err := p.pool.Query(ctx, query, ids)
	if err != nil {
		return fmt.Errorf("query: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}

	return rows.Err()
}

// appendMissing appends the elements of extra that ids does not hold.
func appendMissing(ids, extra []string) []string {
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		seen[id] = struct{}{}
	}

	for _, id := range extra {
		if _, ok := seen[id]; !ok {
			ids = append(ids, id)
		}
	}

	return ids
}
