// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package responses

// RepositorySecurity is the security state of a repository, from its artifacts'
// latest scans. Counts are raw: VEX statements do not suppress any.
type RepositorySecurity struct {
	Critical int64 `json:"critical"`
	High     int64 `json:"high"`
	Medium   int64 `json:"medium"`
	Low      int64 `json:"low"`
	Secrets  int64 `json:"secrets"`
	// LicenseViolations is the number of artifacts whose license scan is
	// quarantined; the server stores no other license violation count.
	LicenseViolations int64 `json:"license_violations"`
	// ScannedAt is the latest completed scan; absent when never scanned.
	ScannedAt *string `json:"scanned_at,omitempty"`
}

// RepositoryQuota is a repository's storage use against its quota.
type RepositoryQuota struct {
	// LimitBytes is the size quota; absent when unlimited.
	LimitBytes *int64 `json:"limit_bytes,omitempty"`
	UsedBytes  int64  `json:"used_bytes"`
}

// RepositoryStats are the catalog figures of a repository in the list.
type RepositoryStats struct {
	// PackageCount is the number of distinct package names.
	PackageCount int64 `json:"package_count"`
	// SizeBytes is the stored size, the proxy cache included; the quota does not
	// count the cache.
	SizeBytes int64 `json:"size_bytes"`
	// LastPublishedAt is the newest package; absent for an empty repository.
	LastPublishedAt *string            `json:"last_published_at,omitempty"`
	Security        RepositorySecurity `json:"security"`
	Quota           RepositoryQuota    `json:"quota"`
}

// PackageSecurity is the vulnerability count of a package row by severity.
type PackageSecurity struct {
	Critical int64 `json:"critical"`
	High     int64 `json:"high"`
	Medium   int64 `json:"medium"`
	Low      int64 `json:"low"`
}

// PackageResponse is one file of a repository's package listing.
type PackageResponse struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Version   string          `json:"version"`
	Format    string          `json:"format"`
	Arch      string          `json:"arch"`
	Size      int64           `json:"size"`
	SHA256    string          `json:"sha256"`
	Filename  string          `json:"filename"`
	CreatedAt string          `json:"created_at"`
	Security  PackageSecurity `json:"security"`
	// Flagged: a critical or high vulnerability, a secret finding or a
	// quarantined scan result.
	Flagged bool `json:"flagged"`
	// ScannedAt is the latest completed scan; absent when never scanned.
	ScannedAt *string `json:"scanned_at,omitempty"`
}

// PackageListResponse is a page of PackageResponse.
type PackageListResponse struct {
	// Total is the number of matching files; absent on a request that carries a
	// cursor, which does not count.
	Total *int `json:"total,omitempty"`
	// TotalExact is false when Total is a lower bound (the count stops at a
	// ceiling on a huge repository): show it as "N+". Absent with Total.
	TotalExact *bool `json:"total_exact,omitempty"`
	Page       int   `json:"page"`
	Limit      int   `json:"limit"`
	// HasMore: the listing continues after this page.
	HasMore bool `json:"has_more"`
	// NextCursor, set whenever HasMore is true on the newest-first listing,
	// is the cursor query parameter that fetches the next page.
	NextCursor string            `json:"next_cursor,omitempty"`
	Packages   []PackageResponse `json:"packages"`
}

// PackageGroupResponse is one package (repository, format, name) across its
// versions: the rollup of GET /api/v1/repositories/{name}/packages?group=package.
type PackageGroupResponse struct {
	Name          string `json:"name"`
	Format        string `json:"format"`
	LatestVersion string `json:"latest_version"`
	VersionCount  int    `json:"version_count"`
	// SizeBytes is the size of the latest version, all its files summed.
	SizeBytes int64 `json:"size_bytes"`
	// UpdatedAt is the latest modification of any version.
	UpdatedAt string `json:"updated_at"`
	// Security sums the latest version's files.
	Security PackageSecurity `json:"security"`
	Flagged  bool            `json:"flagged"`
	// ScannedAt is the latest completed scan of the latest version; absent when never scanned.
	ScannedAt *string `json:"scanned_at,omitempty"`
}

// PackageGroupListResponse is a page of PackageGroupResponse.
type PackageGroupListResponse struct {
	Total    int                    `json:"total"`
	Page     int                    `json:"page"`
	Limit    int                    `json:"limit"`
	Packages []PackageGroupResponse `json:"packages"`
}

