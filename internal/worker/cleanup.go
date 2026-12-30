// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"database/sql"

	"github.com/openartifact/openartifact/internal/cron"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	formatlifecycle "github.com/openartifact/openartifact/internal/format/lifecycle"
	"github.com/openartifact/openartifact/internal/pglock"
	"github.com/openartifact/openartifact/internal/quota"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/internal/trash"
	"github.com/openartifact/openartifact/pkg/logger"
)

// Sentinel errors for cleanup worker.
var (
	ErrRepositoryNotFound = errors.New("repository not found")
	// ErrPolicyNotFound is returned by TriggerPolicy for an unknown policy ID.
	ErrPolicyNotFound = errors.New("cleanup policy not found")
	// ErrPolicyBusy is returned when the policy is already being executed.
	ErrPolicyBusy = errors.New("cleanup policy is already running")
	// ErrCleanupStopping is returned by TriggerPolicy once the worker is shutting down.
	ErrCleanupStopping = errors.New("cleanup worker is shutting down")
)

const (
	policyRunTimeout    = 30 * time.Minute
	policyRecordTimeout = 15 * time.Second
	fallbackInterval    = 24 * time.Hour

	// orphanInterval throttles orphan-blob collection: the unreferenced-blob
	// scan counts references across every package table, which is too heavy
	// to repeat on each one-minute tick.
	orphanInterval = 15 * time.Minute

	// orphanMaxWindows bounds one orphan sweep to this many scan windows
	// (storage.OrphanScanWindow blobs each); a larger table is continued by the
	// next sweep from where this one stopped.
	orphanMaxWindows = 50

	// quotaReconcileInterval throttles the recount of every repository's quota
	// counters from its package rows (database.ReconcileAllStorageUsage). The
	// counters are written with asynchronous commits, so a database crash can
	// leave them off; this is what brings them back. The first run happens on
	// the first tick after startup, which also repairs a crash right before it.
	quotaReconcileInterval = 6 * time.Hour
)

// CleanupStore is the part of the database CleanupWorker needs.
type CleanupStore interface {
	BlobReferenceCount(ctx context.Context, sha256 string) (int, error)
	DecrementStorageUsage(ctx context.Context, repoID string, sizeBytes int64, artifactCount int) error
	DeleteStaleNixPendingNars(ctx context.Context, before time.Time, limit int) ([]models.NixPendingNar, error)
	GetCleanupPolicy(ctx context.Context, id string) (*models.CleanupPolicy, error)
	GetDB() *sql.DB
	GetRepositoryByID(ctx context.Context, id string) (*models.Repository, error)
	HardDeleteFiles(ctx context.Context, repoID string, ids []string) ([]models.FileDeletion, error)
	ListEnabledCleanupPolicies(ctx context.Context) ([]*models.CleanupPolicy, error)
	ListProjectCleanupRepositories(ctx context.Context, projectID string) ([]string, error)
	MarkPackumentStale(ctx context.Context, packageID string) error
	MarkRepoStale(ctx context.Context, repositoryID string) error
	ReconcileAllStorageUsage(ctx context.Context) (int64, error)
	UpdateCleanupPolicyRunResult(ctx context.Context, id string, deletedCount int, runErr error) error
}

type CleanupWorker struct {
	*lifecycle

	db        CleanupStore
	blobStore storage.BlobStore
	log       *logger.Logger

	wg       sync.WaitGroup // manually triggered policy runs
	trigMu   sync.Mutex     // makes "not stopping" + wg.Go atomic w.r.t. Stop
	stopping bool           // guarded by trigMu

	workers *formatlifecycle.Workers // the metadata workers the format lifecycles notify

	orphanCursor         storage.OrphanCursor // the scheduled sweep's own position in the blobs table
	lastOrphanGC         time.Time            // only touched from the tick goroutine
	lastNixPendingSweep  time.Time            // only touched from the tick goroutine
	lastQuotaReconcileAt time.Time            // only touched from the tick goroutine
}

func NewCleanupWorker(db CleanupStore, blobStore storage.BlobStore, log *logger.Logger) *CleanupWorker {
	return &CleanupWorker{
		lifecycle: newLifecycle(),
		db:        db,
		blobStore: blobStore,
		log:       log,
	}
}

// Start begins the schedule. Only the first call counts.
func (w *CleanupWorker) Start() {
	w.startOnce.Do(w.start)
}

func (w *CleanupWorker) start() {
	go w.runEvery(time.Minute, w.safeCycle)
}

// safeCycle runs one cleanup cycle and contains a panic to that cycle: the
// schedule (policies, orphan GC, quota reconcile) must keep ticking.
func (w *CleanupWorker) safeCycle() {
	defer func() {
		if r := recover(); r != nil {
			w.log.Errorw("panic in cleanup cycle; continuing", "panic", r)
		}
	}()

	ctx, cancel := context.WithTimeout(w.runCtx, policyRunTimeout)
	defer cancel()

	w.runCleanupCycle(ctx)
}

// Stop is idempotent and safe without Start. It also waits for the manually
// triggered policy runs.
func (w *CleanupWorker) Stop() {
	w.trigMu.Lock()
	w.stopping = true
	w.trigMu.Unlock()

	w.lifecycle.Stop()
	w.wg.Wait()
}

func (w *CleanupWorker) runCleanupCycle(ctx context.Context) {
	w.runDuePolicies(ctx)
	now := time.Now()

	w.collectOrphansIfDue(ctx, now)
	w.sweepNixPendingNarsIfDue(ctx, now)
	w.reconcileQuotasIfDue(ctx, now)
}

