// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package models

import "time"

// The upstream forward-proxy modes of a proxy repository (Repository.UpstreamProxyMode).
const (
	UpstreamProxyInherit = "inherit"
	UpstreamProxyDirect  = "direct"
	UpstreamProxyEnv     = "proxy"
	UpstreamProxyCustom  = "custom"
)

type Repository struct {
	ID                 string
	Name               string
	Format             string
	Description        string
	Public             bool
	AllowFullUnpublish bool
	RepoType           string // "hosted", "proxy", "group"
	UpstreamURL        string // proxy only
	// UpstreamURLs (raw proxy only) are the upstream origins of a repository
	// without an UpstreamURL: the first path segment is the host of the one a
	// file is fetched from. Never combined with upstream credentials.
	UpstreamURLs            []string
	UpstreamUsername        string // proxy only
	UpstreamPasswordEnc     string // proxy only — AES-256-GCM encrypted
	CacheTTLSeconds         int    // proxy only, default 3600
	NegativeCacheTTLSeconds int    // proxy only, default 60
	// MaxStaleSeconds is proxy only: how long past expiry a cached copy may be served when the upstream fails; 0 disables,
	// default 604800.
	MaxStaleSeconds int
	// MinAgeHours is proxy only: a version the upstream published less than
	// this many hours ago is hidden from the metadata and refused on download;
	// 0 disables the gate.
	MinAgeHours int
	// RetainCachedFiles (raw proxy only) makes every cached file permanent: it
	// is never revalidated, survives an upstream 404/410 and is not evicted by
	// the proxy cache worker.
	RetainCachedFiles bool
	// CacheMaxAgeDays (proxy only) deletes a cached file this many days after
	// it was first filled; nil is off.
	CacheMaxAgeDays *int
	// CacheMaxIdleDays (proxy only) deletes a cached file not downloaded for
	// this many days; nil is off.
	CacheMaxIdleDays *int
	// SkipMetadataOnlyFindings (proxy only) makes the OSV re-match record no
	// finding for a package version whose cache holds only metadata files (a
	// Maven .pom without the artifact).
	SkipMetadataOnlyFindings bool
	// NPMAuditUpstream (npm proxy only) forwards "npm audit" to the upstream
	// registry while the OSV mirror has no npm data.
	NPMAuditUpstream bool
	// UpstreamKeyURLs (deb proxy only) is where the upstream publishes its
	// OpenPGP signing keys, which the proxy serves together as public.key.
	UpstreamKeyURLs []string
	// UpstreamProxyMode is proxy only: "inherit" (the global settings),
	// "direct", "proxy" (the process-wide HTTP(S)_PROXY) or "custom" (the
	// repository's own forward proxy below).
	UpstreamProxyMode string
	// UpstreamProxyURL, UpstreamProxyUsername and UpstreamProxyPasswordEnc
	// (encrypted) are the custom forward proxy; empty in the other modes.
	UpstreamProxyURL         string
	UpstreamProxyUsername    string
	UpstreamProxyPasswordEnc string
	// CurationMode is proxy only: "off" (default), "denylist" or "allowlist"
	// (internal/curation); the rules live in curation_rules.
	CurationMode string
	Blocked      bool // refuses every request for the repository's content
	ProjectID    *string
	// PresignDownloads overrides storage.presignDownloads for this repository:
	// nil inherits the global setting, true/false force redirect/streaming.
	PresignDownloads *bool
	// TrashRetentionDays is how long deleted items stay restorable; nil uses
	// the server default, 0 deletes immediately (no trash).
	TrashRetentionDays *int
	// ImmutableReleases forbids deleting or overwriting released versions
	// without an admin's force.
	ImmutableReleases bool
	// MergeProxyVersions is a group-only setting. false (the default) makes a
	// hosted member win a package name: proxy members' versions and files of
	// a name any hosted member holds are hidden. true merges all members.
	MergeProxyVersions bool
	// LoginChallenge is a group-only setting: an anonymous request that would
	// get 404 gets 401 when a member is not readable anonymously.
	LoginChallenge bool
	// DeployTargetID and DeployTarget (group only) name the hosted member a
	// write sent to the group is served by (Spec.GroupDeploy formats): the id
	// is the column, DeployTarget the name of a live target, "" when there is
	// none or it is in the trash. Writes through the group are 405 without one.
	DeployTargetID *string
	DeployTarget   string
	// SignPackages (hosted rpm only) signs uploaded RPMs with the active GPG key.
	SignPackages bool
	// HonourQuayExpiry (hosted docker only) deletes manifests once the
	// quay.expires-after deadline they declared at push time has passed.
	HonourQuayExpiry bool
	// Federated marks a hosted repository that replicates with peers
	// (see internal/federation). It is set only by federation.Store.Enable.
	Federated bool
	// DeletedAt/DeletedBy are set while the repository is in the trash. Every
	// lookup except the trash API hides such a repository.
	DeletedAt *time.Time
	DeletedBy string
	CreatedAt time.Time
	UpdatedAt time.Time
}