// ProxyPackageResponse is one package in the cache of a proxy repository: the
// cached files of one name, version, architecture and distribution.
type ProxyPackageResponse struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	// Arch is empty when the format, or the file, names none.
	Arch string `json:"arch"`
	// Distro is the distribution release, such as "debian-12"; empty when unknown.
	Distro string `json:"distro"`
	// Path is the cached file, the largest one when there are several.
	Path      string `json:"path"`
	FileCount int    `json:"file_count"`
	// SizeBytes sums the files.
	SizeBytes int64 `json:"size_bytes"`
	// CachedAt is when the newest file was first cached.
	CachedAt         string          `json:"cached_at"`
	LastDownloadedAt *string         `json:"last_downloaded_at,omitempty"`
	Security         PackageSecurity `json:"security"`
	Secrets          int64           `json:"secrets"`
	Quarantined      bool            `json:"quarantined"`
	Flagged          bool            `json:"flagged"`
	// ScannedAt is the latest completed scan of a file; absent when never scanned.
	ScannedAt *string `json:"scanned_at,omitempty"`
}

// ProxyPackageListResponse is a page of ProxyPackageResponse.
type ProxyPackageListResponse struct {
	// Supported is false when the cached files of the format name no packages.
	Supported bool `json:"supported"`
	// Truncated is true when the cache holds more files than were read.
	Truncated bool `json:"truncated"`
	Total     int  `json:"total"`
	Page      int  `json:"page"`
	Limit     int  `json:"limit"`
	// Archs and Distros are the values the packages of the cache have, unfiltered.
	Archs    []string               `json:"archs"`
	Distros  []string               `json:"distros"`
	Packages []ProxyPackageResponse `json:"packages"`
}

// RecentPackageResponse is a recently published package version.
type RecentPackageResponse struct {
	Repository string `json:"repository"`
	Format     string `json:"format"`
	Name       string `json:"name"`
	Version    string `json:"version"`
	CreatedAt  string `json:"created_at"`
	// CreatedByName is the publisher. The server does not record who published
	// a package, so it is never set.
	CreatedByName string `json:"created_by_name,omitempty"`
}

// RecentPackagesResponse is the list of recent package versions.
type RecentPackagesResponse struct {
	Packages []RecentPackageResponse `json:"packages"`
}

// PackageFileResponse is one file of a package version.
type PackageFileResponse struct {
	DownloadCount *int64 `json:"download_count,omitempty"`
	ID            string `json:"id"`
	Filename      string `json:"filename"`
	Arch          string `json:"arch"`
	Size          int64  `json:"size"`
	SHA256        string `json:"sha256"`
}

// PackageDependencyResponse is one declared dependency of a package version.
type PackageDependencyResponse struct {
	Name string `json:"name"`
	// Version is the version requirement as the format writes it.
	Version string `json:"version,omitempty"`
	// Kind is the role: runtime, dev, peer, optional, build, ... as the format names it.
	Kind string `json:"kind,omitempty"`
}

// PackageMetadataEntry is one format-specific field of a package version.
type PackageMetadataEntry struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// PackageDetailResponse is one package version with the metadata its format
// stores: GET /api/v1/repositories/{name}/packages/{id}.
type PackageDetailResponse struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Format      string `json:"format"`
	Arch        string `json:"arch"`
	Filename    string `json:"filename"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	MD5         string `json:"md5,omitempty"`
	SHA1        string `json:"sha1,omitempty"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
	Summary     string `json:"summary,omitempty"`
	Description string `json:"description,omitempty"`
	License     string `json:"license,omitempty"`
	Homepage    string `json:"homepage,omitempty"`
	// Metadata is the format-specific fields, ordered by key.
	Metadata []PackageMetadataEntry `json:"metadata"`
	// Dependencies are the declared dependencies, for the formats that store them.
	Dependencies []PackageDependencyResponse `json:"dependencies"`
	// Files are all the files of this version (one per architecture,
	// classifier or distribution), this one included.
	Files []PackageFileResponse `json:"files"`
	// DownloadCount is the downloads of all files of this version, present only
	// where downloads are counted.
	DownloadCount *int64 `json:"download_count,omitempty"`
	// LastDownloadedAt is the latest counted download of any file of this
	// version; absent while none was counted.
	LastDownloadedAt *string `json:"last_downloaded_at,omitempty"`
	// VersionCount and LatestVersion describe the package this version belongs to.
	VersionCount  int    `json:"version_count"`
	LatestVersion string `json:"latest_version"`
	// CacheOrigin says who caused the proxy to cache this file. Present only for
	// a cached file of a proxy repository, and only for a caller who administers
	// the repository: it carries user names and client addresses.
	CacheOrigin *ProxyCacheOriginResponse `json:"cache_origin,omitempty"`
	// CacheVersion names the package version of a cached proxy file, when its
	// cache keys name versions. Present only for repository administrators.
	CacheVersion *CacheVersionResponse `json:"cache_version,omitempty"`
}

