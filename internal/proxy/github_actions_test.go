// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/openartifact/openartifact/internal/storage"
)

func offlineGitHubStorage(t *testing.T) (storage.BlobStore, storage.StorageConfig) {
	t.Helper()
	// A closed loopback endpoint represents an unavailable cache without
	// sending the test credential to any external service.
	server := httptest.NewTLSServer(http.NotFoundHandler())
	server.Close()
	t.Setenv("ACTIONS_RESULTS_URL", server.URL)
	t.Setenv("ACTIONS_RUNTIME_TOKEN", "fake-test-runtime-token")
	t.Setenv("ACTIONS_RUNTIME_TOKEN_FILE", "")
	t.Setenv("ACTIONS_CACHE_MODE", "")
	cfg := storage.StorageConfig{
		Type: "github-actions", Path: t.TempDir(), SpoolPath: t.TempDir(),
	}
	store, err := storage.NewBlobStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return store, cfg
}

func TestGitHubCacheUnavailableStillCachesProxyMissLocally(t *testing.T) {
	f := newFixture(t, okBody("jar-bytes"))
	store, cfg := offlineGitHubStorage(t)
	f.svc.blobStore = store
	for range 2 {
		response := f.do(http.MethodGet, "artifact.jar")
		if response.Code != http.StatusOK || response.Body.String() != "jar-bytes" {
			t.Fatalf("proxy miss could not be cached locally: %d %s", response.Code, response.Body)
		}
	}
	if got := f.hits.Load(); got != 1 {
		t.Fatalf("local hit refetched upstream: %d", got)
	}
	// Keep the database row but lose the job-local bytes, as after a restart.
	if err := os.RemoveAll(cfg.Path); err != nil {
		t.Fatal(err)
	}
	restarted, err := storage.NewBlobStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.blobStore = restarted
	response := f.do(http.MethodGet, "artifact.jar")
	if response.Code != http.StatusOK || response.Body.String() != "jar-bytes" || f.hits.Load() != 2 {
		t.Fatalf("dangling row did not recover: %d hits=%d", response.Code, f.hits.Load())
	}
}

func TestGitHubCacheUnavailableStillServesControllerImage(t *testing.T) {
	f := newOCIFixture(t)
	store, _ := offlineGitHubStorage(t)
	f.svc.blobStore = store
	f.reg.addManifest("example/controller", "v1", alpineManifest)
	layer := f.reg.addBlob("example/controller", "controller-layer")
	for range 2 {
		manifest := f.do(http.MethodGet, "hub/example/controller/manifests/v1")
		if manifest.Code != http.StatusOK || manifest.Body.String() != alpineManifest {
			t.Fatalf("controller manifest: %d %s", manifest.Code, manifest.Body)
		}
		blob := f.do(http.MethodGet, "hub/example/controller/blobs/"+layer)
		if blob.Code != http.StatusOK || blob.Body.String() != "controller-layer" {
			t.Fatalf("controller layer: %d %s", blob.Code, blob.Body)
		}
	}
	if got := f.reg.count("GET /v2/example/controller/manifests/v1"); got != 1 {
		t.Fatalf("manifest fetched upstream %d times", got)
	}
	if got := f.reg.count("GET /v2/example/controller/blobs/"); got != 1 {
		t.Fatalf("layer fetched upstream %d times", got)
	}
}
