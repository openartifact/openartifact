// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"net/http"
	"testing"
)

// TestPackageMissing: a package is missing once the upstream answered 404 to a
// client's fetch of its metadata and the negative cache still holds the answer.
// Nothing here asks the upstream.
func TestPackageMissing(t *testing.T) {
	ctx := context.Background()

	t.Run("a remembered 404, whichever form of the packument was asked", func(t *testing.T) {
		f, reg := npmFixture(t)

		if f.svc.PackageMissing(ctx, f.repo, "nope") {
			t.Fatal("missing before anything asked the upstream")
		}

		f.do(http.MethodGet, "nope")
		f.doWith("also-nope", map[string]string{"Accept": "application/vnd.npm.install-v1+json"})
		f.do(http.MethodGet, "lib")

		asked := len(reg.paths)

		for pkg, want := range map[string]bool{"nope": true, "also-nope": true, "lib": false, "never-asked": false} {
			if got := f.svc.PackageMissing(ctx, f.repo, pkg); got != want {
				t.Errorf("PackageMissing(%q) = %v, want %v", pkg, got, want)
			}
		}

		if len(reg.paths) != asked {
			t.Errorf("PackageMissing reached the upstream: %v", reg.paths[asked:])
		}

		f.db.expire(f.repo.ID, "nope")

		if f.svc.PackageMissing(ctx, f.repo, "nope") {
			t.Error("an expired negative entry still makes the package missing")
		}
	})

	t.Run("nothing is remembered without a negative cache", func(t *testing.T) {
		f, _ := npmFixture(t)
		f.repo.NegativeCacheTTLSeconds = 0

		f.do(http.MethodGet, "nope")

		if f.svc.PackageMissing(ctx, f.repo, "nope") {
			t.Error("missing although nothing was cached")
		}
	})

	t.Run("an unreachable upstream says nothing", func(t *testing.T) {
		f, reg := npmFixture(t)
		reg.down.Store(true)

		if w := f.do(http.MethodGet, "nope"); w.Code == http.StatusNotFound {
			t.Fatalf("status %d, want an upstream error", w.Code)
		}

		if f.svc.PackageMissing(ctx, f.repo, "nope") {
			t.Error("an unreachable upstream made the package missing")
		}
	})

	t.Run("a format with no document per package", func(t *testing.T) {
		f := newFixture(t, http.NotFound)
		f.repo.Format = "raw"

		f.do(http.MethodGet, "g/a/1.0/a-1.0.jar")

		if f.svc.PackageMissing(ctx, f.repo, "g:a") {
			t.Error("a raw package is missing from one cached 404")
		}
	})
}
