// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/ocipath"
	"github.com/openartifact/openartifact/internal/presign"
	pkghomebrew "github.com/openartifact/openartifact/pkg/homebrew"
)

// Homebrew proxy repositories mirror what `brew install` downloads for the
// official formulae. One repository serves both of its sources, under the paths
// brew appends to HOMEBREW_API_DOMAIN (<repository>/api) and
// HOMEBREW_ARTIFACT_DOMAIN (<repository>):
//
//   - api/... is the package index of formulae.brew.sh. Homebrew signs it and
//     brew checks the signature, so it is served byte for byte: it cannot be
//     filtered by curation, nor merged by a group.
//   - v2/homebrew/<tap>/<image>/... is the bottle registry, ghcr.io. A bottle or
//     manifest addressed by digest is stored only when its bytes have that digest,
//     and never changes; a manifest by tag uses the repository TTL.
//
// Another upstream than formulae.brew.sh must serve both below its own URL, as an
// OpenArtifact repository of this format does.
//
// A bottle's path names its digest only. The formula and version are read from
// the archive when it is cached and recorded as the release of the cache entry,
// which is what curation judges. The registry states no dates brew relies on,
// so the minimum age holds nothing back.
const (
	homebrewAPIHost  = "formulae.brew.sh"
	homebrewRegistry = "https://ghcr.io"

	// homebrewAnonymous is the token brew sends to ghcr.io for public bottles.
	homebrewAnonymous = "Bearer QQ=="

	// homebrewMaxIndex bounds an API document (17 MB for one system, 35 MB for
	// every formula, at the end of 2026).
	homebrewMaxIndex = 128 << 20

	homebrewMaxAge = 60
)

// homebrewTarget is where the file at key lives, and the login for it. The
// public sources are read anonymously: the credentials of the repository belong
// to a private upstream.
func homebrewTarget(repo *models.Repository, key string) (string, fetchOpts, error) {
	u, err := url.Parse(repo.UpstreamURL)
	if err != nil {
		return "", fetchOpts{}, fmt.Errorf("parse upstream url: %w", err)
	}

	base, o := repo.UpstreamURL, fetchOpts{}

	if strings.EqualFold(u.Hostname(), homebrewAPIHost) {
		if strings.HasPrefix(key, "api/") {
			o.noAuth = true
		} else {
			base, o.authorization = homebrewRegistry, homebrewAnonymous
		}
	}

	target, err := upstreamURL(base, key)

	return target, o, err
}

// homebrewVerify hands the spooled document to check.
func homebrewVerify(limit int64, check func([]byte) error) func(io.ReadSeeker) error {
	return func(spool io.ReadSeeker) error {
		body, err := io.ReadAll(io.LimitReader(spool, limit+1))
		if err != nil {
			return fmt.Errorf("read document: %w", err)
		}

		if int64(len(body)) > limit {
			return fmt.Errorf("%w: larger than %d bytes", pkghomebrew.ErrDocument, limit)
		}

		return check(body)
	}
}

// homebrewFetch downloads the file p names and caches it under key.
func (s *Service) homebrewFetch(repo *models.Repository, key string, p pkghomebrew.Path) fetchFunc {
	return func(ctx context.Context) (*models.ProxyCacheEntry, error) {
		target, o, err := homebrewTarget(repo, key)
		if err != nil {
			s.log.Errorw("invalid proxy upstream url", "repo", repo.Name, "error", err)
			return nil, errInternal
		}

		o.wantSHA256 = p.SHA256

		switch p.Kind {
		case pkghomebrew.KindManifest:
			o.accept = ociManifestAccept
			o.verify = homebrewVerify(maxManifestBody, pkghomebrew.VerifyManifest)
			// The upstream chooses the type: only a manifest type is stored.
			o.transform = func(resp *http.Response) error {
				resp.Header.Set("Content-Type", ocipath.ServedMediaType(resp.Header.Get("Content-Type")))
				return nil
			}
		case pkghomebrew.KindBlob:
			o.contentType = blobContentType
			release := &models.ProxyRelease{}
			o.release = release
			o.verify = func(spool io.ReadSeeker) error {
				release.Name, release.Version, _ = pkghomebrew.BottleRelease(spool, p.Image)
				return nil
			}
		case pkghomebrew.KindAPI: // served as a document, see homebrewAPIDoc
		}

		return s.fetchURL(ctx, repo, key, target, o)
	}
}

// homebrewAPIDoc is the document of the package index at key.
func homebrewAPIDoc(repo *models.Repository, key string) metaDoc {
	return metaDoc{
		key: key,
		opts: func(context.Context, string) fetchOpts {
			_, o, _ := homebrewTarget(repo, key)
			o.contentType = jsonMediaType
			o.verify = homebrewVerify(homebrewMaxIndex, func(body []byte) error {
				return pkghomebrew.VerifyAPI(body, pkghomebrew.IsSigned(key)) //nolint:wrapcheck // logged by store
			})

			return o
		},
		limit: homebrewMaxIndex,
		what:  "homebrew index",
		bad:   badDocInternal,
	}
}

func (s *Service) serveHomebrew(w http.ResponseWriter, r *http.Request, repo *models.Repository, rel string) {
	key := strings.TrimPrefix(rel, "/")

	p, ok := pkghomebrew.ParsePath(key)
	if !ok || len(key) > maxPathLen {
		http.NotFound(w, r)
		return
	}

	switch p.Kind {
	case pkghomebrew.KindAPI:
		// Unchanged, but through the render cache: the index shrinks to a
		// fraction of its size when it is compressed.
		s.serveRendered(w, r, repo, renderedDoc{
			metaDoc:    homebrewAPIDoc(repo, key),
			maxAge:     homebrewMaxAge,
			quarantine: true,
			etag:       func(blobKey string) string { return `"` + blobKey + `"` },
			render:     func(body []byte, _ *resolution) ([]byte, string, error) { return body, jsonMediaType, nil },
		})
	case pkghomebrew.KindManifest:
		s.serveCachedFetch(w, r, repo, key, s.homebrewFetch(repo, key, p))
	case pkghomebrew.KindBlob:
		s.serveHomebrewBottle(w, r, repo, key, p)
	}
}

// serveHomebrewBottle serves a bottle the repository's curation allows. Which
// release it is shows once it is cached, so it is fetched first.
func (s *Service) serveHomebrewBottle(w http.ResponseWriter, r *http.Request, repo *models.Repository, key string, p pkghomebrew.Path) {
	resolve := func() (*resolution, error) {
		return s.resolveWith(r.Context(), repo, key, s.homebrewFetch(repo, key, p))
	}

	g, err := s.gateFor(r.Context(), repo, time.Now())
	if err != nil {
		s.writeResolveError(w, r, err)
		return
	}

	res, err := resolve()
	if err == nil && g.Set.Active() {
		err = checkRelease(g, res.entry, "")
	}

	if err != nil {
		s.writeResolveError(w, r, err)
		return
	}

	s.serveResolved(w, r, repo, key, res, resolve)
}

// homebrewByDigest reports whether key addresses its file by digest.
func homebrewByDigest(key string) bool { return strings.Contains(key, "/sha256:") }

// HomebrewHooks is the proxy hooks of the homebrew format.
var HomebrewHooks = Hooks{ //nolint:gochecknoglobals // format hook table
	Serve:      (*Service).serveHomebrew,
	Immutable:  homebrewByDigest,
	IsMetadata: func(key string) bool { return !presign.HomebrewBlobPath(key) },
	BlobPath:   presign.HomebrewBlobPath,
}
