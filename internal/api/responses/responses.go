// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package responses provides typed response structs for all API handler endpoints.
// They avoid ad-hoc map[string]interface{} payloads in the API handlers.
package responses

// UserResponse represents a user in API responses.
type UserResponse struct {
	ID                 string  `json:"id"`
	Username           string  `json:"username"`
	Email              *string `json:"email"`
	FullName           *string `json:"full_name"`
	Disabled           bool    `json:"disabled"`
	MustChangePassword bool    `json:"must_change_password"`
	LastLoginAt        *string `json:"last_login_at"`
	CreatedAt          string  `json:"created_at"`
	UpdatedAt          string  `json:"updated_at"`
}

// UserMeResponse extends UserResponse with admin status and groups (for /auth/me).
type UserMeResponse struct {
	ID                 string   `json:"id"`
	Username           string   `json:"username"`
	Email              *string  `json:"email"`
	FullName           *string  `json:"full_name"`
	Disabled           bool     `json:"disabled"`
	MustChangePassword bool     `json:"must_change_password"`
	IsAdmin            bool     `json:"is_admin"`
	Groups             []string `json:"groups"`
	// Projects are the caller's project roles (global admins are implicit
	// owners everywhere and are not listed unless they hold a role).
	Projects    []ProjectRoleResponse `json:"projects"`
	LastLoginAt *string               `json:"last_login_at"`
	CreatedAt   string                `json:"created_at"`
	UpdatedAt   string                `json:"updated_at"`
}

// GroupResponse represents a group in API responses.
type GroupResponse struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description *string `json:"description"`
	CreatedAt   string  `json:"created_at"`
	UpdatedAt   string  `json:"updated_at"`
}

// TokenResponse represents an API token in responses.
type TokenResponse struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Kind       string   `json:"kind"`
	Scopes     []string `json:"scopes"`
	ExpiresAt  *string  `json:"expires_at"`
	LastUsedAt *string  `json:"last_used_at"`
	CreatedAt  string   `json:"created_at"`
}

// TokenCreateResponse includes the clear-text token on creation.
type TokenCreateResponse struct {
	TokenResponse

	Token string `json:"token"`
}

// AdminTokenResponse extends TokenResponse with user_id for admin views.
type AdminTokenResponse struct {
	TokenResponse

	UserID string `json:"user_id"`
	// Project, ProjectRole and CreatedBy are set for project tokens (CreatedBy
	// is the minting user's name); null for personal tokens.
	Project     *string `json:"project"`
	ProjectRole *string `json:"project_role"`
	CreatedBy   *string `json:"created_by"`
}

// RepositoryResponse represents a repository in API responses.
type RepositoryResponse struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Format      string  `json:"format"`
	Description *string `json:"description"`
	Public      bool    `json:"public"`
	RepoType    string  `json:"repo_type"`
	// Project is the name of the project that owns the repository. Its
	// members get access to the repository (see docs/security/rbac.md).
	Project   string `json:"project,omitempty"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`

	// Permissions is the caller's effective repository-scoped permissions. It
	// is only set by the single-repository GET, so the UI can show the controls
	// the API would accept (the trash tab needs delete, emptying it manage).
	Permissions *RepositoryPermissions `json:"permissions,omitempty"`

	// Stats is the repository's catalog figures. It is only set by the
	// repository list.
	Stats *RepositoryStats `json:"stats,omitempty"`

	// PresignDownloads overrides the global storage.presignDownloads setting:
	// null inherits it, true redirects blob downloads to presigned URLs, false
	// always streams through the server.
	PresignDownloads *bool `json:"presign_downloads"`

	// TrashRetentionDays is how long deleted items stay restorable; null means
	// the server default, 0 deletes immediately. ImmutableReleases forbids
	// deleting or overwriting released versions (an admin can force).
	TrashRetentionDays *int `json:"trash_retention_days"`
	// TrashRetentionEffectiveDays is the retention a delete applies: the
	// repository's own value or else the server default; 0 means no trash.
	TrashRetentionEffectiveDays *int `json:"trash_retention_effective_days,omitempty"`
	ImmutableReleases           bool `json:"immutable_releases"`

	// MergeProxyVersions (groups only): false means hosted members win a
	// package name and proxy members' versions of it are hidden; true merges
	// every member's versions.
	MergeProxyVersions bool `json:"merge_proxy_versions"`
	// LoginChallenge (groups only): an anonymous request that would get 404 gets
	// 401 when a member is not readable anonymously.
	LoginChallenge bool `json:"login_challenge"`
	// MemberRepos (groups only) lists the member repositories by name in
	// priority order (first hit wins). It is present, possibly empty, only for a
	// caller who may manage the group's membership; absent means unknown.
	MemberRepos []string `json:"member_repos,omitzero"`
	// DeployTarget (groups only) is the hosted member a write sent to the group
	// is served by; absent when the group has none (writes are refused).
	DeployTarget string `json:"deploy_target,omitempty"`
	// SignPackages (hosted rpm only): uploads are signed with the active GPG key.
	SignPackages bool `json:"sign_packages"`
	// HonourQuayExpiry (hosted docker only): images with quay.expires-after are deleted when due.
	HonourQuayExpiry bool `json:"honour_quay_expiry"`
	// AllowFullUnpublish (hosted npm only): versions of any age can be unpublished.
	AllowFullUnpublish bool `json:"allow_full_unpublish"`
	// RetainCachedFiles (raw proxy only): cached files are never refetched, dropped or evicted.
	RetainCachedFiles bool `json:"retain_cached_files"`
	// CacheMaxAgeDays and CacheMaxIdleDays (proxy only): cached files are
	// deleted this many days after the fill, or after that long without a
	// download; null is off.
	CacheMaxAgeDays  *int `json:"cache_max_age_days"`
	CacheMaxIdleDays *int `json:"cache_max_idle_days"`
	// SkipMetadataOnlyFindings (proxy only): no vulnerability finding for a package version whose cache holds only metadata files.
	SkipMetadataOnlyFindings bool `json:"skip_metadata_only_findings"`
	// NPMAuditUpstream (npm proxy only): "npm audit" is forwarded to the upstream while the OSV mirror has no npm data.
	NPMAuditUpstream bool `json:"npm_audit_upstream"`
	// Federated: the repository replicates with peer instances (hosted only).
	Federated bool `json:"federated"`

	// Proxy repositories only. The upstream password is never returned.
	UpstreamURL string `json:"upstream_url,omitempty"`
	// UpstreamURLs (raw only) replaces UpstreamURL: the upstream origins, picked
	// by the first path segment.
	UpstreamURLs     []string `json:"upstream_urls,omitempty"`
	UpstreamUsername string   `json:"upstream_username,omitempty"`
	// UpstreamPasswordSet says a password is stored for the upstream. The
	// password itself is write-only: no response ever carries it.
	UpstreamPasswordSet bool `json:"upstream_password_set,omitempty"`
	// UpstreamKeyURLs (deb only) is where the upstream publishes its signing keys,
	// served together as public.key.
	UpstreamKeyURLs []string `json:"upstream_key_urls,omitempty"`
	// UpstreamProxyMode is how upstream requests reach the network: inherit
	// (the global settings), direct, proxy (the process-wide HTTP(S)_PROXY) or
	// custom (the proxy below). The proxy password is write-only too.
	UpstreamProxyMode        string `json:"upstream_proxy_mode,omitempty"`
	UpstreamProxyURL         string `json:"upstream_proxy_url,omitempty"`
	UpstreamProxyUsername    string `json:"upstream_proxy_username,omitempty"`
	UpstreamProxyPasswordSet bool   `json:"upstream_proxy_password_set,omitempty"`
	CacheTTLSeconds          *int   `json:"cache_ttl_seconds,omitempty"`
	NegativeCacheTTLSeconds  *int   `json:"negative_cache_ttl_seconds,omitempty"`
	MaxStaleSeconds          *int   `json:"max_stale_seconds,omitempty"`
	MinAgeHours              *int   `json:"min_age_hours,omitempty"`
	// CurationMode: "off", "denylist" or "allowlist" (see CurationRuleResponse).
	CurationMode *string `json:"curation_mode,omitempty"`
}

