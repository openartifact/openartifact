// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/formattest"
)

// An unchanged artifact must not be rewritten on every regeneration: the
// document embeds lastUpdated, which used to change the hash each time.
func TestMavenRegenerateSkipsUnchangedMetadata(t *testing.T) {
	db := &benchWorkerDB{artifacts: benchMavenArtifacts(20)}
	w := &MavenMetadataWorker{db: db, blobStore: formattest.NewBlobStore()}

	regen := func() int {
		before := db.upserts
		if err := w.regenerate(context.Background(), "repo-1", "com.example", "app"); err != nil {
			t.Fatal(err)
		}

		return db.upserts - before
	}

	first := regen()
	if first == 0 {
		t.Fatal("first regeneration wrote nothing")
	}

	if again := regen(); again != 0 {
		t.Errorf("unchanged regeneration wrote %d metadata rows, want 0", again)
	}

	// A new release changes the group document only; snapshot documents stay.
	db.artifacts = append(db.artifacts, &models.MavenArtifact{Version: "9.9.9", Extension: "jar"})

	if changed := regen(); changed != 1 {
		t.Errorf("after adding a release wrote %d rows, want 1 (group metadata)", changed)
	}
}

// A snapshot uploaded without a timestamp is fetched under its -SNAPSHOT name,
// so the document must not name a build that does not exist.
func TestMavenRegenerateLiteralSnapshot(t *testing.T) {
	literal := &models.MavenArtifact{Version: "1.0-SNAPSHOT", Extension: "jar"}
	timestamped := &models.MavenArtifact{
		Version: "1.0-SNAPSHOT", Extension: "pom", SnapshotTimestamp: "20260426.120000", SnapshotBuildNumber: 3,
	}

	tests := []struct {
		name          string
		artifacts     []*models.MavenArtifact
		want, notWant []string
	}{
		{
			name:      "only literal files",
			artifacts: []*models.MavenArtifact{literal},
			want:      []string{"<value>1.0-SNAPSHOT</value>"},
			notWant:   []string{"<snapshot>", "<value>1.0--0</value>", "<updated></updated>"},
		},
		{
			name:      "literal next to a timestamped file",
			artifacts: []*models.MavenArtifact{literal, timestamped},
			want: []string{
				"<value>1.0-SNAPSHOT</value>", "<value>1.0-20260426.120000-3</value>",
				"<timestamp>20260426.120000</timestamp>", "<buildNumber>3</buildNumber>",
			},
			notWant: []string{"<value>1.0--0</value>", "<updated></updated>"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := &benchWorkerDB{artifacts: tt.artifacts}
			blobs := formattest.NewBlobStore()
			w := &MavenMetadataWorker{db: db, blobStore: blobs}

			if err := w.regenerate(context.Background(), "repo-1", "com.example", "app"); err != nil {
				t.Fatal(err)
			}

			meta := db.meta["com/example/app/1.0-SNAPSHOT/maven-metadata.xml"]
			if meta == nil {
				t.Fatalf("no snapshot metadata, have %v", db.meta)
			}

			doc := string(blobs.Blobs[meta.BlobSHA256])

			for _, s := range tt.want {
				if !strings.Contains(doc, s) {
					t.Errorf("missing %q in\n%s", s, doc)
				}
			}

			for _, s := range tt.notWant {
				if strings.Contains(doc, s) {
					t.Errorf("unexpected %q in\n%s", s, doc)
				}
			}
		})
	}
}