// reconcileQuotasIfDue recounts every repository's quota usage from its package
// rows, at most once per quotaReconcileInterval. Concurrent replicas are
// serialized by the database call, so running it on each is harmless.
func (w *CleanupWorker) reconcileQuotasIfDue(ctx context.Context, now time.Time) {
	if ctx.Err() != nil || now.Sub(w.lastQuotaReconcileAt) < quotaReconcileInterval {
		return
	}

	w.lastQuotaReconcileAt = now

	corrected, err := w.db.ReconcileAllStorageUsage(ctx)
	if err != nil {
		w.log.Warnw("quota usage reconcile failed", "error", err)

		return
	}

	if corrected > 0 {
		w.log.Infow("corrected drifted quota usage counters", "repositories", corrected)
	}
}

// collectOrphansIfDue reclaims blobs that no package row references any more
// (storage.OrphanMinAge old, so in-flight uploads are never touched), at most
// once per orphanInterval. Repository deletes also trigger a pass of their own;
// this one catches what those missed (crash, storage error) and orphans left
// by package deletes whose inline cleanup failed.
func (w *CleanupWorker) collectOrphansIfDue(ctx context.Context, now time.Time) {
	if w.blobStore == nil || ctx.Err() != nil || now.Sub(w.lastOrphanGC) < orphanInterval {
		return
	}

	w.lastOrphanGC = now

	// Every replica ticks; the scan is expensive, so only one runs it at a time.
	if w.db.GetDB() != nil {
		release, err := w.acquirePolicyLock(ctx, "orphan-blob-gc")
		if err != nil {
			if !errors.Is(err, ErrPolicyBusy) {
				w.log.Warnw("orphan blob collection: could not take lock", "error", err)
			}

			return
		}
		defer release()
	}

	removed, err := storage.CollectOrphanBlobsSweep(
		ctx, w.db, w.blobStore, &w.orphanCursor, storage.OrphanMinAge, storage.OrphanBatch, orphanMaxWindows)
	if err != nil {
		w.log.Warnw("orphan blob collection failed", "removed", removed, "error", err)
	}

	if removed > 0 {
		w.log.Infow("collected orphan blobs", "removed", removed)
	}
}

func (w *CleanupWorker) runDuePolicies(ctx context.Context) {
	policies, err := w.db.ListEnabledCleanupPolicies(ctx)
	if err != nil {
		w.log.Errorw("failed to list enabled cleanup policies", "error", err)
		return
	}

	for _, policy := range policies {
		if ctx.Err() != nil {
			return
		}

		if w.shouldRunPolicy(policy) {
			w.executePolicy(ctx, policy)
		}
	}
}

func (w *CleanupWorker) shouldRunPolicy(policy *models.CleanupPolicy) bool {
	return w.shouldRunPolicyAt(policy, time.Now())
}

// shouldRunPolicyAt reports whether the policy's cron schedule has fired since
// its last run (or since its creation if it never ran). A policy whose stored
// schedule cannot be parsed falls back to a 24h interval.
func (w *CleanupWorker) shouldRunPolicyAt(policy *models.CleanupPolicy, now time.Time) bool {
	expr := policy.ScheduleCron
	if expr == "" {
		expr = models.DefaultCleanupCron
	}

	base := policy.CreatedAt
	if policy.LastRunAt != nil {
		base = *policy.LastRunAt
	}

	sched, err := cron.Parse(expr)
	if err != nil {
		if w.log != nil {
			w.log.Warnw(
				"invalid cleanup schedule, falling back to daily interval",
				"policy_id",
				policy.ID,
				"schedule_cron",
				expr,
				"error",
				err,
			)
		}

		return policy.LastRunAt == nil || now.Sub(*policy.LastRunAt) > fallbackInterval
	}

	next := sched.Next(base)

	return !next.IsZero() && !now.Before(next)
}

// acquirePolicyLock takes a session-level advisory lock for the policy on a
// dedicated connection, so lock and unlock are guaranteed to run on the same
// session. The returned release func unlocks and returns the connection.
func (w *CleanupWorker) acquirePolicyLock(ctx context.Context, policyID string) (func(), error) {
	release, locked, err := pglock.Try(ctx, w.db.GetDB(), "cleanup:"+policyID)
	if err != nil {
		return nil, fmt.Errorf("failed to acquire cleanup lock: %w", err)
	}

	if !locked {
		return nil, ErrPolicyBusy
	}

	return release, nil
}

func (w *CleanupWorker) executePolicy(ctx context.Context, policy *models.CleanupPolicy) {
	release, err := w.acquirePolicyLock(ctx, policy.ID)
	if err != nil {
		w.log.Debugw("could not acquire lock for cleanup policy", "policy_id", policy.ID, "error", err)
		return
	}
	defer release()

	// The row was listed before the lock was taken, possibly long before: an
	// administrator may have changed the policy since, or another replica may
	// have run it.
	current, err := w.db.GetCleanupPolicy(ctx, policy.ID)
	if err != nil {
		w.log.Warnw("could not reload cleanup policy, leaving it for the next cycle", "policy_id", policy.ID, "error", err)
		return
	}

	if current == nil || !current.Enabled || !w.shouldRunPolicy(current) {
		w.log.Debugw("cleanup policy is not due any more", "policy_id", policy.ID)
		return
	}

	w.runAndRecord(ctx, current)
}

