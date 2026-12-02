// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type githubCacheFake struct {
	mu          sync.Mutex
	objects     map[string][]byte
	blocks      map[string]map[string][]byte
	pending     map[string][]byte
	calls       []string
	badAuth     bool
	failMethod  string
	badMatch    bool
	redirect    bool
	reservation bool
	base        string
}

func newGitHubCacheFake(t *testing.T) (*githubCacheFake, *GitHubActionsBlobStore) {
	t.Helper()
	fake := &githubCacheFake{
		objects: make(map[string][]byte),
		blocks:  make(map[string]map[string][]byte),
		pending: make(map[string][]byte),
	}
	server := httptest.NewTLSServer(http.HandlerFunc(fake.serveHTTP))
	t.Cleanup(server.Close)
	fake.base = server.URL
	t.Setenv("ACTIONS_RESULTS_URL", server.URL)
	t.Setenv("ACTIONS_RUNTIME_TOKEN", "test-runtime-secret")
	t.Setenv("ACTIONS_CACHE_MODE", "")
	store, err := NewGitHubActionsBlobStore(StorageConfig{
		SpoolPath: t.TempDir(), Options: map[string]string{"readOnly": "false"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Retain the production redirect policy, trusting only this TLS test certificate.
	store.api.client.Transport = server.Client().Transport
	return fake, store
}

func (f *githubCacheFake) serveHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasPrefix(r.URL.Path, githubCacheService) {
		f.serveAPI(w, r)
		return
	}
	f.badAuth = f.badAuth || r.Header.Get("Authorization") != ""
	if f.redirect {
		http.Redirect(w, r, f.base+"/elsewhere?sig=do-not-leak", http.StatusTemporaryRedirect)
		return
	}
	key := strings.TrimPrefix(r.URL.Path, "/objects/")
	if r.Method == http.MethodPut {
		f.serveUpload(w, r, key)
		return
	}
	body, ok := f.objects[key]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func (f *githubCacheFake) serveAPI(w http.ResponseWriter, r *http.Request) {
	f.badAuth = f.badAuth || r.Header.Get("Authorization") != "Bearer test-runtime-secret"
	method := strings.TrimPrefix(r.URL.Path, githubCacheService)
	f.calls = append(f.calls, method)
	if method == f.failMethod {
		http.Error(w, "test-runtime-secret https://secret?sig=do-not-leak", http.StatusForbidden)
		return
	}
	var in githubCacheRequest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if in.Version != githubCacheVersion() || r.Method != http.MethodPost {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	out := githubCacheResponse{OK: true}
	switch method {
	case "GetCacheEntryDownloadURL":
		_, out.OK = f.objects[in.Key]
		out.MatchedKey = in.Key
		if f.badMatch {
			out.MatchedKey += "-other"
		}
		out.DownloadURL = f.base + "/objects/" + in.Key + "?sig=do-not-leak"
	case "CreateCacheEntry":
		if f.reservation {
			// Another writer completes between our lookup and reservation.
			f.objects[in.Key] = []byte("competing writer")
			out.OK = false
		}
		out.UploadURL = f.base + "/objects/" + in.Key + "?sig=do-not-leak"
	case "FinalizeCacheEntryUpload":
		data, ok := f.pending[in.Key]
		if !ok || in.SizeBytes != strconv.Itoa(len(data)) {
			out.OK = false
		} else {
			f.objects[in.Key] = data
			delete(f.pending, in.Key)
		}
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (f *githubCacheFake) serveUpload(w http.ResponseWriter, r *http.Request, key string) {
	body, err := io.ReadAll(r.Body)
	if err != nil || r.URL.Query().Get("sig") != "do-not-leak" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	switch r.URL.Query().Get("comp") {
	case "block":
		if f.blocks[key] == nil {
			f.blocks[key] = make(map[string][]byte)
		}
		id := r.URL.Query().Get("blockid")
		if _, err := base64.StdEncoding.DecodeString(id); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.blocks[key][id] = body
	case "blocklist":
		var list struct {
			IDs []string `xml:"Latest"`
		}
		if err := xml.Unmarshal(body, &list); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for _, id := range list.IDs {
			f.pending[key] = append(f.pending[key], f.blocks[key][id]...)
		}
	default:
		if r.Header.Get("X-Ms-Blob-Type") != "BlockBlob" || len(body) != 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.pending[key] = []byte{}
	}
	w.WriteHeader(http.StatusCreated)
}

func githubTestDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestGitHubActionsConfiguration(t *testing.T) {
	_, store := newGitHubCacheFake(t)
	if _, err := NewBlobStore(StorageConfig{Type: "github-actions"}); err != nil {
		t.Fatal(err)
	}
	cfg := StorageConfig{}
	reader, err := NewGitHubActionsBlobStore(cfg)
	if err != nil || !reader.readOnly {
		t.Fatalf("expected read-only default: %v", err)
	}
	tests := []struct {
		name string
		cfg  StorageConfig
	}{
		{"admin backend", StorageConfig{SafeDial: true}},
		{"endpoint override", StorageConfig{Endpoint: store.api.base.String()}},
		{"invalid prefix", StorageConfig{Options: map[string]string{"prefix": "../bad"}}},
		{"invalid readOnly", StorageConfig{Options: map[string]string{"readOnly": "maybe"}}},
		{"invalid limit", StorageConfig{Options: map[string]string{"maxBlobBytes": "0"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewGitHubActionsBlobStore(tt.cfg); !errors.Is(err, ErrGitHubCacheConfig) {
				t.Fatalf("expected configuration rejection, got %v", err)
			}
		})
	}
	t.Setenv("ACTIONS_RESULTS_URL", "http://example.com")
	if _, err := NewGitHubActionsBlobStore(cfg); !errors.Is(err, ErrGitHubCacheConfig) {
		t.Fatalf("expected TLS requirement: %v", err)
	}
}

func TestGitHubActionsRoundTrip(t *testing.T) {
	for _, size := range []int{0, 100, (8 << 20) + 123} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			fake, store := newGitHubCacheFake(t)
			data := bytes.Repeat([]byte("x"), size)
			id := githubTestDigest(data)
			got, err := store.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": id})
			if err != nil || got != id {
				t.Fatalf("Put: %s %v", got, err)
			}
			key, _ := store.key(id)
			if !bytes.Equal(fake.objects[key], data) {
				t.Fatal("entry was not finalized with the complete body")
			}
			rc, err := store.Get(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			read, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil || !bytes.Equal(read, data) {
				t.Fatalf("Get returned different bytes: %v", err)
			}
			n, err := store.GetSize(t.Context(), id)
			if err != nil || n != int64(size) {
				t.Fatalf("GetSize: %d %v", n, err)
			}
			assertGitHubCacheMetadata(t, store, id, size)
			before := len(fake.calls)
			if _, err := store.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": id}); err != nil {
				t.Fatal(err)
			}
			for _, method := range fake.calls[before:] {
				if method != "GetCacheEntryDownloadURL" {
					t.Fatalf("duplicate Put attempted publication: %s", method)
				}
			}
			if fake.badAuth {
				t.Fatal("runtime bearer missing from RPC or leaked to object storage")
			}
			files, err := filepath.Glob(filepath.Join(store.spoolDir, "*"))
			if err != nil || len(files) != 0 {
				t.Fatalf("temporary files leaked: %v %v", files, err)
			}
		})
	}
}

func assertGitHubCacheMetadata(t *testing.T, store *GitHubActionsBlobStore, id string, size int) {
	t.Helper()
	exists, err := store.Exists(t.Context(), id)
	if err != nil || !exists {
		t.Fatalf("Exists: %v %v", exists, err)
	}
	meta, err := store.GetMetadata(t.Context(), id)
	if err != nil || meta["sha256"] != id || meta["size"] != strconv.Itoa(size) {
		t.Fatalf("GetMetadata: %v %v", meta, err)
	}
}

func TestGitHubActionsCorruptionAndEviction(t *testing.T) {
	fake, store := newGitHubCacheFake(t)
	id := githubTestDigest([]byte("expected"))
	key, _ := store.key(id)
	fake.objects[key] = []byte("corrupt")
	if _, err := store.Get(t.Context(), id); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("corruption accepted: %v", err)
	}
	delete(fake.objects, key)
	if _, err := store.Get(t.Context(), id); !errors.Is(err, ErrBlobNotFound) {
		t.Fatalf("eviction not a miss: %v", err)
	}
}

func TestGitHubActionsPutFailures(t *testing.T) {
	tests := []struct {
		name string
		fail string
	}{
		{"lookup denied", "GetCacheEntryDownloadURL"},
		{"reserve denied", "CreateCacheEntry"},
		{"finalize denied", "FinalizeCacheEntryUpload"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake, store := newGitHubCacheFake(t)
			fake.failMethod = tt.fail
			data := []byte("body")
			id := githubTestDigest(data)
			_, err := store.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": id})
			if !errors.Is(err, ErrGitHubCacheTransfer) {
				t.Fatalf("expected publication failure: %v", err)
			}
			if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "sig=") {
				t.Fatalf("credential-bearing error: %v", err)
			}
			if len(fake.objects) != 0 {
				t.Fatal("failed publication became visible")
			}
		})
	}
}

func TestGitHubActionsBoundsAndPolicy(t *testing.T) {
	fake, store := newGitHubCacheFake(t)
	data := []byte("body")
	id := githubTestDigest(data)
	store.maxBytes = 2
	if _, err := store.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": id}); !errors.Is(err, ErrGitHubCacheSize) {
		t.Fatalf("oversized Put: %v", err)
	}
	key, _ := store.key(id)
	fake.objects[key] = data
	if _, err := store.Get(t.Context(), id); !errors.Is(err, ErrGitHubCacheSize) {
		t.Fatalf("oversized Get: %v", err)
	}
	store.maxBytes = 100
	store.readOnly = true
	if _, err := store.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": id}); !errors.Is(err, ErrGitHubCacheReadOnly) {
		t.Fatalf("read-only Put: %v", err)
	}
	if err := store.Delete(t.Context(), id); !errors.Is(err, ErrGitHubCacheDelete) {
		t.Fatalf("Delete silently succeeded: %v", err)
	}
	if _, _, err := store.List(t.Context(), "", 10); !errors.Is(err, ErrListNotSupported) {
		t.Fatalf("List: %v", err)
	}
	if _, err := store.PresignURL(t.Context(), id, 0); !errors.Is(err, ErrPresignNotSupported) {
		t.Fatalf("PresignURL: %v", err)
	}
	if _, err := store.Get(t.Context(), "../bad"); !errors.Is(err, ErrInvalidBlobID) {
		t.Fatalf("invalid key accepted: %v", err)
	}
}

