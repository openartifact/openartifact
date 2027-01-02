// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

func (f *fakeDB) ListBackupJobs(_ context.Context, _ int) ([]*models.BackupJob, error) {
	out := make([]*models.BackupJob, 0, len(f.jobs))
	for _, job := range f.jobs {
		out = append(out, job)
	}

	return out, nil
}

func TestRecoverInterrupted_FailsAbandonedJobAndRemovesPartialArchive(t *testing.T) {
	db := newFakeDB("src")
	eng, _ := newTestEngine(t, db)

	job := &models.BackupJob{ID: "job-crashed", Status: "running", Type: "full"}
	if err := db.CreateBackupJob(t.Context(), job); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(eng.backupDir, 0o755); err != nil {
		t.Fatal(err)
	}

	tmp := filepath.Join(eng.backupDir, "backup_job-crashed.tar.gz.tmp")
	if err := os.WriteFile(tmp, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := eng.RecoverInterrupted(t.Context()); err != nil {
		t.Fatal(err)
	}

	got := db.jobs[job.ID]
	if got.Status != "failed" || got.ErrorMessage != interruptedBackupMsg {
		t.Errorf("job = %q %q, want failed %q", got.Status, got.ErrorMessage, interruptedBackupMsg)
	}

	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Errorf("partial archive still present: %v", err)
	}
}

func TestRecoverInterrupted_LeavesJobHeldByThisProcess(t *testing.T) {
	db := newFakeDB("src")
	eng, _ := newTestEngine(t, db)

	job := &models.BackupJob{ID: "job-live", Status: "running", Type: "full"}
	if err := db.CreateBackupJob(t.Context(), job); err != nil {
		t.Fatal(err)
	}

	release, err := eng.HoldJob(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	if err := eng.RecoverInterrupted(t.Context()); err != nil {
		t.Fatal(err)
	}

	if db.jobs[job.ID].Status != "running" {
		t.Errorf("held job status = %q, want running", db.jobs[job.ID].Status)
	}
}

func TestRecoverInterrupted_LeavesCompletedJob(t *testing.T) {
	db := newFakeDB("src")
	eng, _ := newTestEngine(t, db)

	job := &models.BackupJob{ID: "job-done", Status: "completed", Type: "full"}
	if err := db.CreateBackupJob(t.Context(), job); err != nil {
		t.Fatal(err)
	}

	if err := eng.RecoverJob(t.Context(), job); err != nil {
		t.Fatal(err)
	}

	if db.jobs[job.ID].Status != "completed" {
		t.Errorf("completed job status = %q", db.jobs[job.ID].Status)
	}
}
