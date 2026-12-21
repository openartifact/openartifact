// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package search

import (
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"
)

// The flagged filter finds the scans of an image under its tag and under its
// manifest digest, and those of any other file under its id.
func TestSearchFlagged(t *testing.T) {
	w := newAITagWorld(t)
	db := w.pg.GetDB()
	docker := w.repos["d"]

	scan := func(repo uuid.UUID, path string, high int) {
		t.Helper()

		if _, err := db.ExecContext(t.Context(), `
			WITH ref AS (
				INSERT INTO artifact_refs (repository_id, artifact_path, format) VALUES ($1, $2, 'raw')
				ON CONFLICT (repository_id, artifact_path) DO UPDATE SET artifact_path = EXCLUDED.artifact_path RETURNING id
			), job AS (
				INSERT INTO scan_jobs (artifact_ref_id, scan_type, scanner, status, completed_at)
				SELECT id, 'vuln', 'osv', 'completed', now() FROM ref RETURNING id
			)
			INSERT INTO vuln_results (scan_job_id, vulnerabilities, vuln_count, critical_count, high_count, medium_count, low_count)
			SELECT id, '[]', $3::int, 0, $3::int, 0, 0 FROM job`, repo, path, high); err != nil {
			t.Fatal(err)
		}
	}

	// pending records a newer vuln job of path that has no result yet.
	pending := func(repo uuid.UUID, path string) {
		t.Helper()

		if _, err := db.ExecContext(t.Context(), `
			WITH ref AS (
				INSERT INTO artifact_refs (repository_id, artifact_path, format) VALUES ($1, $2, 'raw')
				ON CONFLICT (repository_id, artifact_path) DO UPDATE SET artifact_path = EXCLUDED.artifact_path RETURNING id
			)
			INSERT INTO scan_jobs (artifact_ref_id, scan_type, scanner, status, created_at)
			SELECT id, 'vuln', 'osv', 'pending', now() + interval '1 minute' FROM ref`, repo, path); err != nil {
			t.Fatal(err)
		}
	}

	for i, name := range []string{"by-digest", "by-tag", "by-tag-digest-pending", "clean"} {
		digest := fmt.Sprintf("sha256:%064x", i+1)

		var id string
		if err := db.QueryRowContext(t.Context(), `INSERT INTO docker_tags (repository_id, image, name, manifest_digest)
			VALUES ($1, 'app', $2, $3) RETURNING id`, docker, name, digest).Scan(&id); err != nil {
			t.Fatal(err)
		}

		switch name {
		case "by-digest":
			scan(docker, digest, 1)
		case "by-tag":
			scan(docker, id, 1)
		case "by-tag-digest-pending":
			// A digest job with no result yet does not hide the tag's finding.
			scan(docker, id, 1)
			pending(docker, digest)
		default:
			scan(docker, digest, 0)
		}
	}

	var file string
	if err := db.QueryRowContext(t.Context(), `SELECT id FROM package_files WHERE repository_id = $1 AND filename = 'x.txt'`,
		w.repos["a"]).Scan(&file); err != nil {
		t.Fatal(err)
	}

	scan(w.repos["a"], file, 2)

	want := []string{"a/x.txt@", "d/by-digest@", "d/by-tag-digest-pending@", "d/by-tag@"}
	if got := w.hits(t, SearchFilter{Flagged: true}, PageOptions{}); !slices.Equal(got, want) {
		t.Fatalf("flagged hits = %v, want %v", got, want)
	}

	if n, err := NewExecutor(db).CountResults(t.Context(), SearchFilter{Flagged: true}, w.readable); err != nil || n != int64(len(want)) {
		t.Fatalf("flagged count = %d, %v, want %d", n, err, len(want))
	}
}
