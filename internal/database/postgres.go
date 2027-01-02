// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/openartifact/openartifact/internal/database/dbsqlc"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/pkg/logger"
)

var (
	ErrSBOMReportNotFound    = errors.New("SBOM report not found")
	ErrLicensePolicyNotFound = errors.New("license policy not found")
)

// toInt32 converts n to int32, saturating at the int32 bounds so out-of-range
// pagination/limit values cannot wrap around.
func toInt32(n int) int32 {
	if n > math.MaxInt32 {
		return math.MaxInt32
	}

	if n < math.MinInt32 {
		return math.MinInt32
	}

	return int32(n)
}

// core is the connection state every domain store shares: the pools, the
// sqlc queries, the logger and the cross-store caches and settings. A backup
// snapshot view (BeginBackupSnapshot) is a second core bound to the snapshot.
type core struct {
	db *sql.DB
	// pool is what the pgx-native queries run on: the shared pool, or the single
	// transaction of a backup snapshot (see BeginBackupSnapshot).
	pool pgxQuerier
	// rawPool is the shared pgx pool itself (closed by Close, source of the
	// connection settings of snapshot connections); nil on a snapshot view.
	rawPool *pgxpool.Pool
	q       *dbsqlc.Queries
	log     *logger.Logger

	// authCache serves the per-request auth lookups (see auth_cache.go).
	authCache authCache

	// downloads batches the package-file download counters (see download_counts.go).
	downloads downloadCounter

	// trashDefaultDays is the retention, in days, of repositories without their
	// own trash_retention_days (see SetTrashRetentionDays).
	trashDefaultDays atomic.Int32

	// blobDeletionGrace is how long the bytes of a deleted blob are kept before
	// the sweeper may remove them, in nanoseconds (see SetBlobDeletionGrace).
	blobDeletionGrace atomic.Int64

	// lockSlots bounds how many blob-lock transactions (WithBlobLocks,
	// DeleteBlobIfUnreferenced) and vulnerability scan attempt locks
	// (LockVulnScanAttempt, held for a whole scan, which writes its result
	// through the same pool; it takes a slot without waiting) may hold a pooled
	// connection at once. The callback of a blob lock, and the writes of a
	// scan, need further connections of the same pool; if every connection
	// were pinned by a lock holder waiting for one, the pool
	// would deadlock. Keeping holders at half the pool leaves the rest for
	// their callbacks. nil means the pool is unbounded.
	//
	// The bound holds only if a callback does not itself take a slot: inside a
	// WithBlobLocks callback or a FlipBlobPlacement verify, never call
	// WithBlobLock(s), SafeDeleteBlob, DeleteBlobIfUnreferenced or
	// FlipBlobPlacement. A nested holder waits for a slot while holding one, and
	// once the concurrent outer holders fill the slots none of them can proceed.
	// Do the delete after the callback returns.
	lockSlots chan struct{}
}

func NewPostgresDB(cfg DatabaseConfig, log *logger.Logger) (*PostgresDB, error) {
	poolCfg, err := poolConfig(cfg)
	if err != nil {
		return nil, err
	}

	// sql.DB via pgx stdlib — for migrate.go, GetDB(), manual queries. It is
	// built from the parsed pgx config, so no DSN string is ever re-parsed.
	db := stdlib.OpenDB(*poolCfg.ConnConfig.Copy())

	configureSQLPool(db, cfg)

	if err := waitForDatabase(context.Background(), cfg.ConnectTimeout, db.PingContext, sleepContext, log); err != nil {
		_ = db.Close()

		return nil, fmt.Errorf("failed to ping database: %w", err)
	}

	// pgxpool for sqlc-generated queries (requires pgx-native connection),
	// bounded by the same configured limits.
	pool, err := pgxpool.NewWithConfig(context.Background(), poolCfg)
	if err != nil {
		_ = db.Close()

		return nil, fmt.Errorf("failed to create pgx pool: %w", err)
	}

	var lockSlots chan struct{}
	if cfg.MaxOpenConns > 0 {
		lockSlots = make(chan struct{}, max(1, cfg.MaxOpenConns/2))
	}

	c := &core{
		db:        db,
		pool:      pool,
		rawPool:   pool,
		q:         dbsqlc.New(pool),
		log:       log,
		lockSlots: lockSlots,
		authCache: authCache{ttl: time.Duration(cfg.AuthCacheTTLMillis) * time.Millisecond},
	}
	c.downloads.interval = cfg.DownloadCountFlushInterval

	return newPostgresDB(c), nil
}

// sqlIdleTimeout is how long a surplus database/sql connection may sit idle
// before it is closed.
const sqlIdleTimeout = 5 * time.Minute