// RepositoryPermissions reports which actions the calling principal may perform on one repository.
type RepositoryPermissions struct {
	Write  bool `json:"write"`
	Delete bool `json:"delete"`
	Manage bool `json:"manage"`
	// Admin: the caller may configure and delete the repository and run its
	// cleanup policies, quota and trash: a global admin, or a maintainer or
	// owner of its project (a repository-scoped manage target does not count).
	Admin bool `json:"admin"`
}

// PackageItem represents a package in list responses.
type PackageItem struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Version   string  `json:"version"`
	Format    string  `json:"format"`
	Arch      *string `json:"arch,omitempty"`
	Size      *int64  `json:"size,omitempty"`
	Filename  *string `json:"filename,omitempty"`
	CreatedAt string  `json:"created_at"`
}

// PermissionTargetResponse represents a permission target in API responses.
type PermissionTargetResponse struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	RepositoryFilter string   `json:"repository_filter"`
	PathPattern      string   `json:"path_pattern"`
	Actions          []string `json:"actions"`
	CreatedAt        string   `json:"created_at"`
	UpdatedAt        string   `json:"updated_at"`
}

// StorageBackendResponse represents a storage backend in API responses.
type StorageBackendResponse struct {
	ID            string         `json:"id"`
	Name          string         `json:"name"`
	Kind          string         `json:"kind"`
	Config        map[string]any `json:"config"`
	Status        string         `json:"status"`
	StatusMessage *string        `json:"status_message"`
	LastCheckedAt *string        `json:"last_checked_at"`
	CreatedAt     string         `json:"created_at"`
	UpdatedAt     string         `json:"updated_at"`
	// Usage is what the backend holds. Present on the list and get endpoints.
	Usage *StorageBackendUsage `json:"usage,omitempty"`
	// PendingDeletion is what is queued for deferred deletion from this backend.
	PendingDeletion *StorageBackendUsage `json:"pending_deletion,omitempty"`
}

// StoragePrimaryResponse is the primary blob store the server is configured
// with (storage.* settings). It is read-only and holds no credentials.
type StoragePrimaryResponse struct {
	// Name is the reserved name "primary", usable in the /admin/storage/{name} paths.
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Source is always "config": the store is set by the server configuration.
	Source string `json:"source"`
	// Location is where the blobs live (path, endpoint, bucket, region, ...); never a credential.
	Location      map[string]string `json:"location"`
	Status        string            `json:"status"`
	StatusMessage *string           `json:"status_message"`
	LastCheckedAt *string           `json:"last_checked_at"`
	// Usage is the blobs placed on the primary store (those not moved to a tier).
	Usage *StorageBackendUsage `json:"usage,omitempty"`
	// PendingDeletion is the primary store's share of the deferred deletion queue:
	// copies of deleted blobs (the "every copy" entries and the primary copies of
	// tier moves) not removed yet. It is not part of Usage.
	PendingDeletion *StorageBackendUsage `json:"pending_deletion,omitempty"`
}

// StorageBackendUsage is a blob count and byte total: what is placed on one
// backend (usage) or waits for deferred deletion (pending_deletion).
type StorageBackendUsage struct {
	BlobCount int64 `json:"blob_count"`
	SizeBytes int64 `json:"size_bytes"`
}

// SSOProviderResponse represents an SSO provider in API responses.
type SSOProviderResponse struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"`
	Kind        string `json:"kind"`
	DisplayName string `json:"display_name"`
	// Icon is the key an admin chose; empty means automatic.
	Icon string `json:"icon"`
	// ResolvedIcon is the icon the login page shows: Icon when set, else the
	// one derived from the provider configuration.
	ResolvedIcon string `json:"resolved_icon"`
	// CallbackURL is the redirect URI (OIDC) or assertion consumer service URL
	// (SAML) to register with the identity provider.
	CallbackURL        string            `json:"callback_url"`
	Enabled            bool              `json:"enabled"`
	OIDCConfig         map[string]any    `json:"oidc_config,omitempty"`
	SAMLConfig         map[string]any    `json:"saml_config,omitempty"`
	ClaimMapping       map[string]any    `json:"claim_mapping,omitempty"`
	GroupMapping       map[string]string `json:"group_mapping,omitempty"`
	PermissionMapping  map[string]string `json:"permission_mapping,omitempty"`
	AutoProvisionUsers bool              `json:"auto_provision_users"`
	LinkByEmail        bool              `json:"link_by_email"`
	CreatedAt          string            `json:"created_at"`
	UpdatedAt          string            `json:"updated_at"`
}

// ProjectResponse represents a project in API responses.
type ProjectResponse struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	DisplayName *string `json:"display_name"`
	Description *string `json:"description"`
	OwnerID     *string `json:"owner_id"`
	// Slug is the URL-safe unique identifier derived from the name.
	Slug string `json:"slug"`
	// AllowedFormats limits the formats of self-service repositories; null
	// allows every format.
	AllowedFormats   []string `json:"allowed_formats"`
	AllowedRepoTypes []string `json:"allowed_repo_types"`
	RepoNamePrefix   string   `json:"repo_name_prefix"`
	AllowPublicRepos bool     `json:"allow_public_repos"`
	MaxRepositories  int      `json:"max_repositories"`
	TokenMaxTTLDays  int      `json:"token_max_ttl_days"`
	CreatedAt        string   `json:"created_at"`
	UpdatedAt        string   `json:"updated_at"`
	// MyRole is the caller's effective role in the project (viewer, developer,
	// maintainer or owner); a global admin who holds no role is an implicit owner.
	MyRole string `json:"my_role"`
	// RepositoryCount is the number of live (not trashed) repositories.
	RepositoryCount int `json:"repository_count"`
	// IsSystem marks the built-in system project ("unassigned"): it grants
	// nothing and cannot be deleted.
	IsSystem bool `json:"is_system"`
}

// ProjectListItem is one project of GET /api/v1/projects: the project with
// its member count, usage and quota.
type ProjectListItem struct {
	ProjectResponse

	// MemberCount is the number of direct members (group grants not counted).
	MemberCount int               `json:"member_count"`
	Usage       ProjectListUsage  `json:"usage"`
	Quota       *ProjectListQuota `json:"quota,omitempty"`
}

// ProjectListUsage is the stored size across the project's repositories:
// SizeBytes is the metered size, the one the quota applies to, CacheSizeBytes
// the size of the proxy caches, which no quota counts.
type ProjectListUsage struct {
	SizeBytes      int64 `json:"size_bytes"`
	CacheSizeBytes int64 `json:"cache_size_bytes"`
}

// ProjectListQuota is the project's size ceiling; the object is omitted when
// the project has no size limit.
type ProjectListQuota struct {
	LimitBytes int64 `json:"limit_bytes"`
}

// ProjectMemberResponse represents a project member in API responses.
type ProjectMemberResponse struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	UserID    string `json:"user_id"`
	Username  string `json:"username"`
	Role      string `json:"role"`
	CreatedAt string `json:"created_at"`
}

// ProjectRoleResponse is one project role of the caller (GET /api/v1/auth/me).
type ProjectRoleResponse struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

