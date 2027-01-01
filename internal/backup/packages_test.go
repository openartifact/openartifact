// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/storage"
	"github.com/openartifact/openartifact/internal/repotype"
)

// TestMain registers the storage descriptors the unit tests need for the
// formats of their repositories: deb has a companion table, a side table that
// references it and deb regeneration; rpm and maven regenerate their own
// metadata; go, npm and raw have nothing.
func TestMain(m *testing.M) {
	storage.Register("deb", storage.Storage{
		SideTables: []storage.SideTable{{Name: "deb_files", Refs: []string{"distribution_id"}}},
		Backup: storage.Backup{
			Companions: []storage.Companion{{Name: "debian_distributions", Scope: "t.repository_id = $1", RepoColumn: "repository_id"}},
			Regen:      storage.RegenDeb,
		},
	})
	storage.Register("rpm", storage.Storage{Backup: storage.Backup{Regen: storage.RegenRPM}})
	storage.Register("maven", storage.Storage{Backup: storage.Backup{Regen: storage.RegenMaven}})
	storage.Register("npm", storage.Storage{})
	storage.Register("go", storage.Storage{})
	storage.Register("raw", storage.Storage{})

	os.Exit(m.Run())
}

func TestPackageRowSets_OrderCompanionsFirstTagsLast(t *testing.T) {
	d, _ := storage.Lookup("deb")

	var names []string
	for _, s := range packageRowSets(d) {
		names = append(names, s.Name())
	}

	want := "debian_distributions packages package_versions package_files deb_files package_tags"
	if got := strings.Join(names, " "); got != want {
		t.Fatalf("row sets = %q, want %q", got, want)
	}
}

func TestRunBackup_FailsForFormatWithoutDescriptor(t *testing.T) {
	ctx := context.Background()
	src := newFakeDB("src")

	if err := src.CreateRepository(ctx, &models.Repository{Name: "x", Format: "no-such-format", RepoType: "hosted"}); err != nil {
		t.Fatal(err)
	}

	engine, _ := newTestEngine(t, src)
	job := &models.BackupJob{ID: "job1", Status: "pending", Type: "full"}
	_ = src.CreateBackupJob(ctx, job)

	err := engine.RunBackup(ctx, job.ID, "full")
	if !errors.Is(err, ErrNoStorageDescriptor) {
		t.Fatalf("RunBackup error = %v, want ErrNoStorageDescriptor (a backup must not silently omit a repository's rows)", err)
	}

	if src.jobs[job.ID].Status != "failed" {
		t.Fatalf("job status = %q, want failed", src.jobs[job.ID].Status)
	}
}

func TestKeepsPackageRows(t *testing.T) {
	for format, want := range map[string]bool{
		"docker":         false, // dedicated tables
		"cocoapods":      false, // proxy cache only
		"huggingface":    false,
		"p2":             false,
		"raw":            true,
		"npm":            true, // hosted and proxy
		"gitlfs":         true, // hosted only
		"no-such-format": true, // so that the export refuses it
	} {
		t.Run(format, func(t *testing.T) {
			if got := keepsPackageRows(format); got != want {
				t.Errorf("keepsPackageRows(%q) = %v, want %v", format, got, want)
			}
		})
	}
}

// TestBackupRestore_FormatsWithoutHostedRepositories: a format that is proxy
// only keeps no package rows and has no storage descriptor. Its repositories
// must neither fail the backup nor be missing after a restore.
func TestBackupRestore_FormatsWithoutHostedRepositories(t *testing.T) {
	var formats []string

	for _, name := range repotype.Names() {
		if spec, _ := repotype.Lookup(name); spec.NoHosted {
			formats = append(formats, spec.Name)
		}
	}

	if len(formats) == 0 {
		t.Fatal("no format without hosted repositories is registered")
	}

	for _, format := range formats {
		t.Run(format, func(t *testing.T) {
			ctx := context.Background()
			src := newFakeDB("src")

			for _, repo := range []*models.Repository{
				{Name: "proxied", Format: format, RepoType: "proxy"},
				{Name: "files", Format: "raw", RepoType: "hosted"},
			} {
				if err := src.CreateRepository(ctx, repo); err != nil {
					t.Fatal(err)
				}
			}

			engine, _ := newTestEngine(t, src)
			job := &models.BackupJob{ID: "job1", Status: "pending", Type: "full"}
			_ = src.CreateBackupJob(ctx, job)

			if err := engine.RunBackup(ctx, job.ID, "full"); err != nil {
				t.Fatalf("RunBackup: %v", err)
			}

			dst := newFakeDB("dst")
			dstEngine, _ := newTestEngine(t, dst)

			if err := dstEngine.RunRestore(ctx, src.jobs[job.ID].StoragePath); err != nil {
				t.Fatalf("RunRestore: %v", err)
			}

			got := map[string]string{}
			for _, repo := range dst.repos {
				got[repo.Name] = repo.Format + " " + repo.RepoType
			}

			if len(got) != 2 || got["proxied"] != format+" proxy" || got["files"] != "raw hosted" {
				t.Fatalf("restored repositories = %v", got)
			}
		})
	}
}

// writeArchive writes a gzip tar with the given manifest version and entries.
func writeArchive(t *testing.T, version string, entries [][2]string) string {
	t.Helper()

	return writeCountedArchive(t, version, map[string]int{}, entries)
}

