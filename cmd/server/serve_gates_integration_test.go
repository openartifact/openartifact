// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/api"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/curation"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/middleware"
	"github.com/openartifact/openartifact/internal/netutil"
	"github.com/openartifact/openartifact/internal/proxy"
	"github.com/openartifact/openartifact/internal/repodispatch"
	"github.com/openartifact/openartifact/internal/worker"
)

const gateKey = "gate-test-key"

// newGateServer is newFormatServerWith with the real RBAC middleware, a proxy
// service behind the dispatcher and the repositories web API; do sends the
// legacy admin key.
func newGateServer(t *testing.T) (*formatServer, *app) {
	t.Helper()
	t.Setenv(netutil.EnvAllowPrivate, "true")

	var server *app

	s := newFormatServerWith(t,
		func(a *app) func(http.Handler) http.Handler {
			return middleware.RBACMiddleware(middleware.RBACConfig{LegacyAPIKey: gateKey, LegacyAPIKeyEnabled: true},
				a.db, auth.NewEvaluator(a.db, a.log, false), a.log)
		},
		func(a *app) *repodispatch.Dispatcher {
			server = a
			eval := auth.NewEvaluator(a.db, a.log, false)
			proxySvc := proxy.NewService(a.log, a.db, a.store.blobs).WithCuration(a.db)
			api.NewRepositoriesHandler(a.db, a.log, eval).WithBlobStore(a.store.blobs).WithProxy(proxySvc).
				RegisterAuthed(a.web.authed)

			return repodispatch.New(a.log, a.db, proxySvc, eval, a.hostedRouters())
		})

	return s, server
}

func (s *formatServer) admin(want int, method, path string, body []byte) []byte {
	s.t.Helper()

	_, out := s.mustDo(want, method, path, body, "Authorization", "Bearer "+gateKey)

	return out
}

func (s *formatServer) rowID(query string, args ...any) string {
	s.t.Helper()

	var id string
	if err := s.pg.GetDB().QueryRowContext(s.t.Context(), query, args...).Scan(&id); err != nil {
		s.t.Fatalf("%s: %v", query, err)
	}

	return id
}

// quarantine records a quarantining vulnerability result for path in repo.
func (s *formatServer) quarantine(repo *models.Repository, path string) {
	s.t.Helper()

	ref := s.rowID(`INSERT INTO artifact_refs (repository_id, artifact_path, format) VALUES ($1, $2, $3) RETURNING id`,
		repo.ID, path, repo.Format)
	job := s.rowID(`INSERT INTO scan_jobs (artifact_ref_id, scan_type, scanner, status, completed_at)
		VALUES ($1, 'vuln', 'osv', 'completed', now()) RETURNING id`, ref)
	s.rowID(`INSERT INTO vuln_results (scan_job_id, vulnerabilities, vuln_count, critical_count, high_count,
		medium_count, low_count, quarantined, package_name, package_version, ecosystem)
		VALUES ($1, '[]', 1, 1, 0, 0, 0, true, '', '', '') RETURNING id`, job)
}

func (s *formatServer) gateRepo(r models.Repository) *models.Repository {
	s.t.Helper()

	org := systemOrg
	r.ProjectID = &org

	if r.RepoType == "" {
		r.RepoType = "hosted"
	}

	if err := s.pg.CreateRepository(s.t.Context(), &r); err != nil {
		s.t.Fatalf("create %s: %v", r.Name, err)
	}

	return &r
}

func (s *formatServer) group(name, format string, members ...*models.Repository) {
	s.t.Helper()

	grp := s.gateRepo(models.Repository{Name: name, Format: format, RepoType: "group"})

	for i, m := range members {
		if err := s.pg.AddGroupMember(s.t.Context(), grp.ID, m.ID, i); err != nil {
			s.t.Fatalf("add %s to %s: %v", m.Name, name, err)
		}
	}
}

func upstream(t *testing.T, files map[string]string) string {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}

		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	return srv.URL
}

func TestBlockedHostedRepositoryRefusesEveryRequest(t *testing.T) {
	s, _ := newGateServer(t)
	repo := s.gateRepo(models.Repository{Name: "files", Format: "raw"})

	s.admin(http.StatusCreated, http.MethodPut, "/repos/raw/files/a.txt", []byte("a"))
	id := s.rowID(`SELECT id FROM package_files WHERE repository_id = $1`, repo.ID)

	repo.Blocked = true
	if err := s.pg.UpdateRepository(t.Context(), repo); err != nil {
		t.Fatal(err)
	}

	s.admin(http.StatusForbidden, http.MethodGet, "/repos/raw/files/a.txt", nil)
	s.admin(http.StatusForbidden, http.MethodPut, "/repos/raw/files/b.txt", []byte("b"))
	s.admin(http.StatusForbidden, http.MethodGet, "/api/v1/repositories/files/packages/"+id+"/download", nil)
	s.admin(http.StatusOK, http.MethodGet, "/api/v1/repositories/files/packages", nil)
}