// configureSQLPool applies the connection limits to the database/sql handle.
//
// database/sql closes a connection the moment it is returned to a full idle
// list. The per-request authentication queries (token, user, groups) run on
// this handle with as many concurrent callers as there are in-flight
// requests, so an idle cap far below MaxOpenConns turns every burst into a
// stream of connect + SCRAM handshake + close cycles (measured: ~170 new
// backends in 6 s at 32 concurrent clients). Idle connections are therefore
// kept up to MaxOpenConns and shrink back only after sqlIdleTimeout;
// MaxIdleConns keeps its meaning for the pgx pool's warm minimum.
func configureSQLPool(db *sql.DB, cfg DatabaseConfig) {
	db.SetMaxOpenConns(cfg.MaxOpenConns)
	db.SetMaxIdleConns(max(cfg.MaxIdleConns, cfg.MaxOpenConns))
	db.SetConnMaxIdleTime(sqlIdleTimeout)
	db.SetConnMaxLifetime(time.Duration(cfg.ConnMaxLifetimeMinutes) * time.Minute)
}

// GetDB returns the underlying sql.DB connection.
func (p *core) GetDB() *sql.DB {
	return p.db
}

// PoolStat reads the statistics of the shared pgx pool (for the
// openartifact_db_pool_* metrics). It must not be called on a backup snapshot
// view, which has no pool of its own.
func (p *core) PoolStat() *pgxpool.Stat {
	return p.rawPool.Stat()
}

// Close writes the pending download counts and closes the database connection.
func (p *core) Close() error {
	if p.rawPool != nil {
		p.stopDownloadCounter()
	}

	if p.rawPool != nil {
		p.rawPool.Close()
		if p.log != nil {
			p.log.Debugw("pgx pool closed")
		}
	}
	return p.db.Close()
}

// Ping checks if the database is accessible.
func (p *core) Ping(ctx context.Context) error {
	return p.db.PingContext(ctx)
}

// BeginTx starts a new transaction.
func (p *core) BeginTx(ctx context.Context) (Transaction, error) {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to begin transaction: %w", err)
	}

	return &PostgresTx{tx: tx}, nil
}

// inTx runs fn in a transaction: it commits when fn returns nil and rolls back
// when fn returns an error.
func (p *core) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	if err := fn(tx); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}

// Migrate runs database migrations, then revokes the project tokens whose role
// is above what their creator holds. The check runs in Go because it judges
// permission patterns; repeating it changes nothing.
func (p *core) Migrate(ctx context.Context) error {
	if err := NewMigrator(p.db).Apply(ctx); err != nil {
		return err
	}

	// Cached auth lookups must not outlive a revocation.
	defer p.authCache.invalidate()

	return withTokenRevocation(ctx, p.db, func(*sql.Tx) error { return nil })
}

// repoColumns is the column list every repository read selects; repoScanDest
// returns the matching Scan destinations.
const repoColumns = `id, name, format, description, COALESCE(public, false), COALESCE(allow_full_unpublish, false),
	COALESCE(repo_type, 'hosted'), COALESCE(upstream_url, ''), array_to_string(upstream_urls, E'\n'),
	COALESCE(upstream_username, ''), COALESCE(upstream_password_enc,
	''), COALESCE(cache_ttl_seconds, 3600), COALESCE(negative_cache_ttl_seconds, 60), COALESCE(max_stale_seconds, 604800),
	min_age_hours, retain_cached_files, cache_max_age_days, cache_max_idle_days, skip_metadata_only_findings,
	npm_audit_upstream, array_to_string(upstream_key_urls, E'\n'), upstream_proxy_mode, upstream_proxy_url,
	upstream_proxy_username, upstream_proxy_password_enc, curation_mode, COALESCE(blocked, false), project_id,
	presign_downloads, trash_retention_days,
	immutable_releases, merge_proxy_versions, login_challenge, sign_packages, honour_quay_expiry, federated, deleted_at,
	COALESCE(deleted_by, ''),
	created_at, updated_at, deploy_target_id,
	COALESCE((SELECT t.name FROM repositories t WHERE t.id = repositories.deploy_target_id AND t.deleted_at IS NULL), '')`

func repoScanDest(r *models.Repository) []any {
	return []any{
		&r.ID,
		&r.Name,
		&r.Format,
		&r.Description,
		&r.Public,
		&r.AllowFullUnpublish,
		&r.RepoType,
		&r.UpstreamURL,
		(*textLines)(&r.UpstreamURLs),
		&r.UpstreamUsername,
		&r.UpstreamPasswordEnc,
		&r.CacheTTLSeconds,
		&r.NegativeCacheTTLSeconds,
		&r.MaxStaleSeconds,
		&r.MinAgeHours,
		&r.RetainCachedFiles,
		&r.CacheMaxAgeDays,
		&r.CacheMaxIdleDays,
		&r.SkipMetadataOnlyFindings,
		&r.NPMAuditUpstream,
		(*textLines)(&r.UpstreamKeyURLs),
		&r.UpstreamProxyMode,
		&r.UpstreamProxyURL,
		&r.UpstreamProxyUsername,
		&r.UpstreamProxyPasswordEnc,
		&r.CurationMode,
		&r.Blocked,
		&r.ProjectID,
		&r.PresignDownloads,
		&r.TrashRetentionDays,
		&r.ImmutableReleases,
		&r.MergeProxyVersions,
		&r.LoginChallenge,
		&r.SignPackages,
		&r.HonourQuayExpiry,
		&r.Federated,
		&r.DeletedAt,
		&r.DeletedBy,
		&r.CreatedAt,
		&r.UpdatedAt,
		&r.DeployTargetID,
		&r.DeployTarget,
	}
}

