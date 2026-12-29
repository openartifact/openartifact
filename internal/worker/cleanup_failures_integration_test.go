// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package worker

import (
	"context"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

// failOn makes the database refuse to trash or delete the row id of table.
func (s *cleanupSeed) failOn(table, id string) {
	s.t.Helper()

	s.exec(`CREATE FUNCTION test_refuse() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF OLD.id::text = TG_ARGV[0] THEN RAISE EXCEPTION 'row refused'; END IF;
			IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
			RETURN NEW;
		END $$`)
	s.exec(`CREATE TRIGGER test_refuse BEFORE UPDATE OR DELETE ON ` + table +
		` FOR EACH ROW EXECUTE FUNCTION test_refuse('` + id + `')`)
}

// runRecorded runs p like the schedule does and returns the stored outcome.
func (s *cleanupSeed) runRecorded(p *models.CleanupPolicy) (int, string) {
	s.t.Helper()

	s.w.runAndRecord(context.Background(), p)

	got := s.waitRun(p.ID)
	if got.LastRunDeleted == nil {
		s.t.Fatalf("the run was recorded without a count: %+v", got)
	}

	return *got.LastRunDeleted, got.LastRunError
}

// TestCleanupRowFailure: a row the database refuses to remove does not keep the
// other rows of its batch, and the recorded outcome says that it failed.
func TestCleanupRowFailure(t *testing.T) {
	tests := []struct {
		name      string
		trashDays int
		docker    bool
	}{
		{name: "moved to the trash", trashDays: 7},
		{name: "deleted permanently"},
		{name: "docker tags moved to the trash", trashDays: 7, docker: true},
		{name: "docker tags deleted permanently", docker: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newCleanupSeed(t)
			s.pg.SetTrashRetentionDays(tc.trashDays)

			var (
				repoID string
				ids    []string
			)

			table := "package_files"

			if tc.docker {
				table = "docker_tags"
				repoID = s.formatRepo("refused", "docker").ID

				for _, tag := range []string{"1", "2", "3"} {
					var id string
					if err := s.pg.GetDB().QueryRowContext(context.Background(),
						`INSERT INTO docker_tags (repository_id, image, name, manifest_digest, created_at, updated_at)
						 VALUES ($1, 'app', $2, 'sha256:' || $2, now() - interval '40 days', now() - interval '40 days')
						 RETURNING id`, repoID, tag).Scan(&id); err != nil {
						t.Fatal(err)
					}

					ids = append(ids, id)
				}
			} else {
				repoID = s.repo("refused")

				for _, version := range []string{"1.0", "2.0", "3.0"} {
					id, _ := s.mvn(repoID, mvnRow{artifact: "a", version: version, ext: "jar", ageDays: 40})
					ids = append(ids, id)
				}
			}

			s.failOn(table, ids[1])

			deleted, runErr := s.runRecorded(s.policy(repoID, nil, new(30), ""))
			if deleted != 2 {
				t.Errorf("deleted = %d, want the 2 rows that can be removed", deleted)
			}

			if !strings.Contains(runErr, "1 of") || !strings.Contains(runErr, "row refused") {
				t.Errorf("last_run_error = %q, want the number of failed rows and the cause", runErr)
			}

			for i, id := range ids {
				live := s.count(`SELECT COUNT(*) FROM `+table+` WHERE id = $1 AND deleted_at IS NULL`, id) == 1
				if live != (i == 1) {
					t.Errorf("row %d live = %t", i, live)
				}
			}
		})
	}
}

// TestCleanupLookupFailure: when a protection cannot be checked the rows stay,
// and neither a run nor a preview passes that off as "nothing to remove".
func TestCleanupLookupFailure(t *testing.T) {
	tests := []struct {
		name string
		// table is what the lookup reads.
		table string
	}{
		{"release bundles", "release_bundle_items"},
		{"quarantine", "secret_results"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newCleanupSeed(t)
			repoID := s.repo("lookup")
			id, _ := s.mvn(repoID, mvnRow{artifact: "a", version: "1.0", ext: "jar", ageDays: 40})
			p := s.policy(repoID, nil, new(30), "")

			s.exec(`ALTER TABLE ` + tc.table + ` RENAME TO test_gone`)

			if deleted, runErr := s.runRecorded(p); deleted != 0 || runErr == "" || !s.rowExists(id) {
				t.Errorf("deleted = %d, last_run_error = %q, row kept %t; want an error and the row kept", deleted, runErr, s.rowExists(id))
			}

			if _, err := s.w.PreviewPolicy(context.Background(), p.ID); err == nil {
				t.Error("the preview reported nothing to remove, want the error")
			}
		})
	}
}
