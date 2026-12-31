// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package integration_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"testing"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/repotype"
)

// repoTypesOf lists the repository types a format can have.
func repoTypesOf(format string) []string {
	var types []string

	if repotype.HostedSupported(format) {
		types = append(types, "hosted")
	}

	if repotype.ProxySupported(format) {
		types = append(types, "proxy")
	}

	if repotype.GroupSupported(format) {
		types = append(types, "group")
	}

	return types
}

// seedFormatRepos creates one repository of the format per type it supports, the
// hosted one with a package. Docker keeps its content in dedicated tables, so its
// repository stays empty here.
func seedFormatRepos(t *testing.T, pg *database.PostgresDB, format string) {
	t.Helper()

	sys := models.SystemProjectID

	for _, repoType := range repoTypesOf(format) {
		name := "every-" + format + "-" + repoType

		if repoType == "hosted" {
			repo := newPkgRepo(t, pg, name, format)

			if format != "docker" {
				sum := sha256.Sum256([]byte(format))
				version := repo.version(repo.pkg("demo", `{}`), "1.0.0", "1.0.0", `{}`)
				repo.file(version, "demo/demo-1.0.0.bin", hex.EncodeToString(sum[:]), "", 7)
			}

			continue
		}

		repo := &models.Repository{Name: name, Format: format, RepoType: repoType, ProjectID: &sys}
		if err := pg.CreateRepository(context.Background(), repo); err != nil {
			t.Fatal(err)
		}
	}
}

// TestBackupRestore_EveryFormatAndTypeRealDB: an instance with a repository of
// every registered format and type can be backed up, and each comes back with its
// package rows. One repository the backup cannot handle fails the whole backup;
// the error names its format.
func TestBackupRestore_EveryFormatAndTypeRealDB(t *testing.T) {
	src := freshPostgres(t, 5)
	dst := freshPostgres(t, 5)

	for _, format := range repotype.Names() {
		seedFormatRepos(t, src, format)
	}

	backupAndRestoreMetadataOnly(t, src, dst)

	for _, format := range repotype.Names() {
		t.Run(format, func(t *testing.T) {
			types := repoTypesOf(format)
			if len(types) == 0 {
				t.Fatalf("%s supports no repository type", format)
			}

			for _, repoType := range types {
				assertFormatRepoRestored(t, src, dst, format, repoType)
			}
		})
	}
}

// assertFormatRepoRestored compares the repository seedFormatRepos made for the
// format and type, and its package rows, between the two databases.
func assertFormatRepoRestored(t *testing.T, src, dst *database.PostgresDB, format, repoType string) {
	t.Helper()

	name := "every-" + format + "-" + repoType

	got := canonicalRows(t, dst.GetDB(), `SELECT concat_ws('|', x.format, x.repo_type) FROM repositories x WHERE x.id = r.id`, name)
	if !slices.Equal(got, []string{format + "|" + repoType}) {
		t.Errorf("%s: restored repository = %v", name, got)
	}

	for _, table := range []string{"packages", "versions", "files"} {
		want := canonicalRows(t, src.GetDB(), canonicalQueries[table], name)
		if repoType == "hosted" && format != "docker" && len(want) == 0 {
			t.Fatalf("%s/%s: nothing seeded", name, table)
		}

		if got := canonicalRows(t, dst.GetDB(), canonicalQueries[table], name); !slices.Equal(got, want) {
			t.Errorf("%s/%s: restored %v, want %v", name, table, got, want)
		}
	}
}
