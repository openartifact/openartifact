// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/openartifact/openartifact/internal/ai/manifest"
	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/exploit"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/internal/vuln"
)

// BundledStore finds the stored file of a scanned package.
type BundledStore interface {
	GetRepoComponentBlob(ctx context.Context, repoID string, id string) (*models.ComponentBlob, error)
}

// WithBundled makes a package scan also look up the dependencies bundled inside
// the package. What it finds is stored apart from the findings of the package
// (models.VulnScanResult.Bundled) and blocks nothing.
func (h *VulnHandler) WithBundled(db BundledStore, blobs storage.BlobStore) *VulnHandler {
	h.bundledFiles, h.bundledBlobs = db, blobs
	return h
}

// bundledOutcome scans the dependencies bundled inside the scanned package; nil
// for an image, whose scan covers its packages already. A package that cannot be
// read never reads as one without findings: the status says so.
func (h *VulnHandler) bundledOutcome(ctx context.Context, scan *models.VulnScanResult) *models.BundledScan {
	if h.bundledFiles == nil || strings.EqualFold(scan.Ecosystem, vuln.ImageEcosystem) {
		return nil
	}

	out := &models.BundledScan{Status: models.BundledUnsupported, Vulnerabilities: []models.BundledVulnerability{}}

	deps, err := h.bundledDeps(ctx, scan)
	if errors.Is(err, manifest.ErrUnsupported) {
		return out
	}

	if err != nil {
		h.log.Warnw("vuln scan: reading the bundled dependencies",
			"repository_id", scan.RepositoryID, "artifact_id", scan.ArtifactID, "error", err)

		out.Status = vuln.StatusFailed

		return out
	}

	purls := make([]string, 0, len(deps.Deps))
	paths := map[string][]string{}

	for _, d := range deps.Deps {
		if d.Version == scan.PackageVersion && strings.EqualFold(d.Name, scan.PackageName) {
			continue // the package itself
		}

		purl := vuln.PackageURL(d.Format, d.Name, d.Version)
		if pkg, ok := vuln.PackageFromPURL(purl); ok {
			purls = append(purls, purl)
			paths[pkg.Label()] = append(paths[pkg.Label()], d.Paths...)
		}
	}

	out.Truncated = deps.Truncated

	if len(purls) == 0 {
		out.Status = vuln.StatusCompleted
		return out
	}

	res := vuln.RunComponents(ctx, h.log, h.newBackend, strings.Split(scan.Scanner, ","), purls)
	out.Status, out.Scanned = res.Status, res.Scanned

	for _, v := range res.Vulnerabilities {
		out.Vulnerabilities = append(out.Vulnerabilities, models.BundledVulnerability{Vulnerability: v, Paths: paths[v.Package]})
	}

	return out
}

func (h *VulnHandler) bundledDeps(ctx context.Context, scan *models.VulnScanResult) (*manifest.BundledDeps, error) {
	blob, err := h.bundledFiles.GetRepoComponentBlob(ctx, scan.RepositoryID, scan.ArtifactID)
	if err != nil {
		return nil, fmt.Errorf("find the package file: %w", err)
	}

	// A scan can name an artifact the repository does not store.
	if blob == nil || blob.SHA256 == "" {
		return nil, manifest.ErrUnsupported
	}

	return manifest.Bundled(ctx, manifest.Source{ //nolint:wrapcheck // says what failed
		Format: blob.Format, Filename: blob.Filename,
		Open: func() (io.ReadCloser, error) { return h.bundledBlobs.Get(ctx, blob.SHA256) },
	})
}

// bundledResponse annotates the findings in bundled dependencies like those of
// the package; nil when they were not looked for.
func (h *VulnHandler) bundledResponse(ctx context.Context, scan *models.BundledScan) (*responses.BundledScanResponse, error) {
	if scan == nil {
		return nil, nil //nolint:nilnil // null in the response
	}

	list := make([]models.Vulnerability, len(scan.Vulnerabilities))
	for i, v := range scan.Vulnerabilities {
		list[i] = v.Vulnerability
	}

	annotated, err := h.exploit.Annotate(ctx, list)
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller logs it with its operation
	}

	findings := make([]bundledFinding, len(list))

	for i := range list {
		paths := scan.Vulnerabilities[i].Paths
		if paths == nil {
			paths = []string{}
		}

		findings[i] = bundledFinding{Vulnerability: annotated[0][i], Paths: paths}
	}

	return &responses.BundledScanResponse{
		Status: scan.Status, Scanned: scan.Scanned, Truncated: scan.Truncated, Vulnerabilities: findings,
	}, nil
}

// bundledFinding is a finding with the places in the package its dependency is at.
type bundledFinding struct {
	exploit.Vulnerability

	Paths []string `json:"paths"`
}
