// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"embed"
	"html"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/openartifact/openartifact/internal/branding"
	"github.com/openartifact/openartifact/internal/publicurl"
)

// dist holds the Vite build output (untracked). The tracked dist/.gitkeep keeps
// the pattern valid before the UI is built; until then the SPA answers 404.
//
//go:embed all:dist
var distFS embed.FS

// setSecurityHeaders applies the headers every SPA response carries. The
// frame-ancestors / X-Frame-Options pair prevents clickjacking of the admin UI.
func setSecurityHeaders(h http.Header) {
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Content-Security-Policy",
		"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; "+
			"img-src 'self' data:; font-src 'self' data:; connect-src 'self'; "+
			"object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'")
}

func notFound(w http.ResponseWriter, apiPath bool) {
	setSecurityHeaders(w.Header())
	if apiPath {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not found","code":"not_found"}`))
		return
	}
	http.Error(w, "not found", http.StatusNotFound)
}

// Handler serves the embedded SPA. In binaries built with the "dev" tag,
// setting OPENARTIFACT_DEV proxies to the Vite dev server instead (see
// devHandler); release binaries never honour it.
func Handler(src ShellSource) http.Handler {
	if h := devHandler(); h != nil {
		return h
	}

	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		panic("web: failed to create sub FS: " + err.Error())
	}
	return newSPAHandler(sub, src)
}

// ShellSource supplies the effective branding the app shell is rendered with.
// With a nil source the shell is served exactly as built.
type ShellSource interface {
	Snapshot(ctx context.Context) *branding.Snapshot
}

// shell is the branded index.html and web manifest of one branding snapshot
// and path prefix, hashed and precompressed once per change, never per request.
type shell struct {
	etag     string
	prefix   string
	index    *asset
	manifest *asset
}

// shellFor returns the shell for the current snapshot (none with a nil src)
// and the path prefix the server is published under, rebuilding it only when
// either changed.
func shellFor(ctx context.Context, src ShellSource, cur *atomic.Pointer[shell], rawIndex []byte) *shell {
	prefix := publicurl.UIPrefix(ctx)

	var snap *branding.Snapshot

	etag := ""
	if src != nil {
		snap = src.Snapshot(ctx)
		etag = snap.ETag
	}

	if c := cur.Load(); c != nil && c.etag == etag && c.prefix == prefix {
		return c
	}

	c := &shell{etag: etag, prefix: prefix}

	if snap != nil {
		c.manifest = newAsset("application/manifest+json", branding.Manifest(snap, prefix), false)
	}

	if rawIndex != nil {
		index := rawIndex
		if snap != nil {
			index = branding.PatchIndex(index, snap)
		}

		c.index = newAsset("text/html; charset=utf-8", rebaseIndex(index, prefix), false)
	}

	cur.Store(c)

	return c
}

// shellRefRe matches a root-relative ("/x") or build-relative ("./x") URL in
// an href or src attribute of the shell; "//host" stays as it is.
var shellRefRe = regexp.MustCompile(`\b(href|src)="\.?/([^/"])`)

// rebaseIndex points the shell's own URLs (the Vite build is relative, the
// static links root-relative) at prefix, the path the server is published
// under ("" at the host root), and with a prefix tells the app where it lives
// (<meta name="oa-base-path">, read by web/src/lib/basePath.ts).
func rebaseIndex(index []byte, prefix string) []byte {
	out := shellRefRe.ReplaceAllFunc(index, func(m []byte) []byte {
		sub := shellRefRe.FindSubmatch(m)

		return []byte(string(sub[1]) + `="` + prefix + "/" + string(sub[2]))
	})

	if prefix == "" {
		return out
	}

	meta := []byte(`<meta name="oa-base-path" content="` + html.EscapeString(prefix) + `" />` + "\n")
	if i := bytes.Index(out, []byte("</head>")); i >= 0 {
		return slices.Concat(out[:i], meta, out[i:])
	}

	return out
}

// newSPAHandler builds the handler for the SPA files in sub. The files are
// hashed and precompressed once, here, never per request. With a ShellSource,
// index.html (and the SPA fallback) and /manifest.webmanifest are rendered
// with the effective branding.
func newSPAHandler(sub fs.FS, src ShellSource) http.Handler {
	assets := loadAssets(sub)

	var (
		rawIndex []byte
		current  atomic.Pointer[shell]
	)

	if a, ok := assets["index.html"]; ok {
		rawIndex = readPlain(a)
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			notFound(w, true)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		clean := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if clean == "" {
			clean = "index.html"
		}

		if src != nil && clean == "manifest.webmanifest" {
			serveAsset(w, r, shellFor(r.Context(), src, &current, rawIndex).manifest)
			return
		}

		if clean == "index.html" && rawIndex != nil {
			serveAsset(w, r, shellFor(r.Context(), src, &current, rawIndex).index)
			return
		}

		if a, ok := assets[clean]; ok {
			serveAsset(w, r, a)
			return
		}

		// Missing static files (anything under assets/ or with a file
		// extension) must 404 rather than return HTML with a 200. Nothing
		// under /repos/ is a static file: the RBAC middleware only hands this
		// handler real page navigations there, and the last segment is a
		// package name, which routinely carries a dot (lodash.debounce, a raw
		// docs/hello.txt, com.example.app), so the extension says nothing. The
		// same goes for /bundles/NAME/VERSION, whose version is usually semver
		// (1.0.0).
		if strings.HasPrefix(clean, "assets/") || (!strings.HasPrefix(clean, "repos/") &&
			!strings.HasPrefix(clean, "bundles/") && path.Ext(clean) != "") {
			notFound(w, false)
			return
		}

		if rawIndex == nil {
			notFound(w, false)
			return
		}

		serveAsset(w, r, shellFor(r.Context(), src, &current, rawIndex).index)
	})
}
