// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

// The first path segment picks the upstream; a host that is not listed is a 404
// that reaches no upstream.
func TestServe_SeveralUpstreamsArePickedByHost(t *testing.T) {
	echo := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, name+" "+r.URL.Path) }
	}

	f := newFixture(t, echo("first"))
	second := httptest.NewServer(echo("second"))
	t.Cleanup(second.Close)

	f.repo.Format = "raw"
	f.repo.UpstreamURL = ""
	f.repo.UpstreamURLs = []string{f.upstream.URL, second.URL + "/"}

	firstHost := strings.TrimPrefix(f.upstream.URL, "http://")
	secondHost := strings.TrimPrefix(second.URL, "http://")

	for range 2 { // the second round comes from the cache
		for path, want := range map[string]string{
			firstHost + "/download/x.tar.gz":  "first /download/x.tar.gz",
			secondHost + "/download/x.tar.gz": "second /download/x.tar.gz",
		} {
			if w := f.do(http.MethodGet, path); w.Code != http.StatusOK || w.Body.String() != want {
				t.Errorf("%s: status %d body %q, want %q", path, w.Code, w.Body.String(), want)
			}
		}
	}

	if got := f.hits.Load(); got != 1 {
		t.Errorf("requests to the first upstream = %d, want 1", got)
	}

	for _, path := range []string{"unlisted.example/x.tar.gz", "x.tar.gz", firstHost} {
		if w := f.do(http.MethodGet, path); w.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", path, w.Code)
		}
	}

	if got := f.hits.Load(); got != 1 {
		t.Errorf("a path without a listed host reached an upstream (%d requests)", got)
	}
}

// One upstream and a list of only that one serve different files at the same
// path, so they share neither a fetch nor a cache write.
func TestUpstreamOf_ListOfOneIsNotTheSingleUpstream(t *testing.T) {
	single := &models.Repository{ID: "r", UpstreamURL: "https://a.example"}
	list := &models.Repository{ID: "r", UpstreamURLs: []string{"https://a.example"}}

	if upstreamOf(single) == upstreamOf(list) || flightKey(single, "a.example/x") == flightKey(list, "a.example/x") {
		t.Error("a list of one upstream has the identity of the single upstream")
	}
}
