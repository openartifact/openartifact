// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !nomcp

package mcp

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/openartifact/openartifact/internal/api"
	"github.com/openartifact/openartifact/internal/clientsetup"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/exploit"
	"github.com/openartifact/openartifact/internal/publicurl"
)

const (
	// getPackageScanPage and maxGetPackageScanPages bound the repository scan
	// get_package does to collect every version of one package name.
	getPackageScanPage     = 100
	maxGetPackageScanPages = 50
	maxPackageVersions     = 200

	// defaultDependentsLimit and maxDependentsLimit are the page size of get_package_dependents.
	defaultDependentsLimit = 50
	maxDependentsLimit     = 200

	maxFindings       = 100
	maxFindingRefs    = 5
	maxFindingSummary = 500
)

func (s *Server) listPackages(ctx context.Context, in listPackagesIn) (packageListResult, error) {
	repo, err := s.resolveRepo(ctx, in.Repository)
	if err != nil {
		return packageListResult{}, err
	}

	page := clampInt(in.Page, 1, 1, maxPage)
	limit := clampInt(in.Limit, defaultPageSize, 1, maxPageSize)

	components, total, err := s.db.ListComponentsByRepo(ctx, repo.ID, in.Format, page, limit)
	if err != nil {
		return packageListResult{}, s.internalError("list packages", err, "repository", repo.Name)
	}

	items := make([]packageDTO, 0, len(components))
	for _, c := range components {
		items = append(items, toPackageDTO(c))
	}

	return packageListResult{
		provenance: newProvenance(),
		Repository: repo.Name,
		Total:      total,
		Page:       page,
		Limit:      limit,
		Packages:   items,
	}, nil
}

func (s *Server) getPackage(ctx context.Context, in getPackageIn) (packageDetailResult, error) {
	repo, err := s.resolveRepo(ctx, in.Repository)
	if err != nil {
		return packageDetailResult{}, err
	}

	matches, truncated, err := s.findPackageVersions(ctx, repo, in.Name)
	if err != nil {
		return packageDetailResult{}, s.internalError("get package", err, "repository", repo.Name, "package", in.Name)
	}

	if len(matches) == 0 {
		return packageDetailResult{}, errPackageNotFound
	}

	versions := make([]packageVersionDTO, 0, len(matches))
	for _, c := range matches {
		versions = append(versions, packageVersionDTO{
			ID:          c.ID,
			Version:     c.Version,
			Arch:        c.Arch,
			Filename:    c.Filename,
			SHA256:      c.SHA256,
			Size:        c.PackageSize,
			CreatedAt:   formatTime(c.CreatedAt),
			DownloadURL: s.downloadURL(ctx, repo.Name, c.ID),
		})
	}

	return packageDetailResult{
		provenance: newProvenance(),
		Repository: repo.Name,
		Format:     matches[0].Format,
		Name:       in.Name,
		Versions:   versions,
		Truncated:  truncated,
	}, nil
}

// getPackageDependents lists the package versions whose poms declare a direct
// dependency on in.Package, in the Maven repositories the caller may read, as GET
// /api/v1/repositories/{name}/packages/{id}/dependents does.
func (s *Server) getPackageDependents(ctx context.Context, in packageDependentsIn) (packageDependentsResult, error) {
	repo, err := s.resolveRepo(ctx, in.Repository)
	if err != nil {
		return packageDependentsResult{}, err
	}

	if repo.Format != "maven" {
		return packageDependentsResult{}, errNotMaven
	}

	page := clampInt(in.Page, 1, 1, maxPage)
	limit := clampInt(in.Limit, defaultDependentsLimit, 1, maxDependentsLimit)

	readable, err := s.wholeReadableRepos(ctx, "maven")
	if err != nil {
		return packageDependentsResult{}, s.internalError("list readable repositories", err)
	}

	// One more than a page tells whether another follows.
	rows, err := s.db.ListPackageDependents(ctx, models.PackageDependentsOptions{
		Readable: readable, Name: in.Package, Version: in.Version, Limit: limit + 1, Offset: (page - 1) * limit,
	})
	if err != nil {
		return packageDependentsResult{}, s.internalError("get package dependents", err, "repository", repo.Name, "package", in.Package)
	}

	incomplete, err := s.db.CountIncompletePackageDependencySources(ctx, readable)
	if err != nil {
		return packageDependentsResult{}, s.internalError("count incomplete poms", err, "repository", repo.Name)
	}

	hasMore := len(rows) > limit
	rows = rows[:min(len(rows), limit)]

	out := packageDependentsResult{
		provenance: newProvenance(), Repository: repo.Name, Package: in.Package, Version: in.Version,
		Page: page, Limit: limit, HasMore: hasMore, IncompleteSources: incomplete, Dependents: make([]packageDependentDTO, len(rows)),
	}

	for i, d := range rows {
		out.Dependents[i] = packageDependentDTO{
			ID:              d.ID,
			Repository:      d.Repository,
			Name:            d.Name,
			Version:         d.Version,
			DeclaredVersion: d.DeclaredVersion,
			Resolved:        d.ResolvedVersion != "",
			Scope:           d.Scope,
			Optional:        d.Optional,
		}
	}

	return out, nil
}

