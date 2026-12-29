// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package tiering

import (
	"context"
	"testing"
)

// For Docker the path of a policy is the image name: path_glob selects the
// manifests, configs and layers of the matching images of a repository.
func TestDockerPathGlobMatchesImageNameWithPostgres(t *testing.T) {
	r := newPGRig(t)
	ctx := context.Background()
	db := r.pg.GetDB()

	exec := func(query string, args ...any) {
		t.Helper()

		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}

	var repo string
	if err := db.QueryRowContext(ctx,
		`INSERT INTO repositories (name, format, repo_type, project_id)
		 VALUES ('images', 'docker', 'hosted', (SELECT id FROM projects LIMIT 1)) RETURNING id`).Scan(&repo); err != nil {
		t.Fatalf("insert repository: %v", err)
	}

	layer := func(content string, images ...string) string {
		sha := r.addBlob([]byte(content))
		exec(`INSERT INTO docker_blobs (repository_id, digest, blob_id)
		      SELECT $1, 'sha256:' || sha256, id FROM blobs WHERE sha256 = $2`, repo, sha)

		for _, image := range images {
			exec(`INSERT INTO docker_blob_images (repository_id, image, digest) VALUES ($1, $2, 'sha256:' || $3::text)`, repo, image, sha)
		}

		return sha
	}
	manifest := func(content, image string) string {
		sha := r.addBlob([]byte(content))
		exec(`INSERT INTO docker_manifests (repository_id, digest, media_type, blob_id, image)
		      SELECT $1, 'sha256:' || sha256, 'application/vnd.oci.image.manifest.v1+json', id, $3 FROM blobs WHERE sha256 = $2`,
			repo, sha, image)

		return sha
	}

	tests := []struct {
		name, sha string
		moves     bool
	}{
		{"manifest of a matching image", manifest("m1", "store/server"), true},
		{"layer of a matching image", layer("l1", "store/server"), true},
		{"layer shared with a matching image", layer("l2", "app/web", "store/server"), true},
		{"manifest of another image", manifest("m2", "app/web"), false},
		{"layer of another image", layer("l3", "app/web"), false},
		{"image that only starts with the same text", layer("l4", "store-tools/cli"), false},
		{"manifest of the default image", manifest("m3", ""), false},
		{"layer without an image", layer("l5"), false},
	}

	policies, err := r.pg.ListStoragePolicies(ctx)
	if err != nil || len(policies) != 1 {
		t.Fatalf("policies = %v, %v", policies, err)
	}

	policies[0].Formats, policies[0].RepoGlob, policies[0].PathGlob = []string{"docker"}, "images", "store/**"
	if err := r.pg.UpdateStoragePolicy(ctx, policies[0]); err != nil {
		t.Fatalf("UpdateStoragePolicy: %v", err)
	}

	plan, err := r.engine.Plan(ctx, nil, 0)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}

	planned := map[string]bool{}
	for _, s := range plan.Sample {
		planned[s.SHA256] = true
	}

	if _, err := r.engine.RunPass(ctx); err != nil {
		t.Fatalf("RunPass: %v", err)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if planned[tt.sha] != tt.moves {
				t.Errorf("dry run would move = %v, want %v", planned[tt.sha], tt.moves)
			}

			if moved := r.placement(tt.sha) == r.coldID; moved != tt.moves {
				t.Errorf("moved = %v, want %v", moved, tt.moves)
			}
		})
	}
}