type RPMRepo struct {
	ID            string
	RepositoryID  string
	BaseArch      string
	MetadataStale bool
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// ComponentBlob locates the downloadable blob behind one row of the
// repository package listing (any format). SHA256 is empty when the row has
// no blob.
type ComponentBlob struct {
	ID        string
	Format    string
	Filename  string // the listing's filename for the row
	Name      string // the listing's package name for the row
	Version   string // the listing's version for the row ("" for raw and proxy-cache rows)
	SHA256    string
	Size      int64
	MediaType string
	// Path and AltID are the other names a quarantine may be recorded under:
	// the stored file's path and version id, or a docker manifest's row id.
	Path    string
	AltID   string
	Release string // rpm release ("" for other rows)
	Epoch   int    // rpm epoch
}

type Component struct {
	ID            string
	RepositoryID  string
	ArtifactID    string
	SHA256        string
	Format        string
	Name          string
	Version       string
	Release       string
	Epoch         int
	Arch          string
	Summary       string
	Description   string
	License       string
	URL           string
	Vendor        string
	Group         string
	Packager      string
	SourceRPM     string
	BuildHost     string
	BuildTime     int64
	PackageSize   int64
	InstalledSize int64
	ArchiveSize   int64
	Filename      string
	// HeaderStart/HeaderEnd are the RPM header byte range (rpm packages only).
	HeaderStart int64
	HeaderEnd   int64
	// RPMExtra is JSON-encoded dependency/file/changelog data (rpm packages only).
	RPMExtra  []byte
	CreatedAt time.Time
	UpdatedAt time.Time
}

// MetadataBlobRef names a generated-metadata blob and its size, remembered
// from the repository_metadata row that is being removed.
type MetadataBlobRef struct {
	SHA256 string
	Size   int64
}

type RepoMetadata struct {
	ID            string
	RepositoryID  string
	Path          string
	BlobSHA256    string
	BlobSize      int64
	LastGenerated time.Time
}

type RepositoryGroupMember struct {
	GroupRepoID  string
	MemberRepoID string
	Priority     int
	CreatedAt    time.Time
}

type ProxyCacheEntry struct {
	ID           string
	RepositoryID string
	CacheKey     string
	BlobKey      string
	ContentType  string
	StatusCode   int
	SizeBytes    int64
	HitCount     int
	LastHitAt    *time.Time
	ExpiresAt    time.Time
	// UpstreamGone: the upstream answered 404 while the file was still cached,
	// so it is not a stale fallback once it expires.
	UpstreamGone bool
	// Upstream is what the entry was fetched from. A write whose Upstream is no
	// longer the repository's is dropped. It is not stored, so it is empty on
	// an entry read back.
	Upstream  ProxyUpstream
	CreatedAt time.Time
	UpdatedAt time.Time
	// Origin is who caused the first fill; the zero value on a new entry means
	// "no request" (a worker), nil on one read from a row cached before the
	// origin was recorded.
	Origin *ProxyCacheOrigin
	// LastDownloadedAt is when the file was last served, as of the throttled
	// refresh (nil: never recorded).
	LastDownloadedAt *time.Time
	// Release is what the file was fetched as, for formats whose file name does
	// not say it; nil when not recorded.
	Release *ProxyRelease
}

// ProxyRelease is the release a cached package file belongs to. Blob is the
// content it was recorded for: it says nothing about any other.
type ProxyRelease struct {
	Blob    string `json:"blob"`
	Name    string `json:"name"`
	Version string `json:"version"`
}

// ProxyUpstream is the upstream of a proxy repository: where it fetches from and
// as whom. The password is the encrypted one, as stored.
type ProxyUpstream struct {
	URL         string // several upstreams: all of them, each ending in a newline
	Username    string
	PasswordEnc string
}

// Actor types of a ProxyCacheOrigin.
const (
	// ProxyActorUser is a signed-in user (session).
	ProxyActorUser = "user"
	// ProxyActorToken is an API or access token.
	ProxyActorToken = "token"
	// ProxyActorAnonymous is a request without credentials.
	ProxyActorAnonymous = "anonymous"
	// ProxyActorSystem is a fill with no request behind it (a worker).
	ProxyActorSystem = "system"
)

// ProxyCacheOrigin is the request that caused the first fill of a proxy cache
// entry: when, by whom, from where.
type ProxyCacheOrigin struct {
	FilledAt  time.Time
	ActorType string
	// Username is the principal's name; empty for anonymous and system fills.
	Username string
	// TokenID is the token id when ActorType is ProxyActorToken.
	TokenID   string
	IP        string
	UserAgent string
}

// ProxyCacheProvenance is the origin of one cached file as the API reports it.
type ProxyCacheProvenance struct {
	// ID is the cache entry id (the artifact id of a proxy finding).
	ID       string
	CacheKey string
	// CachedAt is when the entry was created.
	CachedAt time.Time
	// Origin is nil for a file cached before the origin was recorded.
	Origin           *ProxyCacheOrigin
	LastDownloadedAt *time.Time
}

// RpmPackage represents an RPM package stored on the generic package tables (package_files and rpm_files).
type RpmPackage struct {
	ID            string
	RepositoryID  string
	BlobID        string
	Name          string
	Version       string
	Release       string
	Epoch         int
	Arch          string
	Summary       string
	Description   string
	License       string
	URL           string
	Vendor        string
	GroupName     string
	Packager      string
	SourceRPM     string
	BuildHost     string
	BuildTime     *time.Time
	Filename      string
	PackageSize   int64
	InstalledSize int64
	ArchiveSize   int64
	CreatedAt     time.Time
	UpdatedAt     time.Time
}
