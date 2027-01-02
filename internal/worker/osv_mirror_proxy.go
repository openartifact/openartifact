// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"fmt"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/proxy"
)

// versionFilesLimit bounds the files read per package version directory: a
// version has an artifact, its sources, javadoc and classifiers, a pom and a
// module file; the checksums and signatures do not count as files of a version.
const versionFilesLimit = 500

// classifyProxyVersion decides whether the proxy cache holds only metadata of
// the package version (a Maven .pom with no jar behind it: the dependency graph
// was read, nothing was downloaded) and sets p.MetadataOnly. It also moves the
// artifact id the version is scanned under to its lowest-id file, so the pom
// that was cached first and the jar that arrived later share one finding
// instead of leaving a stale one behind. Packages of formats without
// metadata-only versions, and hosted ones, are left alone.
func (w *OSVMirrorWorker) classifyProxyVersion(ctx context.Context, format string, p *models.StoredPackage) error {
	if p.CacheKey == "" {
		return nil
	}

	prefix, ok := proxy.VersionPrefix(format, p.CacheKey)
	if !ok {
		return nil
	}

	files, err := w.store.ListProxyVersionFiles(ctx, p.RepositoryID, prefix, versionFilesLimit)
	if err != nil {
		return fmt.Errorf("list files of %s %s: %w", p.Name, p.Version, err)
	}

	artifactID := ""
	metadataOnly := true

	for _, f := range files {
		name, version, ok := proxy.PackageCoordinates(format, f.CacheKey)
		if !ok || name != p.Name || version != p.Version {
			continue
		}

		if artifactID == "" {
			artifactID = f.ID
		}

		if !proxy.IsDescriptorKey(format, f.CacheKey) {
			metadataOnly = false
		}
	}

	// The file the version was found through is gone (evicted since the page
	// was read): keep it as it is.
	if artifactID == "" {
		return nil
	}

	p.ArtifactID, p.MetadataOnly = artifactID, metadataOnly

	return nil
}

// adoptProxyFinding moves a finding stored under another file of the same
// proxy version onto the id classifyProxyVersion chose, so a jar that arrives
// with a lower id does not leave the pom's metadata-only finding behind.
func (w *OSVMirrorWorker) adoptProxyFinding(ctx context.Context, format string, p *models.StoredPackage) error {
	if p.CacheKey == "" || p.ArtifactID == "" {
		return nil
	}

	prefix, ok := proxy.VersionPrefix(format, p.CacheKey)
	if !ok {
		return nil
	}

	files, err := w.store.ListProxyVersionFiles(ctx, p.RepositoryID, prefix, versionFilesLimit)
	if err != nil {
		return fmt.Errorf("list files of %s %s: %w", p.Name, p.Version, err)
	}

	var siblings []models.StoredPackage

	for _, f := range files {
		name, version, ok := proxy.PackageCoordinates(format, f.CacheKey)
		if !ok || name != p.Name || version != p.Version || f.ID == p.ArtifactID {
			continue
		}

		siblings = append(siblings, models.StoredPackage{RepositoryID: p.RepositoryID, ArtifactID: f.ID})
	}

	if len(siblings) == 0 {
		return nil
	}

	stored, err := w.store.GetOSVScanResults(ctx, siblings)
	if err != nil {
		return fmt.Errorf("read findings of %s %s: %w", p.Name, p.Version, err)
	}

	for _, s := range siblings {
		if stored[database.OSVResultKey(s.RepositoryID, s.ArtifactID)] == nil {
			continue
		}

		if err := w.store.MoveOSVScanResult(ctx, p.RepositoryID, s.ArtifactID, p.ArtifactID); err != nil {
			return fmt.Errorf("move finding of %s %s: %w", p.Name, p.Version, err)
		}
	}

	return nil
}

// skipsMetadataOnly reports whether the proxy repository records no findings
// for versions it holds only the metadata of.
func (w *OSVMirrorWorker) skipsMetadataOnly(ctx context.Context, run *rematchRun, repoID string) bool {
	repo := w.repository(ctx, run, repoID)

	return repo != nil && repo.SkipMetadataOnlyFindings
}
