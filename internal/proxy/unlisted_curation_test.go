// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"net/http"
	"testing"

	"github.com/openartifact/openartifact/internal/blockreason"
	"github.com/openartifact/openartifact/internal/curation"
)

// dropCached forgets the cached metadata document, so the next request reads
// what the upstream lists now.
func (f *fixture) dropCached(key string) {
	f.t.Helper()

	if err := f.db.DeleteProxyCacheEntry(context.Background(), f.repo.ID, key); err != nil {
		f.t.Fatal(err)
	}
}

func TestCurationHoldsCachedFilesTheUpstreamNoLongerLists(t *testing.T) {
	tests := []struct {
		name, file, pkg, version, metadata string
		setup                              func(t *testing.T) (*fixture, func())
	}{
		{
			name: "npm", file: "lib/-/lib-1.0.0.tgz", pkg: "lib", version: "1.0.0", metadata: npmPackumentKey("lib", false),
			setup: func(t *testing.T) (*fixture, func()) {
				t.Helper()

				f, reg := npmFixture(t)
				return f, func() { reg.dropLib.Store(true) }
			},
		},
		{
			name: "helm", file: "charts/app-1.0.0.tgz", pkg: "app", version: "1.0.0", metadata: helmIndexKey,
			setup: func(t *testing.T) (*fixture, func()) {
				t.Helper()

				f, repo := helmFixture(t)

				return f, func() {
					repo.mu.Lock()
					defer repo.mu.Unlock()

					repo.index = "apiVersion: v1\nentries: {}\n"
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, drop := tc.setup(t)

			if w := f.do(http.MethodGet, tc.file); w.Code != http.StatusOK {
				t.Fatalf("first download = %d %s", w.Code, w.Body.String())
			}

			drop()
			f.dropCached(tc.metadata)

			// Rules that do not name the version leave the cached file served.
			f.useCuration(curation.ModeDenylist, blockRule(tc.pkg, "9.9.9"))

			if w := f.do(http.MethodGet, tc.file); w.Code != http.StatusOK {
				t.Fatalf("unrelated rule = %d %s", w.Code, w.Body.String())
			}

			f.useCuration(curation.ModeDenylist, blockRule(tc.pkg, tc.version))
			wantBlocked(t, f.do(http.MethodGet, tc.file), blockreason.Curation, tc.pkg, tc.version)
		})
	}
}
