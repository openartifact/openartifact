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

	"github.com/openartifact/openartifact/internal/quarantine"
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
	hold := func(path string) {
		job := seedScanJob(t, pg.GetDB(), s.repo, path, "vuln", "trivy", "completed", time.Now())
		seedVulnResult(t, pg.GetDB(), job, "[]", 1, 0, 0, 0, true)
	}

	id := entry("app/manifests/1", byID)
	entry("app/manifests/2", byPath)
	entry("app/manifests/3", strings.Repeat("d", 64))

	hold("sha256:" + byDigest)
	hold(id)
	hold("app/manifests/2")

	byLicense := strings.Repeat("e", 64)
	license := seedScanJob(t, pg.GetDB(), s.repo, "team/img/manifests/sha256:"+byLicense, "license", "license", "completed", time.Now())

	if _, err := pg.GetDB().ExecContext(ctx,
		`INSERT INTO license_results (scan_job_id, quarantined) VALUES ($1, true)`, license); err != nil {
		t.Fatal(err)
	}

	got, err := pg.QuarantinedManifestDigests(ctx, s.repo)
	if err != nil {
		t.Fatal(err)
	}

	slices.SortFunc(got, func(a, b quarantine.HeldManifest) int { return strings.Compare(a.Sum, b.Sum) })

	want := []quarantine.HeldManifest{
		{Sum: byDigest, Reason: quarantine.ReasonScan},
		{Sum: byID, Reason: quarantine.ReasonScan, Image: "app"},
		{Sum: byPath, Reason: quarantine.ReasonScan, Image: "app"},
		{Sum: byLicense, Reason: quarantine.ReasonLicense, Image: "team/img"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("manifests = %+v, want %+v", got, want)
	}
}
