// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/proxy"
	"github.com/openartifact/openartifact/internal/vuln"
)

// scanPlan returns the package a scan looks up and the scanners that run for
// it. An apk needs its Alpine release and source package from the stored
// artifact, for every scanner, and a deb its source package. Only grype and
// trivy need the distribution release of a deb or rpm (and an rpm's epoch and
// release). None of these is part of the request: they are read from the stored
// package the artifact_id names, the release also from the version. When it
// stays unknown, grype is replaced by osv (as is trivy), which needs no
// release, so the scan is neither refused nor reported clean on the strength of
// a database grype could not use.
func (h *VulnHandler) scanPlan(
	ctx context.Context,
	repo *models.Repository,
	artifactID string,
	pkg vuln.Package,
	scanners []string,
) (vuln.Package, []string, error) {
	if vuln.ConfigScanned(pkg.Ecosystem) {
		pkg, err := h.withChart(ctx, repo.ID, artifactID, pkg)

		return pkg, vuln.ScannersFor(scanners, pkg), err
	}

	// Every scanner matches an apk against one release, and an apk or deb by its
	// source package.
	if !vuln.NeedsDistro(pkg.Ecosystem) || strings.EqualFold(pkg.Ecosystem, "rpm") &&
		!slices.ContainsFunc(scanners, func(n string) bool { return n == "grype" || n == "trivy" }) {
		return pkg, scanners, nil
	}

	pkg, err := h.withDistro(ctx, repo.ID, artifactID, pkg)
	if err != nil {
		return pkg, nil, err
	}

	routed := vuln.ScannersFor(scanners, pkg)
	if !slices.Equal(routed, scanners) {
		h.log.Infow(
			"vuln scan: grype and trivy need the distribution of a deb or rpm and it is unknown or unsupported, scanning with osv instead",
			"repository",
			repo.Name,
			"ecosystem",
			pkg.Ecosystem,
			"package",
			pkg.Name,
			"version",
			pkg.Version,
			"scanners",
			strings.Join(routed, ","),
		)
	}

	return pkg, routed, nil
}

// withDistro adds the distribution release of a deb, rpm or apk to pkg, for an
// rpm its stored epoch and release and for a deb or apk its source package.
func (h *VulnHandler) withDistro(ctx context.Context, repoID, artifactID string, pkg vuln.Package) (vuln.Package, error) {
	// Artifact ids are free-form; a stored package's id is a UUID.
	stored := isUUIDString(artifactID)

	// An explicit case, not a plugin hook: the formats whose vulnerability match
	// is distro-scoped (repotype.Spec.DistroScoped: deb, rpm, apk) are a closed set,
	// and each reads its own stored identity (deb distribution, rpm epoch and
	// release) that no other format has.
	switch strings.ToLower(pkg.Ecosystem) {
	case "deb":
		suite := ""

		if stored {
			dp, err := h.storedDeb(ctx, repoID, artifactID, pkg)
			if err != nil {
				return pkg, err
			}

			if dp != nil {
				if suite, err = h.debSuite(ctx, dp); err != nil {
					return pkg, err
				}

				pkg = pkg.WithDebSource(dp.Source)
			}
		}

		pkg.Distro = vuln.DebDistro(pkg.Version, suite)
	case "rpm":
		if stored {
			c, err := h.db.GetComponentByID(ctx, artifactID)
			if err != nil {
				return pkg, fmt.Errorf("look up rpm package: %w", err)
			}

			// The listing shows an rpm's version without its release and epoch,
			// which the vulnerability match needs. Only the package the request
			// names is used.
			if c != nil && c.Format == "rpm" && c.RepositoryID == repoID && c.Name == pkg.Name && c.Version == pkg.Version {
				pkg.Release, pkg.Epoch = c.Release, c.Epoch
			}
		}

		pkg.Distro = vuln.RPMDistro(pkg.Version, pkg.Release)
	case "apk":
		return h.withApkSource(ctx, repoID, artifactID, pkg)
	}

	return pkg, nil
}

// errNoStoredChart refuses a configuration scan whose artifact is not a stored
// chart of the repository with the requested name and version.
var errNoStoredChart = errors.New("no such chart in the repository")

// writeScanPlanError answers a request whose package scanPlan could not resolve.
func (h *VulnHandler) writeScanPlanError(w http.ResponseWriter, err error) {
	if errors.Is(err, errNoStoredChart) {
		writeError(w, http.StatusBadRequest, "validation_failed",
			"artifact_id must be the id of the stored chart that package_name and package_version name")

		return
	}

	h.log.Errorw("scan vuln: db error resolving the package", "error", err)
	writeError(w, http.StatusInternalServerError, "internal_error", "database error")
}