// runAndRecord executes the policy and persists the outcome, except that of a
// run the shutdown of the worker interrupted: recording it would count as the
// run of the current schedule, and the rest would wait for the next one. The
// caller must hold the policy lock.
func (w *CleanupWorker) runAndRecord(ctx context.Context, policy *models.CleanupPolicy) {
	deletedCount, runErr := w.runPolicy(ctx, policy)

	if w.runCtx.Err() != nil {
		w.log.Infow("cleanup policy run interrupted by shutdown", "policy_id", policy.ID, "policy_name", policy.Name,
			"deleted", deletedCount, "error", runErr)

		return
	}

	// Persist the result even when ctx expired mid-run.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), policyRecordTimeout)
	defer cancel()

	if err := w.db.UpdateCleanupPolicyRunResult(rctx, policy.ID, deletedCount, storedRunError(runErr)); err != nil {
		w.log.Errorw("failed to update cleanup policy run result", "policy_id", policy.ID, "error", err)
	}

	//nolint:errorlint // only the unwrapped report: joined with a failure it is an error
	_, onlySkipped := runErr.(*skippedError)

	switch {
	case onlySkipped:
		w.log.Warnw("cleanup policy skipped repositories", "policy_id", policy.ID, "policy_name", policy.Name,
			"deleted", deletedCount, "reason", runErr)
	case runErr != nil:
		w.log.Errorw("cleanup policy execution failed", "policy_id", policy.ID, "policy_name", policy.Name,
			"deleted", deletedCount, "error", runErr)
	default:
		w.log.Infow("cleanup policy executed successfully", "policy_id", policy.ID, "policy_name", policy.Name, "deleted", deletedCount)
	}
}

// TriggerPolicy starts an immediate asynchronous run of the given policy
// (regardless of schedule or enabled flag). It returns ErrPolicyNotFound for an
// unknown policy and ErrPolicyBusy if the policy is already running; the
// outcome is recorded in the policy's last_run_* fields.
func (w *CleanupWorker) TriggerPolicy(ctx context.Context, policyID string) error {
	policy, err := w.db.GetCleanupPolicy(ctx, policyID)
	if err != nil {
		return fmt.Errorf("failed to load cleanup policy: %w", err)
	}

	if policy == nil {
		return ErrPolicyNotFound
	}

	release, err := w.acquirePolicyLock(w.runCtx, policy.ID)
	if err != nil {
		return err
	}

	w.trigMu.Lock()
	defer w.trigMu.Unlock()

	if w.stopping {
		release()
		return ErrCleanupStopping
	}

	w.wg.Go(func() {
		defer release()
		defer func() {
			if r := recover(); r != nil {
				w.log.Errorw("panic in cleanup policy run", "policy_id", policy.ID, "panic", r)
			}
		}()

		rctx, cancel := context.WithTimeout(w.runCtx, policyRunTimeout)
		defer cancel()

		w.runAndRecord(rctx, policy)
	})

	return nil
}

func (w *CleanupWorker) runPolicy(ctx context.Context, policy *models.CleanupPolicy) (int, error) {
	// Never run a policy that could select everything: re-validate what the API
	// enforces, since rows may predate validation.
	if err := policy.Validate(); err != nil {
		return 0, err
	}

	if policy.RepositoryID == "" && policy.ProjectID != "" {
		return w.runProjectPolicy(ctx, policy)
	}

	repo, err := w.db.GetRepositoryByID(ctx, policy.RepositoryID)
	if err != nil {
		return 0, fmt.Errorf("failed to get repository: %w", err)
	}

	if repo == nil {
		return 0, ErrRepositoryNotFound
	}

	t, ok := cleanupTableFor(repo.Format)
	if !ok {
		return 0, fmt.Errorf("%w: %s", errUnsupportedCleanupFormat, repo.Format)
	}

	if err := requireDownloads(policy, repo); err != nil {
		return 0, err
	}

	run, deleted, err := w.deleteArtifacts(ctx, policy, repo, t)
	auditCleanupRun(ctx, policy, repo, run, deleted, err)

	// Also after a partial run: whatever was removed before the error must
	// leave the generated metadata.
	if deleted > 0 {
		w.refreshFormatMetadata(ctx, repo, run)
	}

	return deleted, err
}

// errUnsupportedCleanupFormat: the repository's format has no cleanup support.
var errUnsupportedCleanupFormat = errors.New("unsupported format for cleanup")

// ErrDownloadsNotRecorded: the policy has keep_downloaded_since_days and the
// repository's format does not record downloads. The repository is left alone:
// running the other criteria, or treating it as never downloaded, would remove
// more than the policy says.
var ErrDownloadsNotRecorded = errors.New("keep_downloaded_since_days needs recorded downloads")

func requireDownloads(policy *models.CleanupPolicy, repo *models.Repository) error {
	if policy.KeepDownloadedSinceDays == nil || repotype.Downloads(repo.Format) != repotype.DownloadsNotRecorded {
		return nil
	}

	return fmt.Errorf("%w: %s repositories do not record them", ErrDownloadsNotRecorded, repo.Format)
}

// maxNamedSkips bounds the repositories a run result names.
const maxNamedSkips = 10

// skippedError reports the repositories a project default policy left alone
// because their format does not record downloads.
type skippedError struct{ repos []string }

func (e *skippedError) Error() string {
	names := e.repos
	more := ""

	if len(names) > maxNamedSkips {
		names, more = names[:maxNamedSkips], fmt.Sprintf(" and %d more", len(e.repos)-maxNamedSkips)
	}

	return "skipped, downloads are not recorded for the format: " + strings.Join(names, ", ") + more
}

func (e *skippedError) Unwrap() error { return ErrDownloadsNotRecorded }

