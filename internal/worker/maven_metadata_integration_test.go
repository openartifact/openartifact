// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package worker

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"strings"
	"testing"
)

// metadataXML returns the maven-metadata.xml generated at path, or "" when no
// metadata row exists there.
func (s *cleanupSeed) metadataXML(repoID, path string) string {
	s.t.Helper()

	meta, err := s.pg.GetRepoMetadataByPath(context.Background(), repoID, path)
	if err != nil {
		s.t.Fatalf("GetRepoMetadataByPath(%s): %v", path, err)
	}

	if meta == nil {
		return ""
	}

	rc, err := s.blobs.Get(context.Background(), meta.BlobSHA256)
	if err != nil {
		s.t.Fatalf("metadata blob of %s is not stored: %v", path, err)
	}

	defer func() { _ = rc.Close() }()

	data, err := io.ReadAll(rc)
	if err != nil {
		s.t.Fatal(err)
	}

	return string(data)
}

// deleteMaven removes one maven file through the store.
func (s *purgeSeed) deleteMaven(id string) {
	s.t.Helper()

	if err := s.pg.DeleteMavenArtifact(context.Background(), id); err != nil {
		s.t.Fatalf("DeleteMavenArtifact: %v", err)
	}
}

// deleteMavenWhere removes, through the store, every live file matching cond.
func (s *purgeSeed) deleteMavenWhere(cond string, args ...any) {
	s.t.Helper()

	rows, err := s.pg.GetDB().QueryContext(context.Background(),
		`SELECT id FROM package_files WHERE deleted_at IS NULL AND `+cond, args...)
	if err != nil {
		s.t.Fatal(err)
	}

	defer func() { _ = rows.Close() }()

	var ids []string

	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			s.t.Fatal(err)
		}

		ids = append(ids, id)
	}

	if err := rows.Err(); err != nil {
		s.t.Fatal(err)
	}

	for _, id := range ids {
		s.deleteMaven(id)
	}
}

// TestMavenRegenerateAdvertisesOnlyLiveVersions: the generated metadata lists
// the live versions with the right release/latest and the newest snapshot
// build, leaves trashed rows out and is pruned (with its blobs) when the last
// version of the artifact is gone.
func TestMavenRegenerateAdvertisesOnlyLiveVersions(t *testing.T) {
	s := newCleanupSeed(t)
	ctx := context.Background()

	repoID := s.repo("maven-meta")
	w := NewMavenMetadataWorker(s.pg, s.blobs, s.pg.GetDB(), testLogger(t), nil)

	defer w.Stop()

	rel10, _ := s.mvn(repoID, mvnRow{artifact: "a", version: "1.0", ext: "jar", ageDays: 5})
	s.mvn(repoID, mvnRow{artifact: "a", version: "1.0", ext: "pom", ageDays: 5})
	rel11, _ := s.mvn(repoID, mvnRow{artifact: "a", version: "1.10", ext: "jar", ageDays: 4})
	rel9, _ := s.mvn(repoID, mvnRow{artifact: "a", version: "1.9", ext: "jar", ageDays: 3})
	trashed, _ := s.mvn(repoID, mvnRow{artifact: "a", version: "3.0", ext: "jar", ageDays: 2})
	s.mvn(repoID, mvnRow{artifact: "a", version: "2.0-SNAPSHOT", ext: "jar", ageDays: 2, snapTS: "20240101.000000", snapBuild: 1})
	s.mvn(repoID, mvnRow{artifact: "a", version: "2.0-SNAPSHOT", ext: "jar", ageDays: 1, snapTS: "20240102.101010", snapBuild: 7})

	s.exec(`UPDATE package_versions SET deleted_at = now() WHERE id = (SELECT version_id FROM package_files WHERE id = $1)`, trashed)
	s.exec(`UPDATE package_files SET deleted_at = now() WHERE id = $1`, trashed)

	if err := w.regenerate(ctx, repoID, "g", "a"); err != nil {
		t.Fatalf("regenerate: %v", err)
	}

	group := s.metadataXML(repoID, "g/a/maven-metadata.xml")

	for _, want := range []string{"<version>1.0</version>", "<version>1.9</version>", "<version>1.10</version>", "<version>2.0-SNAPSHOT</version>",
		"<release>1.10</release>", "<latest>2.0-SNAPSHOT</latest>"} {
		if !strings.Contains(group, want) {
			t.Errorf("group metadata lacks %s:\n%s", want, group)
		}
	}

	if strings.Contains(group, "3.0") {
		t.Errorf("group metadata advertises a trashed version:\n%s", group)
	}

	snap := s.metadataXML(repoID, "g/a/2.0-SNAPSHOT/maven-metadata.xml")
	if !strings.Contains(snap, "2.0-20240102.101010-7") || strings.Contains(snap, "20240101.000000-1") {
		t.Errorf("snapshot metadata does not point at the newest build only:\n%s", snap)
	}

	// Removing a version re-points the group metadata and frees the old blob.
	oldGroup, _ := s.pg.GetRepoMetadataByPath(ctx, repoID, "g/a/maven-metadata.xml")
	s.deleteMaven(rel11)

	if err := w.regenerate(ctx, repoID, "g", "a"); err != nil {
		t.Fatal(err)
	}

	group = s.metadataXML(repoID, "g/a/maven-metadata.xml")
	if strings.Contains(group, "1.10") || !strings.Contains(group, "<release>1.9</release>") {
		t.Errorf("metadata still advertises the removed version or the wrong release:\n%s", group)
	}

	if s.storedBlob(oldGroup.BlobSHA256) || s.blobRowExists(oldGroup.BlobSHA256) {
		t.Error("superseded group metadata blob was not reclaimed")
	}

	// The last live versions go: every metadata row of the artifact goes too.
	snapMeta, _ := s.pg.GetRepoMetadataByPath(ctx, repoID, "g/a/2.0-SNAPSHOT/maven-metadata.xml")
	curGroup, _ := s.pg.GetRepoMetadataByPath(ctx, repoID, "g/a/maven-metadata.xml")

	s.deleteMavenWhere(`repository_id = $1 AND id <> $2`, repoID, rel10)
	s.deleteMaven(rel9)
	s.deleteMaven(rel10)

	if err := w.regenerate(ctx, repoID, "g", "a"); err != nil {
		t.Fatal(err)
	}

	if n := s.count(`SELECT COUNT(*) FROM repository_metadata WHERE repository_id = $1`, repoID); n != 0 {
		t.Errorf("%d metadata rows survive an artifact without versions", n)
	}

	for _, sha := range []string{snapMeta.BlobSHA256, curGroup.BlobSHA256} {
		if s.storedBlob(sha) || s.blobRowExists(sha) {
			t.Errorf("metadata blob %s of the deleted artifact was not reclaimed", sha[:8])
		}
	}
}

