// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/pkg/declarative"
)

const (
	fixtureUser  = "migrator"
	fixturePass  = "s3cret"
	fixtureDir   = "testdata/import_config"
	updateGolden = "UPDATE_GOLDEN"
)

// recordedSource serves the responses recorded from a Nexus or an Artifactory
// server (testdata/import_config/<name>.json, a map of request path to body).
// Everything is behind Basic authentication, like the real servers.
func recordedSource(t *testing.T, name string) *httptest.Server {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(fixtureDir, name+".json"))
	if err != nil {
		t.Fatal(err)
	}

	var answers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &answers); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("the importer wrote to the source: %s %s", r.Method, r.URL.Path)
			http.Error(w, "read only", http.StatusMethodNotAllowed)

			return
		}

		if u, p, ok := r.BasicAuth(); !ok || u != fixtureUser || p != fixturePass {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		a, ok := answers[r.URL.EscapedPath()]
		if !ok || string(a) == "null" {
			http.NotFound(w, r)
			return
		}

		var s string
		if json.Unmarshal(a, &s) == nil {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(s))

			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(a)
	}))
	t.Cleanup(srv.Close)

	return srv
}

func runRecorded(t *testing.T, source string) (*mappingReport, string) {
	t.Helper()

	srv := recordedSource(t, source)
	dir := t.TempDir()

	rep, err := runImportConfig(context.Background(), importConfigOptions{
		Source: source, SourceURL: srv.URL, User: fixtureUser, Token: fixturePass, Dir: dir, HTTP: srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}

	return rep, dir
}

// readTree returns the manifests below dir by relative path.
func readTree(t *testing.T, dir string) map[string]string {
	t.Helper()

	out := map[string]string{}

	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".yaml") {
			return err
		}

		b, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = string(b)

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	return out
}

func checkGolden(t *testing.T, source, dir string) {
	t.Helper()

	got := readTree(t, dir)
	goldenDir := filepath.Join(fixtureDir, source+".golden")

	if os.Getenv(updateGolden) != "" {
		_ = os.RemoveAll(goldenDir)

		for rel, body := range got {
			p := filepath.Join(goldenDir, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	want := readTree(t, goldenDir)

	for rel, w := range want {
		if g, ok := got[rel]; !ok {
			t.Errorf("manifest %s is missing", rel)
		} else if g != w {
			t.Errorf("%s:\n--- got\n%s--- want\n%s", rel, g, w)
		}
	}

	for rel := range got {
		if _, ok := want[rel]; !ok {
			t.Errorf("unexpected manifest %s (%s=1 regenerates the golden files)", rel, updateGolden)
		}
	}
}

// dryRunApply is `oa apply --dry-run` against an empty destination: the
// manifests load, validate, resolve their references and plan as creations.
func dryRunApply(t *testing.T, dir string, wantCreates int) {
	t.Helper()

	dst := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.URL.Path == "/api/v1/admin/declarative" {
			_, _ = w.Write([]byte(`{"items":[]}`))
			return
		}

		_, _ = w.Write([]byte(`{}`))
	}))
	defer dst.Close()

	prep, err := declarative.Prepare(context.Background(), declarative.Options{
		Registry: declarative.DefaultRegistry(),
		Client:   declarative.NewClient(dst.URL, "tok", dst.Client()),
		Load:     declarative.LoadOptions{Paths: []string{dir}, Recursive: true},
	})
	if err != nil {
		t.Fatalf("apply --dry-run: %v", err)
	}

	if errs := prep.Plan.Errors(); len(errs) > 0 {
		t.Fatalf("the plan has errors: %v", errs)
	}

	if n := prep.Plan.Counts()[declarative.ActionCreate]; n != wantCreates {
		t.Errorf("the plan creates %d objects, want %d", n, wantCreates)
	}
}

func entryOf(rep *mappingReport, kind, name string) *mappingEntry {
	for i := range rep.Entries {
		if rep.Entries[i].Kind == kind && rep.Entries[i].Name == name {
			return &rep.Entries[i]
		}
	}

	return nil
}

