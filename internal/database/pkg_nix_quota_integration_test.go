// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// A staged NAR holds its bytes from the upload until its narinfo takes them over
// or the sweep releases them, and every recount in between has to agree, also
// one that runs long after the ledger entry of the reservation expired.
func TestNixStagedNarQuota(t *testing.T) {
	const size, other = 700, 5000

	ctx := context.Background()
	pg := newQuotaTestDB(t, 8)

	type step struct {
		name      string
		run       func(s *quotaSeeder, np *models.NixPath)
		wantBytes int64
		wantCount int64
	}

	age := step{"ledger entries expire", func(s *quotaSeeder, _ *models.NixPath) {
		s.exec(`UPDATE quota_pending SET created_at = created_at - interval '2 hours' WHERE repository_id = $1`, s.repo)
	}, other + size, 0}

	create := step{"narinfo", func(s *quotaSeeder, np *models.NixPath) {
		reserveN(t, pg, s.repo, 0, 1)

		if err := pg.CreateNixPath(ctx, np); err != nil {
			t.Fatal(err)
		}
	}, other + size, 1}

	sweep := func(stale *[]models.NixPendingNar) step {
		return step{"sweep", func(*quotaSeeder, *models.NixPath) {
			got, err := pg.DeleteStaleNixPendingNars(ctx, time.Now().Add(time.Minute), 10)
			if err != nil || len(got) != 1 || got[0].ReservedBytes != size {
				t.Fatalf("DeleteStaleNixPendingNars = %+v, %v; want the one NAR", got, err)
			}

			*stale = got
		}, other + size, 0} // the bytes are still to be released
	}

	release := func(stale *[]models.NixPendingNar) step {
		return step{"release", func(s *quotaSeeder, _ *models.NixPath) {
			for _, nar := range *stale {
				releaseN(t, pg, s.repo, nar.ReservedBytes, 0)
			}
		}, other, 0}
	}

	var swept, sweptLate []models.NixPendingNar

	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{"narinfo at once", []step{create}},
		{"narinfo after an hour", []step{age, create}},
		{"abandoned", []step{sweep(&swept), release(&swept)}},
		{"abandoned for an hour", []step{age, sweep(&sweptLate), release(&sweptLate)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newQuotaSeeder(t, pg, "nix-"+digest(tc.name)[:8], "nix")
			sha := digest("nar of " + tc.name)
			np := &models.NixPath{
				RepositoryID: s.repo, StoreHash: sha[:32], Name: "hello-1.0", NarHash: "sha256:abc", NarSize: 1,
				NarFile: sha[:52] + ".nar.xz", Compression: "xz", SHA256: sha, BlobKey: sha, SizeBytes: size,
			}

			// Another NAR is staged all along: what it holds may never be given away.
			for _, nar := range []models.NixPendingNar{
				{SHA256: digest("other " + tc.name), SizeBytes: other, ReservedBytes: other},
				{SHA256: sha, SizeBytes: size, ReservedBytes: size},
			} {
				nar.RepositoryID, nar.BlobKey, nar.NarFile = s.repo, nar.SHA256, nar.SHA256[:52]+".nar.xz"
				reserveN(t, pg, s.repo, nar.SizeBytes, 0)

				if ok, err := pg.PutNixPendingNar(ctx, &nar); err != nil || !ok {
					t.Fatalf("PutNixPendingNar = %v, %v", ok, err)
				}
			}

			s.exec(
				`UPDATE nix_pending_nars SET created_at = now() + interval '1 day' WHERE repository_id = $1 AND sha256 <> $2`,
				s.repo,
				sha,
			)

			staged := step{"staged", func(*quotaSeeder, *models.NixPath) {}, other + size, 0}

			for _, st := range append([]step{staged}, tc.steps...) {
				st.run(s, np)
				requireUsage(t, pg, s.repo, st.wantBytes, st.wantCount)
				mustReconcile(t, pg, s.repo)
				t.Log("recount after:", st.name)
				requireUsage(t, pg, s.repo, st.wantBytes, st.wantCount)
			}
		})
	}
}

// A NAR uploaded a second time is staged once and takes no second reservation
// over: the caller releases that one.
func TestNixStagedTwiceQuota(t *testing.T) {
	ctx := context.Background()
	pg := newQuotaTestDB(t, 4)
	s := newQuotaSeeder(t, pg, "nix-twice", "nix")
	sha := digest("nar twice")
	nar := models.NixPendingNar{
		RepositoryID: s.repo, SHA256: sha, NarFile: sha[:52] + ".nar.xz", BlobKey: sha, SizeBytes: 700, ReservedBytes: 700,
	}

	for _, want := range []bool{true, false} {
		reserveN(t, pg, s.repo, nar.SizeBytes, 0)

		if ok, err := pg.PutNixPendingNar(ctx, &nar); err != nil || ok != want {
			t.Fatalf("PutNixPendingNar = %v, %v; want %v", ok, err, want)
		}
	}

	releaseN(t, pg, s.repo, nar.SizeBytes, 0)
	mustReconcile(t, pg, s.repo)
	requireUsage(t, pg, s.repo, 700, 0)
}
