// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package tiering

import (
	"context"
	"testing"
)

// The dry run and the mover agree that a proxy-only policy takes what only a
// proxy (or a non-excluded repository) holds, and leaves alone every blob an
// excluded repository references, whatever kind of reference that is.
func TestRepoTypesAndExclusionWithPostgres(t *testing.T) {
	r := newPGRig(t)
	ctx := context.Background()
	db := r.pg.GetDB()

	exec := func(query string, args ...any) {
		t.Helper()

		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}

	repo := func(name, repoType string) string {
		t.Helper()

		var id string
		if err := db.QueryRowContext(ctx,
			`INSERT INTO repositories (name, format, repo_type, project_id)
			 VALUES ($1, 'docker', $2, (SELECT id FROM projects LIMIT 1)) RETURNING id`, name, repoType).Scan(&id); err != nil {
			t.Fatalf("insert repository %s: %v", name, err)
		}

		return id
	}

	proxy, release, scratch := repo("hub-proxy", "proxy"), repo("release-images", "hosted"), repo("scratch", "hosted")

	cached := func(sha string) {
		exec(`INSERT INTO proxy_cache_entries (repository_id, cache_key, blob_key, expires_at) VALUES ($1, $2, $2, now())`, proxy, sha)
	}
	layer := func(repoID, sha string) {
		exec(`INSERT INTO docker_blobs (repository_id, digest, blob_id)
		      SELECT $1, 'sha256:' || sha256, id FROM blobs WHERE sha256 = $2`, repoID, sha)
	}

	proxyOnly := r.addBlob([]byte("cached from upstream only"))
	cached(proxyOnly)

	sharedScratch := r.addBlob([]byte("cached and pushed to a repository that is not excluded"))
	cached(sharedScratch)
	layer(scratch, sharedScratch)

	sharedRelease := r.addBlob([]byte("cached and published"))
	cached(sharedRelease)
	layer(release, sharedRelease)

	// A generated document of the excluded repository is not a package entry,
	// but it is a reference all the same.
	sharedMetadata := r.addBlob([]byte("cached and generated"))
	cached(sharedMetadata)
	exec(`INSERT INTO repository_metadata (repository_id, path, blob_sha256, blob_size) VALUES ($1, 'index', $2, 1)`,
		release, sharedMetadata)

	hostedOnly := r.addBlob([]byte("pushed only"))
	layer(scratch, hostedOnly)

	policies, err := r.pg.ListStoragePolicies(ctx)
	if err != nil || len(policies) != 1 {
		t.Fatalf("policies = %v, %v", policies, err)
	}

	policies[0].RepoTypes, policies[0].ExcludeRepoGlob = []string{"proxy"}, "release-*"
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

	for _, tt := range []struct {
		name, sha string
		moves     bool
	}{
		{"proxy only", proxyOnly, true},
		{"shared with a hosted repository that is not excluded", sharedScratch, true},
		{"shared with an excluded hosted repository", sharedRelease, false},
		{"shared with metadata of an excluded repository", sharedMetadata, false},
		{"hosted only", hostedOnly, false},
	} {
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