// ProxyCacheOriginResponse is who caused a proxy repository to fetch a file
// from its upstream, and when it was last served.
type ProxyCacheOriginResponse struct {
	// CachedAt is when the cache entry was created.
	CachedAt string `json:"cached_at"`
	// FilledAt is when the first fill happened; null when the file was cached
	// before the origin was recorded (the origin fields are then empty too).
	FilledAt *string `json:"filled_at"`
	// ActorType is user, token, anonymous or system (no request: a worker); null
	// when the origin was not recorded.
	ActorType *string `json:"actor_type"`
	// Username is the user, or the owner of the token; empty when anonymous.
	Username string `json:"username"`
	// TokenID is the id of the token that made the request, when ActorType is token.
	TokenID string `json:"token_id"`
	// ClientIP is the address of the client (X-Forwarded-For counts only from a
	// trusted proxy). UserAgent is its User-Agent header, truncated.
	ClientIP  string `json:"client_ip"`
	UserAgent string `json:"user_agent"`
	// LastDownloadedAt is when the cached file was last served, to within the
	// refresh window of an hour; null when never recorded.
	LastDownloadedAt *string `json:"last_downloaded_at"`
}

// PackageDependentResponse is one package version whose pom declares a
// dependency on the package asked about.
type PackageDependentResponse struct {
	// ID is the listing row id of the dependent (GET .../packages/{id}).
	ID string `json:"id"`
	// Repository is the repository holding the dependent's pom, and
	// RepositoryType its type (hosted or proxy).
	Repository     string `json:"repository"`
	RepositoryType string `json:"repository_type"`
	// Name and Version are the "group:artifact" and version of the dependent.
	Name    string `json:"name"`
	Version string `json:"version"`
	// DeclaredVersion is the version or range the dependent declares for the
	// dependency, taken from a parent or imported BOM when those are stored; empty
	// when none is known.
	DeclaredVersion string `json:"declared_version"`
	// Resolved is false when the declaration names no one exact version (a range,
	// LATEST or RELEASE, a parent or BOM that is not stored): it may or may not
	// select the version asked for.
	Resolved bool `json:"resolved"`
	// Scope is the Maven scope of the declaration (compile, runtime, test, ...).
	Scope string `json:"scope"`
	// Optional dependencies, like test and provided ones, are not passed on to
	// the dependents of the dependent.
	Optional bool `json:"optional"`
	// Path is, in a proxy repository, the upstream path of the cached pom: the
	// name its package page is addressed by. Absent in a
	// hosted repository, where the package page is addressed by Name and Version.
	Path string `json:"path,omitempty"`
}

// PackageDependentsResponse lists who declares a dependency on a package, read
// from the poms stored and cached in the Maven repositories the caller may read:
// GET /api/v1/repositories/{name}/packages/{id}/dependents. It is what the poms
// declare, not a resolved build tree: version mediation, exclusions and ranges
// are not applied.
type PackageDependentsResponse struct {
	// Package is the "group:artifact" the dependents declare.
	Package string `json:"package"`
	// Version is the declared-version filter of the request; empty lists the
	// dependents of every version.
	Version    string                     `json:"version"`
	Dependents []PackageDependentResponse `json:"dependents"`
	Page       int                        `json:"page"`
	Limit      int                        `json:"limit"`
	// HasMore is set when another page follows.
	HasMore bool `json:"has_more"`
	// Paths, asked for with paths=true, are chains of declarations from a hosted
	// package (first) down to a direct dependent of the package (last), one
	// shortest chain per hosted package version.
	Paths [][]PackageDependentResponse `json:"paths,omitempty"`
	// PathsTruncated is set when a bound on depth, size or number of paths was
	// hit and paths may be missing.
	PathsTruncated bool `json:"paths_truncated,omitempty"`
	// IncompleteSources counts the poms of those repositories that could not be read
	// completely (malformed, or past a limit on references or dependencies):
	// when it is not zero the list may miss dependents. It does not count the
	// poms not read yet.
	IncompleteSources int `json:"incomplete_sources"`
}