func TestWebDownloadFromProxyAppliesCuration(t *testing.T) {
	s, _ := newGateServer(t)
	repo := s.gateRepo(models.Repository{
		Name: "central", Format: "maven", RepoType: "proxy", CurationMode: curation.ModeDenylist,
		UpstreamURL: upstream(t, map[string]string{"/com/example/lib/1.0/lib-1.0.jar": "jar"}),
	})

	s.admin(http.StatusOK, http.MethodGet, "/repos/central/com/example/lib/1.0/lib-1.0.jar", nil)
	download := "/api/v1/repositories/central/packages/" +
		s.rowID(`SELECT id FROM proxy_cache_entries WHERE repository_id = $1 AND cache_key LIKE '%.jar'`, repo.ID) + "/download"
	s.admin(http.StatusOK, http.MethodGet, download, nil)

	if _, err := s.pg.CreateCurationRule(t.Context(), &curation.Rule{
		RepositoryID: repo.ID, Action: curation.ActionBlock, Package: "com.example:lib",
	}); err != nil {
		t.Fatal(err)
	}

	s.admin(http.StatusForbidden, http.MethodGet, download, nil)
}

func TestWebDownloadOfProxiedDockerLayerFollowsItsImage(t *testing.T) {
	s, _ := newGateServer(t)
	layer := "sha256:" + fmt.Sprintf("%x", sha256.Sum256([]byte("layer")))
	repo := s.gateRepo(models.Repository{
		Name: "images", Format: "docker", RepoType: "proxy",
		UpstreamURL: upstream(t, map[string]string{
			"/v2/lib/app/manifests/1": `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",` +
				`"layers":[{"digest":"` + layer + `"}]}`,
			"/v2/lib/app/blobs/" + layer: "layer",
		}),
	})

	s.admin(http.StatusOK, http.MethodGet, "/v2/images/lib/app/manifests/1", nil)
	s.admin(http.StatusOK, http.MethodGet, "/v2/images/lib/app/blobs/"+layer, nil)

	download := "/api/v1/repositories/images/packages/" +
		s.rowID(`SELECT id FROM proxy_cache_entries WHERE repository_id = $1 AND cache_key LIKE '%/blobs/%'`, repo.ID) +
		"/download"
	s.admin(http.StatusOK, http.MethodGet, download, nil)

	s.quarantine(repo, "lib/app/manifests/1")
	s.admin(http.StatusForbidden, http.MethodGet, download, nil)
}

func TestQuarantinedProxyFileStaysQuarantinedAfterEviction(t *testing.T) {
	s, _ := newGateServer(t)
	const file = "/repos/central/com/example/lib/1.0/lib-1.0.jar"

	repo := s.gateRepo(models.Repository{
		Name: "central", Format: "maven", RepoType: "proxy",
		UpstreamURL: upstream(t, map[string]string{"/com/example/lib/1.0/lib-1.0.jar": "jar"}),
	})

	s.admin(http.StatusOK, http.MethodGet, file, nil)

	entry := `SELECT id FROM proxy_cache_entries WHERE repository_id = $1 AND cache_key LIKE '%.jar'`
	id := s.rowID(entry, repo.ID)
	s.quarantine(repo, id)
	s.admin(http.StatusForbidden, http.MethodGet, file, nil)

	if _, err := s.pg.GetDB().ExecContext(t.Context(),
		`UPDATE proxy_cache_entries SET expires_at = now() - interval '400 days' WHERE repository_id = $1`, repo.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := s.pg.DeleteExpiredProxyCacheEntries(t.Context()); err != nil {
		t.Fatal(err)
	}

	s.admin(http.StatusForbidden, http.MethodGet, file, nil)

	// Dropping the cached file (a lost blob, a changed upstream) keeps the row too.
	if err := s.pg.DeleteProxyCacheEntryByID(t.Context(), id); err != nil {
		t.Fatal(err)
	}

	s.admin(http.StatusForbidden, http.MethodGet, file, nil)

	if got := s.rowID(entry, repo.ID); got != id {
		t.Errorf("cache row id = %s, want %s", got, id)
	}
}

func TestCleanupAndGCKeepQuarantinedDockerImage(t *testing.T) {
	s, a := newGateServer(t)
	repo := s.gateRepo(models.Repository{Name: "images", Format: "docker"})

	digest := func(b []byte) string {
		sum := sha256.Sum256(b)
		return "sha256:" + hex.EncodeToString(sum[:])
	}

	push := func(tag, content string) string {
		t.Helper()

		config := []byte(`{"os":"linux","architecture":"amd64","t":"` + content + `"}`)
		h, _ := s.mustDo(http.StatusAccepted, http.MethodPost, "/v2/images/app/blobs/uploads/", nil,
			"Authorization", "Bearer "+gateKey)
		location := h.Get("Location")
		if _, rest, ok := strings.Cut(location, "/v2/"); ok {
			location = "/v2/" + rest
		}

		sep := "?"

		if strings.Contains(location, "?") {
			sep = "&"
		}

		s.admin(http.StatusCreated, http.MethodPut, location+sep+"digest="+digest(config), config)

		manifest := fmt.Appendf(nil, `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",`+
			`"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":%q,"size":%d},"layers":[]}`,
			digest(config), len(config))
		s.mustDo(http.StatusCreated, http.MethodPut, "/v2/images/app/manifests/"+tag, manifest,
			"Authorization", "Bearer "+gateKey, "Content-Type", "application/vnd.oci.image.manifest.v1+json")

		return digest(manifest)
	}

	held, free := push("held", "1"), push("free", "2")
	push("newest", "3")
	s.quarantine(repo, held)

	keep := 1
	policy := &models.CleanupPolicy{RepositoryID: repo.ID, Name: "old", Enabled: true, KeepLastN: &keep}

	if err := s.pg.CreateCleanupPolicy(t.Context(), policy); err != nil {
		t.Fatal(err)
	}

	cleanup := worker.NewCleanupWorker(a.db, a.store.blobs, a.log)
	if err := cleanup.TriggerPolicy(t.Context(), policy.ID); err != nil {
		t.Fatal(err)
	}

	// The run is asynchronous and Stop cancels it: wait for it to be recorded.
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if s.rowID(`SELECT (last_run_at IS NOT NULL)::text FROM cleanup_policies`) == "true" {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("cleanup run not recorded")
		}
	}

	cleanup.Stop()

	tags := s.rowID(`SELECT COALESCE(string_agg(name, ',' ORDER BY name), '') FROM docker_tags WHERE deleted_at IS NULL`)
	if tags != "held,newest" {
		t.Fatalf("tags after cleanup = %q, want held,newest", tags)
	}

	// Untagged, the quarantined manifest outlives registry GC as well.
	if _, err := s.pg.GetDB().ExecContext(t.Context(), `DELETE FROM docker_tags`); err != nil {
		t.Fatal(err)
	}

	gc := worker.NewDockerGCWorker(a.db, a.store.blobs, a.log, 0, 0)
	if _, err := gc.RunRepo(t.Context(), repo, worker.DockerGCOptions{}); err != nil {
		t.Fatal(err)
	}

	left := s.rowID(`SELECT COALESCE(string_agg(digest, ','), '') FROM docker_manifests WHERE deleted_at IS NULL`)
	if left != held {
		t.Errorf("manifests after gc = %q, want %q (not %q)", left, held, free)
	}
}

