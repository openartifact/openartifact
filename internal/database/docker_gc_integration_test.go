// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"slices"
	"testing"
	"time"
)

// Neither expiry nor registry GC removes quarantined content: a quarantined
// manifest, what a quarantined index lists, and a quarantined referrer of an
// expired image stay, whichever spelling of its id the record uses.
func TestDockerExpiryAndGCKeepQuarantinedManifests(t *testing.T) {
	pg := newQuotaTestDB(t, 8)
	ctx := context.Background()
	s := newQuotaSeeder(t, pg, "gc-quarantine", "docker")

	manifest := func(digest, subject string, expired bool) string {
		id := s.queryID(`INSERT INTO docker_manifests (repository_id, image, digest, media_type, blob_id, subject_digest)
		        VALUES ($1, 'app', $2, 'application/vnd.oci.image.manifest.v1+json', $3, NULLIF($4, '')) RETURNING id`,
			s.repo, digest, s.blob(1), subject)
		if expired {
			s.exec(`UPDATE docker_manifests SET expires_at = now() - interval '1 hour' WHERE id = $1`, id)
		}

		return id
	}
	quarantine := func(path string) {
		job := seedScanJob(t, pg.GetDB(), s.repo, path, "vuln", "trivy", "completed", time.Now())
		seedVulnResult(t, pg.GetDB(), job, "[]", 1, 0, 0, 0, true)
	}

	index := manifest("sha256:index", "", true)
	child := manifest("sha256:child", "", true)
	s.exec(`INSERT INTO docker_manifest_refs (manifest_id, repository_id, image, kind, digest)
	        VALUES ($1, $2, 'app', 'manifest', 'sha256:child')`, index, s.repo)

	subject := manifest("sha256:subject", "", true)
	referrer := manifest("sha256:referrer", "sha256:subject", false)
	slashed := manifest("sha256:slashed", "", true)

	quarantine("sha256:index")
	quarantine("sha256:referrer")
	quarantine("/sha256:slashed")

	expired, err := pg.ExpireDockerManifests(ctx, s.repo, true)
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, m := range expired {
		got = append(got, m.Digest)
	}

	if !slices.Equal(got, []string{"sha256:subject"}) {
		t.Errorf("expired = %v, want only the clean image", got)
	}

	// GC rechecks the quarantine when it deletes, for one set after its listing.
	deleted, err := pg.DeleteDockerManifestsForGC(ctx, s.repo, []string{index, child, subject, referrer, slashed}, 0)
	if err != nil {
		t.Fatal(err)
	}

	if len(deleted) != 0 {
		t.Errorf("deleted %d manifests, want none: each is or goes with a quarantined one", len(deleted))
	}
}
