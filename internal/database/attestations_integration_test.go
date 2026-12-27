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
		}); err != nil {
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
