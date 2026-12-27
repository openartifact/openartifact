// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	pkgmaven "github.com/openartifact/openartifact/pkg/maven"
)

// maxMavenMetadataBytes bounds a cached maven-metadata.xml read into memory.
const maxMavenMetadataBytes = 16 << 20

// mavenMetadataKey is the cache key of the artifact-level maven-metadata.xml of
// pkg ("group:artifact"); ok is false for a name that is not one.
func mavenMetadataKey(pkg string) (string, bool) {
	dir, ok := pkgmaven.PackageDir(pkg)

	return dir + "/maven-metadata.xml", ok
}

// mavenListedPackage is the package ("group:artifact") whose versions the
// maven-metadata.xml at doc lists; ok is false for the document of a SNAPSHOT
// version and for a path too short to name an artifact.
func mavenListedPackage(doc string) (string, bool) {
	dir := path.Dir(doc)

	groupDir, artifact := path.Split(dir)
	if groupDir == "" || strings.HasSuffix(artifact, "-SNAPSHOT") {
		return "", false
	}

	return strings.ReplaceAll(strings.TrimSuffix(groupDir, "/"), "/", ".") + ":" + artifact, true
}

// serveMaven is Hooks.Serve: everything is the upstream's own file, except the
// artifact-level maven-metadata.xml of a repository with curation on. That one
// is rendered without the versions the rules hold back, whose files are refused,
// and its checksum files are computed from the rendering. The .asc signature
// stays the upstream's.
func (s *Service) serveMaven(w http.ResponseWriter, r *http.Request, repo *models.Repository, rel string) {
	key, _ := CleanPath(rel)

	doc, suffix, isMetadata := pkgmaven.SplitMetadataPath(key)

	pkg, listed := mavenListedPackage(doc)
	if !isMetadata || !listed {
		s.serveMirrored(w, r, repo, rel)
		return
	}

	g, err := s.gateFor(r.Context(), repo, time.Now())
	if err != nil {
		s.writeResolveError(w, r, err)
		return
	}

	if !g.Set.Active() {
		s.serveMirrored(w, r, repo, rel)
		return
	}

	s.serveRendered(w, r, repo, renderedDoc{
		key: doc, limit: maxMavenMetadataBytes, what: "maven metadata",
		quarantine: true,
		etag:       func(blobKey string) string { return `"` + blobKey + "-" + g.Stamp() + suffix + `"` },
		render: func(body []byte, _ *resolution) ([]byte, string, error) {
			out, err := dropHeldMaven(body, pkg, g)
			if err != nil || suffix == "" {
				return out, "application/xml", err
			}

			return []byte(pkgmaven.Checksum(suffix, out) + "  " + path.Base(doc) + "\n"), "text/plain", nil
		},
	})
}

// dropHeldMaven is the maven-metadata.xml body without the versions of pkg the
// gate holds back: the same bytes when it holds none, errNotFound when nothing
// is left to list.
func dropHeldMaven(body []byte, pkg string, g versionGate) ([]byte, error) {
	meta, err := pkgmaven.ParseMetadata(body)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errUnusableDoc, err)
	}

	changed := meta.DropVersions(func(version string) bool {
		hidden, _ := g.Hidden(pkg, version, time.Time{})
		return hidden
	})

	switch {
	case !changed:
		return body, nil
	case (meta.Versioning == nil || len(meta.Versioning.Versions) == 0) && len(meta.Plugins) == 0:
		return nil, errNotFound
	}

	return meta.Marshal() //nolint:wrapcheck // caller logs
}

// mavenVersions is Hooks.Versions: the versions the cached artifact-level
// maven-metadata.xml lists. It states no publish time per version. A document
// that lists none (a group-level one at the same path) cannot say.
func (s *Service) mavenVersions(ctx context.Context, repo *models.Repository, pkg string) ([]DatedVersion, bool) {
	key, ok := mavenMetadataKey(pkg)
	if !ok {
		return nil, false
	}

	body, ok := s.cachedDocBody(ctx, repo, metaDoc{key: key, limit: maxMavenMetadataBytes, what: "maven metadata"})
	if !ok {
		return nil, false
	}

	meta, err := pkgmaven.ParseMetadata(body)
	if err != nil || meta.Versioning == nil || len(meta.Versioning.Versions) == 0 {
		return nil, false
	}

	out := make([]DatedVersion, len(meta.Versioning.Versions))
	for i, v := range meta.Versioning.Versions {
		out[i] = DatedVersion{Version: strings.TrimSpace(v)}
	}

	return out, true
}

// mavenPackageKeys is Hooks.PackageKeys: the cache key of the artifact-level metadata.
func (s *Service) mavenPackageKeys(_ context.Context, _ *models.Repository, pkg string) []string {
	key, ok := mavenMetadataKey(pkg)
	if !ok {
		return nil
	}

	return []string{key}
}

// mavenVersionCached is Hooks.VersionCached: the cache holds a POM of the
// version (of a timestamped build, in a SNAPSHOT directory).
func (s *Service) mavenVersionCached(ctx context.Context, repo *models.Repository, pkg, version string) (bool, error) {
	dir, ok := pkgmaven.PackageDir(pkg)
	if !ok {
		return false, nil
	}

	keys, err := s.db.ListCachedProxyKeys(ctx, repo.ID, dir+"/"+version+"/", maxCachedKeys)
	if err != nil {
		return false, fmt.Errorf("list cached files of %s %s: %w", pkg, version, err)
	}

	return slices.ContainsFunc(keys, func(key string) bool {
		name, v, ok := mavenCoordinates(key)

		return ok && name == pkg && v == version && strings.HasSuffix(key, ".pom")
	}), nil
}