// runProjectPolicy applies a project default policy: it is expanded into one
// run per live hosted repository of the project that has no enabled policy of
// its own (a repository-level policy overrides the default, it never adds to
// it), each with that repository's format descriptor. Repositories whose format has
// no cleanup support, or that vanished meanwhile, are skipped; other failures
// do not stop the remaining repositories and are reported together.
func (w *CleanupWorker) runProjectPolicy(ctx context.Context, policy *models.CleanupPolicy) (int, error) {
	repoIDs, err := w.db.ListProjectCleanupRepositories(ctx, policy.ProjectID)
	if err != nil {
		return 0, fmt.Errorf("failed to list project repositories: %w", err)
	}

	total := 0

	var (
		errs    []error
		skipped []string
	)

	for _, repoID := range repoIDs {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}

		perRepo := *policy
		perRepo.RepositoryID = repoID

		n, err := w.runPolicy(ctx, &perRepo)
		total += n

		switch {
		case err == nil, errors.Is(err, errUnsupportedCleanupFormat), errors.Is(err, ErrRepositoryNotFound):
		case errors.Is(err, ErrDownloadsNotRecorded):
			skipped = append(skipped, w.repositoryLabel(ctx, repoID))
		default:
			errs = append(errs, &repositoryError{repoID: repoID, err: err})
		}
	}

	if len(skipped) > 0 {
		errs = append(errs, &skippedError{repos: skipped})
	}

	// Alone, the skip report stays unwrapped so it is logged as a warning.
	switch len(errs) {
	case 0:
		return total, nil
	case 1:
		return total, errs[0]
	default:
		return total, runErrors(errs)
	}
}

// repositoryLabel is "name (format)", the id when the repository cannot be read.
func (w *CleanupWorker) repositoryLabel(ctx context.Context, repoID string) string {
	repo, err := w.db.GetRepositoryByID(ctx, repoID)
	if err != nil || repo == nil {
		return repoID
	}

	return repo.Name + " (" + repo.Format + ")"
}

// cleanupCandidate is a row selected for deletion: its primary key (the listed
// package_files id, or the docker tag id), its package (for the metadata
// refresh), its version (for the immutable-release guard) and the blob IDs it
// holds (for the release-bundle protection).
type cleanupCandidate struct {
	id        string
	name      string
	version   string
	packageID string
	blobIDs   []string
	// stamp is the last change of a docker tag as selected (see
	// candidateSQL.stamp).
	stamp string
	// bytes is the size of the blobs the row references, filled by eligibleCandidates.
	bytes int64
}

// cleanupActor is the deleted_by recorded on rows a cleanup policy moves to the
// trash; there is no HTTP principal in a worker.
const cleanupActor = "cleanup-policy"

// maxKeepSinceDays caps the keep_since_days of the age cutoff. A policy may
// keep up to math.MaxInt32 days, but now() minus more than about 2.4 million
// days is before 4713 BC, which timestamptz cannot hold (the query fails with
// "timestamp out of range"). A million days (about 2700 years) keeps every row
// just the same.
const maxKeepSinceDays = 1_000_000