// wholeReadableRepos returns the ids of every repository of the format the
// caller may read in full.
func (s *Server) wholeReadableRepos(ctx context.Context, format string) ([]string, error) {
	ids := []string{}

	if s.wholeRead == nil {
		return ids, nil
	}

	canRead, err := s.wholeRead(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // logged by the caller with context
	}

	for page := 1; ; page++ {
		batch, err := s.db.ListRepositories(ctx, page, repoScanBatch, format)
		if err != nil {
			return nil, err //nolint:wrapcheck // logged by the caller with context
		}

		for _, r := range batch {
			if r == nil {
				continue
			}

			if ok, rerr := canRead(r); rerr == nil && ok {
				ids = append(ids, r.ID)
			}
		}

		if len(batch) < repoScanBatch {
			return ids, nil
		}
	}
}

// findPackageVersions scans the repository listing for components named name, in
// any spelling the format reads as the same package (api.HostedNameKey).
// The listing has no name filter, so the scan is bounded; truncated reports
// that a bound was hit and results may be incomplete.
func (s *Server) findPackageVersions(ctx context.Context, repo *models.Repository, name string) ([]*models.Component, bool, error) {
	var matches []*models.Component

	key := api.HostedNameKey(repo.Format, name)

	for page := 1; page <= maxGetPackageScanPages; page++ {
		components, total, err := s.db.ListComponentsByRepo(ctx, repo.ID, "", page, getPackageScanPage)
		if err != nil {
			return nil, false, err //nolint:wrapcheck // logged by the caller with context
		}

		for _, c := range components {
			if api.HostedNameKey(repo.Format, c.Name) != key {
				continue
			}

			if len(matches) >= maxPackageVersions {
				return matches, true, nil
			}

			matches = append(matches, c)
		}

		if len(components) == 0 || page*getPackageScanPage >= total {
			return matches, false, nil
		}
	}

	return matches, true, nil
}

// origin is the server origin the caller reached: BASE_URL when the operator
// set one, else the one publicurl derived from the HTTP request the tool call
// arrived in (the stateless Streamable HTTP transport hands the handler the
// request's own context). Empty when neither exists, which yields relative
// download paths.
func (s *Server) origin(ctx context.Context) string {
	return publicurl.FromContext(ctx, s.baseURL)
}

// downloadURL builds the REST download URL of a package; absolute when an
// origin is known.
func (s *Server) downloadURL(ctx context.Context, repoName, id string) string {
	return s.origin(ctx) + "/api/v1/repositories/" + url.PathEscape(repoName) + "/packages/" + url.PathEscape(id) + "/download"
}

func (s *Server) getVulnerabilities(ctx context.Context, in vulnerabilitiesIn) (vulnerabilitiesResult, error) {
	// Same gate as REST GET /api/v1/repositories/{name}/vuln/scans.
	repo, err := s.securityRepo(ctx, in.Repository)
	if err != nil {
		return vulnerabilitiesResult{}, err
	}

	scans, err := s.db.ListVulnScanResults(ctx, repo.ID, false)
	if err != nil {
		return vulnerabilitiesResult{}, s.internalError("list vuln scans", err, "repository", repo.Name)
	}

	res, err := summarizeVulns(ctx, s.exploit, repo.Name, in.Package, in.Version, scans)
	if err != nil {
		return vulnerabilitiesResult{}, s.internalError("annotate vulnerabilities", err, "repository", repo.Name)
	}

	res.provenance = newProvenance()

	return res, nil
}

