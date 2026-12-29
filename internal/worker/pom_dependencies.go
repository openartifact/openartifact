// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/pomdeps"
	"github.com/openartifact/openartifact/internal/proxy"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/pkg/logger"
)

const (
	// pomDependenciesLockKey names the cluster-wide advisory lock (hashed by
	// pglock.Try) that the replica running a pass holds.
	pomDependenciesLockKey = "openartifact:pom-dependencies"

	// pomDependenciesInterval is the time between passes. Uploads and proxy fills
	// record their pom as it arrives; a pass reads the poms that arrived by other
	// ways (a database from before the dependents existed, a promotion, a
	// federation merge, a rebuild from storage, a restored backup).
	pomDependenciesInterval = 6 * time.Hour

	// pomResolveInterval is the time between the short passes that resolve the
	// poms recorded since the last one.
	pomResolveInterval = time.Minute

	// pomPulledInInterval is the longest the precomputed chains go without a
	// rebuild; a newly recorded pom rebuilds them at once, a deleted one only
	// here.
	pomPulledInInterval = time.Hour

	// pomDependenciesBatch is the number of poms read per query.
	pomDependenciesBatch = 200

	// pomDependenciesParallel is how many poms of a batch are read at once.
	pomDependenciesParallel = 8

	// pomDependenciesRunTimeout bounds one scheduled pass; the next pass
	// continues where it stopped, because a pom that was read is not listed again.
	pomDependenciesRunTimeout = time.Hour

	// pomReadTimeout bounds the read of one pom from the blob store.
	pomReadTimeout = time.Minute
)

// PomDependenciesPass is the outcome of one pass of the pom dependencies worker.
type PomDependenciesPass struct {
	// Recorded counts the poms whose dependencies were read.
	Recorded int
	// Failed counts the poms that could not be read from the blob store, resolved
	// or stored; the next pass tries them again.
	Failed int
	// Resolved counts the poms resolved against their parents and BOMs.
	Resolved int
	// Busy is set when another replica holds the lock; nothing was done.
	Busy bool
}

// PomDependenciesStore is the part of the database PomDependenciesWorker needs.
type PomDependenciesStore interface {
	pomdeps.Store
	pomdeps.ResolveStore
	GetDB() *sql.DB
	ListStalePOMs(ctx context.Context, afterID string, limit int) ([]models.StalePOM, error)
	AnnouncePOMs(ctx context.Context, limit int) (int, error)
	MarkChangedPOMReferences(ctx context.Context) (int64, error)
	RebuildMavenPulledIn(ctx context.Context) (truncated bool, err error)
	ListHostedPOMsWithoutDependencies(ctx context.Context, afterID string, limit int) ([]models.PendingHostedPOM, error)
	ListCachedPOMsWithoutDependencies(ctx context.Context, afterID string, limit int) ([]models.PendingCachedPOM, error)
}

// PomDependenciesWorker is the backfill of the dependents of Maven packages: it
// reads the poms that were stored in a hosted repository or cached by a proxy
// repository without their declared dependencies being recorded, and records
// them. It also resolves recorded poms against the parents and BOMs stored on
// the server, and keeps the chains of hosted packages (maven_pulled_in) that the
// findings inbox filters on. Replicas are excluded from each other by a Postgres advisory lock held
// on a pinned connection for the pass.
type PomDependenciesWorker struct {
	*lifecycle

	db    PomDependenciesStore
	blobs storage.BlobStore
	log   *logger.Logger

	// lock takes the cluster-wide lock; a field so tests can simulate another
	// replica.
	lock func(ctx context.Context) (release func(), acquired bool, err error)

	// rebuilt is when this replica last rebuilt the chains; zero when they are
	// due. Only the loop goroutine and RunOnce use it.
	rebuilt time.Time
	// refsChecked is when this replica last looked for parents and BOMs that
	// disappeared or were replaced. Unlike rebuilt, new poms do not reset it:
	// they are announced.
	refsChecked time.Time
}

// NewPomDependenciesWorker creates the worker, which runs a pass at Start and
// then one every six hours.
func NewPomDependenciesWorker(db PomDependenciesStore, blobs storage.BlobStore, log *logger.Logger) *PomDependenciesWorker {
	w := &PomDependenciesWorker{lifecycle: newLifecycle(), db: db, blobs: blobs, log: log}
	w.lock = func(ctx context.Context) (func(), bool, error) {
		return tryClusterLock(ctx, w.db.GetDB(), pomDependenciesLockKey)
	}

	return w
}