// Metadata of one artifact never touches another's: regenerating a.b while a.c
// has none leaves a.c's rows alone.
func TestMavenRegenerateIsScopedToItsArtifact(t *testing.T) {
	s := newCleanupSeed(t)
	ctx := context.Background()

	repoID := s.repo("maven-scope")
	w := NewMavenMetadataWorker(s.pg, s.blobs, s.pg.GetDB(), testLogger(t), nil)

	defer w.Stop()

	s.mvn(repoID, mvnRow{artifact: "one", version: "1.0", ext: "jar", ageDays: 1})
	s.mvn(repoID, mvnRow{artifact: "two", version: "2.0", ext: "jar", ageDays: 1})

	for _, a := range []string{"one", "two"} {
		if err := w.regenerate(ctx, repoID, "g", a); err != nil {
			t.Fatal(err)
		}
	}

	s.deleteMavenWhere(`path LIKE 'g/one/%'`)

	if err := w.regenerate(ctx, repoID, "g", "one"); err != nil {
		t.Fatal(err)
	}

	if got := s.metadataXML(repoID, "g/one/maven-metadata.xml"); got != "" {
		t.Errorf("metadata of the emptied artifact survives:\n%s", got)
	}

	if got := s.metadataXML(repoID, "g/two/maven-metadata.xml"); !strings.Contains(got, "<release>2.0</release>") {
		t.Errorf("a neighbouring artifact's metadata was damaged:\n%s", got)
	}
}

// pendingDeletionSize returns the size_bytes recorded for sha in the deferred
// deletion queue and whether it is queued at all.
func (s *cleanupSeed) pendingDeletionSize(sha string) (int64, bool) {
	s.t.Helper()

	var size int64

	err := s.pg.GetDB().QueryRowContext(context.Background(),
		`SELECT size_bytes FROM blob_deletions WHERE sha256 = $1`, sha).Scan(&size)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false
	}

	if err != nil {
		s.t.Fatal(err)
	}

	return size, true
}

// A generated metadata blob has no blobs row and its repository_metadata row is
// replaced (or pruned) before the blob is reclaimed, so the deferred-deletion
// queue must get the size the worker read from the old row, not 0.
func TestMavenReclaimRecordsSizeOfReplacedAndPrunedMetadata(t *testing.T) {
	s := newCleanupSeed(t)
	ctx := context.Background()

	repoID := s.repo("maven-pending-size")
	w := NewMavenMetadataWorker(s.pg, s.blobs, s.pg.GetDB(), testLogger(t), nil)

	defer w.Stop()

	rel10, _ := s.mvn(repoID, mvnRow{artifact: "a", version: "1.0", ext: "jar", ageDays: 5})

	if err := w.regenerate(ctx, repoID, "g", "a"); err != nil {
		t.Fatal(err)
	}

	first, _ := s.pg.GetRepoMetadataByPath(ctx, repoID, "g/a/maven-metadata.xml")
	if first == nil || first.BlobSize <= 0 {
		t.Fatalf("seed metadata row = %+v, want a sized row", first)
	}

	// Replace: a new version changes the document, the row moves to a new blob.
	s.mvn(repoID, mvnRow{artifact: "a", version: "1.1", ext: "jar", ageDays: 4})

	if err := w.regenerate(ctx, repoID, "g", "a"); err != nil {
		t.Fatal(err)
	}

	if got, ok := s.pendingDeletionSize(first.BlobSHA256); !ok || got != first.BlobSize {
		t.Errorf("replaced metadata queued with size %d (queued=%v), want %d", got, ok, first.BlobSize)
	}

	// Prune: the last versions go and the artifact's metadata row is removed.
	second, _ := s.pg.GetRepoMetadataByPath(ctx, repoID, "g/a/maven-metadata.xml")

	s.deleteMavenWhere(`repository_id = $1 AND id <> $2`, repoID, rel10)
	s.deleteMaven(rel10)

	if err := w.regenerate(ctx, repoID, "g", "a"); err != nil {
		t.Fatal(err)
	}

	if got, ok := s.pendingDeletionSize(second.BlobSHA256); !ok || got != second.BlobSize {
		t.Errorf("pruned metadata queued with size %d (queued=%v), want %d", got, ok, second.BlobSize)
	}
}