// summarizeVulns aggregates scan results matching the optional package and
// version filters into severity counts and a capped, priority-then-severity
// ordered list of findings, each with its KEV/EPSS annotation (one feed read
// for all of them). Scanner error text is never included.
func summarizeVulns(
	ctx context.Context, enricher *exploit.Enricher, repoName, pkg, version string, scans []*models.VulnScanResult,
) (vulnerabilitiesResult, error) {
	res := vulnerabilitiesResult{
		Repository:    repoName,
		PackageFilter: pkg,
		VersionFilter: version,
		Findings:      []findingDTO{},
	}

	var (
		matched []*models.VulnScanResult
		lists   [][]models.Vulnerability
	)

	for _, scan := range scans {
		if scan == nil || (pkg != "" && scan.PackageName != pkg) || (version != "" && scan.PackageVersion != version) {
			continue
		}

		switch scan.ScanStatus {
		case "completed":
			res.ScannedPackages++
		case "pending", "scanning":
			res.PendingScans++
		case "failed", "partial":
			// A partial scan lacks the findings of the scanners that failed, so
			// it is not a clean "no vulnerabilities" result; its own findings
			// are still counted below.
			res.FailedScans++
		}

		if len(scan.Vulnerabilities) > 0 {
			res.VulnerablePackages++
		}

		matched = append(matched, scan)
		lists = append(lists, scan.Vulnerabilities)
	}

	annotated, err := enricher.Annotate(ctx, lists...)
	if err != nil {
		return res, err //nolint:wrapcheck // the caller wraps it
	}

	var findings []findingDTO

	for i, scan := range matched {
		for _, v := range annotated[i] {
			res.Totals.add(v.Severity)
			findings = append(findings, toFindingDTO(scan, v))
		}
	}

	slices.SortStableFunc(findings, func(a, b findingDTO) int {
		if c := cmp.Compare(exploitTier(b), exploitTier(a)); c != 0 {
			return c
		}

		if c := cmp.Compare(severityRank(b.Severity), severityRank(a.Severity)); c != 0 {
			return c
		}

		return cmp.Compare(b.CVSS, a.CVSS)
	})

	res.KEVCount, res.MaxEPSS, res.Priority = exploitSummary(findings)

	if len(findings) > maxFindings {
		findings = findings[:maxFindings]
		res.FindingsTruncated = true
	}

	if findings != nil {
		res.Findings = findings
	}

	return res, nil
}

// exploitTier orders findings above their severity: 2 in the KEV catalog, 1
// with an EPSS score at the threshold, else 0.
func exploitTier(f findingDTO) int {
	switch f.Priority {
	case exploit.PriorityKEV:
		return 2
	case exploit.PriorityEPSS:
		return 1
	default:
		return 0
	}
}

// exploitSummary aggregates the annotations of findings: how many are in KEV,
// the highest EPSS score, and the highest priority.
func exploitSummary(findings []findingDTO) (int, *float64, string) {
	kev := 0

	var maxEPSS *float64

	top := exploit.PriorityNone

	for i := range findings {
		f := &findings[i]
		if f.KEV {
			kev++
		}

		if f.EPSS != nil && (maxEPSS == nil || *f.EPSS > *maxEPSS) {
			maxEPSS = f.EPSS
		}

		if f.Priority.Rank() > top.Rank() {
			top = f.Priority
		}
	}

	return kev, maxEPSS, string(top)
}

func (c *severityCounts) add(severity string) {
	switch strings.ToUpper(severity) {
	case "CRITICAL":
		c.Critical++
	case "HIGH":
		c.High++
	case "MEDIUM", "MODERATE":
		c.Medium++
	case "LOW":
		c.Low++
	default:
		c.Unknown++
	}
}

func severityRank(severity string) int {
	switch strings.ToUpper(severity) {
	case "CRITICAL":
		return 4
	case "HIGH":
		return 3
	case "MEDIUM", "MODERATE":
		return 2
	case "LOW":
		return 1
	default:
		return 0
	}
}

func toFindingDTO(scan *models.VulnScanResult, ev exploit.Vulnerability) findingDTO {
	v := ev.Vulnerability
	refs := v.References
	if len(refs) > maxFindingRefs {
		refs = refs[:maxFindingRefs]
	}

	if refs == nil {
		refs = []string{}
	}

	summary := truncateText(v.Summary, maxFindingSummary)

	return findingDTO{
		PackageName:    scan.PackageName,
		PackageVersion: scan.PackageVersion,
		ID:             v.ID,
		Severity:       strings.ToUpper(v.Severity),
		CVSS:           v.CVSS,
		Summary:        summary,
		FixedIn:        v.FixedIn,
		References:     refs,
		Annotation:     ev.Annotation,
	}
}

func (s *Server) clientSetup(ctx context.Context, in clientSetupIn) (clientSetupResult, error) {
	repo, err := s.resolveRepo(ctx, in.Repository)
	if err != nil {
		return clientSetupResult{}, err
	}

	origin := s.origin(ctx)

	return clientSetupResult{
		Repository: repo.Name,
		Format:     repo.Format,
		BaseURL:    clientsetup.RepoBaseURL(repo.Format, origin, repo.Name),
		Clients:    clientsetup.Snippets(repo.Format, origin, repo.Name, repo.RepoType),
	}, nil
}
