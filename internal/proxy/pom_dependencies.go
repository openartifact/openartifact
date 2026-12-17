// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/pomdeps"
)

// pomDependenciesTimeout bounds recording the dependencies of one cached pom.
const pomDependenciesTimeout = 10 * time.Second

// WithDependencyRecorder sets where the dependencies of the poms a Maven proxy
// caches are recorded (the dependents of a package, see internal/pomdeps).
// Without it none are. It must be called before the service serves requests.
func (s *Service) WithDependencyRecorder(db pomdeps.Store) *Service {
	s.dependencies = db
	return s
}

// CachedPOMSource describes the pom cached at key of a Maven proxy repository as
// the source of the dependencies it declares; ok is false for any other key.
// sha256 is the digest of the cached file.
func CachedPOMSource(repoID, entryID, key, sha256 string) (*models.PackageDependencySource, bool) {
	if !strings.HasSuffix(key, ".pom") {
		return nil, false
	}

	name, version, ok := PackageCoordinates(mavenFormat, key)
	if !ok {
		return nil, false
	}

	return &models.PackageDependencySource{
		RepositoryID: repoID, CacheEntryID: entryID, DependentName: name, DependentVersion: version, SHA256: sha256,
	}, true
}

// recordPOMDependencies records the dependencies of the pom just cached as
// entry, read from body (positioned anywhere). A failure is logged: the file is
// cached and the backfill reads the pom again.
func (s *Service) recordPOMDependencies(ctx context.Context, repo *models.Repository, entry *models.ProxyCacheEntry, body io.ReadSeeker) {
	if s.dependencies == nil || repo.Format != mavenFormat || entry.ID == "" {
		return
	}

	src, ok := CachedPOMSource(repo.ID, entry.ID, entry.CacheKey, entry.BlobKey)
	if !ok {
		return
	}

	if _, err := body.Seek(0, io.SeekStart); err != nil {
		s.log.Warnw("proxy: pom dependencies not recorded", "repo", repo.Name, "path", entry.CacheKey, "error", err)
		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pomDependenciesTimeout)
	defer cancel()

	switch err := pomdeps.Record(ctx, s.dependencies, src, body); {
	case err == nil:
	case errors.Is(err, pomdeps.ErrUnreadable):
		s.log.Debugw("proxy: pom dependencies not recorded", "repo", repo.Name, "path", entry.CacheKey, "error", err)
	default:
		s.log.Warnw("proxy: recording pom dependencies failed", "repo", repo.Name, "path", entry.CacheKey, "error", err)
	}
}
