// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/ocipath"
)

// An upstream that sends the headers of a document and then stalls must not
// hold a slot of the documents in memory: every proxy repository shares them.
func TestStalledDocumentsLeaveTheSharedSlotsFree(t *testing.T) {
	serve := func(f *fixture, path string) func() {
		return func() { f.do(http.MethodGet, path) }
	}

	for name, setup := range map[string]func(t *testing.T) (srv *httptest.Server, s *Service, part string, request func()){
		"nuget search": func(t *testing.T) (*httptest.Server, *Service, string, func()) {
			t.Helper()

			f, _ := nugetFixture(t)
			f.do(http.MethodGet, "v3/index.json") // the search URL is read from the cached index

			return f.upstream, f.svc, "query", serve(f, "v3/query")
		},
		"conan search": func(t *testing.T) (*httptest.Server, *Service, string, func()) {
			t.Helper()

			f, _ := conanFixture(t)

			return f.upstream, f.svc, "conans/search", serve(f, "v2/conans/search")
		},
		"docker tags": func(t *testing.T) (*httptest.Server, *Service, string, func()) {
			t.Helper()

			f := newOCIFixture(t)
			f.reg.tags["alpine"] = []string{"latest"}

			return f.reg.srv, f.svc, "tags/list", func() {
				req := httptest.NewRequestWithContext(context.WithoutCancel(t.Context()), http.MethodGet, "/v2/hub/alpine/tags/list", nil)
				f.svc.ServeOCI(httptest.NewRecorder(), req, f.repo, ocipath.Parse("hub/alpine/tags/list"))
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv, svc, part, request := setup(t)
			arrived := stallUpstream(t, srv, part, request)

			for range maxConcurrentPackuments {
				select {
				case <-arrived:
				case <-time.After(5 * time.Second):
					t.Fatal("the upstream did not get every request")
				}
			}

			// The answers' headers are on their way to the proxy: let it get to
			// the body before the slots are counted.
			time.Sleep(100 * time.Millisecond)

			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()

			for i := range maxConcurrentPackuments {
				if err := svc.packuments.Acquire(ctx); err != nil {
					t.Fatalf("only %d of %d document slots are free while the upstream stalls", i, maxConcurrentPackuments)
				}

				defer svc.packuments.Release()
			}
		})
	}
}

// stallUpstream makes srv answer a path that contains part with the headers and
// one byte, and nothing more until the test ends, and runs request as many times
// as there are document slots. The channel gets a message per stalled answer.
func stallUpstream(t *testing.T, srv *httptest.Server, part string, request func()) <-chan struct{} {
	t.Helper()

	arrived, done := make(chan struct{}, maxConcurrentPackuments), make(chan struct{})
	inner := srv.Config.Handler

	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A registry asks for a token first.
		if !strings.Contains(r.URL.Path, part) || (part == "tags/list" && r.Header.Get("Authorization") == "") {
			inner.ServeHTTP(w, r)
			return
		}

		_, _ = w.Write([]byte("{"))
		_ = http.NewResponseController(w).Flush()

		arrived <- struct{}{}

		<-done
	})

	var wg sync.WaitGroup

	for range maxConcurrentPackuments {
		wg.Go(request)
	}

	t.Cleanup(func() {
		close(done)
		wg.Wait()
	})

	return arrived
}
