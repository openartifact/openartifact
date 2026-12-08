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
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type githubCacheFake struct {
	mu             sync.Mutex
	objects        map[string][]byte
	blocks         map[string]map[string][]byte
	pending        map[string][]byte
	calls          []string
	badAuth        bool
	failMethod     string
	badMatch       bool
	redirect       bool
	reservation    bool
	camel          bool
	failStatus     int
	failCount      int
	uploadFailures int
	published      chan string
	downloadGets   int
	truncate       bool
	chunked        bool
	lookupKeys     []string
	base           string
	// resetLookups connections are dropped without a response when the lookup
	// RPC arrives; resetDownloads the same for signed object reads, and
	// downloadFailures answer those reads with 503 first.
	resetLookups     int
	resetDownloads   int
	downloadFailures int
	// truncateReads object reads promise their full length but stop half-way.
	truncateReads int
	// uploadDelay slows every object upload; unreserved makes CreateCacheEntry
	// answer ok=false the way an entry reserved by another upload is refused.
	uploadDelay time.Duration
	unreserved  bool
}

func newGitHubCacheFake(t *testing.T) (*githubCacheFake, *githubCacheRemote) {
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
	t.Setenv("ACTIONS_RUNTIME_TOKEN_FILE", "")
	t.Setenv("ACTIONS_CACHE_MODE", "")
	store, err := newGitHubCacheRemote(StorageConfig{
		SpoolPath: t.TempDir(), Options: map[string]string{"readOnly": "false"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Retain the production redirect policy, trusting only this TLS test certificate.
	store.api.client.Transport = server.Client().Transport
	store.api.readPace.limit = 0
	store.api.writePace.limit = 0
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
	if r.Method == http.MethodGet && f.resetDownloads > 0 {
		f.resetDownloads--
		f.reset(w)
		return
	}
	if r.Method == http.MethodGet && f.downloadFailures > 0 {
		f.downloadFailures--
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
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
	if f.chunked {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
	} else {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	}
	if r.Method != http.MethodHead {
		f.downloadGets++
		if f.truncate || f.truncateReads > 0 {
			f.truncateReads = max(0, f.truncateReads-1)
			body = body[:len(body)/2]
		}
		_, _ = w.Write(body)
	}
}

func (f *githubCacheFake) serveAPI(w http.ResponseWriter, r *http.Request) {
	f.badAuth = f.badAuth || r.Header.Get("Authorization") != "Bearer test-runtime-secret"
	method := strings.TrimPrefix(r.URL.Path, githubCacheService)
	f.calls = append(f.calls, method)
	if method == "GetCacheEntryDownloadURL" && f.resetLookups > 0 {
		f.resetLookups--
		f.reset(w)
		return
	}
	if method == f.failMethod {
		if f.failStatus == 0 || f.failCount > 0 {
			if f.failStatus == 0 {
				f.failStatus = http.StatusForbidden
				f.failCount = -1
			}
			f.failCount--
			http.Error(w, "test-runtime-secret https://secret?sig=do-not-leak", f.failStatus)
			return
		}
		if f.failCount < 0 {
			http.Error(w, "test-runtime-secret", f.failStatus)
			return
		}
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
		f.lookupKeys = append(f.lookupKeys, in.Key)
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
		if f.unreserved {
			out.OK = false
		}
		out.UploadURL = f.base + "/objects/" + in.Key + "?sig=do-not-leak"
	case "FinalizeCacheEntryUpload":
		out.OK = f.finalize(in)
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if f.camel {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": out.OK, "signedUploadUrl": out.UploadURL,
			"signedDownloadUrl": out.DownloadURL, "matchedKey": out.MatchedKey,
		})
	} else {
		_ = json.NewEncoder(w).Encode(out)
	}
}

// reset drops the connection mid-request, as a restarting service or a proxy would.
func (f *githubCacheFake) reset(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

func (f *githubCacheFake) finalize(in githubCacheRequest) bool {
	data, ok := f.pending[in.Key]
	if !ok || in.SizeBytes != strconv.Itoa(len(data)) {
		return false
	}
	f.objects[in.Key] = data
	delete(f.pending, in.Key)
	if f.published != nil {
		select {
		case f.published <- in.Key:
		default:
		}
	}
	return true
}

func (f *githubCacheFake) serveUpload(w http.ResponseWriter, r *http.Request, key string) {
	body, err := io.ReadAll(r.Body)
	if err != nil || r.URL.Query().Get("sig") != "do-not-leak" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	time.Sleep(f.uploadDelay)
	if f.uploadFailures > 0 {
		f.uploadFailures--
		w.WriteHeader(http.StatusServiceUnavailable)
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
	if _, err := NewBlobStore(StorageConfig{Type: "github-actions", Path: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	cfg := StorageConfig{}
	reader, err := newGitHubCacheRemote(cfg)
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
			if _, err := newGitHubCacheRemote(tt.cfg); !errors.Is(err, ErrGitHubCacheConfig) {
				t.Fatalf("expected configuration rejection, got %v", err)
			}
		})
	}
	t.Setenv("ACTIONS_RESULTS_URL", "http://example.com")
	if _, err := newGitHubCacheRemote(cfg); !errors.Is(err, ErrGitHubCacheConfig) {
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
		})
	}
}

func TestGitHubActionsCorruptionAndEviction(t *testing.T) {
	fake, store := newGitHubCacheFake(t)
	id := githubTestDigest([]byte("expected"))
	key, _ := store.key(id)
	fake.objects[key] = []byte("corrupt")
	if _, err := store.verifyExisting(t.Context(), id); !errors.Is(err, ErrDigestMismatch) {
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
	if _, err := store.Get(t.Context(), "../bad"); !errors.Is(err, ErrInvalidBlobID) {
		t.Fatalf("invalid key accepted: %v", err)
	}
}

func TestGitHubActionsCancellation(t *testing.T) {
	fake, store := newGitHubCacheFake(t)
	data := []byte("abcdef")
	id := githubTestDigest(data)
	key, _ := store.key(id)
	fake.objects[key] = data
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

func TestGitHubActionsCamelCaseAndRetry(t *testing.T) {
	fake, store := newGitHubCacheFake(t)
	data := []byte("retry body")
	id := githubTestDigest(data)
	key, _ := store.key(id)
	fake.objects[key] = data
	fake.camel = true
	fake.failMethod = "GetCacheEntryDownloadURL"
	fake.failStatus = http.StatusTooManyRequests
	fake.failCount = 1
	rc, err := store.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	_ = rc.Close()
	if len(fake.calls) != 2 {
		t.Fatalf("expected one bounded retry: %v", fake.calls)
	}
}

func TestGitHubActionsUploadRetriesWholeBlock(t *testing.T) {
	fake, store := newGitHubCacheFake(t)
	fake.uploadFailures = 1
	data := bytes.Repeat([]byte("retry upload"), 100)
	id := githubTestDigest(data)
	if _, err := store.Put(t.Context(), bytes.NewReader(data), map[string]string{"sha256": id}); err != nil {
		t.Fatal(err)
	}
	key, _ := store.key(id)
	if !bytes.Equal(fake.objects[key], data) {
		t.Fatal("retry did not rewind the full block")
	}
}

func TestGitHubActionsRuntimeTokenFile(t *testing.T) {
	newGitHubCacheFake(t)
	name := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(name, []byte("mounted-runtime-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ACTIONS_RUNTIME_TOKEN_FILE", name)
	token, err := githubRuntimeToken()
	if err != nil || token != "mounted-runtime-token" {
		t.Fatalf("mounted token not read: %v", err)
	}
	if err := os.Chmod(name, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := githubRuntimeToken(); !errors.Is(err, ErrGitHubCacheConfig) {
		t.Fatalf("world-readable token accepted: %v", err)
	}
}

func TestGitHubCacheCanceledWaitDoesNotReserveLaterSlot(t *testing.T) {
	pace := newGitHubCachePace(1, 250*time.Millisecond)
	if err := pace.wait(t.Context(), time.Second); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := pace.wait(canceled, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled wait: %v", err)
	}
	// The next original slot fits; an abandoned extra reservation would not.
	ctx, release := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer release()
	if err := pace.wait(ctx, time.Second); err != nil {
		t.Fatalf("canceled request consumed the next slot: %v", err)
	}
}

func TestGitHubCachePaceReleasesSlotOfAbandonedWait(t *testing.T) {
	pace := newGitHubCachePace(1, 300*time.Millisecond)
	if err := pace.wait(t.Context(), time.Second); err != nil {
		t.Fatal(err)
	}
	// This request is granted a slot 300 ms away but gives up after 20 ms.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := pace.wait(ctx, time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait: %v", err)
	}
	start := time.Now()
	if err := pace.wait(t.Context(), time.Second); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited > 400*time.Millisecond {
		t.Fatalf("abandoned request kept its slot: waited %v", waited)
	}
}

func TestGitHubCachePaceAllowsBurstThenRefills(t *testing.T) {
	const burst = 50
	pace := newGitHubCachePace(burst, 200*time.Millisecond)
	start := time.Now()
	for range burst {
		if err := pace.wait(t.Context(), 0); err != nil {
			t.Fatalf("burst request throttled after %v: %v", time.Since(start), err)
		}
	}
	if burst := time.Since(start); burst > 100*time.Millisecond {
		t.Fatalf("a burst within the budget waited %v", burst)
	}
	// The budget is spent: a caller that will not wait is turned away at once.
	if err := pace.wait(t.Context(), 10*time.Millisecond); !errors.Is(err, errGitHubCacheThrottled) {
		t.Fatalf("over-budget request: %v", err)
	}
	// One that waits gets its slot when the oldest grant leaves the window.
	if err := pace.wait(t.Context(), time.Second); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < 200*time.Millisecond {
		t.Fatalf("budget refilled early, after %v", elapsed)
	}
}
