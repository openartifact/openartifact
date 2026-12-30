// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package promote

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

// fakeLicenses is a LicenseSource answering from a table by file id and
// recording which files it was asked about.
type fakeLicenses struct {
	mu     sync.Mutex
	byFile map[string][]string
	added  []string
	props  map[string][]string
	err    error
	asked  []string
}

func (f *fakeLicenses) Licenses(_ context.Context, _, artifactID string) ([]string, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.asked = append(f.asked, artifactID)

	return f.byFile[artifactID], f.added, f.err
}

func (f *fakeLicenses) Properties(_ context.Context, _, artifactID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.props[artifactID], nil
}

// blockGPL gives repo a blocking policy that denies GPL-3.0.
func blockGPL(t *testing.T, h *harness, repo *models.Repository) {
	t.Helper()

	policy := &models.LicensePolicy{
		RepositoryID: &repo.ID, Name: "no gpl", Action: "block", DeniedLicenses: []string{"GPL-3.0"}, Enabled: true,
	}
	if err := h.pg.CreateLicensePolicy(context.Background(), policy); err != nil {
		t.Fatalf("CreateLicensePolicy: %v", err)
	}
}

// promoteBundleOf seals the single item sha of src and promotes it to dst with
// a license source.
func promoteBundleOf(t *testing.T, h *harness, src, dst *models.Repository, source LicenseSource, sha, path string) error {
	t.Helper()

	env := &bundleEnv{h: h, engine: NewEngine(h.pg, h.log, nil, source), src: src, dst: dst}
	env.seal([]string{sha}, src.Format, path)

	_, err := env.engine.Promote(context.Background(), env.params())

	return err
}

// TestPromoteJudgesJarsByThePOMBesideThem: a maven jar declares no license, the
// .pom of its version does, so promoting the jar alone is judged on the pom.
func TestPromoteJudgesJarsByThePOMBesideThem(t *testing.T) {
	h := newHarness(t)
	src, dst := h.repo("maven", false), h.repo("maven", false)
	blockGPL(t, h, dst)

	jarBlob, jarSHA := h.blob("jar")
	pomBlob, _ := h.blob("pom")
	h.file(src.ID, jarBlob, fileSeed{pkg: "com.acme:shop", version: "1.0", path: "com/acme/shop/1.0/shop-1.0.jar"})
	pomID := h.file(src.ID, pomBlob, fileSeed{pkg: "com.acme:shop", version: "1.0", path: "com/acme/shop/1.0/shop-1.0.pom"})

	source := &fakeLicenses{byFile: map[string][]string{pomID: {"GPL-3.0"}}}

	err := promoteBundleOf(t, h, src, dst, source, jarSHA, "com/acme/shop/1.0/shop-1.0.jar")

	var blocked *LicenseBlockedError
	if !errors.As(err, &blocked) || !slices.Equal(blocked.Licenses, []string{"GPL-3.0"}) {
		t.Fatalf("err = %v, want a LicenseBlockedError for GPL-3.0", err)
	}

	if !slices.Equal(source.asked, []string{pomID}) {
		t.Errorf("licenses read from %v, want only the pom %s", source.asked, pomID)
	}

	if n := h.count(`SELECT COUNT(*) FROM package_files WHERE repository_id = $1`, dst.ID); n != 0 {
		t.Errorf("target holds %d rows after a blocked promotion", n)
	}
}