// selectCandidates returns the rows the policy would delete. A row is selected
// when it is outside the newest keep_last_n versions of its package (if set)
// AND older than keep_since_days (if set) AND its version unused for
// keep_downloaded_since_days (if set), i.e. it is kept when any criterion
// protects it; name_pattern then restricts the selection. The caller has
// checked that the format records downloads (requireDownloads).
func (w *CleanupWorker) selectCandidates(ctx context.Context, policy *models.CleanupPolicy, t cleanupTable) ([]cleanupCandidate, error) {
	var nameRegex *regexp.Regexp

	if policy.NamePattern != "" {
		var err error

		nameRegex, err = regexp.Compile(policy.NamePattern)
		if err != nil {
			return nil, fmt.Errorf("invalid name pattern regex: %w", err)
		}
	}

	args := []any{policy.RepositoryID}
	conds := []string{"NOT prot"}

	if policy.KeepLastN != nil {
		args = append(args, *policy.KeepLastN)
		conds = append(conds, fmt.Sprintf("rk > $%d", len(args)))
	}

	if policy.KeepSinceDays != nil {
		args = append(args, min(*policy.KeepSinceDays, maxKeepSinceDays))
		conds = append(conds, fmt.Sprintf("created_at < now() - make_interval(days => $%d)", len(args)))
	}

	since := ""

	if policy.KeepDownloadedSinceDays != nil {
		args = append(args, t.format, min(*policy.KeepDownloadedSinceDays, maxKeepSinceDays))
		since = fmt.Sprintf("COALESCE((SELECT started_at FROM download_tracking WHERE format = $%d), now())", len(args)-1)
		conds = append(conds, fmt.Sprintf("used_at < now() - make_interval(days => $%d)", len(args)))
	}

	rows, err := w.db.GetDB().QueryContext(ctx, t.sql().query(conds, since), args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query artifacts for deletion: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var candidates []cleanupCandidate

	for rows.Next() {
		c, err := scanCandidate(rows)
		if err != nil {
			return nil, err
		}

		if nameRegex != nil && !nameRegex.MatchString(c.name) {
			continue
		}

		candidates = append(candidates, c)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating artifact rows: %w", err)
	}

	return candidates, nil
}

// scanCandidate reads one row of the candidate query: id, name, version,
// package id, comma-separated blob ids, the artifact count (unused here) and
// the change stamp.
func scanCandidate(rows interface{ Scan(...any) error }) (cleanupCandidate, error) {
	var (
		c         cleanupCandidate
		blobs     string
		artifacts int
	)

	if err := rows.Scan(&c.id, &c.name, &c.version, &c.packageID, &blobs, &artifacts, &c.stamp); err != nil {
		return c, fmt.Errorf("failed to scan artifact row: %w", err)
	}

	if blobs != "" {
		c.blobIDs = strings.Split(blobs, ",")
	}

	return c, nil
}

// trashOutcome is what trashCandidates did with a batch of selected rows.
type trashOutcome int

const (
	// trashHard: the repository keeps no trash (or the database cannot), the
	// row must be deleted permanently.
	trashHard trashOutcome = iota
	// trashMoved: the row sits in the trash now; nothing else to release.
	trashMoved
	// trashSkipped: leave the row alone (already gone, or the move failed).
	trashSkipped
)

// trashCandidates moves cs to the trash, in one transaction, when the
// repository's retention allows it. It returns first the rows it moved, then those that
// must be deleted permanently because the repository keeps no trash. If the
// batch fails the rows are retried one by one, so one bad row cannot keep the
// rest. A row whose own move fails is added to failed and stays: deleting it
// permanently because the soft path broke would defeat the point of the trash.
func (w *CleanupWorker) trashCandidates(
	ctx context.Context,
	repoID string,
	t cleanupTable,
	cs []cleanupCandidate,
	failed *cleanupFailures,
) ([]cleanupCandidate, []cleanupCandidate) {
	outcome, trashed, err := w.moveToTrash(ctx, repoID, t, cs, cleanupActor)

	switch {
	case err == nil && outcome == trashMoved:
		return trashed, nil
	case err == nil && outcome == trashHard:
		return nil, cs
	case err == nil, errors.Is(err, database.ErrTrashNotFound):
		return nil, nil
	case len(cs) == 1 || ctx.Err() != nil:
		w.log.Warnw("failed to move artifacts to trash", "count", len(cs), "first_id", cs[0].id, "error", err)
		failed.add(failedTrash, len(cs))

		return nil, nil
	}

	w.log.Warnw("failed to move artifacts to trash in one batch, retrying one by one", "count", len(cs), "error", err)

	var moved, permanent []cleanupCandidate

	for i := range cs {
		m, p := w.trashCandidates(ctx, repoID, t, cs[i:i+1], failed)
		moved, permanent = append(moved, m...), append(permanent, p...)
	}

	return moved, permanent
}

// moveToTrash is trashCandidates with the failure reported: database.ErrTrashNotFound
// when concurrent deletes removed every row since they were selected. actor is
// recorded as the rows' deleted_by. The rows returned are the ones moved: a
// docker tag pushed again since it was selected stays.
func (w *CleanupWorker) moveToTrash(
	ctx context.Context,
	repoID string,
	t cleanupTable,
	cs []cleanupCandidate,
	actor string,
) (trashOutcome, []cleanupCandidate, error) {
	store, ok := w.db.(database.TrashOps)
	if !ok {
		return trashHard, nil, nil
	}

	ids := make([]string, len(cs))
	for i, c := range cs {
		ids[i] = c.id
	}

	var (
		soft  bool
		err   error
		moved = cs
	)

	if t.docker {
		var trashed []string

		soft, trashed, err = store.TrashDockerTags(ctx, repoID, ids, candidateStamps(cs), actor)
		moved = slices.DeleteFunc(slices.Clone(cs), func(c cleanupCandidate) bool { return !slices.Contains(trashed, c.id) })
	} else {
		soft, err = store.TrashRows(ctx, repoID, t.kind, ids, actor)
	}

	switch {
	case err != nil:
		return trashSkipped, nil, err
	case soft:
		return trashMoved, moved, nil
	default:
		return trashHard, nil, nil
	}
}

func candidateStamps(cs []cleanupCandidate) []string {
	stamps := make([]string, len(cs))
	for i, c := range cs {
		stamps[i] = c.stamp
	}

	return stamps
}

// cleanupRun is the state of one policy run on one repository: the usage the
// run took out of the repository's quota, the packages it removed rows of
// (their generated metadata needs a refresh afterwards) and the rows it failed
// to remove.
type cleanupRun struct {
	released quotaRelease
	// selected counts the rows handled so far, failed those that an error kept.
	selected int
	failed   cleanupFailures
	// touched maps a package (its id, or its name for docker tags) to its name.
	touched map[string]string
	// hard counts the rows removed permanently (not moved to the trash).
	hard int
	// heads are, for a docker run, the manifests the tags about to be removed
	// point at, by tag id; removedHeads the ones of the tags actually removed.
	heads        map[string]dockerHead
	removedHeads []dockerHead
}

func newCleanupRun() *cleanupRun { return &cleanupRun{touched: map[string]string{}} }

// touch records the packages cs belong to, and the manifests of the docker tags
// among them.
func (r *cleanupRun) touch(cs []cleanupCandidate) {
	for _, c := range cs {
		if h, ok := r.heads[c.id]; ok {
			r.removedHeads = append(r.removedHeads, h)
		}

		key := c.packageID
		if key == "" {
			key = c.name
		}

		r.touched[key] = c.name
	}
}

// names returns the touched package names, sorted and without duplicates.
func (r *cleanupRun) names() []string {
	out := make([]string, 0, len(r.touched))
	for _, n := range r.touched {
		out = append(out, n)
	}

	slices.Sort(out)

	return slices.Compact(out)
}

// deleteArtifacts removes the rows the policy selects in repo and returns how
// many. Rows it could not remove do not stop it; they are reported in the error.
func (w *CleanupWorker) deleteArtifacts(
	ctx context.Context,
	policy *models.CleanupPolicy,
	repo *models.Repository,
	t cleanupTable,
) (*cleanupRun, int, error) {
	run := newCleanupRun()

	deleted, err := w.deleteSelected(ctx, policy, repo, t, run)
	if failed := run.failed.err(run.selected); failed != nil {
		// Alone it stays unwrapped, so the stored text is one line.
		if err == nil {
			return run, deleted, failed
		}

		err = runErrors{err, failed}
	}

	return run, deleted, err
}

func (w *CleanupWorker) deleteSelected(
	ctx context.Context,
	policy *models.CleanupPolicy,
	repo *models.Repository,
	t cleanupTable,
	run *cleanupRun,
) (int, error) {
	// Usage of the rows removed so far is handed back to the repository's quota
	// in one update when the run ends, however it ends (finished, timed out,
	// cancelled); a crash in between leaves it to the periodic reconcile.
	defer func() { w.releaseQuota(ctx, policy.RepositoryID, run.released) }()

	toDelete, err := w.selectCandidates(ctx, policy, t)
	if err != nil {
		return 0, err
	}

	totalDeleted, err := w.deleteInChunks(ctx, policy, repo, t, toDelete, run)
	if err != nil || !t.docker {
		return totalDeleted, err
	}

	// The dependent tags (signatures, attestations) of the images just removed
	// go with them, as do those whose image was already gone.
	orphans, err := w.selectOrphanDependents(ctx, policy, run.removedHeads, nil)
	if err != nil {
		return totalDeleted, err
	}

	// Dependents follow their image, whenever they were last pulled.
	dependents := *policy
	dependents.KeepDownloadedSinceDays = nil

	n, err := w.deleteInChunks(ctx, &dependents, repo, t, orphans, run)

	return totalDeleted + n, err
}

// deleteInChunks removes the rows of selected chunk by chunk and returns how
// many it removed. Its error means the run was interrupted; rows that could not
// be removed are counted in run.failed.
func (w *CleanupWorker) deleteInChunks(
	ctx context.Context,
	policy *models.CleanupPolicy,
	repo *models.Repository,
	t cleanupTable,
	selected []cleanupCandidate,
	run *cleanupRun,
) (int, error) {
	total := 0

	for chunk := range slices.Chunk(selected, cleanupChunkSize) {
		if err := ctx.Err(); err != nil {
			return total, fmt.Errorf("cleanup interrupted: %w", err)
		}

		run.selected += len(chunk)
		total += w.deleteChunk(ctx, policy, repo, t, chunk, run)
	}

	return total, nil
}

// cleanupChunkSize is how many selected rows are looked up and deleted per
// batch: a handful of statements per chunk instead of several per row, while
// the bundle-protection answer stays a few seconds old at most.
const cleanupChunkSize = 200

// blobFacts is what the cleanup needs to know about one blob row.
type blobFacts struct {
	// bundled: a release bundle references the blob and pins it.
	bundled bool
	// sizeBytes is the size of the blob.
	sizeBytes int64
}

// deleteChunk removes the rows of chunk the policy may remove and returns how
// many it removed (or moved to the trash). The blob facts of the whole chunk
// come from one query; the rows go with one transaction; the underlying blobs
// leave storage only when no other row still references them.
func (w *CleanupWorker) deleteChunk(
	ctx context.Context,
	policy *models.CleanupPolicy,
	repo *models.Repository,
	t cleanupTable,
	chunk []cleanupCandidate,
	run *cleanupRun,
) int {
	facts, err := w.loadBlobFacts(ctx, chunk)
	if err != nil {
		// A failed protection check protects: deleting on doubt cannot be undone.
		return w.skipBatch(run, repo.ID, len(chunk), fmt.Errorf("look up blobs: %w", err))
	}

	eligible, err := w.eligibleCandidates(ctx, repo, chunk, facts)
	if err != nil {
		return w.skipBatch(run, repo.ID, len(chunk), err)
	}

	if policy.KeepDownloadedSinceDays != nil && len(eligible) > 0 {
		unused, err := w.stillUnused(ctx, policy, t, eligible)
		if err != nil {
			return w.skipBatch(run, repo.ID, len(eligible), err)
		}

		eligible = unused
	}

	if len(eligible) == 0 {
		return 0
	}

	w.recordDockerHeads(ctx, repo.ID, t, eligible, run)

	// Soft delete keeps the rows, their blobs and their quota usage until the
	// purge; only the permanent path below releases them.
	moved, permanent := w.trashCandidates(ctx, policy.RepositoryID, t, eligible, &run.failed)
	run.touch(moved)

	if len(permanent) == 0 {
		return len(moved)
	}

	return len(moved) + w.hardDelete(ctx, repo.ID, t, permanent, run)
}

// skipBatch records that count rows stay because a check on them failed, and
// returns the number of rows removed: none.
func (w *CleanupWorker) skipBatch(run *cleanupRun, repoID string, count int, err error) int {
	w.log.Warnw("cleanup check failed, skipping batch", "repository_id", repoID, "count", count, "error", err)
	run.failed.add(failedCheck, count)

	return 0
}

// hardDelete removes rows permanently: the rows go in one transaction, the
// usage they reserved is added to run for release, and each blob leaves
// storage once no other row references it. It returns how many rows it removed.
func (w *CleanupWorker) hardDelete(
	ctx context.Context,
	repoID string,
	t cleanupTable,
	eligible []cleanupCandidate,
	run *cleanupRun,
) int {
	byID := make(map[string]cleanupCandidate, len(eligible))
	for _, c := range eligible {
		byID[c.id] = c
	}

	var (
		removed int
		shas    []string
	)

	for _, d := range w.deleteRows(ctx, repoID, t, eligible, &run.failed) {
		removed++

		run.touch([]cleanupCandidate{byID[d.ID]})

		run.hard++
		run.released.rows += d.QuotaArtifacts
		run.released.bytes += d.QuotaBytes
		shas = append(shas, d.BlobSHA256...)
	}

	slices.Sort(shas)

	for _, sha256 := range slices.Compact(shas) {
		if ctx.Err() != nil {
			break
		}

		if err := storage.SafeDeleteBlob(ctx, w.db, w.blobStore, sha256); err != nil {
			w.log.Warnw("failed to delete blob from storage", "sha256", sha256, "error", err)
		}
	}

	return removed
}

// eligibleCandidates drops the rows a cleanup must leave: those whose blobs a
// release bundle pins, those a scan quarantined (kept for the review that
// quarantine asks for) and, in an immutable repository, released versions (a
// worker has no admin to force). When the quarantine lookup fails the caller
// must leave the whole chunk: deleting on doubt cannot be undone.
func (w *CleanupWorker) eligibleCandidates(
	ctx context.Context,
	repo *models.Repository,
	chunk []cleanupCandidate,
	facts map[string]blobFacts,
) ([]cleanupCandidate, error) {
	quarantined, err := w.quarantinedIDs(ctx, repo, chunk)
	if err != nil {
		return nil, fmt.Errorf("look up quarantine state: %w", err)
	}

	eligible := make([]cleanupCandidate, 0, len(chunk))

nextRow:
	for _, c := range chunk {
		if _, q := quarantined[c.id]; q {
			w.log.Debugw("skipping cleanup: artifact is quarantined", "repository_id", repo.ID, "id", c.id, "name", c.name)

			continue
		}

		for _, blobID := range c.blobIDs {
			if facts[blobID].bundled {
				w.log.Debugw("skipping cleanup: blob is referenced by a release bundle", "blob_id", blobID)

				continue nextRow
			}
		}

		if repo.ImmutableReleases && trash.IsRelease(repo.Format, c.version) {
			w.log.Debugw("skipping cleanup: released version is immutable",
				"repository_id", repo.ID, "id", c.id, "name", c.name, "version", c.version)

			continue
		}

		for _, blobID := range c.blobIDs {
			c.bytes += facts[blobID].sizeBytes
		}

		eligible = append(eligible, c)
	}

	return eligible, nil
}

// stillUnused drops the rows downloaded since they were selected. When the
// lookup fails the caller must leave them all.
func (w *CleanupWorker) stillUnused(
	ctx context.Context,
	policy *models.CleanupPolicy,
	t cleanupTable,
	chunk []cleanupCandidate,
) ([]cleanupCandidate, error) {
	used, err := w.downloadedIDs(ctx, policy, t, chunk)
	if err != nil {
		return nil, fmt.Errorf("look up downloads: %w", err)
	}

	return slices.DeleteFunc(chunk, func(c cleanupCandidate) bool {
		_, ok := used[c.id]
		return ok
	}), nil
}

func (w *CleanupWorker) downloadedIDs(
	ctx context.Context,
	policy *models.CleanupPolicy,
	t cleanupTable,
	chunk []cleanupCandidate,
) (map[string]struct{}, error) {
	ids := make([]string, len(chunk))
	for i, c := range chunk {
		ids[i] = c.id
	}

	rows, err := w.db.GetDB().QueryContext(ctx, t.sql().downloadedSince(t.docker),
		policy.RepositoryID, ids, min(*policy.KeepDownloadedSinceDays, maxKeepSinceDays), t.format)
	if err != nil {
		return nil, fmt.Errorf("query downloads: %w", err)
	}

	defer func() { _ = rows.Close() }()

	used := make(map[string]struct{})

	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan download row: %w", err)
		}

		used[id] = struct{}{}
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate download rows: %w", err)
	}

	return used, nil
}