// ProjectGroupResponse represents a group attached to a project.
type ProjectGroupResponse struct {
	ProjectID string `json:"project_id"`
	GroupID   string `json:"group_id"`
	GroupName string `json:"group_name"`
	Role      string `json:"role"`
	CreatedAt string `json:"created_at"`
}

// BackupJobResponse represents a backup job in API responses.
type BackupJobResponse struct {
	ID           string  `json:"id"`
	Status       string  `json:"status"`
	Type         string  `json:"type"`
	SizeBytes    int64   `json:"size_bytes"`
	CreatedAt    string  `json:"created_at"`
	UpdatedAt    string  `json:"updated_at"`
	ErrorMessage *string `json:"error_message"`
	StartedAt    *string `json:"started_at"`
	CompletedAt  *string `json:"completed_at"`
}

// CleanupPolicyResponse represents a cleanup policy in API responses.
type CleanupPolicyResponse struct {
	ID string `json:"id"`
	// RepositoryID is empty for a project default policy, which carries ProjectID.
	RepositoryID            string  `json:"repo_id,omitempty"`
	ProjectID               string  `json:"project_id,omitempty"`
	Name                    string  `json:"name"`
	Enabled                 bool    `json:"enabled"`
	KeepLastN               *int    `json:"keep_last_n"`
	KeepSinceDays           *int    `json:"keep_since_days"`
	KeepDownloadedSinceDays *int    `json:"keep_downloaded_since_days"`
	NamePattern             *string `json:"name_pattern"`
	ScheduleCron            *string `json:"schedule_cron"`
	CreatedAt               string  `json:"created_at"`
	UpdatedAt               string  `json:"updated_at"`
	LastRunAt               *string `json:"last_run_at"`
	LastRunDeleted          *int    `json:"last_run_deleted"`
	LastRunError            *string `json:"last_run_error"`
}

// StorageQuotaResponse represents a storage quota in API responses.
type StorageQuotaResponse struct {
	ID                   string `json:"id"`
	RepositoryID         string `json:"repo_id"`
	MaxSizeBytes         int64  `json:"max_size_bytes"`
	MaxArtifactCount     int    `json:"max_artifact_count"`
	WarnThresholdPercent int    `json:"warn_threshold_percent"`
	CurrentSizeBytes     int64  `json:"current_size_bytes"`
	CurrentArtifactCount int    `json:"current_artifact_count"`
	UsagePercent         int    `json:"usage_percent"`
	IsExceeded           bool   `json:"is_exceeded"`
	CreatedAt            string `json:"created_at"`
	UpdatedAt            string `json:"updated_at"`
}

// QuotaLine is a quota next to its live usage. Limits are omitted when
// unlimited.
type QuotaLine struct {
	LimitBytes *int64 `json:"limit_bytes,omitempty"`
	UsedBytes  int64  `json:"used_bytes"`
	// SoftLimitBytes is the usage at which the warning threshold is crossed
	// (LimitBytes times WarnThresholdPercent), set with LimitBytes.
	SoftLimitBytes       *int64 `json:"soft_limit_bytes,omitempty"`
	WarnThresholdPercent int    `json:"warn_threshold_percent"`
	MaxArtifactCount     *int64 `json:"max_artifact_count,omitempty"`
	ArtifactCount        int64  `json:"artifact_count"`
	// UsagePercent is UsedBytes of LimitBytes (0 when unlimited); Exceeded is
	// true once the size or the artifact count limit is reached.
	UsagePercent int  `json:"usage_percent"`
	Exceeded     bool `json:"exceeded"`
}

// RepositoryUsageResponse is GET /api/v1/repositories/{name}/usage.
type RepositoryUsageResponse struct {
	PackageCount    int64     `json:"package_count"`
	VersionCount    int64     `json:"version_count"`
	SizeBytes       int64     `json:"size_bytes"`
	LastPublishedAt *string   `json:"last_published_at,omitempty"`
	Quota           QuotaLine `json:"quota"`
}

// QuotaOverviewItem is one repository or project of GET /api/v1/admin/quotas.
type QuotaOverviewItem struct {
	QuotaLine

	// Scope is "repository" or "project".
	Scope string `json:"scope"`
	Name  string `json:"name"`
	// Project is the project owning a repository (omitted for a project line
	// and for a repository without one).
	Project string `json:"project,omitempty"`
}

// QuotaOverviewList is GET /api/v1/admin/quotas.
type QuotaOverviewList struct {
	Quotas []QuotaOverviewItem `json:"quotas"`
	Total  int                 `json:"total"`
	Page   int                 `json:"page"`
	Limit  int                 `json:"limit"`
}

// ProjectQuotaResponse is a project's storage ceiling and its live usage (the
// sum of its repositories' counters). Limits of 0 mean unlimited.
type ProjectQuotaResponse struct {
	Project              string `json:"project"`
	MaxSizeBytes         int64  `json:"max_size_bytes"`
	MaxArtifactCount     int64  `json:"max_artifact_count"`
	WarnThresholdPercent int    `json:"warn_threshold_percent"`
	CurrentSizeBytes     int64  `json:"current_size_bytes"`
	CurrentArtifactCount int64  `json:"current_artifact_count"`
	UsagePercent         int    `json:"usage_percent"`
	// Enforced is true when a limit is set, i.e. uploads must fit the project ceiling.
	Enforced  bool   `json:"enforced"`
	UpdatedAt string `json:"updated_at"`
}

// ProjectRepoUsageResponse is one repository's line in a project usage report.
type ProjectRepoUsageResponse struct {
	Name                 string `json:"name"`
	Format               string `json:"format"`
	RepoType             string `json:"repo_type"`
	SizeBytes            int64  `json:"size_bytes"`
	ArtifactCount        int64  `json:"artifact_count"`
	MaxSizeBytes         int64  `json:"max_size_bytes"`
	MaxArtifactCount     int64  `json:"max_artifact_count"`
	WarnThresholdPercent int    `json:"warn_threshold_percent"`
	// QuotaEnforced is false for repositories whose bytes are not metered
	// (proxy and group repositories hold no uploaded packages).
	QuotaEnforced bool `json:"quota_enforced"`
}

// ProjectUsageResponse is GET /api/v1/projects/{project}/usage.
type ProjectUsageResponse struct {
	Project string `json:"project"`
	// SizeBytes is the metered size, the one the quota applies to.
	SizeBytes int64 `json:"size_bytes"`
	// CacheSizeBytes is the size of the proxy caches, which no quota counts.
	CacheSizeBytes int64                      `json:"cache_size_bytes"`
	ArtifactCount  int64                      `json:"artifact_count"`
	Quota          ProjectQuotaResponse       `json:"quota"`
	Repositories   []ProjectRepoUsageResponse `json:"repositories"`
}

