// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"fmt"
	"slices"
	"strings"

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