// Start runs a first pass right away, so a freshly migrated database is filled
// in without waiting, then one per interval and short passes in between.
func (w *PomDependenciesWorker) Start() {
	w.startOnce.Do(func() { go w.loop() })
}

func (w *PomDependenciesWorker) loop() {
	defer close(w.doneCh)

	w.runScheduled(w.RunOnce)

	full := time.NewTicker(pomDependenciesInterval)
	defer full.Stop()

	short := time.NewTicker(pomResolveInterval)
	defer short.Stop()

	for {
		select {
		case <-full.C:
			w.runScheduled(w.RunOnce)
		case <-short.C:
			w.runScheduled(w.ResolveOnce)
		case <-w.stopCh:
			return
		}
	}
}

// runScheduled runs one pass of the schedule. A panic ends the pass, not the
// schedule.
func (w *PomDependenciesWorker) runScheduled(run func(context.Context) (PomDependenciesPass, error)) {
	defer func() {
		if r := recover(); r != nil {
			w.log.Errorw("panic in pom dependencies pass", "panic", r)
		}
	}()

	ctx, cancel := context.WithTimeout(w.runCtx, pomDependenciesRunTimeout)
	defer cancel()

	pass, err := run(ctx)

	switch {
	case err != nil && w.runCtx.Err() == nil:
		w.log.Errorw("pom dependencies pass failed", "error", err, "recorded", pass.Recorded,
			"resolved", pass.Resolved, "failed", pass.Failed)
	case pass.Recorded > 0 || pass.Resolved > 0 || pass.Failed > 0:
		w.log.Infow("pom dependencies recorded", "recorded", pass.Recorded, "resolved", pass.Resolved, "failed", pass.Failed)
	}
}

// RunOnce reads, batch after batch, the stored poms of hosted repositories and
// then the cached poms of proxy repositories whose dependencies are not recorded,
// until none is left or ctx ends, and then does what ResolveOnce does. A pass
// that finds the lock held by another replica does nothing and reports Busy. The
// error is non-nil only when the pass could not run to the end; what was
// recorded stays stored.
func (w *PomDependenciesWorker) RunOnce(ctx context.Context) (PomDependenciesPass, error) {
	return w.locked(ctx, func(pass *PomDependenciesPass) error {
		if err := w.hosted(ctx, pass); err != nil {
			return err
		}

		if err := w.cached(ctx, pass); err != nil {
			return err
		}

		return w.settle(ctx, pass)
	})
}

// ResolveOnce resolves the poms recorded or affected since the last pass and
// rebuilds the chains of hosted packages when something changed or they are due.
func (w *PomDependenciesWorker) ResolveOnce(ctx context.Context) (PomDependenciesPass, error) {
	return w.locked(ctx, func(pass *PomDependenciesPass) error { return w.settle(ctx, pass) })
}

func (w *PomDependenciesWorker) locked(
	ctx context.Context, run func(*PomDependenciesPass) error,
) (PomDependenciesPass, error) {
	var pass PomDependenciesPass

	release, acquired, err := w.lock(ctx)
	if err != nil {
		return pass, fmt.Errorf("lock pom dependencies: %w", err)
	}

	if !acquired {
		pass.Busy = true

		return pass, nil
	}
	defer release()

	return pass, run(&pass)
}

// settle marks the poms that refer to newly recorded ones, resolves every pom
// left to be resolved and rebuilds the chains.
func (w *PomDependenciesWorker) settle(ctx context.Context, pass *PomDependenciesPass) error {
	for {
		n, err := w.db.AnnouncePOMs(ctx, pomDependenciesBatch)
		if err != nil {
			return fmt.Errorf("announce poms: %w", err)
		}

		if n > 0 {
			w.rebuilt = time.Time{}
		}

		if n < pomDependenciesBatch {
			break
		}
	}

	// Deleted poms announce nothing: what depends on them is looked for by a
	// scan of its own.
	if time.Since(w.refsChecked) >= pomPulledInInterval {
		if _, err := w.db.MarkChangedPOMReferences(ctx); err != nil {
			return fmt.Errorf("mark changed pom references: %w", err)
		}

		w.refsChecked = time.Now()
	}

	if err := w.resolve(ctx, pass); err != nil {
		return err
	}

	if time.Since(w.rebuilt) < pomPulledInInterval {
		return nil
	}

	truncated, err := w.db.RebuildMavenPulledIn(ctx)
	if err != nil {
		return fmt.Errorf("rebuild pulled in packages: %w", err)
	}

	if truncated {
		w.log.Warnw("the chains of hosted maven packages were cut at a size limit; the findings filter may miss some")
	}

	w.rebuilt = time.Now()

	return nil
}