// TestPromoteJudgesEachDeclarationOnItsOwn: an allow list is not met for one
// file or row declaration by the license of another, and a file that declares
// nothing does not fail beside one that declares an allowed license.
func TestPromoteJudgesEachDeclarationOnItsOwn(t *testing.T) {
	h := newHarness(t)
	src, dst := h.repo("maven", false), h.repo("maven", false)

	policy := &models.LicensePolicy{
		RepositoryID: &dst.ID, Name: "mit only", Action: "block", AllowedLicenses: []string{"MIT"}, Enabled: true,
	}
	if err := h.pg.CreateLicensePolicy(context.Background(), policy); err != nil {
		t.Fatalf("CreateLicensePolicy: %v", err)
	}

	engine := NewEngine(h.pg, h.log, nil, &fakeLicenses{
		byFile: map[string][]string{"mit": {"MIT"}, "gpl": {"GPL-3.0"}},
		props:  map[string][]string{"tagged": {"MIT"}},
	})

	for _, tc := range []struct {
		name    string
		res     Result
		blocked bool
	}{
		{"files", Result{LicenseFiles: []string{"mit", "gpl"}}, true},
		{"rows", Result{Licenses: [][]string{{"MIT"}, {"GPL-3.0"}}}, true},
		{"silent file", Result{LicenseFiles: []string{"mit", "none"}}, false},
		{"property beside a row", Result{Licenses: [][]string{{"GPL-3.0"}}, Copies: []RowCopy{{Src: "tagged"}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := engine.checkPolicies(context.Background(), src, dst, &tc.res)
			if got := errors.As(err, new(*LicenseBlockedError)); got != tc.blocked || (!got && err != nil) {
				t.Errorf("err = %v, want blocked %v", err, tc.blocked)
			}
		})
	}
}

// TestPromoteMatchesPropertiesAgainstDenyLists: the license properties of a
// row whose declaration comes from its columns are matched against deny lists.
func TestPromoteMatchesPropertiesAgainstDenyLists(t *testing.T) {
	h := newHarness(t)
	src, dst := h.repo("pypi", false), h.repo("pypi", false)
	blockGPL(t, h, dst)

	blob, sha := h.blob("wheel")
	id := h.file(src.ID, blob, fileSeed{pkg: "shop", version: "1.0", path: "shop-1.0.whl", versionMeta: `{"license": "MIT"}`})
	source := &fakeLicenses{props: map[string][]string{id: {"GPL-3.0"}}}

	err := promoteBundleOf(t, h, src, dst, source, sha, "shop-1.0.whl")
	if !errors.As(err, new(*LicenseBlockedError)) {
		t.Fatalf("err = %v, want a LicenseBlockedError", err)
	}
}

// TestPromoteAdmitsFilesThatDeclareAllowedLicenses: nuget and helm packages are
// read from their file and admitted when the license passes.
func TestPromoteAdmitsFilesThatDeclareAllowedLicenses(t *testing.T) {
	for _, tc := range []struct{ format, path string }{{"nuget", "shop.1.0.nupkg"}, {"helm", "shop-1.0.tgz"}} {
		t.Run(tc.format, func(t *testing.T) {
			h := newHarness(t)
			src, dst := h.repo(tc.format, false), h.repo(tc.format, false)
			blockGPL(t, h, dst)

			blob, sha := h.blob("package " + tc.format)
			id := h.file(src.ID, blob, fileSeed{pkg: "shop", version: "1.0", path: tc.path})
			source := &fakeLicenses{byFile: map[string][]string{id: {"MIT"}}}

			if err := promoteBundleOf(t, h, src, dst, source, sha, tc.path); err != nil {
				t.Fatalf("promote: %v", err)
			}

			if !slices.Equal(source.asked, []string{id}) {
				t.Errorf("licenses read from %v, want %s", source.asked, id)
			}

			if n := h.count(`SELECT COUNT(*) FROM package_files WHERE repository_id = $1`, dst.ID); n != 1 {
				t.Errorf("target holds %d files, want 1", n)
			}
		})
	}
}

// TestPromoteRefusesFilesWhoseLicenseCannotBeRead: a source that cannot read
// the package file under a blocking policy refuses the promotion and the
// target stays untouched.
func TestPromoteRefusesFilesWhoseLicenseCannotBeRead(t *testing.T) {
	h := newHarness(t)
	src, dst := h.repo("nuget", false), h.repo("nuget", false)

	blob, sha := h.blob("broken nupkg")
	h.file(src.ID, blob, fileSeed{pkg: "shop", version: "1.0", path: "shop.1.0.nupkg"})

	err := promoteBundleOf(t, h, src, dst, &fakeLicenses{err: ErrLicenseUnreadable}, sha, "shop.1.0.nupkg")
	if !errors.Is(err, ErrLicenseUnreadable) {
		t.Fatalf("err = %v, want ErrLicenseUnreadable", err)
	}

	if n := h.count(`SELECT COUNT(*) FROM package_files WHERE repository_id = $1`, dst.ID); n != 0 {
		t.Errorf("target holds %d rows after a refused promotion", n)
	}
}

// TestPromoteWithoutLicenseSourceFailsClosed: an engine with no source cannot
// judge a format that keeps its license in the package file, and must not
// silently skip the policy.
func TestPromoteWithoutLicenseSourceFailsClosed(t *testing.T) {
	h := newHarness(t)
	src, dst := h.repo("nuget", false), h.repo("nuget", false)

	blob, sha := h.blob("nupkg")
	h.file(src.ID, blob, fileSeed{pkg: "shop", version: "1.0", path: "shop.1.0.nupkg"})

	if err := promoteBundleOf(t, h, src, dst, nil, sha, "shop.1.0.nupkg"); !errors.Is(err, ErrNoLicenseSource) {
		t.Fatalf("err = %v, want ErrNoLicenseSource", err)
	}
}