// textLines scans a text[] column selected with array_to_string(col, E'\n'),
// for values that cannot hold a newline. An empty array is nil.
type textLines []string

// Scan implements sql.Scanner.
func (l *textLines) Scan(src any) error {
	var s sql.NullString
	if err := s.Scan(src); err != nil {
		return fmt.Errorf("scan text array: %w", err)
	}

	*l = nil
	if s.String != "" {
		*l = strings.Split(s.String, "\n")
	}

	return nil
}

func isUUID(s string) bool { return uuid.Validate(s) == nil }

// orNow returns t, or the current time when the caller left it unset, so an
// upsert never persists the zero time.
func orNow(t time.Time) time.Time {
	if t.IsZero() {
		return time.Now().UTC()
	}

	return t
}

// createdAtOrNil maps an unset (zero) timestamp to SQL NULL so the INSERT's
// COALESCE(..., now()) applies; callers that carry an origin timestamp (the
// admin-only import path) keep it.
func createdAtOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}

	return &t
}

// blobRefSpecs lists every (table, condition) that references blob alias b. It
// is the single source of truth for both the reference sum (blobRefSumExpr,
// point lookups by sha) and the anti-join (blobUnreferencedExpr, orphan scan);
// a new referrer table is added here once. Package formats need no entry:
// they all share package_files.
var blobRefSpecs = []struct{ table, cond string }{ //nolint:gochecknoglobals // built once, read-only
	// Every package format except docker stores its files here; a trashed row
	// keeps pinning its blob until the purge deletes the row.
	{"package_files", "blob_id = b.id"},
	{"docker_blobs", "blob_id = b.id"},
	{"docker_manifests", "blob_id = b.id"},
	{"nix_pending_nars", "blob_id = b.id"},
	{"release_bundle_items", "sha256 = b.sha256"},
	{"proxy_cache_entries", "blob_key = b.sha256"},
	{"sbom_results", "blob_id = b.id"},
	{"release_bundle_boms", "blob_id = b.id"},
	// Generated metadata (maven-metadata.xml, Packages, ...) lives in the same
	// content-addressed key space but has no blobs row; a blobs row created for
	// byte-identical content must not let its object be deleted.
	{"repository_metadata", "blob_sha256 = b.sha256"},
	{"package_deltas", "delta_sha256 = b.sha256"},
}

// blobUnreferencedExpr is true when no table references blob alias b. NOT
// EXISTS short-circuits at the first hit and never counts, unlike
// blobRefSumExpr = 0.
var blobUnreferencedExpr = buildBlobRefExpr( //nolint:gochecknoglobals // built once, read-only
	" AND\n",
	"NOT EXISTS (SELECT 1 FROM %s WHERE %s)",
)

func buildBlobRefExpr(sep, format string) string {
	parts := make([]string, len(blobRefSpecs))
	for i, r := range blobRefSpecs {
		parts[i] = fmt.Sprintf(format, r.table, r.cond)
	}

	return strings.Join(parts, sep)
}

// rowQuerier is satisfied by *sql.DB and *sql.Tx.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// PostgresTx implements the Transaction interface for PostgreSQL.
type PostgresTx struct {
	tx *sql.Tx
}

// Commit commits the transaction.
func (t *PostgresTx) Commit() error {
	return t.tx.Commit()
}

// Rollback rolls back the transaction.
func (t *PostgresTx) Rollback() error {
	return t.tx.Rollback()
}

// ExecContext executes a query without returning rows.
func (t *PostgresTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return t.tx.ExecContext(ctx, query, args...)
}

// QueryContext executes a query that returns rows.
func (t *PostgresTx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return t.tx.QueryContext(ctx, query, args...)
}

// QueryRowContext executes a query that returns a single row.
func (t *PostgresTx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return t.tx.QueryRowContext(ctx, query, args...)
}

// Helper functions for nullable types with pgx/v5.
func strPtr(s string) *string {
	if s == "" {
		return nil
	}

	return &s
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}

	return *s
}

func vulnScanStatusFromJob(status string) string {
	if status == "running" {
		return "scanning"
	}

	return status
}