// VulnScanResultResponse represents a vulnerability scan result.
type VulnScanResultResponse struct {
	ID             string `json:"id"`
	RepositoryID   string `json:"repo_id"`
	ArtifactID     string `json:"artifact_id"`
	PackageName    string `json:"package_name"`
	PackageVersion string `json:"package_version"`
	Ecosystem      string `json:"ecosystem"`
	Scanner        string `json:"scanner"`
	ScanStatus     string `json:"scan_status"`
	// Vulnerabilities is left out of a list that was not asked for the findings.
	Vulnerabilities any     `json:"vulnerabilities,omitempty"`
	VulnCount       int     `json:"vuln_count"`
	CriticalCount   int     `json:"critical_count"`
	HighCount       int     `json:"high_count"`
	MediumCount     int     `json:"medium_count"`
	LowCount        int     `json:"low_count"`
	Quarantined     bool    `json:"quarantined"`
	CreatedAt       string  `json:"created_at"`
	UpdatedAt       string  `json:"updated_at"`
	ScannedAt       *string `json:"scanned_at"`
	// ScanError is a sanitized summary of the failing scanners; it never holds
	// raw scanner output or error text.
	ScanError *string `json:"scan_error"`
	// FailedScanners lists the scanners that produced no result (scan_status
	// "failed" or "partial").
	FailedScanners []string `json:"failed_scanners"`
	// KEVCount is the number of findings whose CVE is in the CISA KEV catalog.
	KEVCount int `json:"kev_count"`
	// MaxEPSS is the highest EPSS score among the findings; null when none is scored.
	MaxEPSS *float64 `json:"max_epss"`
	// Priority is the scan's priority: kev, epss, or its worst severity (critical
	// ... low, none).
	Priority string `json:"priority"`
	// MetadataOnly is true when the scanned package version is cached by a proxy
	// as metadata files only (a Maven .pom), without the artifact itself.
	MetadataOnly bool `json:"metadata_only"`
	// CacheOrigin says who caused the proxy to cache the scanned file. Present
	// only on a single scan of a proxy repository, and only when the cache entry
	// still exists.
	CacheOrigin *ProxyCacheOriginResponse `json:"cache_origin,omitempty"`
}

// VulnScannerResponse reports whether one vulnerability scanner can run on the
// server. Fixed, client-safe text only: no paths, versions or scanner output.
type VulnScannerResponse struct {
	// Name is osv, trivy or grype.
	Name string `json:"name"`
	// Available is false when the scanner binary cannot be started.
	Available bool `json:"available"`
	// Ready is true when a scan with this scanner can run now (available and,
	// for trivy and grype, a vulnerability database is present).
	Ready bool `json:"ready"`
	// DBState is ready, updating, failed or missing for trivy and grype when
	// the binary is available; null otherwise.
	DBState *string `json:"db_state"`
	// DBUpdatedAt is when the vulnerability database was last refreshed; null
	// when there is none or the time is unknown.
	DBUpdatedAt *string `json:"db_updated_at"`
	// InstallState is installing, ready or failed for a scanner whose install
	// mode is auto and whose binary comes from the installer; null otherwise.
	InstallState *string `json:"install_state"`
	// Code is scanner_unavailable, scanner_installing, scanner_install_failed,
	// scanner_install_noexec or scanner_db_unavailable when the scanner is not
	// ready, else null.
	Code *string `json:"code"`
	// Message says what the operator must do when the scanner is not ready.
	Message *string `json:"message"`
	// DocsURL links the installation guide when the scanner is not ready.
	DocsURL *string `json:"docs_url"`
}

// OSVMirrorEcosystemResponse is the state of one ecosystem of the local OSV mirror.
type OSVMirrorEcosystemResponse struct {
	// Ecosystem is the OSV ecosystem name, e.g. npm or crates.io.
	Ecosystem string `json:"ecosystem"`
	// Populated is true once an import completed: only then does the osv
	// scanner match against the mirror instead of the online API.
	Populated bool `json:"populated"`
	// Advisories counts the advisories that affect the ecosystem.
	Advisories int `json:"advisories"`
	// HighWater is the newest advisory modification imported.
	HighWater *string `json:"high_water"`
	// LastCheckedAt is when the export was last requested; LastImportedAt when
	// new data was last applied.
	LastCheckedAt  *string `json:"last_checked_at"`
	LastImportedAt *string `json:"last_imported_at"`
	// LastImportSeconds and LastRematchSeconds are the durations of the last
	// import and of the last re-match against the stored packages.
	LastImportSeconds  float64 `json:"last_import_seconds"`
	LastRematchSeconds float64 `json:"last_rematch_seconds"`
	// LastError is the failure of the last import, null when it succeeded.
	LastError *string `json:"last_error"`
	// RematchPending is true while changed advisories are not yet matched.
	RematchPending bool `json:"rematch_pending"`
}

// OSVAttributionResponse names the source and license of the advisory data.
type OSVAttributionResponse struct {
	Source  string `json:"source"`
	License string `json:"license"`
	URL     string `json:"url"`
}

// OSVMirrorStatusResponse reports the local OSV mirror.
type OSVMirrorStatusResponse struct {
	// Enabled is false when osvMirror is off: the osv scanner then uses the online API.
	Enabled bool `json:"enabled"`
	// SourceURL is the configured export location, without credentials.
	SourceURL string `json:"source_url"`
	// IntervalSeconds is the import schedule.
	IntervalSeconds int                          `json:"interval_seconds"`
	Ecosystems      []OSVMirrorEcosystemResponse `json:"ecosystems"`
	Attribution     OSVAttributionResponse       `json:"attribution"`
}

// SecretScanResultResponse represents a secret scan result.
type SecretScanResultResponse struct {
	ID           string  `json:"id"`
	RepositoryID string  `json:"repo_id"`
	ArtifactID   string  `json:"artifact_id"`
	ScanStatus   string  `json:"scan_status"`
	Findings     any     `json:"findings"`
	FindingCount int     `json:"finding_count"`
	Quarantined  bool    `json:"quarantined"`
	CreatedAt    string  `json:"created_at"`
	UpdatedAt    string  `json:"updated_at"`
	ScannedAt    *string `json:"scanned_at"`
	ScanError    *string `json:"scan_error"`
}

// SBOMReportResponse represents an SBOM report in API responses.
type SBOMReportResponse struct {
	ID             string `json:"id"`
	RepositoryID   string `json:"repo_id"`
	ArtifactID     string `json:"artifact_id"`
	Format         string `json:"format"`
	SpecVersion    string `json:"spec_version"`
	ContentType    string `json:"content_type"`
	ComponentCount int    `json:"component_count"`
	GeneratedAt    string `json:"generated_at"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
	SBOMData       any    `json:"sbom_data,omitempty"`
}

// VEXStatementResponse is an admin VEX decision in API responses.
type VEXStatementResponse struct {
	ID              string `json:"id"`
	ArtifactID      string `json:"artifact_id"`
	VulnID          string `json:"vuln_id"`
	Status          string `json:"status"`
	Justification   string `json:"justification"`
	ImpactStatement string `json:"impact_statement"`
	ActionStatement string `json:"action_statement"`
	// SourceKind is local (an operator decision), csaf (a vendor VEX feed) or
	// peer (a federated peer); SourceName names the feed or peer and SourceRef
	// is the CSAF document URL or the peer base URL.
	SourceKind string `json:"source_kind"`
	SourceName string `json:"source_name"`
	SourceRef  string `json:"source_ref"`
	CreatedBy  string `json:"created_by"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
}

// VEXFeedResponse is a vendor CSAF VEX feed and its import state.
type VEXFeedResponse struct {
	ID               string  `json:"id"`
	Name             string  `json:"name"`
	URL              string  `json:"url"`
	Enabled          bool    `json:"enabled"`
	RequireSignature bool    `json:"require_signature"`
	PGPKeys          string  `json:"pgp_keys"`
	IntervalHours    int     `json:"interval_hours"`
	CursorAt         *string `json:"cursor_at"`
	LastAttemptAt    *string `json:"last_attempt_at"`
	LastSuccessAt    *string `json:"last_success_at"`
	LastError        string  `json:"last_error"`
	DocumentsTotal   int     `json:"documents_total"`
	RejectedTotal    int     `json:"rejected_total"`
	Statements       int     `json:"statements"`
	Applied          int     `json:"applied"`
	CreatedAt        string  `json:"created_at"`
	UpdatedAt        string  `json:"updated_at"`
}