func TestGitHubActionsRangeAndCancellation(t *testing.T) {
	fake, store := newGitHubCacheFake(t)
	data := []byte("abcdef")
	id := githubTestDigest(data)
	key, _ := store.key(id)
	fake.objects[key] = data
	rc, err := store.GetFrom(t.Context(), id, 3)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || string(got) != "def" {
		t.Fatalf("range bytes: %q %v", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := store.Get(ctx, id); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
}

func TestGitHubActionsWrongKeyAndRedirect(t *testing.T) {
	fake, store := newGitHubCacheFake(t)
	id := githubTestDigest([]byte("data"))
	key, _ := store.key(id)
	fake.objects[key] = []byte("data")
	fake.badMatch = true
	if _, err := store.Get(t.Context(), id); !errors.Is(err, ErrGitHubCacheTransfer) {
		t.Fatalf("wrong key accepted: %v", err)
	}
	fake.badMatch = false
	fake.redirect = true
	if _, err := store.Get(t.Context(), id); !errors.Is(err, ErrGitHubCacheTransfer) {
		t.Fatalf("redirect followed: %v", err)
	}
}

func TestGitHubActionsCompetingWriter(t *testing.T) {
	fake, store := newGitHubCacheFake(t)
	fake.reservation = true
	data := []byte("competing writer")
	id := githubTestDigest(data)
	if _, err := store.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": id}); err != nil {
		t.Fatalf("verified competing writer not reused: %v", err)
	}
}

func TestGitHubActionsBadUploadDigest(t *testing.T) {
	fake, store := newGitHubCacheFake(t)
	_, err := store.Put(t.Context(), strings.NewReader("wrong"), map[string]string{"sha256": githubTestDigest([]byte("right"))})
	if !errors.Is(err, ErrDigestMismatch) || len(fake.calls) != 0 {
		t.Fatalf("invalid bytes reached cache service: %v %v", err, fake.calls)
	}
}
