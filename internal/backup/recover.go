// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/pglock"
)

// interruptedBackupMsg is stored on a job whose process died while it ran.
const interruptedBackupMsg = "backup was interrupted"

// backupJobListLimit is how many recent jobs a recovery pass inspects. A job
// left running by a crash is among the newest until that many later jobs exist.
const backupJobListLimit = 1000

// backupJobLister is the optional list the recovery pass needs. The real
// database has it; a fake that does not is recovered job by job from Get.
type backupJobLister interface {
	ListBackupJobs(ctx context.Context, limit int) ([]*models.BackupJob, error)
}

// backupLockDB is the optional pool the cluster lock is pinned on. Without it
// (unit-test fakes) a job is held only inside this process.
type backupLockDB interface {
	GetDB() *sql.DB
}

// HoldJob claims jobID for this process until the returned release runs. A
// crash drops the claim, so RecoverInterrupted can tell a live backup on
// another replica from one whose server is gone. Nested holds of the same job
// share one claim.
func (e *Engine) HoldJob(ctx context.Context, jobID string) (func(), error) {
	e.jobMu.Lock()
	if h := e.jobHolds[jobID]; h != nil {
		h.n++
		e.jobMu.Unlock()

		return e.releaseHold(jobID), nil
	}
	e.jobMu.Unlock()

	release, acquired, err := e.tryClusterJobLock(ctx, jobID)
	if err != nil {
		return nil, err
	}

	if !acquired {
		return nil, fmt.Errorf("backup job %s is already running", jobID) //nolint:err113 // dynamic error with runtime context
	}

	e.jobMu.Lock()
	if h := e.jobHolds[jobID]; h != nil {
		h.n++
		e.jobMu.Unlock()
		release()

		return e.releaseHold(jobID), nil
	}

	e.jobHolds[jobID] = &jobHold{n: 1, release: release}
	e.jobMu.Unlock()

	return e.releaseHold(jobID), nil
}

func (e *Engine) releaseHold(jobID string) func() {
	return func() {
		e.jobMu.Lock()
		defer e.jobMu.Unlock()

		h := e.jobHolds[jobID]
		if h == nil {
			return
		}

		h.n--
		if h.n > 0 {
			return
		}

		delete(e.jobHolds, jobID)
		h.release()
	}
}

func (e *Engine) holdsJob(jobID string) bool {
	e.jobMu.Lock()
	defer e.jobMu.Unlock()

	return e.jobHolds[jobID] != nil
}

func (e *Engine) tryClusterJobLock(ctx context.Context, jobID string) (func(), bool, error) {
	locker, ok := e.db.(backupLockDB)
	if !ok || locker.GetDB() == nil {
		return func() {}, true, nil
	}

	return pglock.Try(ctx, locker.GetDB(), "openartifact:backup:"+jobID)
}

// RecoverInterrupted fails unfinished jobs whose server is gone and removes
// their partial archives. A job this process or another replica still holds
// is left alone.
func (e *Engine) RecoverInterrupted(ctx context.Context) error {
	jobs, err := e.unfinishedJobs(ctx)
	if err != nil {
		return err
	}

	for _, job := range jobs {
		if err := e.recoverJob(ctx, job); err != nil {
			return err
		}
	}

	return nil
}

// RecoverJob fails job when it is unfinished and nobody holds it.
func (e *Engine) RecoverJob(ctx context.Context, job *models.BackupJob) error {
	if job == nil {
		return nil
	}

	return e.recoverJob(ctx, job)
}

func (e *Engine) unfinishedJobs(ctx context.Context) ([]*models.BackupJob, error) {
	lister, ok := e.db.(backupJobLister)
	if !ok {
		return nil, nil
	}

	jobs, err := lister.ListBackupJobs(ctx, backupJobListLimit)
	if err != nil {
		return nil, fmt.Errorf("list backup jobs: %w", err)
	}

	out := make([]*models.BackupJob, 0)

	for _, job := range jobs {
		if job.Status == "pending" || job.Status == "running" {
			out = append(out, job)
		}
	}

	return out, nil
}

func (e *Engine) recoverJob(ctx context.Context, job *models.BackupJob) error {
	if job.Status != "pending" && job.Status != "running" {
		return nil
	}

	if e.holdsJob(job.ID) {
		return nil
	}

	release, acquired, err := e.tryClusterJobLock(ctx, job.ID)
	if err != nil {
		return err
	}

	if !acquired {
		return nil
	}
	defer release()

	current, err := e.db.GetBackupJob(ctx, job.ID)
	if err != nil {
		return fmt.Errorf("reload backup job: %w", err)
	}

	if current == nil || (current.Status != "pending" && current.Status != "running") {
		return nil
	}

	now := time.Now()
	current.Status = "failed"
	current.ErrorMessage = interruptedBackupMsg
	current.CompletedAt = &now

	if err := e.persistJob(ctx, current); err != nil {
		return fmt.Errorf("fail interrupted backup job: %w", err)
	}

	e.removePartialArchive(current.ID)
	e.log.Warnw("backup was interrupted", "job_id", current.ID)

	job.Status = current.Status
	job.ErrorMessage = current.ErrorMessage
	job.CompletedAt = current.CompletedAt

	return nil
}

func (e *Engine) removePartialArchive(jobID string) {
	_ = os.Remove(filepath.Join(e.backupDir, fmt.Sprintf("backup_%s.tar.gz.tmp", jobID)))
}