// VEXSuggestionResponse is a federated peer's VEX decision offered to a
// repository.
type VEXSuggestionResponse struct {
	ID              string  `json:"id"`
	ArtifactID      string  `json:"artifact_id"`
	VulnID          string  `json:"vuln_id"`
	Status          string  `json:"status"`
	Justification   string  `json:"justification"`
	ImpactStatement string  `json:"impact_statement"`
	ActionStatement string  `json:"action_statement"`
	PeerID          string  `json:"peer_id"`
	PeerName        string  `json:"peer_name"`
	PeerBaseURL     string  `json:"peer_base_url"`
	PeerUpdatedAt   *string `json:"peer_updated_at"`
	State           string  `json:"state"`
	DecidedBy       string  `json:"decided_by"`
	DecidedAt       *string `json:"decided_at"`
	LocalStatus     string  `json:"local_status"`
	LocalSourceKind string  `json:"local_source_kind"`
	CreatedAt       string  `json:"created_at"`
	UpdatedAt       string  `json:"updated_at"`
}

// LicenseScanResultResponse represents a license scan result.
type LicenseScanResultResponse struct {
	ID              string   `json:"id"`
	RepositoryID    string   `json:"repo_id"`
	ArtifactID      string   `json:"artifact_id"`
	Licenses        []string `json:"licenses"`
	ScanStatus      string   `json:"scan_status"`
	CreatedAt       string   `json:"created_at"`
	UpdatedAt       string   `json:"updated_at"`
	ScannedAt       *string  `json:"scanned_at"`
	ScanError       *string  `json:"scan_error"`
	SPDXExpressions []string `json:"spdx_expressions"`
	// UnresolvedLicenses are the entries of licenses that are not SPDX
	// expressions: raw text read from the artifact ("BSD", "BSD License"),
	// kept as written and flagged for review.
	UnresolvedLicenses []string `json:"unresolved_licenses"`
	// LicenseSource is "artifact" when the licenses include ones read from the
	// package file, "client_declared" when they only come from what a client
	// declared (license properties).
	LicenseSource string `json:"license_source"`
	// Quarantined: downloads of the artifact answer 403 until it is approved
	// (a blocking license policy matched its licenses).
	Quarantined bool `json:"quarantined"`
	// QuarantineApproved: an admin approved the artifact for these licenses.
	QuarantineApproved bool `json:"quarantine_approved"`
}

// LicensePolicyResponse represents a license policy.
type LicensePolicyResponse struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Description     *string  `json:"description"`
	Action          *string  `json:"action"`
	AllowedLicenses []string `json:"allowed_licenses"`
	DeniedLicenses  []string `json:"denied_licenses"`
	Enabled         bool     `json:"enabled"`
	CreatedAt       string   `json:"created_at"`
	UpdatedAt       string   `json:"updated_at"`
	RepositoryID    *string  `json:"repo_id"`
}

// RepositoryMemberResponse represents a repository member.
type RepositoryMemberResponse struct {
	ID       string `json:"id"`
	Priority int    `json:"priority"`
}

// GPGKeyResponse represents a GPG key in API responses.
type GPGKeyResponse struct {
	Fingerprint string  `json:"fingerprint"`
	UID         *string `json:"uid"`
	CreatedAt   *string `json:"created_at"`
	ExpiresAt   *string `json:"expires_at"`
	IsDefault   *bool   `json:"is_default"`
}

// AuditEntryResponse represents an audit log entry.
type AuditEntryResponse struct {
	ID        string         `json:"id"`
	Timestamp string         `json:"timestamp"`
	Actor     *string        `json:"actor"`
	Action    *string        `json:"action"`
	Target    *string        `json:"target"`
	Result    *string        `json:"result"`
	IP        *string        `json:"ip"`
	Details   map[string]any `json:"details"`
}