func TestGoGroupKeepsModuleOfHostedMemberWithQuarantinedVersions(t *testing.T) {
	s, _ := newGateServer(t)
	const mod, escaped = "example.com/internal/Lib", "example.com/internal/!lib"

	hosted := s.gateRepo(models.Repository{Name: "go-hosted", Format: "go"})
	remote := s.gateRepo(models.Repository{
		Name: "go-remote", Format: "go", RepoType: "proxy",
		UpstreamURL: upstream(t, map[string]string{"/" + escaped + "/@v/list": "v9.0.0\n"}),
	})
	s.group("go-all", "go", hosted, remote)

	s.admin(http.StatusCreated, http.MethodPut, "/repos/go-hosted/"+escaped+"/@v/v1.0.0", moduleZip(t, mod, "v1.0.0"))
	s.quarantine(hosted, mod+"@v1.0.0")

	code, _, body := s.do(http.MethodGet, "/repos/go-all/"+escaped+"/@v/list", nil, "Authorization", "Bearer "+gateKey)
	if code != http.StatusNotFound || bytes.Contains(body, []byte("v9.0.0")) {
		t.Errorf("list = %d %q, want 404 without upstream versions", code, body)
	}
}

func TestRubyGemsGroupKeepsGemOfHostedMemberWithYankedVersions(t *testing.T) {
	s, _ := newGateServer(t)

	hosted := s.gateRepo(models.Repository{Name: "gem-hosted", Format: "rubygems"})
	remote := s.gateRepo(models.Repository{
		Name: "gem-remote", Format: "rubygems", RepoType: "proxy",
		UpstreamURL: upstream(t, map[string]string{
			"/info/internal": "---\n9.0.0 |checksum:" + strings.Repeat("a", 64) + "\n",
			"/versions":      "created_at: 2020-01-01T00:00:00Z\n---\ninternal 9.0.0 " + strings.Repeat("b", 32) + "\n",
		}),
	})
	s.group("gem-all", "rubygems", hosted, remote)

	if err := s.pg.CreateRubyGem(t.Context(), &models.RubyGem{
		RepositoryID: hosted.ID, Name: "internal", Version: "1.0.0", Platform: "ruby",
		ChecksumSHA256: strings.Repeat("c", 64), Size: 1,
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.pg.YankRubyGem(t.Context(), hosted.ID, "internal", "1.0.0", "ruby", true); err != nil {
		t.Fatal(err)
	}

	s.admin(http.StatusNotFound, http.MethodGet, "/repos/gem-all/info/internal", nil)

	if versions := s.admin(http.StatusOK, http.MethodGet, "/repos/gem-all/versions", nil); bytes.Contains(versions, []byte("9.0.0")) {
		t.Errorf("versions lists the proxy's gem: %q", versions)
	}
}