func wantEntry(t *testing.T, rep *mappingReport, kind, name, status, reason string) {
	t.Helper()

	e := entryOf(rep, kind, name)
	if e == nil {
		t.Errorf("%s/%s is not in the report", kind, name)
		return
	}

	if e.Status != status {
		t.Errorf("%s/%s is %s (%v), want %s", kind, name, e.Status, e.Reasons, status)
	}

	if reason != "" && !strings.Contains(strings.Join(e.Reasons, "; "), reason) {
		t.Errorf("%s/%s reasons %v lack %q", kind, name, e.Reasons, reason)
	}
}

func TestImportConfigNexus(t *testing.T) {
	rep, dir := runRecorded(t, kindNexus)
	checkGolden(t, kindNexus, dir)

	// 8 repositories less bower = 7, 3 users, 2 groups, 3 permission targets
	dryRunApply(t, dir, 7+3+2+rep.countOf("PermissionTarget"))

	wantEntry(t, rep, "Repository", "maven-releases", mapApproximated, "old-releases")
	wantEntry(t, rep, "Repository", "maven-central", mapApproximated, "OA_REPOSITORY_MAVEN_CENTRAL_UPSTREAM_PASSWORD")
	wantEntry(t, rep, "Repository", "maven-public", mapApproximated, "anonymous access")
	wantEntry(t, rep, "Repository", "npmjs", mapApproximated, "never expires")
	wantEntry(t, rep, "Repository", "apt-hosted", mapApproximated, "read-only")
	wantEntry(t, rep, "Repository", "bower-proxy", mapSkipped, "bower")
	wantEntry(t, rep, "Repository", "npm-internal", mapTranslated, "")
	wantEntry(t, rep, "User", "alice", mapApproximated, "must_change_password")
	wantEntry(t, rep, "User", "carol", mapSkipped, "LDAP")
	wantEntry(t, rep, "User", "dave", mapApproximated, "nx-admin")
	wantEntry(t, rep, "Group", "developers", mapTranslated, "")
	wantEntry(t, rep, "Privilege", "nx-repository-content-selector-internal", mapSkipped, "content selector")
	wantEntry(t, rep, "Privilege", "nx-search-read", mapSkipped, "Nexus server")

	for _, builtin := range []string{"admin", "anonymous"} {
		if entryOf(rep, "User", builtin) != nil {
			t.Errorf("the built-in user %s was exported", builtin)
		}
	}

	tree := readTree(t, dir)

	// a disabled user stays disabled; only the public group repository is public
	if !strings.Contains(tree["user/bob.yaml"], "disabled: true") {
		t.Errorf("bob lost his disabled flag:\n%s", tree["user/bob.yaml"])
	}

	if !strings.Contains(tree["repository/maven-public.yaml"], "public: true") ||
		strings.Contains(tree["repository/maven-releases.yaml"], "public: true") {
		t.Error("anonymous read access did not make exactly maven-public public")
	}

	for rel, body := range tree {
		if strings.Contains(body, fixturePass) {
			t.Errorf("%s carries the source credentials", rel)
		}
	}
}

func TestImportConfigArtifactory(t *testing.T) {
	rep, dir := runRecorded(t, kindArtifactory)
	checkGolden(t, kindArtifactory, dir)
	dryRunApply(t, dir, 8+3+3+rep.countOf("PermissionTarget"))

	wantEntry(t, rep, "Repository", "libs-release", mapApproximated, "does-not-exist")
	wantEntry(t, rep, "Repository", "libs-snapshot-local", mapApproximated, "switched off")
	wantEntry(t, rep, "Repository", "maven-central", mapApproximated, "at most 2592000s")
	wantEntry(t, rep, "Repository", "deb-fed", mapApproximated, "federated")
	wantEntry(t, rep, "Repository", "puppet-local", mapSkipped, "puppet")
	wantEntry(t, rep, "Repository", "npm-remote", mapApproximated, "anonymous access")
	wantEntry(t, rep, "User", "saml-sue", mapSkipped, "saml")
	wantEntry(t, rep, "User", "root", mapApproximated, "administrator")
	wantEntry(t, rep, "Group", "ldap-ops", mapApproximated, "ldap")
	wantEntry(t, rep, "PermissionTarget", "locked-down", mapSkipped, "exclude patterns")
	wantEntry(t, rep, "PermissionTarget", "builds-only", mapSkipped, "no repository")

	tree := readTree(t, dir)

	// the exclusion-free permission is split by action set, with the anonymous
	// user turned into public repositories
	for _, rel := range []string{"permissiontarget/release-deploy-1.yaml", "permissiontarget/release-deploy-2.yaml", "permissiontarget/release-deploy-3.yaml"} {
		if _, ok := tree[rel]; !ok {
			t.Errorf("missing %s; have %v", rel, keys(tree))
		}
	}

	if !strings.Contains(tree["repository/libs-release-local.yaml"], "public: true") {
		t.Error("the anonymous read permission on ANY did not make the repositories public")
	}

	if !strings.Contains(tree["permissiontarget/release-deploy-1.yaml"], `com/acme/.*|org/acme/[^/]*\.jar`) {
		t.Error("the Ant include patterns were not converted")
	}
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}

	return out
}

