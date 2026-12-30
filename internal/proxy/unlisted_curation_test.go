// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"net/http"
	"testing"

	"github.com/openartifact/openartifact/internal/curation"
	"github.com/openartifact/openartifact/internal/database/models"
)

// dropCached forgets the cached metadata document, so the next request reads
// what the upstream lists now.
func (f *fixture) dropCached(key string) {
	f.t.Helper()

	if err := f.db.DeleteProxyCacheEntry(context.Background(), f.repo.ID, key); err != nil {
		f.t.Fatal(err)
	}
}

// A file the upstream dropped is judged by the release it was cached as, which
// its name need not say; without a record, by whether a rule could apply.
func TestCurationHoldsCachedFilesTheUpstreamNoLongerLists(t *testing.T) {
	const released = "9.9.9" // the file names say 1.0.0

	formats := []struct {
		name, file, key, pkg, metadata string
		setup                          func(t *testing.T) (*fixture, func())
	}{
		{
			name: "npm", file: "lib/-/lib-1.0.0.tgz", key: "lib/-/lib-1.0.0.tgz", pkg: "lib",
			metadata: npmPackumentKey("lib", false),
			setup: func(t *testing.T) (*fixture, func()) {
				t.Helper()

				f, reg := npmFixture(t)
				reg.libRelease = released

				return f, func() { reg.dropLib.Store(true) }
			},
		},
		{
			name: "helm", file: "charts/app-1.0.0.tgz", key: "charts/app-1.0.0.tgz", pkg: "app", metadata: helmIndexKey,
			setup: func(t *testing.T) (*fixture, func()) {
				t.Helper()

				f, repo := helmFixture(t)
				repo.index = "apiVersion: v1\nentries:\n  app:\n  - apiVersion: v2\n    name: app\n    version: " +
					released + "\n    urls: [app-1.0.0.tgz]\n"

				return f, func() {
					repo.mu.Lock()
					defer repo.mu.Unlock()

					repo.index = "apiVersion: v1\nentries: {}\n"
				}
			},
		},
	}

	for _, tc := range formats {
		cases := []struct {
			name     string
			record   func(*models.ProxyCacheEntry)
			rule     curation.Rule
			wantHeld bool
		}{
			{name: "recorded, its release blocked", rule: blockRule(tc.pkg, released), wantHeld: true},
			{name: "recorded, the version of the file name blocked", rule: blockRule(tc.pkg, "1.0.0")},
			{name: "not recorded, a rule names the package", record: forgetRelease, rule: blockRule(tc.pkg, "5.0.0"), wantHeld: true},
			{name: "not recorded, rules name others", record: forgetRelease, rule: blockRule("other", "")},
			{name: "not recorded, only an allow rule", record: forgetRelease, rule: allowRule(tc.pkg, "1.0.0")},
			{
				name: "recorded for other content",
				record: func(e *models.ProxyCacheEntry) {
					e.Release = &models.ProxyRelease{Blob: "other", Name: tc.pkg, Version: released}
				},
				rule:     blockRule(tc.pkg, "5.0.0"),
				wantHeld: true,
			},
		}

		for _, c := range cases {
			t.Run(tc.name+"/"+c.name, func(t *testing.T) {
				f, drop := tc.setup(t)

				if w := f.do(http.MethodGet, tc.file); w.Code != http.StatusOK {
					t.Fatalf("first download = %d %s", w.Code, w.Body.String())
				}

				if c.record != nil {
					e := f.db.entry(f.repo.ID, tc.key)
					c.record(e)
					e.Upstream = upstreamOf(f.repo)

					if err := f.db.UpsertProxyCacheEntry(context.Background(), e); err != nil {
						t.Fatal(err)
					}
				}

				drop()
				f.dropCached(tc.metadata)
				f.useCuration(curation.ModeDenylist, c.rule)

				w := f.do(http.MethodGet, tc.file)
				if c.wantHeld {
					if w.Code != http.StatusForbidden {
						t.Fatalf("status = %d %s, want 403", w.Code, w.Body.String())
					}
				} else if w.Code != http.StatusOK {
					t.Fatalf("status = %d %s, want 200", w.Code, w.Body.String())
				}
			})
		}
	}
}

func forgetRelease(e *models.ProxyCacheEntry) { e.Release = nil }
