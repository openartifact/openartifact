// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"strings"
	"testing"
	"time"
)

type downloadStatsFixture struct {
	t    *testing.T
	pg   *PostgresDB
	repo string
}

// stats is VersionDownloadStats of the version a file belongs to.
func (f *downloadStatsFixture) stats(file string) (int64, *time.Time) {
	f.t.Helper()

	var version string
	if err := f.pg.GetDB().QueryRowContext(context.Background(), `SELECT version_id FROM package_files WHERE id = $1`, file).
		Scan(&version); err != nil {
		f.t.Fatal(err)
	}

	s, err := f.pg.VersionDownloadStats(context.Background(), f.repo, version)
	if err != nil {
		f.t.Fatal(err)
	}

	return s.Total, s.LastDownloadedAt
}

func (f *downloadStatsFixture) updatedAt(file string) time.Time {
	f.t.Helper()

	var at time.Time
	if err := f.pg.GetDB().QueryRowContext(context.Background(), `SELECT updated_at FROM package_files WHERE id = $1`, file).
		Scan(&at); err != nil {
		f.t.Fatal(err)
	}

	return at
}

func (f *downloadStatsFixture) count(n int, file string) {
	for range n {
		f.pg.CountFileDownload(file)
	}
}

func (f *downloadStatsFixture) flush() {
	f.t.Helper()

	if err := f.pg.FlushDownloadCounts(context.Background()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *downloadStatsFixture) exec(query string, args ...any) {
	f.t.Helper()

	if _, err := f.pg.GetDB().ExecContext(context.Background(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

// TestDownloadFlushStampsAndVersionTotals: the batched flush writes
// last_downloaded_at with the counts, never moves it back, leaves updated_at
// alone, and VersionDownloadStats sums the listed live files of one version.
func TestDownloadFlushStampsAndVersionTotals(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	repo := seedRepo(t, pg.GetDB(), "dl-stats", "pypi")
	w := &detailFixture{pg: pg}
	f := &downloadStatsFixture{t: t, pg: pg, repo: repo}

	blob := func(c string) BlobWrite { return BlobWrite{SHA256: strings.Repeat(c, 64), Key: "k-" + c, Size: 1} }
	v1 := w.write(t, &PackageWrite{
		RepoID: repo, Format: "pypi", Name: "demo", NameKey: "demo", Version: "1.0", VersionKey: "1.0",
		Files: []FileWrite{
			{Path: "demo/1.0/demo.whl", Filename: "demo.whl", Blob: blob("a")},
			{Path: "demo/1.0/demo.tar.gz", Filename: "demo.tar.gz", Blob: blob("b")},
			{Path: "demo/1.0/demo.meta", Filename: "demo.meta", Role: "meta", Unlisted: true},
		},
	})
	v2 := w.write(t, &PackageWrite{
		RepoID: repo, Format: "pypi", Name: "demo", NameKey: "demo", Version: "2.0", VersionKey: "2.0",
		Files: []FileWrite{{Path: "demo/2.0/demo.whl", Filename: "demo.whl", Blob: blob("c")}},
	})

	if n, last := f.stats(v1[0]); n != 0 || last != nil {
		t.Fatalf("stats before any download = %d, %v; want 0, nil", n, last)
	}

	updatedBefore := f.updatedAt(v1[0])
	before := time.Now().Add(-time.Second)

	f.count(3, v1[0])
	f.count(2, v1[1])
	f.count(4, v1[2])
	f.count(10, v2[0])

	if _, last := f.stats(v1[0]); last != nil {
		t.Fatalf("last_downloaded_at = %v before the flush, want nil (counts are batched)", last)
	}

	f.flush()

	after := time.Now().Add(time.Second)

	n, last := f.stats(v1[0])
	if n != 5 {
		t.Errorf("version 1 total = %d, want 5 (the unlisted file is not part of the version's files)", n)
	}

	if last == nil || last.Before(before) || last.After(after) {
		t.Errorf("version 1 last_downloaded_at = %v, want between %v and %v", last, before, after)
	}

	if n, _ := f.stats(v2[0]); n != 10 {
		t.Errorf("version 2 total = %d, want 10 (versions do not mix)", n)
	}

	if got := f.updatedAt(v1[0]); !got.Equal(updatedBefore) {
		t.Errorf("updated_at moved from %v to %v: a download is not a modification", updatedBefore, got)
	}

	// A flush carrying an older time (another replica, a clock step) never moves the stamp back.
	future := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	f.exec(`UPDATE package_files SET last_downloaded_at = $2 WHERE id = $1`, v1[0], future)
	f.count(1, v1[0])
	f.flush()

	n, last = f.stats(v1[0])
	if n != 6 || last == nil || !last.Equal(future) {
		t.Errorf("after an older flush: total %d, last %v; want 6, %v", n, last, future)
	}

	// A trashed file leaves the version's total.
	f.exec(`UPDATE package_files SET deleted_at = now() WHERE id = $1`, v1[1])

	if n, _ := f.stats(v1[0]); n != 4 {
		t.Errorf("total after trashing a file = %d, want 4", n)
	}
}