func (r *mappingReport) countOf(kind string) int {
	n := 0

	for _, e := range r.Entries {
		if e.Kind == kind && e.Status != mapSkipped {
			n++
		}
	}

	return n
}

// The same source twice gives the same manifests, so `oa apply` after a re-run
// changes nothing.
func TestImportConfigForeignIsDeterministic(t *testing.T) {
	for _, source := range []string{kindNexus, kindArtifactory} {
		_, a := runRecorded(t, source)
		_, b := runRecorded(t, source)

		ta, tb := readTree(t, a), readTree(t, b)
		if len(ta) == 0 || len(ta) != len(tb) {
			t.Fatalf("%s: %d and %d manifests", source, len(ta), len(tb))
		}

		for rel, body := range ta {
			if tb[rel] != body {
				t.Errorf("%s: %s differs between runs", source, rel)
			}
		}
	}
}

func TestImportConfigForeignRejectsBadCredentials(t *testing.T) {
	srv := recordedSource(t, kindNexus)

	_, err := runImportConfig(context.Background(), importConfigOptions{
		Source: kindNexus, SourceURL: srv.URL, User: fixtureUser, Token: "wrong", Dir: t.TempDir(), HTTP: srv.Client(),
	})
	if err == nil {
		t.Fatal("wrong source credentials were accepted")
	}
}

func TestAntToRegex(t *testing.T) {
	cases := map[string]string{
		"com/acme/**":    `com/acme/.*`,
		"**/*.jar":       `(?:.*/)?[^/]*\.jar`,
		"org/?cme/*.pom": `org/[^/]cme/[^/]*\.pom`,
	}

	for in, want := range cases {
		if got := antToRegex(in); got != want {
			t.Errorf("antToRegex(%q) = %q, want %q", in, got, want)
		}
	}

	if p, _ := antPatterns([]string{"com/**", "**"}); p != allPattern {
		t.Errorf("a catch-all include did not collapse to %q: %q", allPattern, p)
	}
}

func TestImportConfigForeignFlags(t *testing.T) {
	env := func(k string) string {
		if k == envSourceToken {
			return "tok"
		}

		return ""
	}

	var f importConfigFlags

	f.sourceURL, f.dir = "http://localhost:8081", "out"

	if _, err := f.options(kindNexus, env, strings.NewReader("")); err == nil {
		t.Error("a Nexus source without --source-user was accepted")
	}

	f.user = "migrator"

	opts, err := f.options(kindNexus, env, strings.NewReader(""))
	if err != nil || opts.Source != kindNexus || opts.User != "migrator" || opts.Token != "tok" {
		t.Errorf("opts = %+v, %v", opts, err)
	}

	f.user = ""

	if _, err := f.options(kindArtifactory, env, strings.NewReader("")); err != nil {
		t.Errorf("an Artifactory bearer token needs no user: %v", err)
	}
}

func TestImportConfigReportPrints(t *testing.T) {
	rep, dir := runRecorded(t, kindArtifactory)

	var b bytes.Buffer

	rep.print(&b, dir)

	for _, want := range []string{"skipped PermissionTarget/locked-down", "exclude patterns", "externally managed users"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("summary lacks %q", want)
		}
	}
}
