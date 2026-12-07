// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"net/http"
	"testing"
	"time"
)

const (
	retainKey  = "distributions/gradle-1.0-bin.zip"
	retainBody = "gradle-distribution"
)

// retainFixture is a raw proxy over an upstream that serves retainBody until
// the test makes it answer something else.
func retainFixture(t *testing.T, retain bool) *staleFixture {
	t.Helper()

	sf := &staleFixture{}
	sf.mode.Store(okBody(retainBody))
	sf.fixture = newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		sf.mode.Load().(http.HandlerFunc)(w, r)
	})
	sf.repo.Format = "raw"
	sf.repo.RetainCachedFiles = retain

	if w := sf.do(http.MethodGet, retainKey); w.Code != http.StatusOK || w.Body.String() != retainBody {
		t.Fatalf("priming fetch: status %d body %q", w.Code, w.Body.String())
	}

	return sf
}

func TestRetainedFileIsServedAfterTTLWithoutAskingTheUpstream(t *testing.T) {
	sf := retainFixture(t, true)
	sf.db.expireAgo("repo-1", retainKey, 400*24*time.Hour)

	for range 3 {
		w := sf.do(http.MethodGet, retainKey)
		if w.Code != http.StatusOK || w.Body.String() != retainBody {
			t.Fatalf("status %d body %q, want 200 with the cached file", w.Code, w.Body.String())
		}

		if got := w.Header().Get("Warning"); got != "" {
			t.Errorf("Warning = %q, want none: a retained file is not stale", got)
		}
	}

	if got := sf.hits.Load(); got != 1 {
		t.Errorf("upstream requests = %d, want only the first fetch", got)
	}
}

func TestRetainedFileSurvivesUpstreamRemoval(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusGone} {
		sf := retainFixture(t, true)
		sf.db.expireAgo("repo-1", retainKey, 400*24*time.Hour)
		sf.setUpstream(status(code))

		if w := sf.do(http.MethodGet, retainKey); w.Code != http.StatusOK || w.Body.String() != retainBody {
			t.Fatalf("upstream %d: status %d body %q, want the cached file", code, w.Code, w.Body.String())
		}

		if e := sf.db.entry("repo-1", retainKey); e == nil || e.BlobKey != sum(retainBody) || e.StatusCode != http.StatusOK {
			t.Errorf("upstream %d: cache entry = %+v, want the file kept", code, e)
		}
	}
}

// A file that was never fetched is still a plain miss: the setting keeps what
// was cached, it does not invent files.
func TestRetainStillNegativeCachesUnknownFiles(t *testing.T) {
	sf := retainFixture(t, true)
	sf.setUpstream(http.NotFound)

	for range 2 {
		if w := sf.do(http.MethodGet, "distributions/missing.zip"); w.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", w.Code)
		}
	}

	if got := sf.hits.Load(); got != 2 {
		t.Errorf("upstream requests = %d, want the priming fetch and one 404", got)
	}
}

// Files cached before the setting was turned on are kept too.
func TestRetainAppliesToFilesCachedEarlier(t *testing.T) {
	sf := retainFixture(t, false)
	sf.db.expireAgo("repo-1", retainKey, 400*24*time.Hour)
	sf.repo.RetainCachedFiles = true
	sf.setUpstream(status(http.StatusNotFound))

	if w := sf.do(http.MethodGet, retainKey); w.Code != http.StatusOK || w.Body.String() != retainBody {
		t.Fatalf("status %d body %q, want the cached file", w.Code, w.Body.String())
	}
}

// A permanent copy must be known to be whole.
func TestRetainRefusesBodyWithoutLength(t *testing.T) {
	sf := &staleFixture{}
	sf.fixture = newFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}

		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nConnection: close\r\n\r\npartial")
		_ = buf.Flush()
		_ = conn.Close()
	})
	sf.repo.Format = "raw"
	sf.repo.RetainCachedFiles = true

	if w := sf.do(http.MethodGet, retainKey); w.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", w.Code)
	}

	if e := sf.db.entry("repo-1", retainKey); e != nil {
		t.Errorf("cache entry = %+v, want nothing kept", e)
	}
}

func TestWithoutRetainTheFileIsRevalidatedAndDropped(t *testing.T) {
	t.Run("refetched after the TTL", func(t *testing.T) {
		sf := retainFixture(t, false)
		sf.db.expire("repo-1", retainKey)
		sf.setUpstream(okBody("replaced"))

		if w := sf.do(http.MethodGet, retainKey); w.Body.String() != "replaced" {
			t.Fatalf("body %q, want the refetched file", w.Body.String())
		}

		if got := sf.hits.Load(); got != 2 {
			t.Errorf("upstream requests = %d, want 2", got)
		}
	})

	t.Run("upstream 404 drops the cached file", func(t *testing.T) {
		sf := retainFixture(t, false)
		sf.db.expire("repo-1", retainKey)
		sf.setUpstream(http.NotFound)

		if w := sf.do(http.MethodGet, retainKey); w.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", w.Code)
		}

		if e := sf.db.entry("repo-1", retainKey); e != nil && e.BlobKey != "" {
			t.Errorf("cache entry = %+v, want the file dropped", e)
		}
	})
}

// An HTTP/2 body has no Content-Length or chunked framing in the response, but
// the stream framing proves it whole, so a retaining proxy keeps it. Only a
// close-delimited HTTP/1 body is refused.
func TestCompleteBodyFraming(t *testing.T) {
	for _, tc := range []struct {
		name string
		resp http.Response
		want bool
	}{
		{"content-length", http.Response{ProtoMajor: 1, ContentLength: 3}, true},
		{"chunked", http.Response{ProtoMajor: 1, ContentLength: -1, TransferEncoding: []string{"chunked"}}, true},
		{"http2 without length", http.Response{ProtoMajor: 2, ContentLength: -1}, true},
		{"http1 close-delimited", http.Response{ProtoMajor: 1, ContentLength: -1}, false},
	} {
		if got := completeBody(&tc.resp); got != tc.want {
			t.Errorf("%s: completeBody = %v, want %v", tc.name, got, tc.want)
		}
	}
}