// quarantinedIDs returns the ids of the rows of chunk that are quarantined
// under any name the format's protocol refuses them by: a scan may be anchored
// on the row id the package pages record or on the file's path, and a docker
// image on its manifest as well as on a tag.
func (w *CleanupWorker) quarantinedIDs(
	ctx context.Context,
	repo *models.Repository,
	chunk []cleanupCandidate,
) (map[string]struct{}, error) {
	ids := make([]string, len(chunk))
	for i, c := range chunk {
		ids[i] = c.id
	}

	query := quarantinedFilesSQL
	if repo.Format == "docker" {
		query = quarantinedTagsSQL
	}

	rows, err := w.db.GetDB().QueryContext(ctx, query, repo.ID, "{"+strings.Join(ids, ",")+"}")
	if err != nil {
		return nil, fmt.Errorf("query quarantined artifacts: %w", err)
	}

	defer func() { _ = rows.Close() }()

	out := map[string]struct{}{}

	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan quarantined artifact: %w", err)
		}

		out[id] = struct{}{}
	}

	return out, rows.Err()
}

// quarantinedFilesSQL picks, from the package_files ids $2 of repository $1,
// those quarantined.
const quarantinedFilesSQL = `
	SELECT f.id::text
	FROM package_files f
	JOIN package_versions v ON v.id = f.version_id
	JOIN packages p ON p.id = v.package_id
	JOIN repositories r ON r.id = f.repository_id
	WHERE f.repository_id = $1 AND f.id = ANY($2::uuid[])
	  AND EXISTS (
		SELECT 1
		FROM artifact_refs ref
		JOIN scan_jobs sj ON sj.artifact_ref_id = ref.id
		WHERE ref.repository_id = f.repository_id
		  AND ref.artifact_path = ANY(ARRAY[
			f.id::text, v.id::text, f.path, '/' || f.path, ltrim(f.path, '/'), f.filename, '/' || f.filename,
			p.name || '@' || v.version, p.name || '/' || v.version,
			'repos/' || r.name || '/' || ltrim(f.path, '/'), '/repos/' || r.name || '/' || ltrim(f.path, '/')])
		  AND (EXISTS (SELECT 1 FROM vuln_results vr WHERE vr.scan_job_id = sj.id AND vr.quarantined)
		    OR EXISTS (SELECT 1 FROM secret_results sr WHERE sr.scan_job_id = sj.id AND sr.quarantined)
		    OR EXISTS (SELECT 1 FROM license_results lr WHERE lr.scan_job_id = sj.id AND lr.quarantined)))`