// withChart adds the stored file of a hosted or cached Helm chart to pkg.
func (h *VulnHandler) withChart(ctx context.Context, repoID, artifactID string, pkg vuln.Package) (vuln.Package, error) {
	if !isUUIDString(artifactID) {
		return pkg, errNoStoredChart
	}

	blob, err := h.db.GetRepoComponentBlob(ctx, repoID, artifactID)
	if err != nil {
		return pkg, fmt.Errorf("look up chart: %w", err)
	}

	if blob == nil || blob.Format != "helm" || blob.SHA256 == "" {
		return pkg, errNoStoredChart
	}

	same := blob.Name == pkg.Name && blob.Version == pkg.Version
	if blob.Version == "" {
		if pkg, same, err = h.cachedChart(ctx, repoID, blob, pkg); err != nil {
			return pkg, err
		}
	}

	if !same {
		return pkg, errNoStoredChart
	}

	pkg.File = blob.SHA256

	return pkg, nil
}

// cachedChart reports whether pkg names the chart a proxy cached as blob. A
// cached file is listed with its path and no version: a request names the chart,
// or repeats the listing row and gets the chart's name and version. They are
// those of the index entry the file was fetched for; only a file cached before
// that was recorded is known by its file name alone.
func (h *VulnHandler) cachedChart(
	ctx context.Context, repoID string, blob *models.ComponentBlob, pkg vuln.Package,
) (vuln.Package, bool, error) {
	// A provenance file is recorded with the release of its chart.
	if strings.HasSuffix(blob.Filename, ".prov") {
		return pkg, false, nil
	}

	entry, err := h.db.GetProxyCacheEntry(ctx, repoID, blob.Filename)
	if err != nil {
		return pkg, false, fmt.Errorf("look up cached chart: %w", err)
	}

	listed := pkg.Name == blob.Name && pkg.Version == ""

	if entry != nil && entry.Release != nil && entry.Release.Blob == blob.SHA256 {
		rel := entry.Release
		if !listed {
			return pkg, pkg.Name == rel.Name && pkg.Version == rel.Version, nil
		}

		pkg.Name, pkg.Version = rel.Name, rel.Version

		return pkg, true, nil
	}

	if listed {
		name, version, ok := proxy.PackageCoordinates("helm", blob.Filename)
		if ok {
			pkg.Name, pkg.Version = name, version
		}

		return pkg, ok, nil
	}

	return pkg, path.Base(blob.Filename) == pkg.Name+"-"+pkg.Version+".tgz", nil
}

// withApkSource returns the package of the apk artifact of the repository the
// request names (by its listing id, name and version). Any other request keeps
// pkg without a release, and no scanner matches it: an apk is never matched
// across Alpine releases.
func (h *VulnHandler) withApkSource(ctx context.Context, repoID, artifactID string, pkg vuln.Package) (vuln.Package, error) {
	if h.apkSources == nil {
		return pkg, nil
	}

	sources, err := h.apkSources.Resolve(ctx, []string{artifactID}, nil)
	if err != nil {
		return pkg, fmt.Errorf("look up apk package: %w", err)
	}

	src, ok := sources[artifactID]
	if !ok || src.RepositoryID != repoID || pkg.Version != src.Package.Version ||
		pkg.Name != src.Package.Name && pkg.Name != src.ListName {
		return pkg, nil
	}

	return src.Package, nil
}

// storedDeb returns the stored deb package artifactID, or nil when it is not a
// deb package of the repository with the requested name and version.
func (h *VulnHandler) storedDeb(ctx context.Context, repoID, artifactID string, pkg vuln.Package) (*models.DebPackage, error) {
	dp, err := h.db.GetDebPackageByID(ctx, artifactID)
	if err != nil {
		return nil, fmt.Errorf("look up deb package: %w", err)
	}

	if dp == nil || dp.RepositoryID != repoID || dp.Name != pkg.Name || dp.Version != pkg.Version {
		return nil, nil //nolint:nilnil // no such package is not an error
	}

	return dp, nil
}

// debSuite returns the name of the repository distribution ("jammy",
// "bookworm") the stored deb package is served from, or "".
func (h *VulnHandler) debSuite(ctx context.Context, dp *models.DebPackage) (string, error) {
	dists, err := h.db.GetDebianDistributionsByRepo(ctx, dp.RepositoryID)
	if err != nil {
		return "", fmt.Errorf("list deb distributions: %w", err)
	}

	for _, d := range dists {
		if d.ID == dp.DistributionID {
			return d.Name, nil
		}
	}

	return "", nil
}
