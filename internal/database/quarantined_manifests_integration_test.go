// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestQuarantinedManifestDigests: a quarantine record names a proxied manifest
// by digest, by cache entry id or by path.
func TestQuarantinedManifestDigests(t *testing.T) {
	pg := newQuotaTestDB(t, 8)
	ctx := context.Background()
	s := newQuotaSeeder(t, pg, "held-manifests", "docker")

	byDigest, byID, byPath := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)

	entry := func(key, blob string) string {
		return s.queryID(`INSERT INTO proxy_cache_entries (repository_id, cache_key, blob_key, expires_at)
			VALUES ($1, $2, $3, now() + interval '1 hour') RETURNING id`, s.repo, key, blob)
	}
	quarantine := func(path string) {
		job := seedScanJob(t, pg.GetDB(), s.repo, path, "vuln", "trivy", "completed", time.Now())
		seedVulnResult(t, pg.GetDB(), job, "[]", 1, 0, 0, 0, true)
	}

	id := entry("app/manifests/1", byID)
	entry("app/manifests/2", byPath)
	entry("app/manifests/3", strings.Repeat("d", 64))

	quarantine("sha256:" + byDigest)
	quarantine(id)
	quarantine("app/manifests/2")

	got, err := pg.QuarantinedManifestDigests(ctx, s.repo)
	if err != nil {
		t.Fatal(err)
	}

	slices.Sort(got)

	if want := []string{byDigest, byID, byPath}; !slices.Equal(got, want) {
		t.Errorf("digests = %v, want %v", got, want)
	}
}