// quarantinedTagsSQL picks, from the docker tag ids $2 of repository $1, those
// whose image is quarantined.
const quarantinedTagsSQL = `
	SELECT t.id::text
	FROM docker_tags t
	WHERE t.repository_id = $1 AND t.id = ANY($2::uuid[])
	  AND repository_has_quarantine($1)
	  AND docker_manifest_quarantined(t.repository_id, t.image, t.manifest_digest)`

// loadBlobFacts reads the release-bundle pinning of every blob the chunk's rows
// reference, keyed by blob id, in one query. Blobs that no longer exist are
// simply absent.
func (w *CleanupWorker) loadBlobFacts(ctx context.Context, chunk []cleanupCandidate) (map[string]blobFacts, error) {
	var ids []string

	for _, c := range chunk {
		for _, id := range c.blobIDs {
			if id != "" {
				ids = append(ids, id)
			}
		}
	}

	facts := make(map[string]blobFacts, len(ids))
	if len(ids) == 0 {
		return facts, nil
	}

	rows, err := w.db.GetDB().QueryContext(ctx,
		`SELECT b.id::text, EXISTS(SELECT 1 FROM release_bundle_items rbi WHERE rbi.sha256 = b.sha256), b.size_bytes
		 FROM blobs b WHERE b.id = ANY($1::uuid[])`, uuidArrayLiteral(ids))
	if err != nil {
		return nil, fmt.Errorf("query blobs: %w", err)
	}

	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var (
			id string
			f  blobFacts
		)

		if err := rows.Scan(&id, &f.bundled, &f.sizeBytes); err != nil {
			return nil, fmt.Errorf("scan blob: %w", err)
		}

		facts[id] = f
	}

	return facts, rows.Err()
}

