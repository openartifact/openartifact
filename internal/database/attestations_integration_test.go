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

	"github.com/openartifact/openartifact/internal/database/models"
)

// No image lists the attachments of every image with the digest; an empty name
// is the default image.
func TestListOCIAttestationsByImage(t *testing.T) {
	db := newQuotaTestDB(t, 4)
	ctx := context.Background()
	repoID := seedRepo(t, db.db, "docker-main", "docker")
	subject := "sha256:" + strings.Repeat("a", 64)

	mustExec(t, db.db, `INSERT INTO blobs (sha256, size_bytes, blob_key) VALUES (repeat('e', 64), 3, repeat('e', 64))`)

	for _, image := range []string{"", "app"} {
		manifestID := mustScan[string](t, db.db, `INSERT INTO docker_manifests (repository_id, image, digest, media_type, blob_id)
			VALUES ($1, $2, $3, 'application/vnd.oci.image.manifest.v1+json', (SELECT id FROM blobs WHERE sha256 = repeat('e', 64)))
			RETURNING id`, repoID, image, "sha256:"+strings.Repeat("e", 64))

		if err := db.UpsertOCIAttestation(ctx, &models.OCIAttestation{
			RepositoryID: repoID, Image: image, SubjectDigest: subject, AttestationDigest: "sha256:" + strings.Repeat("d", 64),
			ManifestID: manifestID, Kind: models.AttestationKindSignature, PayloadBlob: strings.Repeat("d", 64),
		}, nil); err != nil {
			t.Fatal(err)
		}
	}

	root, app, unknown := "", "app", "other"

	for _, tt := range []struct {
		name  string
		image *string
		want  []string
	}{
		{"any image", nil, []string{"", "app"}},
		{"default image", &root, []string{""}},
		{"named image", &app, []string{"app"}},
		{"unknown image", &unknown, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rows, err := db.ListOCIAttestations(ctx, repoID, subject, tt.image)
			if err != nil {
				t.Fatal(err)
			}

			var got []string
			for _, row := range rows {
				got = append(got, row.Image)
			}

			slices.Sort(got)

			if !slices.Equal(got, tt.want) {
				t.Errorf("images = %q, want %q", got, tt.want)
			}
		})
	}
}

// A verified row is only replaced by an unverified result when the caller judged
// the manifest it points to; signature times keep their earliest value.
func TestUpsertOCIAttestationKeepsVerified(t *testing.T) {
	db := newQuotaTestDB(t, 4)
	ctx := context.Background()
	repoID := seedRepo(t, db.db, "docker-main", "docker")
	subject, digest := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("d", 64)

	mustExec(t, db.db, `INSERT INTO blobs (sha256, size_bytes, blob_key) VALUES (repeat('e', 64), 3, repeat('e', 64))`)

	manifest := func(c string) string {
		return mustScan[string](t, db.db, `INSERT INTO docker_manifests (repository_id, image, digest, media_type, blob_id)
			VALUES ($1, '', $2, 'application/vnd.oci.image.manifest.v1+json', (SELECT id FROM blobs WHERE sha256 = repeat('e', 64)))
			RETURNING id`, repoID, "sha256:"+strings.Repeat(c, 64))
	}

	good, bad := manifest("1"), manifest("2")
	first := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)

	upsert := func(manifestID string, verified bool, seen map[string]time.Time, replaces ...string) {
		t.Helper()

		if err := db.UpsertOCIAttestation(ctx, &models.OCIAttestation{
			RepositoryID: repoID, SubjectDigest: subject, AttestationDigest: digest, ManifestID: manifestID, Verified: verified,
			Kind: models.AttestationKindSignature, PayloadBlob: strings.Repeat("d", 64), SignatureSeen: seen,
		}, replaces); err != nil {
			t.Fatal(err)
		}
	}

	check := func(manifestID string, keys ...string) {
		t.Helper()

		st, err := db.GetOCIAttestationState(ctx, repoID, "", subject, digest)
		if err != nil || st == nil {
			t.Fatalf("state = %v, %v", st, err)
		}

		if st.ManifestID != manifestID || len(st.SignatureSeen) != len(keys) {
			t.Fatalf("state = %+v, want manifest %s and keys %q", st, manifestID, keys)
		}

		if len(keys) > 0 && !st.SignatureSeen[keys[0]].Equal(first) {
			t.Fatalf("first time of %q = %v, want %v", keys[0], st.SignatureSeen[keys[0]], first)
		}
	}

	upsert(good, true, nil, good)
	check(good)
	upsert(good, true, map[string]time.Time{"one": first}, good)
	upsert(bad, false, map[string]time.Time{"two": first}, bad)
	check(good, "one")
	upsert(bad, false, map[string]time.Time{"one": time.Now(), "two": first}, bad, good)
	check(bad, "one", "two")
}

// Each signature keeps its earliest time whichever of two ingests commits first,
// and the row remembers the other manifests that carried the envelope.
func TestUpsertOCIAttestationMergesTimesAndCarriers(t *testing.T) {
	early := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	late := early.Add(time.Minute)

	for _, tt := range []struct {
		name  string
		order []time.Time
	}{
		{"early first", []time.Time{early, late}},
		{"late first", []time.Time{late, early}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := newQuotaTestDB(t, 4)
			ctx := context.Background()
			repoID := seedRepo(t, db.db, "docker-main", "docker")
			subject, digest := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("d", 64)

			mustExec(t, db.db, `INSERT INTO blobs (sha256, size_bytes, blob_key) VALUES (repeat('e', 64), 3, repeat('e', 64))`)

			var manifests []string

			for i, at := range tt.order {
				id := mustScan[string](t, db.db, `INSERT INTO docker_manifests (repository_id, image, digest, media_type, blob_id)
					VALUES ($1, '', $2, 'application/vnd.oci.image.manifest.v1+json', (SELECT id FROM blobs WHERE sha256 = repeat('e', 64)))
					RETURNING id`, repoID, "sha256:"+strings.Repeat(string(rune('1'+i)), 64))
				manifests = append(manifests, id)

				if err := db.UpsertOCIAttestation(ctx, &models.OCIAttestation{
					RepositoryID: repoID, SubjectDigest: subject, AttestationDigest: digest, ManifestID: id, Verified: true,
					Kind: models.AttestationKindSignature, PayloadBlob: strings.Repeat("d", 64),
					SignatureSeen: map[string]time.Time{"sig": at},
				}, []string{id}); err != nil {
					t.Fatal(err)
				}
			}

			st, err := db.GetOCIAttestationState(ctx, repoID, "", subject, digest)
			if err != nil || st == nil {
				t.Fatalf("state = %v, %v", st, err)
			}

			if !st.SignatureSeen["sig"].Equal(early) {
				t.Errorf("first seen = %v, want %v", st.SignatureSeen["sig"], early)
			}

			if st.ManifestID != manifests[1] || len(st.Others) != 1 || st.Others[0].ManifestID != manifests[0] {
				t.Errorf("carriers = %s and %+v, want %s and %s", st.ManifestID, st.Others, manifests[1], manifests[0])
			}
		})
	}
}