func (w *PomDependenciesWorker) resolve(ctx context.Context, pass *PomDependenciesPass) error {
	after := ""

	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("pom dependencies interrupted: %w", err)
		}

		poms, err := w.db.ListStalePOMs(ctx, after, pomDependenciesBatch)
		if err != nil {
			return fmt.Errorf("list stale poms: %w", err)
		}

		for _, p := range poms {
			switch err := pomdeps.Resolve(ctx, w.db, p); {
			case err == nil:
				pass.Resolved++
				w.rebuilt = time.Time{}
			case ctx.Err() != nil:
				return fmt.Errorf("pom dependencies interrupted: %w", ctx.Err())
			default:
				pass.Failed++

				w.log.Warnw("pom dependencies: resolving a pom failed", "source", p.ID, "error", err)
			}
		}

		if len(poms) < pomDependenciesBatch {
			return nil
		}

		after = poms[len(poms)-1].ID
	}
}

func (w *PomDependenciesWorker) hosted(ctx context.Context, pass *PomDependenciesPass) error {
	after := ""

	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("pom dependencies interrupted: %w", err)
		}

		poms, err := w.db.ListHostedPOMsWithoutDependencies(ctx, after, pomDependenciesBatch)
		if err != nil {
			return fmt.Errorf("list hosted poms: %w", err)
		}

		jobs := make([]pomJob, len(poms))
		for i, p := range poms {
			jobs[i] = pomJob{
				src: &models.PackageDependencySource{
					RepositoryID: p.RepositoryID, FileID: p.FileID, DependentName: p.DependentName,
					DependentVersion: p.DependentVersion, SHA256: p.SHA256,
				},
			}
		}

		w.record(ctx, jobs, pass)

		if len(poms) < pomDependenciesBatch {
			return nil
		}

		after = poms[len(poms)-1].FileID
	}
}

func (w *PomDependenciesWorker) cached(ctx context.Context, pass *PomDependenciesPass) error {
	after := ""

	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("pom dependencies interrupted: %w", err)
		}

		poms, err := w.db.ListCachedPOMsWithoutDependencies(ctx, after, pomDependenciesBatch)
		if err != nil {
			return fmt.Errorf("list cached poms: %w", err)
		}

		jobs := make([]pomJob, 0, len(poms))

		for _, p := range poms {
			// A cached pom whose key names no package version has nothing to
			// attach edges to; it is listed again every pass, which costs a row.
			if src, ok := proxy.CachedPOMSource(p.RepositoryID, p.CacheEntryID, p.CacheKey, p.SHA256); ok {
				jobs = append(jobs, pomJob{src: src})
			}
		}

		w.record(ctx, jobs, pass)

		if len(poms) < pomDependenciesBatch {
			return nil
		}

		after = poms[len(poms)-1].CacheEntryID
	}
}

// pomJob is one pom of a batch.
type pomJob struct {
	src *models.PackageDependencySource
}

// record reads and records the poms of a batch, a few at a time.
func (w *PomDependenciesWorker) record(ctx context.Context, jobs []pomJob, pass *PomDependenciesPass) {
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, pomDependenciesParallel)
	)

	for _, j := range jobs {
		sem <- struct{}{}

		wg.Go(func() {
			defer func() { <-sem }()

			err := w.recordOne(ctx, j.src)

			mu.Lock()
			defer mu.Unlock()

			switch {
			case err == nil, errors.Is(err, pomdeps.ErrUnreadable):
				pass.Recorded++
			case ctx.Err() != nil:
			default:
				pass.Failed++

				w.log.Warnw("pom dependencies: reading a pom failed", "package", j.src.DependentName,
					"version", j.src.DependentVersion, "sha256", j.src.SHA256, "error", err)
			}
		})
	}

	wg.Wait()
}

func (w *PomDependenciesWorker) recordOne(ctx context.Context, src *models.PackageDependencySource) error {
	ctx, cancel := context.WithTimeout(ctx, pomReadTimeout)
	defer cancel()

	r, err := w.blobs.Get(ctx, src.SHA256)
	if err != nil {
		return fmt.Errorf("read pom blob: %w", err)
	}

	defer func() { _ = r.Close() }()

	return pomdeps.Record(ctx, w.db, src, io.Reader(r))
}