// deleteRows deletes the rows permanently and returns what it removed; rows a
// concurrent API delete got to first are not among them (that delete already
// released their quota and blobs). If the batch fails the rows are retried one
// by one, so one bad row cannot keep the rest; the rows that fail again are
// added to failed.
func (w *CleanupWorker) deleteRows(
	ctx context.Context,
	repoID string,
	t cleanupTable,
	cs []cleanupCandidate,
	failed *cleanupFailures,
) []models.FileDeletion {
	ids := make([]string, len(cs))
	for i, c := range cs {
		ids[i] = c.id
	}

	if t.docker {
		return w.deleteDockerTags(ctx, repoID, ids, candidateStamps(cs), failed)
	}

	out, err := w.db.HardDeleteFiles(ctx, repoID, ids)
	if err == nil {
		return out
	}

	w.log.Warnw("failed to delete artifacts in one batch, retrying one by one", "count", len(ids), "error", err)

	out = nil

	for _, id := range ids {
		one, err := w.db.HardDeleteFiles(ctx, repoID, []string{id})
		if err != nil {
			w.log.Warnw("failed to delete artifact from database", "id", id, "error", err)
			failed.add(failedDelete, 1)

			continue
		}

		out = append(out, one...)
	}

	return out
}

// deleteDockerTags is deleteRows for docker: tags hold no blobs and no quota
// (the manifests and layers they leave behind are collected by registry GC). A
// tag pushed again since it was selected stays.
func (w *CleanupWorker) deleteDockerTags(
	ctx context.Context,
	repoID string,
	ids, stamps []string,
	failed *cleanupFailures,
) []models.FileDeletion {
	const query = `DELETE FROM docker_tags t USING unnest($1::uuid[], $2::text[]) AS s(id, stamp)
		 WHERE t.id = s.id AND t.updated_at = s.stamp::timestamptz AND t.repository_id = $3 AND t.deleted_at IS NULL
		 RETURNING t.id::text`

	conn := w.db.GetDB()

	var out []models.FileDeletion

	rows, err := conn.QueryContext(ctx, query, ids, stamps, repoID)
	if err == nil {
		defer func() { _ = rows.Close() }()

		for rows.Next() {
			var id string
			if scanErr := rows.Scan(&id); scanErr != nil {
				w.log.Warnw("failed to read deleted tag id", "error", scanErr)
				failed.add(failedDelete, len(ids)-len(out))

				return out
			}

			out = append(out, models.FileDeletion{ID: id})
		}

		if rowsErr := rows.Err(); rowsErr != nil {
			w.log.Warnw("failed to read deleted tag ids", "error", rowsErr)
			failed.add(failedDelete, len(ids)-len(out))
		}

		return out
	}

	w.log.Warnw("failed to delete tags in one batch, retrying one by one", "count", len(ids), "error", err)

	for i, id := range ids {
		res, err := conn.ExecContext(ctx, query, ids[i:i+1], stamps[i:i+1], repoID)
		if err != nil {
			w.log.Warnw("failed to delete tag from database", "id", id, "error", err)
			failed.add(failedDelete, 1)

			continue
		}

		if n, rowsErr := res.RowsAffected(); rowsErr == nil && n > 0 {
			out = append(out, models.FileDeletion{ID: id})
		}
	}

	return out
}

// uuidArrayLiteral renders ids as a Postgres array literal for ANY($1::uuid[]).
func uuidArrayLiteral(ids []string) string {
	return "{" + strings.Join(ids, ",") + "}"
}

// quotaRelease is the usage a cleanup run took out of a repository: the summed
// blob sizes and the number of package rows deleted.
type quotaRelease struct {
	bytes int64
	rows  int
}

// releaseQuota gives r back to the repository's quota counters. It is detached
// from ctx cancellation: a run that timed out still deleted its rows.
func (w *CleanupWorker) releaseQuota(ctx context.Context, repoID string, r quotaRelease) {
	if r.rows == 0 && r.bytes == 0 {
		return
	}

	if err := quota.ReleaseN(ctx, w.db, repoID, r.bytes, r.rows); err != nil {
		w.log.Warnw("failed to release quota for cleaned-up artifacts",
			"repository_id", repoID, "artifacts", r.rows, "bytes", r.bytes, "error", err)
	}
}
