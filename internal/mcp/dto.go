// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !nomcp

package mcp

import (
	"time"

	"github.com/openartifact/openartifact/internal/api"
	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/clientsetup"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/exploit"
	"github.com/openartifact/openartifact/internal/sbom"
)

// Every tool result is built from the explicit snake_case DTOs below. Never
// marshal a database model directly: models carry secrets (upstream
// credentials) and have no JSON tags.

type repositoryListResult struct {
	provenance

	Total        int                            `json:"total"`
	Page         int                            `json:"page"`
	Limit        int                            `json:"limit"`
	Repositories []responses.RepositoryResponse `json:"repositories"`
}

// packageDTO mirrors the package item of GET /api/v1/repositories/{name}/packages.
type packageDTO struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Version   string `json:"version"`
	Format    string `json:"format"`
	Arch      string `json:"arch"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	Filename  string `json:"filename"`
	CreatedAt string `json:"created_at"`
}

func toPackageDTO(c *models.Component) packageDTO {
	return packageDTO{
		ID:        c.ID,
		Name:      c.Name,
		Version:   c.Version,
		Format:    c.Format,
		Arch:      c.Arch,
		Size:      c.PackageSize,
		SHA256:    c.SHA256,
		Filename:  c.Filename,
		CreatedAt: formatTime(c.CreatedAt),
	}
}

type packageListResult struct {
	provenance

	Repository string       `json:"repository"`
	Total      int          `json:"total"`
	Page       int          `json:"page"`
	Limit      int          `json:"limit"`
	Packages   []packageDTO `json:"packages"`
}

type packageDependentDTO struct {
	ID              string `json:"id"`
	Repository      string `json:"repository"`
	Name            string `json:"name"`
	Version         string `json:"version"`
	DeclaredVersion string `json:"declared_version"`
	// Resolved is false when the declaration names no one exact version.
	Resolved bool   `json:"resolved"`
	Scope    string `json:"scope"`
	Optional bool   `json:"optional"`
}

type packageDependentsResult struct {
	provenance

	Repository string `json:"repository"`
	Package    string `json:"package"`
	Version    string `json:"version"`
	Page       int    `json:"page"`
	Limit      int    `json:"limit"`
	HasMore    bool   `json:"has_more"`
	// IncompleteSources counts the poms of the repository read incompletely
	// (malformed, or past a limit); when it is not zero the list may miss dependents.
	IncompleteSources int                   `json:"incomplete_sources"`
	Dependents        []packageDependentDTO `json:"dependents"`
}

type searchHit struct {
	Repository string     `json:"repository"`
	Package    packageDTO `json:"package"`
}

type searchResult struct {
	provenance

	Query   string      `json:"query"`
	Results []searchHit `json:"results"`
	Count   int         `json:"count"`
}

type packageVersionDTO struct {
	ID          string `json:"id"`
	Version     string `json:"version"`
	Arch        string `json:"arch"`
	Filename    string `json:"filename"`
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
	CreatedAt   string `json:"created_at"`
	DownloadURL string `json:"download_url"`
}

type packageDetailResult struct {
	provenance

	Repository string              `json:"repository"`
	Format     string              `json:"format"`
	Name       string              `json:"name"`
	Versions   []packageVersionDTO `json:"versions"`
	// Truncated is set when the version list or the repository scan hit its
	// cap, so the list may be incomplete.
	Truncated bool `json:"truncated"`
}

type severityCounts struct {
	Critical int `json:"critical"`
	High     int `json:"high"`
	Medium   int `json:"medium"`
	Low      int `json:"low"`
	Unknown  int `json:"unknown"`
}

type findingDTO struct {
	// Annotation is what the CISA KEV and FIRST EPSS feeds say about the
	// vulnerability, plus its derived priority (kev, epss, or the severity).
	exploit.Annotation

	PackageName    string   `json:"package_name"`
	PackageVersion string   `json:"package_version"`
	ID             string   `json:"id"`
	Severity       string   `json:"severity"`
	CVSS           float64  `json:"cvss"`
	Summary        string   `json:"summary"`
	FixedIn        string   `json:"fixed_in"`
	References     []string `json:"references"`
}

type vulnerabilitiesResult struct {
	provenance

	Repository         string         `json:"repository"`
	PackageFilter      string         `json:"package_filter,omitempty"`
	VersionFilter      string         `json:"version_filter,omitempty"`
	ScannedPackages    int            `json:"scanned_packages"`
	VulnerablePackages int            `json:"vulnerable_packages"`
	PendingScans       int            `json:"pending_scans"`
	FailedScans        int            `json:"failed_scans"`
	Totals             severityCounts `json:"totals"`
	Findings           []findingDTO   `json:"findings"`
	FindingsTruncated  bool           `json:"findings_truncated"`
	// KEVCount counts the matching vulnerabilities in the CISA KEV catalog,
	// MaxEPSS is the highest EPSS score among them (null when none is scored)
	// and Priority the highest priority: kev, epss, or the worst severity.
	KEVCount int      `json:"kev_count"`
	MaxEPSS  *float64 `json:"max_epss"`
	Priority string   `json:"priority"`
}

type clientSetupResult struct {
	Repository string                `json:"repository"`
	Format     string                `json:"format"`
	BaseURL    string                `json:"base_url"`
	Clients    []clientsetup.Snippet `json:"clients"`
}

// analysisDTO deliberately omits error_message (may echo provider errors) and
// token accounting.
type analysisDTO struct {
	ID                    string   `json:"id"`
	RepositoryID          string   `json:"repository_id"`
	ArtifactID            string   `json:"artifact_id"`
	ArtifactFormat        string   `json:"artifact_format"`
	ArtifactName          string   `json:"artifact_name"`
	ArtifactVersion       string   `json:"artifact_version"`
	Summary               string   `json:"summary"`
	Tags                  []string `json:"tags"`
	LicenseStatus         string   `json:"license_status"`
	LicenseName           string   `json:"license_name"`
	SecurityNotes         string   `json:"security_notes"`
	QuarantineRecommended bool     `json:"quarantine_recommended"`
	Status                string   `json:"status"`
	ModelUsed             string   `json:"model_used"`
	CreatedAt             string   `json:"created_at"`
	UpdatedAt             string   `json:"updated_at"`
}

func toAnalysisDTO(a *models.AIAnalysis) analysisDTO {
	tags := a.Tags
	if tags == nil {
		tags = []string{}
	}

	return analysisDTO{
		ID:                    a.ID,
		RepositoryID:          a.RepositoryID,
		ArtifactID:            a.ArtifactID,
		ArtifactFormat:        a.ArtifactFormat,
		ArtifactName:          a.ArtifactName,
		ArtifactVersion:       a.ArtifactVersion,
		Summary:               truncateText(a.Summary, maxUntrustedText),
		Tags:                  tags,
		LicenseStatus:         a.LicenseStatus,
		LicenseName:           a.LicenseName,
		SecurityNotes:         truncateText(a.SecurityNotes, maxUntrustedText),
		QuarantineRecommended: a.QuarantineRecommended,
		Status:                a.Status,
		ModelUsed:             a.ModelUsed,
		CreatedAt:             formatTime(a.CreatedAt),
		UpdatedAt:             formatTime(a.UpdatedAt),
	}
}

type analysisListResult struct {
	provenance

	Analyses []analysisDTO `json:"analyses"`
	Total    int           `json:"total"`
	Limit    int           `json:"limit"`
	Offset   int           `json:"offset"`
}

// analysisResult is one analysis with the untrusted-content marker.
type analysisResult struct {
	provenance
	analysisDTO
}

// repositoryResult is one repository with the untrusted-content marker.
type repositoryResult struct {
	provenance
	responses.RepositoryResponse

	// Members are the member repositories of a group in serving order; nil (left
	// out) for other repository types.
	Members *[]groupMember `json:"members,omitempty"`
}

// groupMember is one member of a group repository: one the caller can read.
type groupMember struct {
	Name     string `json:"name"`
	Format   string `json:"format"`
	RepoType string `json:"repo_type"`
	Priority int    `json:"priority"`
}

type queuedResult struct {
	Status     string `json:"status"`
	ArtifactID string `json:"artifact_id"`
	Message    string `json:"message"`
}

func formatTime(t time.Time) string { return t.Format(time.RFC3339Nano) }

// toRepositoryDTO is the REST repository shape minus the upstream location and
// account: an MCP client has no need for them and they can name internal hosts.
func toRepositoryDTO(r *models.Repository) responses.RepositoryResponse {
	resp := api.RepositoryToResponse(r)
	resp.UpstreamURL = ""
	resp.UpstreamURLs = nil
	resp.UpstreamUsername = ""
	resp.UpstreamKeyURLs = nil
	resp.UpstreamProxyURL = ""
	resp.UpstreamProxyUsername = ""

	return resp
}

// availabilityResult is the answer of the availability endpoint for one package
// version. Reason details quote curation rule reasons written by repository
// admins, so the result is marked untrusted.
type availabilityResult struct {
	provenance

	responses.AvailabilityResponse

	Repository string `json:"repository"`
	Package    string `json:"package"`
	Version    string `json:"version"`
}

// dependenciesResult is the check_dependencies answer.
type dependenciesResult struct {
	provenance

	responses.AvailabilityBatchResponse
}

// heldBackResult is the held-back-versions answer for one proxy package.
type heldBackResult struct {
	provenance

	Repository string `json:"repository"`
	Package    string `json:"package"`
	// Supported is false when the format cannot list versions or the upstream
	// metadata of the package is not cached yet: Versions is then empty.
	Supported bool                        `json:"supported"`
	Versions  []responses.HeldBackVersion `json:"versions"`
	// Truncated is set when more versions are held back than Versions lists.
	Truncated bool `json:"truncated"`
}

// proxyVersionsResult is the proxy-versions answer for one proxy package.
type proxyVersionsResult struct {
	provenance

	Repository string `json:"repository"`
	Package    string `json:"package"`
	Supported  bool   `json:"supported"`
	// CacheKnown is false when the format's cache keys name no version: Cached
	// is then false for every version.
	CacheKnown bool `json:"cache_known"`
	// TotalVersions counts the versions the upstream metadata names; Versions
	// lists the newest of them, at most maxUpstreamVersions.
	TotalVersions int                      `json:"total_versions"`
	Versions      []responses.ProxyVersion `json:"versions"`
	Truncated     bool                     `json:"truncated"`
}

// licenseResult is the license scan result of one artifact. The scan error
// text of the REST shape is left out: it can echo file paths and parser
// messages.
type licenseResult struct {
	provenance

	responses.LicenseScanResultResponse

	Repository string `json:"repository"`
}

// sbomResult is one stored SBOM of an artifact with the packages it names.
type sbomResult struct {
	provenance

	Repository  string `json:"repository"`
	ArtifactID  string `json:"artifact_id"`
	ReportID    string `json:"report_id"`
	Format      string `json:"format"`
	SpecVersion string `json:"spec_version"`
	GeneratedAt string `json:"generated_at"`
	// ComponentCount is the number of components the report recorded when it
	// was generated; Components lists at most Limit of them, in document order.
	ComponentCount int              `json:"component_count"`
	Components     []sbom.Component `json:"components"`
	Truncated      bool             `json:"truncated"`
	// AvailableFormats are the formats the artifact has a stored SBOM in; pass
	// one as format to read another.
	AvailableFormats []string `json:"available_formats"`
}

// activityResult is one page of the activity feed of a repository. Messages
// name packages, users and rule reasons written by third parties, so the result
// is marked untrusted.
type activityResult struct {
	provenance

	responses.ActivityPage

	Repository string `json:"repository"`
}