// SystemInfoResponse represents system information.
type SystemInfoResponse struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildTime string `json:"build_time"`
	GoVersion string `json:"go_version"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
}

// PaginatedResponse is a generic paginated response envelope.
type PaginatedResponse struct {
	Data    any `json:"data"`
	Page    int `json:"page"`
	PerPage int `json:"per_page"`
	Total   int `json:"total"`
}

// TestResultResponse represents a test connection result.
type TestResultResponse struct {
	OK      bool    `json:"ok"`
	Error   *string `json:"error,omitempty"`
	Message *string `json:"message,omitempty"`
}

// SSOProviderPublicResponse represents a public SSO provider (no secrets).
type SSOProviderPublicResponse struct {
	Slug        string `json:"slug"`
	Kind        string `json:"kind"`
	DisplayName string `json:"display_name"`
	Enabled     bool   `json:"enabled"`
}

// ProjectTokenResponse represents a project token in API responses.
type ProjectTokenResponse struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Project string `json:"project"`
	// Role is viewer or developer.
	Role       string  `json:"role"`
	ExpiresAt  *string `json:"expires_at"`
	LastUsedAt *string `json:"last_used_at"`
	CreatedAt  string  `json:"created_at"`
	// CreatedBy is the ID of the user who minted the token.
	CreatedBy         string `json:"created_by"`
	CreatedByUsername string `json:"created_by_username"`
}

// ProjectTokenCreateResponse includes the clear-text token on creation.
type ProjectTokenCreateResponse struct {
	ProjectTokenResponse

	Token string `json:"token"`
}

// ProjectActivityEntry is one audit event of a project or of a repository it
// owns. It carries no client address: members see what happened, not from where.
type ProjectActivityEntry struct {
	ID           string  `json:"id"`
	Timestamp    string  `json:"timestamp"`
	Action       string  `json:"action"`
	Actor        string  `json:"actor"`
	ActorType    *string `json:"actor_type"`
	Message      string  `json:"message"`
	ResourceType *string `json:"resource_type"`
	ResourceID   *string `json:"resource_id"`
	RepositoryID *string `json:"repository_id"`
}

// UnifiedTokenResponse is one token of GET /api/v1/tokens, whatever its kind:
// personal (type "personal", Owner is the user), project (Project, Role, Owner
// is the creator) or federation (Repository, Project when the repository
// belongs to one). The secret is never returned.
type UnifiedTokenResponse struct {
	ID         string   `json:"id"`
	Type       string   `json:"type"`
	Name       string   `json:"name"`
	Owner      string   `json:"owner"`
	Project    string   `json:"project,omitempty"`
	Repository string   `json:"repository,omitempty"`
	Role       string   `json:"role,omitempty"`
	Scopes     []string `json:"scopes,omitempty"`
	CreatedAt  string   `json:"created_at"`
	ExpiresAt  *string  `json:"expires_at,omitempty"`
	LastUsedAt *string  `json:"last_used_at,omitempty"`
	// Expired is true once ExpiresAt has passed; a token without an expiry never expires.
	Expired bool `json:"expired"`
}

// UnifiedTokenList is GET /api/v1/tokens.
type UnifiedTokenList struct {
	Tokens []UnifiedTokenResponse `json:"tokens"`
	Total  int                    `json:"total"`
	Page   int                    `json:"page"`
	Limit  int                    `json:"limit"`
}

// AuditSubject names what an audit event acted on, resolved server-side so
// clients do not look ids up. Name is null when the subject is gone and the
// event did not record its name.
type AuditSubject struct {
	// Kind is repository, package, project, user, group, token, bundle,
	// permission_target, gpg_key, sso_provider, setting, or the raw
	// resource_type of an event kind without a dedicated one.
	Kind    string  `json:"kind"`
	Name    *string `json:"name"`
	Version string  `json:"version,omitempty"`
	// Repository and Project name the repository and project the event belongs to.
	Repository string `json:"repository,omitempty"`
	Project    string `json:"project,omitempty"`
}

// ActivityEntry is a ProjectActivityEntry with the actor's and the subject's
// names resolved. It is the entry of the project and repository activity feeds.
type ActivityEntry struct {
	ProjectActivityEntry

	// ActorName is the user, token owner or "system" behind the event ("" when unknown).
	ActorName string        `json:"actor_name"`
	Subject   *AuditSubject `json:"subject"`
}

// ActivityPage is GET /api/v1/projects/{project}/activity and
// GET /api/v1/repositories/{name}/activity: keyset paging only, no total.
// NextCursor is empty when HasMore is false.
type ActivityPage struct {
	Data       []ActivityEntry `json:"data"`
	PerPage    int             `json:"per_page"`
	HasMore    bool            `json:"has_more"`
	NextCursor string          `json:"next_cursor,omitempty"`
}

// VulnScanOverviewRowResponse is one scan of the cross-repository overview:
// a VulnScanResultResponse without its findings, with the repository's name
// and format.
type VulnScanOverviewRowResponse struct {
	ID               string  `json:"id"`
	RepositoryID     string  `json:"repo_id"`
	RepositoryName   string  `json:"repository_name"`
	RepositoryFormat string  `json:"repository_format"`
	ArtifactID       string  `json:"artifact_id"`
	PackageName      string  `json:"package_name"`
	PackageVersion   string  `json:"package_version"`
	Ecosystem        string  `json:"ecosystem"`
	Scanner          string  `json:"scanner"`
	ScanStatus       string  `json:"scan_status"`
	VulnCount        int     `json:"vuln_count"`
	CriticalCount    int     `json:"critical_count"`
	HighCount        int     `json:"high_count"`
	MediumCount      int     `json:"medium_count"`
	LowCount         int     `json:"low_count"`
	Quarantined      bool    `json:"quarantined"`
	CreatedAt        string  `json:"created_at"`
	UpdatedAt        string  `json:"updated_at"`
	ScannedAt        *string `json:"scanned_at"`
	// ScanError is a sanitized summary of the failing scanners.
	ScanError      *string  `json:"scan_error"`
	FailedScanners []string `json:"failed_scanners"`
	// KEVCount, MaxEPSS and Priority are as in VulnScanResultResponse.
	KEVCount int      `json:"kev_count"`
	MaxEPSS  *float64 `json:"max_epss"`
	Priority string   `json:"priority"`
	// MetadataOnly is as in VulnScanResultResponse.
	MetadataOnly bool `json:"metadata_only"`
}

// VulnGateCriteria echoes the conditions a gate check applied.
type VulnGateCriteria struct {
	KEV         bool     `json:"kev"`
	EPSSMin     *float64 `json:"epss_min"`
	MinPriority string   `json:"min_priority"`
}

// VulnGateFailure is one finding that trips the gate.
type VulnGateFailure struct {
	ID string `json:"id"`
	// CVE is the CVE id the signals were looked up by; empty when the finding has none.
	CVE      string `json:"cve"`
	Priority string `json:"priority"`
	// Reasons names the conditions it meets ("kev", "epss>=0.5", "priority>=high").
	Reasons []string `json:"reasons"`
}

// VulnGateResponse is the verdict of a gate check on one scan: Pass is true
// when the scan completed and no finding meets any condition. A scan that did
// not complete, or a kev/epss_min condition whose feed is not loaded, is not a
// pass: Reason says why.
type VulnGateResponse struct {
	Pass           bool              `json:"pass"`
	Reason         string            `json:"reason,omitempty"`
	ScanStatus     string            `json:"scan_status"`
	FailedScanners []string          `json:"failed_scanners"`
	Criteria       VulnGateCriteria  `json:"criteria"`
	Checked        int               `json:"checked"`
	Failed         []VulnGateFailure `json:"failed"`
	// Checks lists what the gate looked at, one entry per check; Pass is true
	// only when every one passed.
	Checks []GateCheck `json:"checks"`
}

// GateCheck is one check of a gate verdict.
type GateCheck struct {
	// Name is vulnerabilities, license, quarantine or attestations.
	Name string `json:"name"`
	Pass bool   `json:"pass"`
	// Detail is a short client-safe sentence.
	Detail string `json:"detail"`
}

// GateResponse is GET /api/v1/repositories/{name}/gate: the aggregate verdict
// for one image digest.
type GateResponse struct {
	Pass   bool   `json:"pass"`
	Reason string `json:"reason,omitempty"`
	// Digest is the image the verdict is about.
	Digest string      `json:"digest"`
	Checks []GateCheck `json:"checks"`
	// ScanStatus is the status of the latest vulnerability scan of the image,
	// "none" when it has none.
	ScanStatus string `json:"scan_status"`
	// Scan is the id of that scan; empty when there is none.
	Scan string `json:"scan_id,omitempty"`
}

// ExploitFeedResponse is the state of one exploitation-signal feed.
type ExploitFeedResponse struct {
	// Name is kev or epss.
	Name      string `json:"name"`
	SourceURL string `json:"source_url"`
	Version   string `json:"version"`
	// PublishedAt is when the feed says the data was released; null when never loaded.
	PublishedAt *string `json:"published_at"`
	EntryCount  int     `json:"entry_count"`
	// ImportedAt is when the data was last replaced; CheckedAt when the source
	// was last asked.
	ImportedAt *string `json:"imported_at"`
	CheckedAt  *string `json:"checked_at"`
	// LastError is the sanitized reason the last check failed; empty after a success.
	LastError string `json:"last_error"`
}

// ExploitFeedsResponse is GET /api/v1/security/exploit-feeds.
type ExploitFeedsResponse struct {
	Feeds []ExploitFeedResponse `json:"feeds"`
	// EPSSThreshold is the EPSS score from which a finding has priority epss.
	EPSSThreshold float64 `json:"epss_threshold"`
	// Enabled is true when the feeds are loaded into this instance's database.
	Enabled bool `json:"enabled"`
}

// VulnScanExportResponse is one scan of the cross-repository JSON export: the
// scan with its findings and the name of its repository.
type VulnScanExportResponse struct {
	VulnScanResultResponse

	RepositoryName string `json:"repository_name"`
}

// VulnScanOverviewResponse is one keyset page of the overview.
type VulnScanOverviewResponse struct {
	Scans   []VulnScanOverviewRowResponse `json:"scans"`
	HasMore bool                          `json:"has_more"`
	// NextCursor is the opaque cursor of the next page, present when HasMore.
	NextCursor *string `json:"next_cursor,omitempty"`
}

// VulnScanSeverityCounts counts scans by their worst finding: each field is
// the number of scans with at least one finding of that severity or worse.
type VulnScanSeverityCounts struct {
	Critical int `json:"critical"`
	High     int `json:"high"`
	Medium   int `json:"medium"`
	Low      int `json:"low"`
}

// VulnScanSummaryResponse counts the scans of the overview.
type VulnScanSummaryResponse struct {
	Total           int                    `json:"total"`
	Completed       int                    `json:"completed"`
	Partial         int                    `json:"partial"`
	Failed          int                    `json:"failed"`
	Scanning        int                    `json:"scanning"`
	Quarantined     int                    `json:"quarantined"`
	SeverityAtLeast VulnScanSeverityCounts `json:"severity_at_least"`
}

// SecretFindingExport is a secret finding as exported: its type and severity
// only, never the (redacted) value or the text around it.
type SecretFindingExport struct {
	Type        string `json:"type"`
	Description string `json:"description"`
	Severity    string `json:"severity"`
}

// SecretScanExportResponse is a secret scan in the JSON export.
type SecretScanExportResponse struct {
	ID           string                `json:"id"`
	ArtifactID   string                `json:"artifact_id"`
	ScanStatus   string                `json:"scan_status"`
	Findings     []SecretFindingExport `json:"findings"`
	FindingCount int                   `json:"finding_count"`
	Quarantined  bool                  `json:"quarantined"`
	CreatedAt    string                `json:"created_at"`
	ScannedAt    *string               `json:"scanned_at"`
	ScanError    *string               `json:"scan_error"`
}

// AttestationKeyResponse describes the key SBOM and VEX attestations are signed with.
type AttestationKeyResponse struct {
	KeyID        string `json:"key_id"`
	Algorithm    string `json:"algorithm"`
	Source       string `json:"source"`
	PublicKeyPEM string `json:"public_key_pem"`
	PublicKeyURL string `json:"public_key_url"`
}

// DependencyTrackSettingsResponse is the global Dependency-Track configuration.
// The API key is write-only; APIKeySet tells whether one is stored.
type DependencyTrackSettingsResponse struct {
	Enabled        bool   `json:"enabled"`
	BaseURL        string `json:"base_url"`
	APIKeySet      bool   `json:"api_key_set"`
	ProjectName    string `json:"project_name"`
	ProjectVersion string `json:"project_version"`
	AutoPush       bool   `json:"auto_push"`
	PushVEX        bool   `json:"push_vex"`
	ReleasesOnly   bool   `json:"releases_only"`
	NamePattern    string `json:"name_pattern"`
	VersionPattern string `json:"version_pattern"`

	BundlePush          bool     `json:"bundle_push"`
	BundleLatest        bool     `json:"bundle_latest"`
	BundleParentName    string   `json:"bundle_parent_name"`
	BundleParentVersion string   `json:"bundle_parent_version"`
	BundleTags          []string `json:"bundle_tags"`
}

// DependencyTrackOverrideResponse is a repository's override of the global
// configuration: empty strings and null booleans inherit.
type DependencyTrackOverrideResponse struct {
	Enabled        bool   `json:"enabled"`
	BaseURL        string `json:"base_url"`
	APIKeySet      bool   `json:"api_key_set"`
	ProjectName    string `json:"project_name"`
	ProjectVersion string `json:"project_version"`
	AutoPush       *bool  `json:"auto_push"`
	PushVEX        *bool  `json:"push_vex"`
	ReleasesOnly   *bool  `json:"releases_only"`
	NamePattern    string `json:"name_pattern"`
	VersionPattern string `json:"version_pattern"`
}

// DependencyTrackEffectiveResponse is the configuration that applies to a repository.
type DependencyTrackEffectiveResponse struct {
	Enabled        bool   `json:"enabled"`
	Ready          bool   `json:"ready"`
	Source         string `json:"source"`
	BaseURL        string `json:"base_url"`
	APIKeySet      bool   `json:"api_key_set"`
	ProjectName    string `json:"project_name"`
	ProjectVersion string `json:"project_version"`
	AutoPush       bool   `json:"auto_push"`
	PushVEX        bool   `json:"push_vex"`
	ReleasesOnly   bool   `json:"releases_only"`
	NamePattern    string `json:"name_pattern"`
	VersionPattern string `json:"version_pattern"`
}

// DependencyTrackRepositoryResponse is a repository's override and the effective configuration.
type DependencyTrackRepositoryResponse struct {
	Override  *DependencyTrackOverrideResponse `json:"override"`
	Effective DependencyTrackEffectiveResponse `json:"effective"`
}

// DependencyTrackPushResponse is the last push of one artifact.
type DependencyTrackPushResponse struct {
	ArtifactID     string  `json:"artifact_id"`
	State          string  `json:"state"`
	Detail         string  `json:"detail"`
	ProjectUUID    string  `json:"project_uuid"`
	ProjectName    string  `json:"project_name"`
	ProjectVersion string  `json:"project_version"`
	Components     int     `json:"components"`
	VEXStatements  int     `json:"vex_statements"`
	VEXApplied     int     `json:"vex_applied"`
	BOMPushedAt    *string `json:"bom_pushed_at"`
	VEXPushedAt    *string `json:"vex_pushed_at"`
	UpdatedAt      string  `json:"updated_at"`
}

// DependencyTrackTestResponse is the outcome of a connection test.
type DependencyTrackTestResponse struct {
	Version            string   `json:"version"`
	Permissions        []string `json:"permissions"`
	MissingPermissions []string `json:"missing_permissions"`
}

// AttestationAttachSettingsResponse is a repository's referrer-attach switch.
type AttestationAttachSettingsResponse struct {
	Enabled bool `json:"enabled"`
}

// AttestationAttachResponse reports an attestation attached to a docker image
// as an OCI referrer.
type AttestationAttachResponse struct {
	ArtifactID    string `json:"artifact_id"`
	Kind          string `json:"kind"`
	PredicateType string `json:"predicate_type"`
	// Subject is the digest of the image manifest the attestation is attached to.
	Subject string `json:"subject"`
	// ArtifactType is the referrer's OCI artifactType.
	ArtifactType string `json:"artifact_type"`
	// ReferrerDigest is the digest of the referrer manifest.
	ReferrerDigest string `json:"referrer_digest"`
	// Created is false when an identical attestation was already attached.
	Created bool `json:"created"`
	// Replaced is the digest of the earlier attestation this one replaced.
	Replaced string `json:"replaced,omitempty"`
}

// CurationRuleResponse is one curation rule of a proxy repository.
type CurationRuleResponse struct {
	ID string `json:"id"`
	// Action is "block" or "allow".
	Action string `json:"action"`
	// PackagePattern is a glob over the normalized package name; VersionPattern
	// a glob over the version string ("" matches every version).
	PackagePattern string `json:"package_pattern"`
	VersionPattern string `json:"version_pattern"`
	Reason         string `json:"reason"`
	CreatedBy      string `json:"created_by"`
	CreatedAt      string `json:"created_at"`
}

// CurationRulesResponse is the list answer of the curation rules endpoint.
type CurationRulesResponse struct {
	Rules []CurationRuleResponse `json:"rules"`
}

// AvailabilityReason is one reason a package version is not available.
type AvailabilityReason struct {
	// Source is "min_age", "curation", "quarantine", "license_policy" or
	// "repository_blocked"; the batch answer adds "not_found" and "unknown".
	Source string `json:"source"`
	Detail string `json:"detail"`
	// Until is when a minimum-age hold ends (RFC 3339).
	Until string `json:"until,omitempty"`
	// RuleID is the curation rule that blocks the version; absent for a
	// version the allowlist does not list.
	RuleID string `json:"rule_id,omitempty"`
}

// AvailabilityResponse explains whether a package version can be fetched from a
// repository.
type AvailabilityResponse struct {
	Available bool                 `json:"available"`
	Reasons   []AvailabilityReason `json:"reasons"`
	// PublishedAt is the publish time the upstream states (RFC 3339), when known.
	PublishedAt string `json:"published_at,omitempty"`
	// MinAge is "off" (no minimum age), "checked" or "unknown" (the repository
	// has a minimum age but the publish time is not known, so the version cannot
	// be held back).
	MinAge string `json:"min_age"`
}

// AvailabilityQuery is one package version of a batch availability request.
type AvailabilityQuery struct {
	Package string `json:"package"`
	Version string `json:"version"`
}

// AvailabilityBatchRequest is the body of POST /api/v1/repositories/{name}/availability.
type AvailabilityBatchRequest struct {
	Packages []AvailabilityQuery `json:"packages"`
	// Vulnerabilities asks for the advisories of the local OSV mirror that
	// affect each package version.
	Vulnerabilities bool `json:"vulnerabilities,omitempty"`
}

// AvailabilityAdvisory is an advisory of the local OSV mirror that affects a
// package version of a batch.
type AvailabilityAdvisory struct {
	ID string `json:"id"`
	// Aliases are the other ids of the advisory (CVE, GHSA, ...).
	Aliases []string `json:"aliases,omitempty"`
	// Severity is CRITICAL, HIGH, MEDIUM, LOW or UNKNOWN.
	Severity string `json:"severity"`
	Summary  string `json:"summary,omitempty"`
	// FixedIn is the first version that fixes it, when the advisory names one.
	FixedIn string `json:"fixed_in,omitempty"`
}

// AvailabilityBatchResult is the answer for one package version of a batch: the
// fields of the single-version answer plus the version it is about, a status and
// the repository that decided it.
type AvailabilityBatchResult struct {
	AvailabilityResponse

	Package string `json:"package"`
	Version string `json:"version"`
	// Status is "available", "held", "not_found" or "unknown" (a proxy whose
	// cached metadata cannot say whether the version exists, and whose upstream
	// has not answered 404 or 410 for the package: that is not_found).
	Status string `json:"status"`
	// Repository is the repository that decided: the repository asked, or for a
	// group the member that decides (the group itself when no member has the
	// version or the group is blocked).
	Repository string `json:"repository"`
	// Vulnerabilities are the advisories that affect the version, sorted by id;
	// absent when none does or when the response's vulnerabilities is not
	// "checked".
	Vulnerabilities []AvailabilityAdvisory `json:"vulnerabilities,omitempty"`
}

// Values of AvailabilityBatchResponse.Vulnerabilities.
const (
	// VulnerabilitiesChecked: every package version was matched against the
	// local OSV mirror.
	VulnerabilitiesChecked = "checked"
	// VulnerabilitiesUnavailable: the mirror is off, does not cover the
	// repository's format, or has not finished importing its ecosystem, so no
	// result says anything about vulnerabilities.
	VulnerabilitiesUnavailable = "unavailable"
)

// AvailabilityBatchResponse answers a batch availability request: one result
// per requested package version, in request order.
type AvailabilityBatchResponse struct {
	Repository string                    `json:"repository"`
	Results    []AvailabilityBatchResult `json:"results"`
	// Vulnerabilities is VulnerabilitiesChecked or VulnerabilitiesUnavailable
	// when the request asked for vulnerabilities, absent otherwise.
	Vulnerabilities string `json:"vulnerabilities,omitempty"`
}

// UpstreamKeyResponse is the check of the signing keys a deb proxy repository
// serves as public.key (see proxy.KeyStatus for the statuses).
type UpstreamKeyResponse struct {
	Status string `json:"status"`
	// Files are the key files of upstream_key_urls.
	Files []UpstreamKeyFile `json:"files"`
	// Suites are the cached suites whose signatures were checked with the keys.
	Suites []UpstreamKeySuite `json:"suites"`
	// Incomplete is true when there are more cached suites than were checked.
	Incomplete bool `json:"incomplete"`
}

// UpstreamKeyFile is one entry of upstream_key_urls.
type UpstreamKeyFile struct {
	URL    string `json:"url"`
	Status string `json:"status"`
	// Keys is empty when the file has none to read.
	Keys []UpstreamKeyInfo `json:"keys"`
}

// UpstreamKeyInfo is one public key of an upstream.
type UpstreamKeyInfo struct {
	Fingerprint string `json:"fingerprint"`
	UserID      string `json:"user_id,omitempty"`
	// Status is valid, expired or revoked.
	Status string `json:"status"`
	// ExpiresAt is absent for a key that does not expire.
	ExpiresAt string `json:"expires_at,omitempty"`
}

// UpstreamKeySuite is the check of the signatures of one suite.
type UpstreamKeySuite struct {
	Suite string `json:"suite"`
	// Status is valid, mismatch, expired or revoked.
	Status string `json:"status"`
	// SignedBy are the fingerprints of the configured keys that signed the suite.
	SignedBy []string `json:"signed_by,omitempty"`
	// MissingKeys are the signing keys of the suite that are not configured.
	MissingKeys []string `json:"missing_keys,omitempty"`
}

// HeldBackVersion is a version of a proxy package its repository keeps from
// clients, with why.
type HeldBackVersion struct {
	Version string `json:"version"`
	// PublishedAt is the publish time the upstream states (RFC 3339), when known.
	PublishedAt string `json:"published_at,omitempty"`
	// Reasons is never empty; a reason has the shape of an availability reason.
	Reasons []AvailabilityReason `json:"reasons"`
}

// ProxyVersion is a version of a proxy package named by the cached upstream
// metadata, with what the repository's gate says about it.
type ProxyVersion struct {
	Version string `json:"version"`
	// Status is "available" or "held" (the gate keeps it from clients).
	Status string `json:"status"`
	// PublishedAt is the publish time the upstream states (RFC 3339), when known.
	PublishedAt string `json:"published_at,omitempty"`
	// Cached is true when a file of the version is already in the proxy cache.
	Cached bool `json:"cached"`
	// Reasons is empty for an available version; a reason has the shape of an
	// availability reason.
	Reasons []AvailabilityReason `json:"reasons"`
}

// ProxyVersionsResponse lists every version of a proxy package its cached
// upstream metadata names, newest first.
type ProxyVersionsResponse struct {
	// Supported is false when the repository's format cannot list the versions
	// of a package or the metadata is not cached yet; Versions is then empty.
	Supported bool `json:"supported"`
	// CacheKnown is false when the format's cache keys name no versions: Cached
	// is then false for every version.
	CacheKnown bool           `json:"cache_known"`
	Versions   []ProxyVersion `json:"versions"`
}

// HeldBackResponse lists the versions of a proxy package its repository holds
// back, computed from the upstream metadata already cached.
type HeldBackResponse struct {
	// Supported is false when the repository's format cannot list the versions
	// of a package or the metadata is not cached yet; Versions is then empty.
	Supported bool              `json:"supported"`
	Versions  []HeldBackVersion `json:"versions"`
}

// CacheRemovalResponse counts cached files of a proxy repository: those removed,
// or, for a retention dry run, those that would be.
type CacheRemovalResponse struct {
	Files int64 `json:"files"`
	// Bytes is the size of the files. Less storage is freed when other files
	// share their content.
	Bytes int64 `json:"bytes"`
}

// CacheVersionResponse names the package version a cached proxy file belongs to.
type CacheVersionResponse struct {
	Package string `json:"package"`
	Version string `json:"version"`
}

// BundleBOMResponse describes the CycloneDX document attached to a release bundle.
type BundleBOMResponse struct {
	SHA256      string `json:"sha256"`
	SizeBytes   int64  `json:"size_bytes"`
	SpecVersion string `json:"spec_version"`
	Components  int    `json:"components"`
	UploadedBy  string `json:"uploaded_by"`
	UploadedAt  string `json:"uploaded_at"`
}

// BundleDependencyTrackPushResponse is the last push of a release bundle to
// Dependency-Track.
type BundleDependencyTrackPushResponse struct {
	State          string  `json:"state"`
	Detail         string  `json:"detail"`
	ProjectUUID    string  `json:"project_uuid"`
	ProjectName    string  `json:"project_name"`
	ProjectVersion string  `json:"project_version"`
	Components     int     `json:"components"`
	Latest         bool    `json:"latest"`
	BOMPushedAt    *string `json:"bom_pushed_at"`
	UpdatedAt      string  `json:"updated_at"`
}

// BundleDependencyTrackResponse is what Dependency-Track knows of a bundle:
// whether it can be pushed, and its last push (null when never pushed).
type BundleDependencyTrackResponse struct {
	Configured bool                               `json:"configured"`
	Push       *BundleDependencyTrackPushResponse `json:"push"`
}