// writeCountedArchive is writeArchive with the table_counts of the manifest.
func writeCountedArchive(t *testing.T, version string, counts map[string]int, entries [][2]string) string {
	t.Helper()

	path := t.TempDir() + "/b.tar.gz"

	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}

	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)

	manifest, _ := json.Marshal(BackupManifest{Version: version, TableCounts: counts})
	all := append([][2]string{{"manifest.json", string(manifest)}}, entries...)

	for _, e := range all {
		name, body := e[0], e[1]
		if err := tw.WriteHeader(&tar.Header{Name: name, Size: int64(len(body)), Mode: 0o644}); err != nil {
			t.Fatal(err)
		}

		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}

	if err := errors.Join(tw.Close(), gz.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}

	return path
}

func TestRunRestore_RefusesArchivesOfOlderVersions(t *testing.T) {
	for _, version := range []string{"1.0", "", "3.0"} {
		dst := newFakeDB("dst")
		engine, _ := newTestEngine(t, dst)

		err := engine.RunRestore(context.Background(), writeArchive(t, version, nil))
		if !errors.Is(err, ErrUnsupportedArchive) {
			t.Fatalf("version %q: error = %v, want ErrUnsupportedArchive", version, err)
		}

		if !strings.Contains(err.Error(), "oa import") {
			t.Fatalf("version %q: error %q does not point at oa import", version, err)
		}
	}
}

// An entry can only target the tables of its repository's descriptor: a
// crafted entry naming another table must be skipped and counted, never run.
func TestRunRestore_IgnoresPackageRowsOutsideTheDescriptor(t *testing.T) {
	repos, _ := json.Marshal([]*models.Repository{{ID: "old1", Name: "plainrepo", Format: "raw", RepoType: "hosted"}})
	path := writeArchive(t, ArchiveVersion, [][2]string{
		{"repositories.jsonl", string(repos)},
		{"package_rows/old1/users.jsonl", `{"id":"x"}` + "\n"},
		{"package_rows/old1/packages.jsonl", `{"id":"p1"}` + "\n"},
		{"package_rows/unknown/packages.jsonl", `{"id":"p2"}` + "\n"},
		{"package_rows/old1/deb_files.jsonl", `{"id":"f"}` + "\n"},
		{"package_rows/old1/../../x/packages.jsonl", `{"id":"p3"}` + "\n"},
	})

	dst := newFakeDB("dst")
	engine, _ := newTestEngine(t, dst)

	err := engine.RunRestore(context.Background(), path)
	if !errors.Is(err, ErrRestoreIncomplete) {
		t.Fatalf("error = %v, want ErrRestoreIncomplete for the skipped entries", err)
	}

	if len(dst.restoredRows) != 1 || dst.restoredRows[0].table != "packages" || dst.restoredRows[0].rows[0] != `{"id":"p1"}` {
		t.Fatalf("restored = %+v, want only old1's packages row", dst.restoredRows)
	}
}

// An archive that holds fewer package rows than its manifest records must not
// restore as complete.
func TestRunRestore_ComparesPackageRowsWithTheManifest(t *testing.T) {
	repos, _ := json.Marshal([]*models.Repository{{ID: "old1", Name: "plainrepo", Format: "raw", RepoType: "hosted"}})
	rows := `{"id":"p1"}` + "\n" + `{"id":"p2"}` + "\n"

	for name, tc := range map[string]struct {
		counts map[string]int
		want   error
	}{
		"complete":      {map[string]int{"packages": 2, "repositories": 1}, nil},
		"row missing":   {map[string]int{"packages": 3}, ErrRestoreIncomplete},
		"table missing": {map[string]int{"packages": 2, "package_files": 1}, ErrRestoreIncomplete},
		"no counts":     {nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			dst := newFakeDB("dst")
			engine, _ := newTestEngine(t, dst)

			err := engine.RunRestore(context.Background(), writeCountedArchive(t, ArchiveVersion, tc.counts, [][2]string{
				{"repositories.jsonl", string(repos)},
				{"package_rows/old1/packages.jsonl", rows},
			}))
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}

			if len(dst.restoredRows) != 1 || len(dst.restoredRows[0].rows) != 2 {
				t.Fatalf("restored = %+v, want both rows", dst.restoredRows)
			}
		})
	}
}

func TestReadRow(t *testing.T) {
	long := strings.Repeat("a", 100)

	t.Run("lines longer than the buffer", func(t *testing.T) {
		br := bufio.NewReaderSize(strings.NewReader(long+"\n\n b \nlast"), 16)

		var got []string

		for {
			line, err := readRow(br, 101)
			got = append(got, string(line))

			if errors.Is(err, io.EOF) {
				break
			}

			if err != nil {
				t.Fatal(err)
			}
		}

		if want := []string{long, "", "b", "last"}; !slices.Equal(got, want) {
			t.Fatalf("lines = %q, want %q", got, want)
		}
	})

	t.Run("line over the limit", func(t *testing.T) {
		if _, err := readRow(bufio.NewReaderSize(strings.NewReader(long), 16), 99); !errors.Is(err, errRowTooLong) {
			t.Fatalf("error = %v, want errRowTooLong", err)
		}
	})
}
