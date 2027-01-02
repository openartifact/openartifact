// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openartifact/openartifact/internal/branding"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/netutil"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/internal/telemetry"
	"go.yaml.in/yaml/v3"
)

// placeholderPassword is the value the example files ship for secrets; a server
// started with it as the database password is a copied-and-forgotten config.
const placeholderPassword = "CHANGE_ME"

var (
	errInvalidServerLimit = errors.New("invalid server limit")
	errInvalidPort        = errors.New("invalid server port")
	errInvalidEnv         = errors.New("invalid environment override")
	errMCPTransport       = errors.New(`mcp.transport must be "http" (stdio is not supported)`)
	errMCPLimits          = errors.New(
		"mcp.maxBodyBytes must be positive; mcp.rateLimitPerMinute and mcp.aiTriggerPerMinute must not be negative",
	)
	errMCPHTTPPath = errors.New(
		"mcp.httpPath must start with '/', not be '/' or end with '/', and not overlap /api, /repos, /v2, /federation or /.well-known",
	)
	errMCPOrigin          = errors.New("mcp.allowedOrigins entries must be origins like https://host[:port]")
	errMissingDBDriver    = errors.New("database driver is required")
	errMissingStorageType = errors.New("storage type is required")
	errMissingLogLevel    = errors.New("logger level is required")
	errTLSFilesRequired   = errors.New("server TLS is enabled but tlsCert/tlsKey are not set")

	errNegativeDockerGCGrace  = errors.New("workers.dockerGcGracePeriod must not be negative")
	errRepoStatsInterval      = errors.New("workers.repoStatsInterval must be positive")
	errNegativeStallTimeout   = errors.New("workers.proxyUpstreamStallTimeout must not be negative")
	errProxyMaxFetches        = errors.New("workers.proxyMaxConcurrentFetches must be positive")
	errGroupWaitTimeout       = errors.New("workers.groupMetadataWaitTimeout must be positive")
	errGroupGenerationTimeout = errors.New(
		"workers.groupMetadataGenerationTimeout must be positive and not shorter than workers.groupMetadataWaitTimeout",
	)
	errBadCustomProxy           = errors.New("workers.proxyUpstreamCustomProxies entries must be http://host[:port] or https://host[:port]")
	errBadProxyHostPattern      = errors.New("workers.proxyUpstreamProxyHosts entries must be a host name, *.domain or .domain")
	errBadGoSumdbHost           = errors.New("workers.proxyGoSumdbHosts entries must be host names without scheme or path")
	errNegativeDigestTTL        = errors.New("workers.proxyDockerDigestTtl must not be negative")
	errNegativeWebhookRetention = errors.New("workers.webhookDeliveryRetentionDays must not be negative")
	errNegativeTrashRetention   = errors.New("trash.retentionDays must not be negative")
	errNegativeArgon2Concurrent = errors.New("auth.argon2MaxConcurrent must not be negative")
	errAuditRetention           = errors.New(
		"audit.retentionDays must not be negative; audit.purgeInterval and audit.purgeBatchSize must be positive",
	)
	errFederationSettings = errors.New(
		"federation.pollInterval, batchSize, maxBackoff, requestTimeout, maxPartialBytes, maxPartialAge and maxClockSkew must be positive, " +
			"tombstoneRetention must not be negative",
	)
	errBlobDeletionBatch    = errors.New("blobDeletion.sweepBatch must be at least 1")
	errBlobDeletionNegative = errors.New("blobDeletion.grace must not be negative")
	errBackupLeaseTTL       = errors.New("backup.leaseTtl must be positive")
	errRecoveryBatch        = errors.New("recovery.journal.batch and recovery.journal.concurrency must be at least 1")
	errRecoveryNegative     = errors.New(
		"recovery.journal.interval must be positive when the journal is enabled and recovery.journal.reconcileInterval must not be negative",
	)
	errTieringBatch    = errors.New("tiering.batch and tiering.concurrency must be at least 1")
	errTieringNegative = errors.New("tiering.maxBytesPerSecond, accessFlushInterval and refreshInterval must not be negative")
	errTieringPoolSize = errors.New(
		"database.maxOpenConns must be 0 (driver default) or at least 4 while tiering.enabled is true: " +
			"a mover pass pins one connection for its cluster lock, and blob-lock transactions need two each",
	)
	errPlaceholderDBPassword = errors.New(
		"database.password is still the CHANGE_ME placeholder from the example files: set a real password",
	)
	errNegativeDownloadFlush = errors.New("database.downloadCountFlushInterval must not be negative")
	errMaxOpenConnsTooSmall  = errors.New(
		"database.maxOpenConns must be 0 (driver default) or at least 2: " +
			"a blob-lock transaction pins one connection and its callback needs another",
	)

	errBundleSigner = errors.New(`gpg.bundleSigners entries must be "<key id or fingerprint>=<username>"`)

	errPresignEndpoint   = errors.New("storage.presignEndpoint must be an absolute http(s) URL without query or fragment")
	errPresignMinSize    = errors.New("storage.presignMinSize must not be negative")
	errPresignMaxPending = errors.New("storage.presignMaxPendingUploads must not be negative")
)

type Config struct {
	// Server configures the HTTP listener, TLS, timeouts and request limits.
	Server ServerConfig `yaml:"server"`
	// Database configures the PostgreSQL connection and its pool.
	Database database.DatabaseConfig `yaml:"database"`
	// Storage selects and configures the blob store (see
	// docs/operations/storage.md). Its replica block adds an asynchronous
	// second copy of every blob (see docs/operations/replication.md).
	Storage storage.StorageConfig `yaml:"storage"`
	// Logger configures the log level, format and destination.
	Logger LoggerConfig `yaml:"log"`
	// GPG configures the key file that signs APT and RPM metadata and release
	// bundle manifests (see docs/security/signing.md).
	GPG GPGConfig `yaml:"gpg"`
	// Attest configures the signing key of SBOM and VEX attestations (see
	// docs/security/sbom.md).
	Attest AttestationConfig `yaml:"attestation"`
	// Auth configures sessions, anonymous reads and the login-state and SAML
	// service provider keys (see docs/security/authentication.md).
	Auth AuthConfig `yaml:"auth"`
	// Bootstrap configures the first admin account and API token created on an
	// empty instance (see docs/getting-started/installation.md).
	Bootstrap BootstrapConfig `yaml:"bootstrap"`
	// Backup configures where backups are written and how long a running
	// backup holds back blob deletions (see docs/operations/backup.md).
	Backup BackupConfig `yaml:"backup"`
	// AI configures AI-assisted package analysis (see docs/integrations/ai-analysis.md).
	AI AIConfig `yaml:"ai"`
	// MCP configures the embedded Model Context Protocol server (see docs/integrations/mcp.md).
	MCP MCPConfig `yaml:"mcp"`
	// Workers tunes the background workers: metadata regeneration, Docker
	// registry garbage collection and upload staging, webhook retention.
	Workers WorkersConfig `yaml:"workers"`
	Trash   TrashConfig   `yaml:"trash"`
	// Audit tunes the retention of the audit log (see docs/operations/audit-retention.md).
	Audit AuditConfig `yaml:"audit"`
	// Docs configures the links from the web UI to the published documentation.
	Docs DocsConfig `yaml:"docs"`
	// API configures the REST API explorer (see docs/integrations/api.md).
	API APIConfig `yaml:"api"`
	// Branding white-labels the UI: product name, logos, favicon, colour, login
	// message and support/source links (see docs/operations/branding.md).
	// Administrators can override every value at runtime.
	Branding branding.Config `yaml:"branding"`
	// BlobDeletion tunes the deferred deletion of blob bytes (see
	// docs/operations/storage.md).
	BlobDeletion BlobDeletionConfig `yaml:"blobDeletion"`
	Tiering      TieringConfig      `yaml:"tiering"`
	// Recovery groups the disaster-recovery settings.
	Recovery RecoveryConfig `yaml:"recovery"`
	// Docker configures the docker registry (see docs/formats/docker.md).
	Docker     DockerConfig     `yaml:"docker"`
	Projects   ProjectsConfig   `yaml:"projects"`
	Federation FederationConfig `yaml:"federation"`
	// Telemetry configures OpenTelemetry export (off by default), see
	// docs/operations/monitoring.md.
	Telemetry telemetry.Config `yaml:"telemetry"`
	Scanners  ScannersConfig   `yaml:"scanners"`
	// Exploit configures the KEV and EPSS feeds behind the exploitation
	// signals of vulnerability findings.
	Exploit ExploitConfig `yaml:"exploit"`
	// QuayAPI configures the Quay-compatible API facade for the Konflux
	// image-controller (see docs/integrations/konflux-image-controller.md).
	QuayAPI QuayAPIConfig `yaml:"quayApi"`
	// OSVMirror configures the local OSV vulnerability mirror (see docs/security/osv-mirror.md).
	OSVMirror OSVMirrorConfig `yaml:"osvMirror"`
	// BaseURL is the public URL of the server. SSO callbacks, SAML metadata,
	// webhook sources and anything else sent outside a client's own request
	// always use it. Package-client URLs (npm tarballs, the Cargo config.json,
	// NuGet resources, Composer dists, ...) are derived from the request when
	// it is unset (see internal/publicurl) and use it as an override when set.
	BaseURL string `yaml:"baseUrl"`
	// BaseURLSet reports that the operator configured BaseURL (YAML or env);
	// false means BaseURL holds the localhost default.
	BaseURLSet bool `yaml:"-"`

	// The replica lives under storage.replica in the YAML file; loadReplicaFromYAML
	// decodes it, which is why the field itself carries no yaml key.

	// StorageReplica is the optional blob replica: an asynchronous second copy
	// of every blob on another backend (see docs/operations/replication.md).
	StorageReplica storage.ReplicaConfig `yaml:"-"`
}

// ProjectsConfig tunes project self-service (see docs/security/projects.md).
type ProjectsConfig struct {
	// SelfCreate lets any authenticated human user create a project and become
	// its owner. Off by default: only global admins create projects. An
	// administrator can change it at runtime (system setting projects.self_create),
	// which then takes precedence over this default.
	SelfCreate bool `yaml:"selfCreate"`
}

// BootstrapConfig controls how the first admin account is provisioned. It only
// applies to an empty instance: an existing admin is never reset.
type BootstrapConfig struct {
	// AdminPasswordFile is a file holding the initial admin password (a
	// trailing newline is trimmed). Preferred over AdminPassword.
	AdminPasswordFile string `yaml:"adminPasswordFile"`
	// AdminPassword is the initial admin password itself (compose
	// convenience; AdminPasswordFile wins when both are set).
	AdminPassword string `yaml:"adminPassword"`
	// ForcePasswordChange forces a password change at the first login of a
	// supplied password. A generated password always forces it.
	ForcePasswordChange bool `yaml:"forcePasswordChange"`
	// AdminTokenFile is a file holding an admin API token secret
	// (oa_pat_ followed by 32 to 128 characters from A-Za-z0-9_-), created as
	// the access token "bootstrap" of the admin user.
	AdminTokenFile string `yaml:"adminTokenFile"`
	// AdminTokenTTL is the lifetime of the bootstrap token; 0 means none.
	AdminTokenTTL time.Duration `yaml:"adminTokenTtl"`
	// GeneratedPasswordTTL is how long a generated (printed) admin password
	// stays valid for login; 0 means it never expires.
	GeneratedPasswordTTL time.Duration `yaml:"generatedPasswordTtl"`
}

// WorkersConfig contains background worker tuning.
type WorkersConfig struct {
	// MetadataRegenConcurrency caps how many metadata regenerations (deb,
	// maven, npm, rpm together) run at once. Each pins up to two database
	// connections, so keep it well below database.maxOpenConns.
	MetadataRegenConcurrency int `yaml:"metadataRegenConcurrency"`
	// GroupMetadataWaitTimeout is how long a request for the generated metadata
	// of a deb, rpm, pacman or apk group (its first one, or a first one for a
	// distribution or a set of readable members) waits for the generation
	// before it is answered 503 with Retry-After. The generation is not
	// interrupted by it: it continues in the background, bounded by
	// groupMetadataGenerationTimeout, and the next request is served from the
	// result. Must be positive.
	GroupMetadataWaitTimeout time.Duration `yaml:"groupMetadataWaitTimeout"`
	// GroupMetadataGenerationTimeout is the longest one generation of group
	// metadata may run, whether a request or a member change started it. It
	// must be positive and not shorter than groupMetadataWaitTimeout. A
	// generation that exceeds it is abandoned and the next request or change
	// starts it again; what it already fetched from proxy members stays cached.
	GroupMetadataGenerationTimeout time.Duration `yaml:"groupMetadataGenerationTimeout"`
	// DockerGCInterval is the pause between scheduled Docker registry garbage
	// collection passes (untagged manifests and the blobs only they used).
	// Zero or negative disables the schedule; the admin API can still run it.
	DockerGCInterval time.Duration `yaml:"dockerGcInterval"`
	// DockerGCGracePeriod is how long an untagged manifest, or an unreferenced
	// blob, must have been idle before registry GC may delete it. It must
	// outlast the slowest push: layers are uploaded before the manifest that
	// references them.
	DockerGCGracePeriod time.Duration `yaml:"dockerGcGracePeriod"`
	// RepoStatsInterval is the pause between passes of the worker that
	// recomputes the per-repository figures of the repository list (package
	// count, proxy cache size, newest publication, security counts) for the
	// repositories that changed. The list can lag the data by about this long. It must be
	// positive.
	RepoStatsInterval time.Duration `yaml:"repoStatsInterval"`
	// ProxyDockerDigestTTL is how long a docker proxy keeps a manifest or blob
	// addressed by digest after its last pull. Such content never changes, so
	// this only bounds the cache's size: the proxy cache worker evicts what has
	// not been pulled for this long, and the next pull fetches it again. Zero
	// keeps it until an admin purge or the repository's removal.
	ProxyDockerDigestTTL time.Duration `yaml:"proxyDockerDigestTtl"`
	// ProxyUpstreamStallTimeout is how long a proxy upstream response body may
	// deliver no data before the fetch fails and its flight is released. It
	// is reset on every read, so slow but steady downloads are unaffected.
	// Zero disables the check.
	ProxyUpstreamStallTimeout time.Duration `yaml:"proxyUpstreamStallTimeout"`
	// ProxyMaxConcurrentFetches is how many files the proxy repositories may
	// download from their upstreams at once. One repository may use half of
	// them, so a slow upstream leaves the rest to the others. Metadata, such as
	// package indexes and docker manifests, has as many slots of its own. Each
	// download keeps a temporary file until it is stored. It must be positive.
	ProxyMaxConcurrentFetches int `yaml:"proxyMaxConcurrentFetches"`
	// ProxyUpstreamEnvProxy sends proxy repository upstream fetches through the
	// forward proxy named by the HTTP_PROXY, HTTPS_PROXY and NO_PROXY
	// environment variables, for networks whose only egress is a forward proxy.
	// The proxy address itself is not filtered and a literal private or
	// metadata IP address in an upstream URL is still refused, but a host name
	// that goes through the proxy is resolved by the proxy, so the proxy's
	// egress policy, not this server, is the SSRF boundary for those upstreams.
	// Hosts NO_PROXY sends direct stay checked at connect time. Default false.
	ProxyUpstreamEnvProxy bool `yaml:"proxyUpstreamEnvProxy"`
	// ProxyUpstreamProxyHosts limits proxyUpstreamEnvProxy to the upstream
	// hosts it lists; every other upstream host is fetched directly, with the
	// usual address checks. An entry is a host name or IP literal (that host
	// only) or "*.domain" / ".domain" (every subdomain of domain, not domain
	// itself). Matching is case-insensitive, ignores the port, and applies to
	// each redirect hop by its own host. NO_PROXY still applies to a listed
	// host. Empty (the default) sends every upstream through the proxy. Has no
	// effect while proxyUpstreamEnvProxy is false.
	ProxyUpstreamProxyHosts []string `yaml:"proxyUpstreamProxyHosts"`
	// ProxyUpstreamCustomProxies lists the forward proxies a global admin may
	// pick for a single proxy repository ("custom" upstream proxy mode). An
	// entry is http://host[:port] or https://host[:port] (a trailing "/" is
	// tolerated; no user info, path, query or fragment). A repository's proxy
	// URL must match an entry by scheme, host (case-insensitive) and port (the
	// scheme's default when omitted); the list is re-checked on every fetch.
	// A listed proxy is dialled without the address filter and resolves the
	// upstream host itself, so its egress policy is the SSRF boundary for that
	// repository. Empty (the default) turns the custom mode off.
	ProxyUpstreamCustomProxies []string `yaml:"proxyUpstreamCustomProxies"`
	// ProxyGoSumdbHosts lists the Go checksum databases that Go proxy and group
	// repositories relay under /sumdb/<host>/ (the GOPROXY sumdb protocol). A
	// request for any other host is 404. Each entry is a bare host name (with
	// an optional port); the relay always uses https. Empty turns the relay
	// off.
	ProxyGoSumdbHosts []string `yaml:"proxyGoSumdbHosts"`
	// DockerUploadTTL is how long a blob upload session may sit idle before
	// the sweeper deletes it and its data. Zero or negative disables the
	// sweeper.
	DockerUploadTTL time.Duration `yaml:"dockerUploadTtl"`
	// DockerUploadDir is where uploads are kept when the blob store
	// cannot hold them (the oci backend); other backends keep them in the
	// blob store. Empty means /tmp/openartifact/docker-uploads.
	DockerUploadDir string `yaml:"dockerUploadDir"`
	// WebhookDeliveryRetentionDays is how many days finished (success or
	// failed) webhook delivery records are kept before the hourly purge deletes
	// them. 0 keeps them forever. Pending deliveries are never purged.
	WebhookDeliveryRetentionDays int `yaml:"webhookDeliveryRetentionDays"`
}

// APIConfig configures the REST API surface that is not the API itself.
type APIConfig struct {
	// Docs configures the interactive API reference.
	Docs APIDocsConfig `yaml:"docs"`
}

// APIDocsConfig configures the interactive API reference served at
// /api/reference.
type APIDocsConfig struct {
	// Enabled serves the interactive API reference at /api/reference (the old
	// /swagger paths redirect to it) and links it from the About dialog. When
	// false both answer 404. The OpenAPI spec at /api/v1/openapi.json and
	// /api/v1/openapi.yaml is always served: the web client and tooling use it.
	Enabled bool `yaml:"enabled"`
}

// DocsConfig configures the documentation links shown in the web UI.
type DocsConfig struct {
	// BaseURL is the root of the published documentation site; the web UI
	// links to the version matching the server (release builds) or to the
	// latest docs (development builds). Point it at an internal mirror for
	// air-gapped installs; empty hides every documentation link.
	BaseURL string `yaml:"baseUrl"`
}

// TrashConfig tunes soft delete (see docs/operations/trash.md).
type TrashConfig struct {
	// RetentionDays is how many days a deleted artifact, version or
	// repository stays restorable before the purge worker removes it for good.
	// It applies to repositories without their own trash_retention_days;
	// 0 disables the trash (deletes are immediate and permanent).
	RetentionDays int `yaml:"retentionDays"`
	// PurgeInterval is the pause between purge passes. Zero or negative
	// disables the schedule: nothing expires until an admin purges by hand.
	PurgeInterval time.Duration `yaml:"purgeInterval"`
}

func (c *Config) validateAudit() error {
	if c.Audit.RetentionDays < 0 || c.Audit.PurgeInterval <= 0 || c.Audit.PurgeBatchSize <= 0 {
		return errAuditRetention
	}

	return nil
}

// AuditConfig tunes the retention of the audit log (see
// docs/operations/audit-retention.md).
type AuditConfig struct {
	// RetentionDays is how many days audit entries are kept before the
	// retention worker deletes them in batches. 0 keeps them forever (the
	// default): export them with `oa audit export` before enabling a limit.
	RetentionDays int `yaml:"retentionDays"`
	// PurgeInterval is the pause between retention passes. Only used when
	// RetentionDays is positive.
	PurgeInterval time.Duration `yaml:"purgeInterval"`
	// PurgeBatchSize is how many entries one delete statement removes; a pass
	// repeats it, paced, until nothing older than the retention is left.
	PurgeBatchSize int `yaml:"purgeBatchSize"`
}

// FederationConfig tunes federated repositories (see docs/operations/federation.md).
// Repositories are federated individually through the admin API; this only
// switches the pull workers and the peer endpoints on and tunes them.
type FederationConfig struct {
	// Enabled starts the pull workers and mounts the /federation/v1 peer
	// endpoints. Off by default.
	Enabled bool `yaml:"enabled"`
	// PollInterval is the pause between pulls of one peer that is caught up.
	PollInterval time.Duration `yaml:"pollInterval"`
	// BatchSize is how many log entries one pull page carries.
	BatchSize int `yaml:"batchSize"`
	// MaxBackoff caps the retry delay of an unreachable or failing peer.
	MaxBackoff time.Duration `yaml:"maxBackoff"`
	// RequestTimeout bounds one request to a peer (blob transfers are bounded
	// by it per request, not in total).
	RequestTimeout time.Duration `yaml:"requestTimeout"`
	// TombstoneRetention is how long the tombstone of a deleted unit is kept
	// in the log; a member that stays offline longer must be resynced.
	TombstoneRetention time.Duration `yaml:"tombstoneRetention"`
	// SpoolDir is where blobs pulled from peers are downloaded to. An
	// interrupted download stays there and the next pull resumes it with a
	// Range request. Empty uses a directory under the OS temp dir; set it to a
	// persistent volume to resume across restarts, and give every instance
	// its own.
	SpoolDir string `yaml:"spoolDir"`
	// MaxPartialBytes caps the total size of the interrupted downloads kept in
	// the spool; the least recently written are removed first.
	MaxPartialBytes int64 `yaml:"maxPartialBytes"`
	// MaxPartialAge removes an interrupted download that was not written to for
	// this long.
	MaxPartialAge time.Duration `yaml:"maxPartialAge"`
	// MaxClockSkew is how far ahead of this instance's clock the stamp of a
	// peer's change may be. The change of a peer whose clock runs further ahead
	// is set aside and applied once the local clock catches up, instead of moving
	// the repository's logical clock to that time for good.
	MaxClockSkew time.Duration `yaml:"maxClockSkew"`
}

// TieringConfig tunes the storage tier mover (see docs/operations/storage-tiering.md).
// Tiers and policies themselves are managed through the admin API; with no
// tier besides the primary store configured none of this has any effect.
type TieringConfig struct {
	// Enabled switches the background mover on. Reads from every tier work
	// regardless; only the movement of blobs between tiers depends on it.
	Enabled bool `yaml:"enabled"`
	// Interval is the pause between mover passes. Zero or negative disables the
	// schedule; an admin can still start a pass by hand.
	Interval time.Duration `yaml:"interval"`
	// Batch caps how many blobs one pass moves; the rest wait for the next pass.
	Batch int `yaml:"batch"`
	// Concurrency is how many blobs are copied at once.
	Concurrency int `yaml:"concurrency"`
	// MaxBytesPerSecond caps the mover's total copy bandwidth (all concurrent
	// copies together). Zero is unlimited.
	MaxBytesPerSecond int64 `yaml:"maxBytesPerSecond"`
	// VerifyReadback re-reads each copied blob from the target tier and
	// compares its sha256 before the placement flips, on top of the size check.
	VerifyReadback bool `yaml:"verifyReadback"`
	// AccessFlushInterval is how often recorded blob downloads (used by
	// "idle for N days" policies and promote-on-read) are written to the database.
	AccessFlushInterval time.Duration `yaml:"accessFlushInterval"`
	// RefreshInterval is how often each replica reloads the tier list, so a tier
	// created on one replica is used by the others.
	RefreshInterval time.Duration `yaml:"refreshInterval"`
}

// RecoveryConfig groups the disaster-recovery settings.
type RecoveryConfig struct {
	Journal RecoveryJournalConfig `yaml:"journal"`
}

// RecoveryJournalConfig tunes the row journal that mirrors package metadata as
// sidecar blobs in the blob store (see docs/operations/rebuild-from-storage.md).
type RecoveryJournalConfig struct {
	// Enabled switches the journal on: the database triggers mark changed rows
	// and the worker writes their sidecar blobs. Off, nothing is captured and
	// `openartifact rebuild` cannot restore rows created while it was off.
	Enabled bool `yaml:"enabled"`
	// Interval is the pause between worker passes that drain the dirty queue.
	Interval time.Duration `yaml:"interval"`
	// Batch is how many dirty rows one drain step claims.
	Batch int `yaml:"batch"`
	// Concurrency is how many sidecar blobs are written or deleted at once.
	Concurrency int `yaml:"concurrency"`
	// ReconcileInterval is how often every journaled table is re-checked for
	// rows without a sidecar (backfill) and sidecars without a row. Zero
	// disables periodic reconciles after the first complete one.
	ReconcileInterval time.Duration `yaml:"reconcileInterval"`
}

type AuthConfig struct {
	// AllowAnonymousRead lets anonymous clients read private repositories (via
	// the "anonymous-read" permission target). Repositories flagged public are
	// always anonymously readable, never writable, whatever this says.
	AllowAnonymousRead bool `yaml:"allowAnonymousRead"`
	// LegacyAPIKeyEnabled accepts the deprecated server.apiKey on write
	// endpoints.
	LegacyAPIKeyEnabled bool `yaml:"legacyApiKeyEnabled"`
	// SessionDurationHours is the lifetime of a web session, in hours.
	SessionDurationHours int `yaml:"sessionDurationHours"`
	// HMACKey signs OIDC and SAML login state and registry tokens. Unset: a random key is
	// generated once and persisted in system_settings (shared by replicas); a
	// configured value wins.
	HMACKey string `yaml:"hmacKey"`
	// SAMLSPCertPEM is the PEM certificate of the SAML service provider. Unset:
	// a self-signed pair is generated once and persisted encrypted in
	// system_settings (shared by replicas); regenerating it means
	// re-registering the certificate at the identity provider.
	SAMLSPCertPEM string `yaml:"samlSpCert"`
	// SAMLSPKeyPEM is the PEM private key of the SAML service provider. Unset
	// together with the certificate: a self-signed pair is generated (see
	// samlSpCert). Stored unencrypted while OPENARTIFACT_SECRET_KEY is unset.
	SAMLSPKeyPEM string `yaml:"samlSpKey"`
	// Argon2MaxConcurrent caps the password hashes and verifications running at
	// once, each of which holds 64 MiB until it ends; further logins wait. 0
	// (default): the CPU count clamped to 2..4 (256 MiB at most).
	Argon2MaxConcurrent int `yaml:"argon2MaxConcurrent"`
	// OIDCServiceAccountTokenFile is the projected Kubernetes service account
	// token OpenArtifact presents as bearer when a CI OIDC trust policy with the
	// serviceaccount discovery mode reads its issuer. It is read for every
	// request (the kubelet rotates it).
	OIDCServiceAccountTokenFile string `yaml:"oidcServiceAccountTokenFile"`
	// OIDCServiceAccountCAFile is the PEM CA bundle, in addition to the system
	// roots, trusted for that read (the cluster CA of the API server).
	OIDCServiceAccountCAFile string `yaml:"oidcServiceAccountCaFile"`
}

// ServerConfig contains HTTP server configuration.
type ServerConfig struct {
	// Host is the listen address.
	Host string `yaml:"host"`
	// Port is the listen port.
	Port int `yaml:"port"`
	// Role selects what this process does: "all" (the default) serves HTTP and
	// runs every background worker; "web" only serves HTTP, handing metadata
	// regeneration, scans and the like to a "worker" process through the
	// database; "worker" runs the background workers and serves only /health,
	// /ready and /metrics. See docs/operations/scaling.md.
	Role string `yaml:"role"`
	// ReadTimeout bounds an entire request (headers + body), in seconds. 0
	// (the default) means no limit so large artifact uploads are never
	// truncated; slowloris protection instead comes from readHeaderTimeout.
	ReadTimeout int `yaml:"readTimeout"`
	// WriteTimeout bounds writing the response, in seconds. 0 (the default)
	// means no limit: large artifact downloads and streams rely on per-handler
	// deadlines instead of one server-wide cutoff.
	WriteTimeout int `yaml:"writeTimeout"`
	// ReadHeaderTimeout bounds only the time to read request headers, in
	// seconds. It stays short regardless of readTimeout to still mitigate
	// slowloris-style attacks even when body reads are unbounded.
	ReadHeaderTimeout int `yaml:"readHeaderTimeout"`
	// IdleTimeout is how many seconds an idle keep-alive connection is kept
	// open before the server closes it. 0 disables the limit.
	IdleTimeout int `yaml:"idleTimeout"`
	// MaxHeaderBytes caps the size of request headers in bytes. 0 uses the Go
	// default (1 MiB).
	MaxHeaderBytes int `yaml:"maxHeaderBytes"`
	// MaxBodyBytes caps the body of every request (http.MaxBytesReader), a
	// last line of defence behind the per-handler limits so no endpoint can be
	// made to spool or buffer an unbounded body. 0 disables the cap.
	MaxBodyBytes int64 `yaml:"maxBodyBytes"`
	// ShutdownTimeout is how many seconds in-flight requests get to finish
	// during a graceful shutdown. Must be at least 1: 0 would leave them no time.
	ShutdownTimeout int `yaml:"shutdownTimeout"`
	// ShutdownDelay is how many seconds the server keeps serving, reporting
	// not ready on /ready, after a shutdown signal and before it stops
	// accepting connections, so load balancers stop routing to it first. A
	// second signal skips the delay. 0 disables it.
	ShutdownDelay int `yaml:"shutdownDelay"`
	// TLSEnabled serves HTTPS and sends HSTS; it requires tlsCert and tlsKey.
	TLSEnabled bool `yaml:"tlsEnabled"`
	// TLSCert is the path of the PEM certificate file.
	TLSCert string `yaml:"tlsCert"`
	// TLSKey is the path of the PEM private key file.
	TLSKey string `yaml:"tlsKey"`
	// APIKey is a deprecated static key accepted on write endpoints while
	// auth.legacyApiKeyEnabled is true. It authenticates as
	// system/legacy-api-key and logs a warning on each use; empty disables it.
	APIKey string `yaml:"apiKey"`
	// CORSOrigins lists the browser origins allowed by CORS; none by default.
	CORSOrigins []string `yaml:"corsOrigins"`
	// InstanceID names this instance in HA deployments; /health reports it
	// (omitted when empty, the hostname is never disclosed).
	InstanceID string `yaml:"instanceId"`
	// IPAllowlist lists the CIDR blocks allowed to connect; empty allows all.
	IPAllowlist []string `yaml:"ipAllowlist"`
	// RateLimitRPS caps requests per second per client IP; 0 disables the limit.
	RateLimitRPS int `yaml:"rateLimitRps"`
	// TrustedProxies lists CIDR blocks of reverse proxies allowed to set
	// X-Forwarded-For/X-Real-IP. Empty (default) means no proxy is trusted —
	// the immediate TCP peer is always used as the client IP,
	// so a client can never spoof its own IP via those headers.
	TrustedProxies []string `yaml:"trustedProxies"`
	// PprofEnabled mounts Go's runtime profiler under /api/v1/admin/pprof/
	// (admin "manage" permission required). Off by default: profiles expose
	// internals and CPU profiling costs cycles. Sets non-zero mutex and block
	// profile rates while enabled.
	PprofEnabled bool `yaml:"pprofEnabled"`
}

// LoggerConfig contains logging configuration.
type LoggerConfig struct {
	// Level is the minimum severity logged: debug, info, warn or error.
	// Unknown values fall back to info.
	Level string `yaml:"level"`
	// Format is json or text; any other value gives console text.
	Format string `yaml:"format"`
	// OutputPath is stdout, stderr or a file path (appended to).
	OutputPath string `yaml:"output"`
}

type GPGConfig struct {
	// Enabled loads the file key at keyPath. Keys managed through the admin
	// API sign regardless.
	Enabled bool `yaml:"enabled"`
	// KeyPath is the private key file (the read-only fallback key).
	KeyPath string `yaml:"keyPath"`
	// Passphrase unlocks the key at keyPath.
	Passphrase string `yaml:"passphrase"`
	// AutoGenerate generates an RSA-4096 global signing key at startup when
	// no key exists yet. It needs OPENARTIFACT_SECRET_KEY and is replica-safe.
	AutoGenerate bool `yaml:"autoGenerate"`
	// BundleSigners lets users other than administrators seal release bundles
	// with a stored key: each entry is "<key id or fingerprint>=<username>".
	// Administrators (global manage) may use any stored key; the key at
	// keyPath never signs bundles (see docs/security/signing.md).
	BundleSigners []string `yaml:"bundleSigners"`
}

// AttestationConfig configures the signing key of SBOM and VEX attestations.
type AttestationConfig struct {
	// KeyPath is an unencrypted PKCS#8 or SEC1 PEM private key (ECDSA or Ed25519).
	// Empty: a P-256 key is generated on first use and stored encrypted in the
	// database; that needs OPENARTIFACT_SECRET_KEY (without it no key is generated).
	KeyPath string `yaml:"keyPath"`
}

// BackupConfig contains backup configuration.
type BackupConfig struct {
	// BackupDir is the directory backup files are written to.
	BackupDir string `yaml:"backupDir"`
	// LeaseTTL is how long a running backup's hold on deleted blob bytes
	// survives without a heartbeat. A running backup renews it every third of
	// this; a crashed backup stops holding deletions back once it expires.
	LeaseTTL time.Duration `yaml:"leaseTtl"`
}

// BlobDeletionConfig tunes the deferred deletion of blob bytes (see
// docs/operations/storage.md). Deleting a blob (or retiring a tier copy)
// removes its database row at once but queues its bytes, which a sweeper
// removes after the grace period and once no running backup can still need
// them; storage is freed then, not at the delete.
type BlobDeletionConfig struct {
	// Grace is how long the bytes of a deleted blob are kept before they may be
	// removed. During it a re-upload of the same content reuses them. Zero
	// removes them as soon as no running backup needs them.
	Grace time.Duration `yaml:"grace"`
	// SweepInterval is the pause between sweeper passes. Zero or negative
	// disables the schedule (the queue then only grows).
	SweepInterval time.Duration `yaml:"sweepInterval"`
	// SweepBatch is how many queued deletions a sweeper claims at a time.
	SweepBatch int `yaml:"sweepBatch"`
}

// AIConfig contains AI analysis configuration.
type AIConfig struct {
	// Enabled turns AI-assisted artifact analysis on (metadata tagging,
	// license check, security notes).
	Enabled bool `yaml:"enabled"`
	// AutoAnalyze analyses every upload without being asked. Off: analyses
	// start only on request (UI, API or MCP). Needs enabled.
	AutoAnalyze bool `yaml:"autoAnalyze"`
	// Provider is the LLM backend: openai, azure, ollama or custom (any
	// OpenAI-compatible endpoint; needs baseUrl).
	Provider string `yaml:"provider"`
	// BaseURL overrides the API base URL (Azure OpenAI, Ollama or a custom
	// endpoint).
	BaseURL string `yaml:"baseUrl"`
	// APIKey authenticates to the provider; required for openai and azure,
	// leave it empty for a local ollama.
	APIKey string `yaml:"apiKey"`
	// Model is the model to use, for example gpt-6-luna or llama3; it must be
	// available on the configured provider.
	Model string `yaml:"model"`
	// MaxTokens caps the completion tokens of one analysis request. Reasoning
	// models count their reasoning tokens against it, so it must leave room
	// for them before the JSON answer.
	MaxTokens int `yaml:"maxTokens"`
	// TimeoutSecs is the HTTP timeout of an AI API call, in seconds.
	TimeoutSecs int `yaml:"timeoutSecs"`
	// SystemPrompt overrides the built-in system prompt; empty uses it.
	SystemPrompt string `yaml:"systemPrompt"`
}

// MCPConfig contains MCP server configuration.
type MCPConfig struct {
	// Enabled mounts the MCP server on the main HTTP listener.
	Enabled bool `yaml:"enabled"`
	// Transport must be http (the only supported transport; stdio is
	// rejected). The endpoint requires an "Authorization: Bearer" token.
	Transport string `yaml:"transport"`
	// HTTPPath is the mount path of the HTTP endpoint.
	HTTPPath string `yaml:"httpPath"`
	// AllowedOrigins are the browser origins (scheme://host[:port]) accepted in
	// the Origin header of MCP requests, besides the origin of baseUrl. A request
	// with any other Origin is refused with 403; requests without an Origin
	// header (non-browser clients) are unaffected.
	AllowedOrigins []string `yaml:"allowedOrigins"`
	// MaxBodyBytes caps one MCP request body (default 1 MiB).
	MaxBodyBytes int64 `yaml:"maxBodyBytes"`
	// RateLimitPerMinute caps MCP requests per authenticated principal per
	// minute (default 600; 0 disables the limit).
	RateLimitPerMinute int `yaml:"rateLimitPerMinute"`
	// AITriggerPerMinute caps trigger_ai_analysis calls per principal per
	// minute, since each one can cost an LLM call (default 10; 0 disables).
	AITriggerPerMinute int `yaml:"aiTriggerPerMinute"`
}

// Load loads configuration from YAML file (if provided) and environment variables.
// Precedence: defaults < YAML file < environment variables.
func Load(filePath string) (*Config, error) {
	// 1. Start with defaults
	cfg := defaultConfig()

	// 2. Load YAML file if provided
	if filePath != "" {
		if err := loadFromFile(filePath, cfg); err != nil {
			return nil, err
		}
	}

	// 3. Apply environment variable overrides
	if err := applyEnvChecked(cfg); err != nil {
		return nil, err
	}

	// 4. Finalize config (handle special cases)
	finalizeConfig(cfg)

	return cfg, nil
}

// Defaults returns the built-in default configuration, the starting point of
// Load before the YAML file and the environment are applied.
func Defaults() *Config { return defaultConfig() }

// defaultConfig returns a Config with all default values.
func defaultConfig() *Config {
	return &Config{
		Server: ServerConfig{
			Host:              "0.0.0.0",
			Port:              8080,
			Role:              RoleAll,
			ReadTimeout:       0,
			WriteTimeout:      0,
			ReadHeaderTimeout: 20,
			IdleTimeout:       120,
			MaxHeaderBytes:    1 << 20,
			MaxBodyBytes:      16 << 30,
			ShutdownTimeout:   30,
			ShutdownDelay:     0,
			TLSEnabled:        false,
			TLSCert:           "",
			TLSKey:            "",
			APIKey:            "",
			CORSOrigins:       []string{},
			InstanceID:        "",
			IPAllowlist:       []string{},
			RateLimitRPS:      0,
			TrustedProxies:    []string{},
		},
		Database: database.DatabaseConfig{
			Driver:                     "postgres",
			Host:                       "localhost",
			Port:                       5432,
			User:                       "postgres",
			Password:                   "",
			Database:                   "artifact_repo",
			SSLMode:                    "require",
			Options:                    make(map[string]string),
			MaxOpenConns:               25,
			MaxIdleConns:               5,
			ConnMaxLifetimeMinutes:     30,
			AuthCacheTTLMillis:         2000,
			DownloadCountFlushInterval: 5 * time.Second,
			ConnectTimeout:             60 * time.Second,
		},
		Storage: storage.StorageConfig{
			Type:                     "filesystem",
			Endpoint:                 "",
			Bucket:                   "artifacts",
			Region:                   "us-east-1",
			AccessKey:                "",
			SecretKey:                "",
			Path:                     "/var/lib/artifacts",
			Options:                  make(map[string]string),
			ForcePathStyle:           false,
			PresignTTL:               5 * time.Minute,
			PresignUploadTTL:         30 * time.Minute,
			PresignMaxPendingUploads: 20,
			PresignMinSize:           1 << 20,
			GCSBucket:                "",
			GCSHMACKey:               "",
			GCSHMACSecret:            "",
			AzureAccountName:         "",
			AzureAuth:                "",
			AzureAccountKey:          "",
			AzureTenantID:            "",
			AzureClientID:            "",
			AzureClientSecret:        "",
			AzureFederatedTokenFile:  "",
			AzureAuthorityHost:       "",
			AzureContainerName:       "",
			AzureEndpoint:            "",
			StagingPath:              "",
		},
		Telemetry: telemetry.DefaultConfig(),
		Logger: LoggerConfig{
			Level:      "info",
			Format:     "json",
			OutputPath: "stdout",
		},
		GPG: GPGConfig{
			Enabled:      false,
			KeyPath:      "",
			Passphrase:   "",
			AutoGenerate: false,
		},
		Auth: AuthConfig{
			AllowAnonymousRead:   false,
			LegacyAPIKeyEnabled:  false,
			SessionDurationHours: 24,
			HMACKey:              "",
			SAMLSPCertPEM:        "",
			SAMLSPKeyPEM:         "",
			Argon2MaxConcurrent:  0,

			OIDCServiceAccountTokenFile: inPodServiceAccountFile("token"),
			OIDCServiceAccountCAFile:    inPodServiceAccountFile("ca.crt"),
		},
		Backup: BackupConfig{
			BackupDir: "/var/lib/openartifact/backups",
			LeaseTTL:  5 * time.Minute,
		},
		BlobDeletion: BlobDeletionConfig{
			Grace:         24 * time.Hour,
			SweepInterval: time.Minute,
			SweepBatch:    200,
		},
		AI: AIConfig{
			Enabled:      false,
			Provider:     "openai",
			BaseURL:      "",
			APIKey:       "",
			Model:        "gpt-6-luna",
			MaxTokens:    4096,
			TimeoutSecs:  30,
			SystemPrompt: "",
		},
		MCP: MCPConfig{
			Enabled:   false,
			Transport: "http",
			HTTPPath:  "/mcp",

			AllowedOrigins:     []string{},
			MaxBodyBytes:       1 << 20,
			RateLimitPerMinute: 600,
			AITriggerPerMinute: 10,
		},
		Workers: WorkersConfig{
			MetadataRegenConcurrency:       4,
			GroupMetadataWaitTimeout:       2 * time.Minute,
			GroupMetadataGenerationTimeout: 15 * time.Minute,
			DockerGCInterval:               time.Hour,
			DockerGCGracePeriod:            24 * time.Hour,
			RepoStatsInterval:              15 * time.Second,
			ProxyDockerDigestTTL:           30 * 24 * time.Hour,
			ProxyUpstreamStallTimeout:      60 * time.Second,
			ProxyMaxConcurrentFetches:      32,
			ProxyGoSumdbHosts:              []string{"sum.golang.org"},
			DockerUploadTTL:                24 * time.Hour,
			WebhookDeliveryRetentionDays:   30,
		},
		StorageReplica: defaultReplicaConfig(),
		Docs:           DocsConfig{BaseURL: "https://openartifact.github.io/"},
		API:            APIConfig{Docs: APIDocsConfig{Enabled: true}},
		Trash: TrashConfig{
			RetentionDays: 7,
			PurgeInterval: 15 * time.Minute,
		},
		Audit: AuditConfig{
			PurgeInterval:  time.Hour,
			PurgeBatchSize: 5000,
		},
		Bootstrap: BootstrapConfig{
			GeneratedPasswordTTL: 24 * time.Hour,
		},
		Federation: FederationConfig{
			PollInterval:       30 * time.Second,
			BatchSize:          200,
			MaxBackoff:         15 * time.Minute,
			RequestTimeout:     30 * time.Second,
			TombstoneRetention: 720 * time.Hour,
			MaxPartialBytes:    10 << 30,
			MaxPartialAge:      24 * time.Hour,
			MaxClockSkew:       5 * time.Minute,
		},
		Tiering: TieringConfig{
			Enabled:             true,
			Interval:            5 * time.Minute,
			Batch:               200,
			Concurrency:         2,
			MaxBytesPerSecond:   64 << 20,
			VerifyReadback:      true,
			AccessFlushInterval: 30 * time.Second,
			RefreshInterval:     30 * time.Second,
		},
		Recovery: RecoveryConfig{Journal: RecoveryJournalConfig{
			Enabled:           true,
			Interval:          10 * time.Second,
			Batch:             400,
			Concurrency:       32,
			ReconcileInterval: 24 * time.Hour,
		}},
		OSVMirror: defaultOSVMirror(),
		Scanners: ScannersConfig{
			UpdateInterval:  6 * time.Hour,
			DownloadBaseURL: DefaultScannerDownloadBaseURL,
			Image:           []string{"osv"},
			Trivy:           TrivyScanner{Install: InstallNone},
			Grype:           GrypeScanner{Install: InstallNone},
		},
		Exploit: defaultExploitConfig(),
		QuayAPI: defaultQuayAPIConfig(),
	}
}

// loadFromFile loads configuration from a YAML file.
func loadFromFile(path string, cfg *Config) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read config file: %w", err)
	}

	if err := yaml.Unmarshal(data, cfg); err != nil {
		return fmt.Errorf("parse config file: %w", err)
	}

	return loadReplicaFromYAML(data, cfg)
}

// applyEnvOverrides applies environment variable overrides to the config.
func applyEnvOverrides(cfg *Config) {
	// Server config
	overrideString(&cfg.Server.Host, "SERVER_HOST")
	overrideInt(&cfg.Server.Port, "SERVER_PORT")
	overrideString(&cfg.Server.Role, "OPENARTIFACT_ROLE")
	overrideInt(&cfg.Server.ReadTimeout, "SERVER_READ_TIMEOUT")
	overrideInt(&cfg.Server.WriteTimeout, "SERVER_WRITE_TIMEOUT")
	overrideInt(&cfg.Server.ReadHeaderTimeout, "SERVER_READ_HEADER_TIMEOUT")
	overrideInt(&cfg.Server.IdleTimeout, "SERVER_IDLE_TIMEOUT")
	overrideInt(&cfg.Server.MaxHeaderBytes, "SERVER_MAX_HEADER_BYTES")
	overrideInt64(&cfg.Server.MaxBodyBytes, "SERVER_MAX_BODY_BYTES")
	overrideInt(&cfg.Server.ShutdownTimeout, "SERVER_SHUTDOWN_TIMEOUT")
	overrideInt(&cfg.Server.ShutdownDelay, "SERVER_SHUTDOWN_DELAY")
	overrideBool(&cfg.Server.TLSEnabled, "SERVER_TLS_ENABLED")
	overrideString(&cfg.Server.TLSCert, "SERVER_TLS_CERT")
	overrideString(&cfg.Server.TLSKey, "SERVER_TLS_KEY")
	overrideString(&cfg.Server.APIKey, "API_KEY")
	overrideSlice(&cfg.Server.CORSOrigins, "CORS_ORIGINS")
	overrideString(&cfg.Server.InstanceID, "OPENARTIFACT_INSTANCE_ID")
	overrideSlice(&cfg.Server.IPAllowlist, "OPENARTIFACT_IP_ALLOWLIST")
	overrideInt(&cfg.Server.RateLimitRPS, "OPENARTIFACT_RATE_LIMIT_RPS")
	overrideSlice(&cfg.Server.TrustedProxies, "OPENARTIFACT_TRUSTED_PROXIES")
	overrideBool(&cfg.Server.PprofEnabled, "OPENARTIFACT_PPROF_ENABLED")

	// Database config
	overrideString(&cfg.Database.Driver, "DB_DRIVER")
	overrideString(&cfg.Database.Host, "DB_HOST")
	overrideInt(&cfg.Database.Port, "DB_PORT")
	overrideString(&cfg.Database.User, "DB_USER")
	overrideString(&cfg.Database.Password, "DB_PASSWORD")
	overrideString(&cfg.Database.Database, "DB_NAME")
	overrideString(&cfg.Database.SSLMode, "DB_SSLMODE")
	overrideInt(&cfg.Database.MaxOpenConns, "DB_MAX_OPEN_CONNS")
	overrideInt(&cfg.Database.MaxIdleConns, "DB_MAX_IDLE_CONNS")
	overrideInt(&cfg.Database.ConnMaxLifetimeMinutes, "DB_CONN_MAX_LIFETIME_MINUTES")
	overrideDuration(&cfg.Database.ConnectTimeout, "DB_CONNECT_TIMEOUT")
	overrideInt(&cfg.Database.AuthCacheTTLMillis, "DB_AUTH_CACHE_TTL_MS")
	overrideDuration(&cfg.Database.DownloadCountFlushInterval, "DB_DOWNLOAD_COUNT_FLUSH_INTERVAL")
	overrideKeyValues(&cfg.Database.Options, "DB_OPTIONS")

	// Storage config
	if v, ok := os.LookupEnv("STORAGE_BACKEND"); ok {
		cfg.Storage.Type = v
	} else if v, ok := os.LookupEnv("STORAGE_TYPE"); ok {
		cfg.Storage.Type = v
	}

	overrideString(&cfg.Storage.Endpoint, "STORAGE_ENDPOINT")

	overrideString(&cfg.Storage.Bucket, "STORAGE_BUCKET")
	overrideString(&cfg.Storage.Region, "STORAGE_REGION")
	overrideString(&cfg.Storage.AccessKey, "STORAGE_ACCESS_KEY")
	overrideString(&cfg.Storage.SecretKey, "STORAGE_SECRET_KEY")
	overrideString(&cfg.Storage.Path, "STORAGE_PATH")
	overrideKeyValues(&cfg.Storage.Options, "STORAGE_OPTIONS")
	overrideBool(&cfg.Storage.ForcePathStyle, "STORAGE_S3_FORCE_PATH_STYLE")
	overrideDuration(&cfg.Storage.PresignTTL, "STORAGE_S3_PRESIGN_TTL")
	overrideDuration(&cfg.Storage.PresignUploadTTL, "STORAGE_PRESIGN_UPLOAD_TTL")
	overrideInt(&cfg.Storage.PresignMaxPendingUploads, "STORAGE_PRESIGN_MAX_PENDING_UPLOADS")
	overrideBool(&cfg.Storage.PresignDownloads, "STORAGE_PRESIGN_DOWNLOADS")
	overrideInt64(&cfg.Storage.PresignMinSize, "STORAGE_PRESIGN_MIN_SIZE")
	overrideString(&cfg.Storage.PresignEndpoint, "STORAGE_PRESIGN_ENDPOINT")
	overrideString(&cfg.Storage.GCSBucket, "OPENARTIFACT_GCS_BUCKET")
	overrideString(&cfg.Storage.GCSHMACKey, "OPENARTIFACT_GCS_HMAC_KEY")
	overrideString(&cfg.Storage.GCSHMACSecret, "OPENARTIFACT_GCS_HMAC_SECRET")
	overrideString(&cfg.Storage.AzureAccountName, "OPENARTIFACT_AZURE_ACCOUNT_NAME")
	overrideString(&cfg.Storage.AzureAuth, "OPENARTIFACT_AZURE_AUTH")
	overrideString(&cfg.Storage.AzureAccountKey, "OPENARTIFACT_AZURE_ACCOUNT_KEY")
	overrideString(&cfg.Storage.AzureTenantID, "OPENARTIFACT_AZURE_TENANT_ID")
	overrideString(&cfg.Storage.AzureClientID, "OPENARTIFACT_AZURE_CLIENT_ID")
	overrideString(&cfg.Storage.AzureClientSecret, "OPENARTIFACT_AZURE_CLIENT_SECRET")
	overrideString(&cfg.Storage.AzureFederatedTokenFile, "OPENARTIFACT_AZURE_FEDERATED_TOKEN_FILE")
	overrideString(&cfg.Storage.AzureAuthorityHost, "OPENARTIFACT_AZURE_AUTHORITY_HOST")
	overrideString(&cfg.Storage.AzureContainerName, "OPENARTIFACT_AZURE_CONTAINER_NAME")
	overrideString(&cfg.Storage.AzureEndpoint, "OPENARTIFACT_AZURE_ENDPOINT")
	overrideString(&cfg.Storage.StagingPath, "STORAGE_STAGING_PATH")
	overrideString(&cfg.Storage.SpoolPath, "STORAGE_SPOOL_PATH")
	overrideString(&cfg.Storage.OCIUsername, "STORAGE_OCI_USERNAME")
	overrideString(&cfg.Storage.OCIPassword, "STORAGE_OCI_PASSWORD")
	overrideBool(&cfg.Storage.OCIInsecure, "STORAGE_OCI_INSECURE")

	// Logger config
	overrideString(&cfg.Logger.Level, "LOG_LEVEL")
	overrideString(&cfg.Logger.Format, "LOG_FORMAT")
	overrideString(&cfg.Logger.OutputPath, "LOG_OUTPUT")

	applyTelemetryEnv(&cfg.Telemetry.OTLP)
	applyFrontendTelemetryEnv(&cfg.Telemetry.Frontend)

	// GPG config
	overrideBool(&cfg.GPG.Enabled, "GPG_ENABLED")
	overrideString(&cfg.GPG.KeyPath, "GPG_KEY_PATH")
	overrideString(&cfg.GPG.Passphrase, "GPG_PASSPHRASE")
	overrideBool(&cfg.GPG.AutoGenerate, "GPG_AUTO_GENERATE")
	overrideSlice(&cfg.GPG.BundleSigners, "GPG_BUNDLE_SIGNERS")

	// Attestation signing key
	overrideString(&cfg.Attest.KeyPath, "ATTESTATION_KEY_PATH")

	// Auth config
	overrideBool(&cfg.Auth.AllowAnonymousRead, "ALLOW_ANONYMOUS_READ")
	overrideBool(&cfg.Auth.LegacyAPIKeyEnabled, "LEGACY_API_KEY_ENABLED")
	overrideInt(&cfg.Auth.SessionDurationHours, "SESSION_DURATION_HOURS")
	overrideInt(&cfg.Auth.Argon2MaxConcurrent, "OPENARTIFACT_ARGON2_MAX_CONCURRENT")
	overrideString(&cfg.Auth.HMACKey, "AUTH_HMAC_KEY")
	overrideString(&cfg.Auth.OIDCServiceAccountTokenFile, "OPENARTIFACT_OIDC_SERVICEACCOUNT_TOKEN_FILE")
	overrideString(&cfg.Auth.OIDCServiceAccountCAFile, "OPENARTIFACT_OIDC_SERVICEACCOUNT_CA_FILE")
	overrideString(&cfg.Auth.SAMLSPCertPEM, "OPENARTIFACT_SAML_SP_CERT")
	overrideString(&cfg.Auth.SAMLSPKeyPEM, "OPENARTIFACT_SAML_SP_KEY")

	// Backup config
	overrideString(&cfg.Backup.BackupDir, "OPENARTIFACT_BACKUP_DIR")
	overrideDuration(&cfg.Backup.LeaseTTL, "OPENARTIFACT_BACKUP_LEASE_TTL")

	// Deferred blob deletion
	overrideDuration(&cfg.BlobDeletion.Grace, "OPENARTIFACT_BLOB_DELETION_GRACE")
	overrideDuration(&cfg.BlobDeletion.SweepInterval, "OPENARTIFACT_BLOB_DELETION_SWEEP_INTERVAL")
	overrideInt(&cfg.BlobDeletion.SweepBatch, "OPENARTIFACT_BLOB_DELETION_SWEEP_BATCH")

	// AI config
	overrideBool(&cfg.AI.Enabled, "AI_ENABLED")
	overrideBool(&cfg.AI.AutoAnalyze, "AI_AUTO_ANALYZE")
	overrideString(&cfg.AI.Provider, "AI_PROVIDER")
	overrideString(&cfg.AI.BaseURL, "AI_BASE_URL")
	overrideString(&cfg.AI.APIKey, "AI_API_KEY")
	overrideString(&cfg.AI.Model, "AI_MODEL")
	overrideInt(&cfg.AI.MaxTokens, "AI_MAX_TOKENS")
	overrideInt(&cfg.AI.TimeoutSecs, "AI_TIMEOUT_SECS")
	overrideString(&cfg.AI.SystemPrompt, "AI_SYSTEM_PROMPT")

	// Branding
	overrideString(&cfg.Branding.ProductName, "OPENARTIFACT_BRANDING_PRODUCT_NAME")
	overrideString(&cfg.Branding.LogoLight, "OPENARTIFACT_BRANDING_LOGO_LIGHT")
	overrideString(&cfg.Branding.LogoDark, "OPENARTIFACT_BRANDING_LOGO_DARK")
	overrideString(&cfg.Branding.Favicon, "OPENARTIFACT_BRANDING_FAVICON")
	overrideString(&cfg.Branding.PrimaryColor, "OPENARTIFACT_BRANDING_PRIMARY_COLOR")
	overrideString(&cfg.Branding.LoginMessage, "OPENARTIFACT_BRANDING_LOGIN_MESSAGE")
	overrideString(&cfg.Branding.SupportURL, "OPENARTIFACT_BRANDING_SUPPORT_URL")
	overrideString(&cfg.Branding.SourceURL, "OPENARTIFACT_BRANDING_SOURCE_URL")

	// Bootstrap config
	overrideString(&cfg.Bootstrap.AdminPasswordFile, "OPENARTIFACT_BOOTSTRAP_ADMIN_PASSWORD_FILE")
	overrideString(&cfg.Bootstrap.AdminPassword, "OPENARTIFACT_BOOTSTRAP_ADMIN_PASSWORD")
	overrideBool(&cfg.Bootstrap.ForcePasswordChange, "OPENARTIFACT_BOOTSTRAP_FORCE_PASSWORD_CHANGE")
	overrideString(&cfg.Bootstrap.AdminTokenFile, "OPENARTIFACT_BOOTSTRAP_ADMIN_TOKEN_FILE")
	overrideDuration(&cfg.Bootstrap.AdminTokenTTL, "OPENARTIFACT_BOOTSTRAP_ADMIN_TOKEN_TTL")
	overrideDuration(&cfg.Bootstrap.GeneratedPasswordTTL, "OPENARTIFACT_BOOTSTRAP_GENERATED_PASSWORD_TTL")

	// Projects config
	overrideBool(&cfg.Projects.SelfCreate, "OPENARTIFACT_PROJECTS_SELF_CREATE")

	// MCP config
	overrideBool(&cfg.MCP.Enabled, "MCP_ENABLED")
	overrideString(&cfg.MCP.Transport, "MCP_TRANSPORT")
	overrideString(&cfg.MCP.HTTPPath, "MCP_HTTP_PATH")
	overrideSlice(&cfg.MCP.AllowedOrigins, "MCP_ALLOWED_ORIGINS")
	overrideInt64(&cfg.MCP.MaxBodyBytes, "MCP_MAX_BODY_BYTES")
	overrideInt(&cfg.MCP.RateLimitPerMinute, "MCP_RATE_LIMIT_PER_MINUTE")
	overrideInt(&cfg.MCP.AITriggerPerMinute, "MCP_AI_TRIGGER_PER_MINUTE")

	// Worker config
	overrideInt(&cfg.Workers.MetadataRegenConcurrency, "OPENARTIFACT_METADATA_REGEN_CONCURRENCY")
	overrideDuration(&cfg.Workers.GroupMetadataWaitTimeout, "OPENARTIFACT_GROUP_METADATA_WAIT_TIMEOUT")
	overrideDuration(&cfg.Workers.GroupMetadataGenerationTimeout, "OPENARTIFACT_GROUP_METADATA_GENERATION_TIMEOUT")
	overrideDuration(&cfg.Workers.DockerGCInterval, "OPENARTIFACT_DOCKER_GC_INTERVAL")
	overrideDuration(&cfg.Workers.DockerGCGracePeriod, "OPENARTIFACT_DOCKER_GC_GRACE_PERIOD")
	overrideDuration(&cfg.Workers.RepoStatsInterval, "OPENARTIFACT_REPO_STATS_INTERVAL")
	overrideDuration(&cfg.Workers.ProxyDockerDigestTTL, "OPENARTIFACT_PROXY_DOCKER_DIGEST_TTL")
	overrideDuration(&cfg.Workers.ProxyUpstreamStallTimeout, "OPENARTIFACT_PROXY_UPSTREAM_STALL_TIMEOUT")
	overrideInt(&cfg.Workers.ProxyMaxConcurrentFetches, "OPENARTIFACT_PROXY_MAX_CONCURRENT_FETCHES")
	overrideBool(&cfg.Workers.ProxyUpstreamEnvProxy, "OPENARTIFACT_PROXY_UPSTREAM_ENV_PROXY")
	overrideSlice(&cfg.Workers.ProxyUpstreamProxyHosts, "OPENARTIFACT_PROXY_UPSTREAM_PROXY_HOSTS")
	overrideSlice(&cfg.Workers.ProxyUpstreamCustomProxies, "OPENARTIFACT_PROXY_UPSTREAM_CUSTOM_PROXIES")
	overrideSlice(&cfg.Workers.ProxyGoSumdbHosts, "OPENARTIFACT_PROXY_GO_SUMDB_HOSTS")
	overrideDuration(&cfg.Workers.DockerUploadTTL, "OPENARTIFACT_DOCKER_UPLOAD_TTL")
	overrideString(&cfg.Workers.DockerUploadDir, "OPENARTIFACT_DOCKER_UPLOAD_DIR")
	overrideInt(&cfg.Workers.WebhookDeliveryRetentionDays, "OPENARTIFACT_WEBHOOK_DELIVERY_RETENTION_DAYS")
	overrideString(&cfg.Docs.BaseURL, "OPENARTIFACT_DOCS_BASE_URL")
	overrideBool(&cfg.API.Docs.Enabled, "OPENARTIFACT_API_DOCS_ENABLED")
	overrideInt(&cfg.Trash.RetentionDays, "OPENARTIFACT_TRASH_RETENTION")
	overrideDuration(&cfg.Trash.PurgeInterval, "OPENARTIFACT_TRASH_PURGE_INTERVAL")
	overrideInt(&cfg.Audit.RetentionDays, "OPENARTIFACT_AUDIT_RETENTION_DAYS")
	overrideDuration(&cfg.Audit.PurgeInterval, "OPENARTIFACT_AUDIT_PURGE_INTERVAL")
	overrideInt(&cfg.Audit.PurgeBatchSize, "OPENARTIFACT_AUDIT_PURGE_BATCH_SIZE")

	// Federation
	overrideBool(&cfg.Federation.Enabled, "OPENARTIFACT_FEDERATION_ENABLED")
	overrideDuration(&cfg.Federation.PollInterval, "OPENARTIFACT_FEDERATION_POLL_INTERVAL")
	overrideInt(&cfg.Federation.BatchSize, "OPENARTIFACT_FEDERATION_BATCH_SIZE")
	overrideDuration(&cfg.Federation.MaxBackoff, "OPENARTIFACT_FEDERATION_MAX_BACKOFF")
	overrideDuration(&cfg.Federation.RequestTimeout, "OPENARTIFACT_FEDERATION_REQUEST_TIMEOUT")
	overrideDuration(&cfg.Federation.TombstoneRetention, "OPENARTIFACT_FEDERATION_TOMBSTONE_RETENTION")
	overrideString(&cfg.Federation.SpoolDir, "OPENARTIFACT_FEDERATION_SPOOL_DIR")
	overrideInt64(&cfg.Federation.MaxPartialBytes, "OPENARTIFACT_FEDERATION_MAX_PARTIAL_BYTES")
	overrideDuration(&cfg.Federation.MaxPartialAge, "OPENARTIFACT_FEDERATION_MAX_PARTIAL_AGE")
	overrideDuration(&cfg.Federation.MaxClockSkew, "OPENARTIFACT_FEDERATION_MAX_CLOCK_SKEW")

	// Storage replica
	applyReplicaEnvOverrides(cfg)

	// Storage tiering
	overrideBool(&cfg.Tiering.Enabled, "OPENARTIFACT_TIERING_ENABLED")
	overrideDuration(&cfg.Tiering.Interval, "OPENARTIFACT_TIERING_INTERVAL")
	overrideInt(&cfg.Tiering.Batch, "OPENARTIFACT_TIERING_BATCH")
	overrideInt(&cfg.Tiering.Concurrency, "OPENARTIFACT_TIERING_CONCURRENCY")
	overrideInt64(&cfg.Tiering.MaxBytesPerSecond, "OPENARTIFACT_TIERING_MAX_BYTES_PER_SECOND")
	overrideBool(&cfg.Tiering.VerifyReadback, "OPENARTIFACT_TIERING_VERIFY_READBACK")
	overrideDuration(&cfg.Tiering.AccessFlushInterval, "OPENARTIFACT_TIERING_ACCESS_FLUSH_INTERVAL")
	overrideDuration(&cfg.Tiering.RefreshInterval, "OPENARTIFACT_TIERING_REFRESH_INTERVAL")

	// Disaster-recovery row journal
	overrideBool(&cfg.Recovery.Journal.Enabled, "OPENARTIFACT_RECOVERY_JOURNAL_ENABLED")
	overrideDuration(&cfg.Recovery.Journal.Interval, "OPENARTIFACT_RECOVERY_JOURNAL_INTERVAL")
	overrideInt(&cfg.Recovery.Journal.Batch, "OPENARTIFACT_RECOVERY_JOURNAL_BATCH")
	overrideInt(&cfg.Recovery.Journal.Concurrency, "OPENARTIFACT_RECOVERY_JOURNAL_CONCURRENCY")
	overrideDuration(&cfg.Recovery.Journal.ReconcileInterval, "OPENARTIFACT_RECOVERY_JOURNAL_RECONCILE_INTERVAL")

	// Vulnerability scanners
	overrideBool(&cfg.OSVMirror.Enabled, "OPENARTIFACT_OSV_MIRROR_ENABLED")
	overrideString(&cfg.OSVMirror.BaseURL, "OPENARTIFACT_OSV_MIRROR_BASE_URL")
	overrideSlice(&cfg.OSVMirror.Ecosystems, "OPENARTIFACT_OSV_MIRROR_ECOSYSTEMS")
	overrideDuration(&cfg.OSVMirror.Interval, "OPENARTIFACT_OSV_MIRROR_INTERVAL")
	overrideString(&cfg.OSVMirror.TempDir, "OPENARTIFACT_OSV_MIRROR_TEMP_DIR")
	overrideInt64(&cfg.OSVMirror.MaxArchiveBytes, "OPENARTIFACT_OSV_MIRROR_MAX_ARCHIVE_BYTES")
	overrideString(&cfg.Scanners.CacheDir, "OPENARTIFACT_SCANNER_CACHE_DIR")
	overrideDuration(&cfg.Scanners.UpdateInterval, "OPENARTIFACT_SCANNER_UPDATE_INTERVAL")
	overrideBool(&cfg.Scanners.Offline, "OPENARTIFACT_SCANNER_OFFLINE")
	overrideString(&cfg.Scanners.Trivy.Path, "OPENARTIFACT_TRIVY_PATH")
	overrideString(&cfg.Scanners.Trivy.DBRepository, "OPENARTIFACT_TRIVY_DB_REPOSITORY")
	overrideString(&cfg.Scanners.Trivy.JavaDBRepository, "OPENARTIFACT_TRIVY_JAVA_DB_REPOSITORY")
	overrideString(&cfg.Scanners.Grype.Path, "OPENARTIFACT_GRYPE_PATH")
	overrideString(&cfg.Scanners.Grype.DBURL, "OPENARTIFACT_GRYPE_DB_URL")
	overrideString(&cfg.Scanners.DownloadBaseURL, "OPENARTIFACT_SCANNER_DOWNLOAD_BASE_URL")
	overrideString(&cfg.Scanners.Trivy.Install, "OPENARTIFACT_TRIVY_INSTALL")
	overrideString(&cfg.Scanners.Grype.Install, "OPENARTIFACT_GRYPE_INSTALL")
	overrideSlice(&cfg.Scanners.Image, "OPENARTIFACT_IMAGE_SCANNERS")
	overrideBool(&cfg.Exploit.Enabled, "OPENARTIFACT_EXPLOIT_ENABLED")
	overrideString(&cfg.Exploit.KEVURL, "OPENARTIFACT_EXPLOIT_KEV_URL")
	overrideString(&cfg.Exploit.EPSSURL, "OPENARTIFACT_EXPLOIT_EPSS_URL")
	overrideDuration(&cfg.Exploit.Interval, "OPENARTIFACT_EXPLOIT_INTERVAL")
	overrideFloat(&cfg.Exploit.EPSSThreshold, "OPENARTIFACT_EXPLOIT_EPSS_THRESHOLD")
	overrideBool(&cfg.QuayAPI.Enabled, "OPENARTIFACT_QUAY_API_ENABLED")
	overrideSlice(&cfg.QuayAPI.Organizations, "OPENARTIFACT_QUAY_API_ORGANIZATIONS")

	overrideDockerHostnames(&cfg.Docker.Hostnames, "OPENARTIFACT_DOCKER_HOSTNAMES")

	// Base URL
	overrideString(&cfg.BaseURL, "BASE_URL")
}

// finalizeConfig handles special configuration cases.
func finalizeConfig(cfg *Config) {
	// Handle BASE_URL default: SSO callbacks and webhook sources need a
	// configured value; package-client URLs follow the request instead.
	cfg.BaseURLSet = cfg.BaseURL != ""
	if !cfg.BaseURLSet {
		cfg.BaseURL = "http://localhost:8080"

		fmt.Fprintln(os.Stderr, "WARN: BASE_URL not set, defaulting to localhost — package-client URLs follow the request host, "+
			"but SSO callbacks and webhook links will not work behind a proxy")
	}

	// Server-relayed presigned uploads (filesystem and oci storage) point
	// clients at this server: at BASE_URL when set, else at the request's origin.
	cfg.Storage.PublicURL = cfg.ClientBaseURL()
	cfg.Storage.PublicURLFromRequest = !cfg.BaseURLSet
}

// ClientBaseURL is the operator's BASE_URL as an explicit override for the URLs
// handed to package clients, or "" when it was not set and those URLs are
// derived from each request (internal/publicurl).
func (c *Config) ClientBaseURL() string {
	if c.BaseURLSet {
		return c.BaseURL
	}

	return ""
}

// ValidateFile validates a config file without loading it into the application.
func ValidateFile(path string) error {
	cfg, err := Load(path)
	if err != nil {
		return err
	}

	return cfg.Validate()
}

func (c *Config) validateProxyWorkers() error {
	if c.Workers.GroupMetadataWaitTimeout <= 0 {
		return errGroupWaitTimeout
	}

	if c.Workers.GroupMetadataGenerationTimeout < c.Workers.GroupMetadataWaitTimeout {
		return errGroupGenerationTimeout
	}

	if c.Workers.ProxyDockerDigestTTL < 0 {
		return errNegativeDigestTTL
	}

	if c.Workers.ProxyUpstreamStallTimeout < 0 {
		return errNegativeStallTimeout
	}

	if c.Workers.ProxyMaxConcurrentFetches < 1 {
		return errProxyMaxFetches
	}

	for _, h := range c.Workers.ProxyUpstreamProxyHosts {
		if err := netutil.ValidateProxyHostPattern(h); err != nil {
			return fmt.Errorf("%w: %q", errBadProxyHostPattern, h)
		}
	}

	for _, p := range c.Workers.ProxyUpstreamCustomProxies {
		if _, err := netutil.NormalizeProxyURL(p); err != nil {
			// An entry with user info is refused; its password stays out of the error.
			if u, perr := url.Parse(p); perr == nil {
				p = u.Redacted()
			}

			return fmt.Errorf("%w: %q", errBadCustomProxy, p)
		}
	}

	for _, h := range c.Workers.ProxyGoSumdbHosts {
		if h == "" || strings.ContainsAny(h, "/@?#\\ ") {
			return fmt.Errorf("%w: %q", errBadGoSumdbHost, h)
		}
	}

	if c.Workers.RepoStatsInterval <= 0 {
		return errRepoStatsInterval
	}

	return nil
}

// Validate validates the configuration.
func (c *Config) Validate() error {
	if err := c.Server.validateListen(); err != nil {
		return err
	}

	if c.Database.Driver == "" {
		return errMissingDBDriver
	}

	if c.Storage.Type == "" {
		return errMissingStorageType
	}

	if c.Logger.Level == "" {
		return errMissingLogLevel
	}

	if c.Server.TLSEnabled && (c.Server.TLSCert == "" || c.Server.TLSKey == "") {
		return errTLSFilesRequired
	}

	if err := c.validateAIAndMCP(); err != nil {
		return err
	}

	if c.Workers.WebhookDeliveryRetentionDays < 0 {
		return errNegativeWebhookRetention
	}

	if c.Workers.DockerGCGracePeriod < 0 {
		return errNegativeDockerGCGrace
	}

	if err := c.validateProxyWorkers(); err != nil {
		return err
	}

	if c.Trash.RetentionDays < 0 {
		return errNegativeTrashRetention
	}

	if err := c.validateFederation(); err != nil {
		return err
	}

	if err := c.validateBackgroundServices(); err != nil {
		return err
	}

	if c.Database.MaxOpenConns < 0 || c.Database.MaxOpenConns == 1 {
		return errMaxOpenConnsTooSmall
	}

	if c.Database.DownloadCountFlushInterval < 0 {
		return errNegativeDownloadFlush
	}

	if c.Database.Password == placeholderPassword {
		return errPlaceholderDBPassword
	}

	if _, err := netutil.ParseNetworks(c.Server.IPAllowlist); err != nil {
		return fmt.Errorf("server.ipAllowlist: %w", err)
	}

	return c.validateFeatures()
}

// validateFeatures checks the scanner and presign settings.
func (c *Config) validateFeatures() error {
	if err := c.Scanners.validate(); err != nil {
		return err
	}

	if err := c.Scanners.normalizeImage(); err != nil {
		return err
	}

	if err := c.QuayAPI.validate(); err != nil {
		return err
	}

	if err := c.Exploit.validate(); err != nil {
		return err
	}

	if c.Auth.Argon2MaxConcurrent < 0 {
		return errNegativeArgon2Concurrent
	}

	if err := c.validateDockerHostnames(); err != nil {
		return err
	}

	if err := c.validateReplica(); err != nil {
		return err
	}

	if err := c.GPG.validate(); err != nil {
		return err
	}

	return c.validatePresign()
}

// validate rejects bundle signer entries that are not "<key>=<username>".
func (g GPGConfig) validate() error {
	for _, e := range g.BundleSigners {
		key, user, ok := strings.Cut(e, "=")
		if !ok || strings.TrimSpace(key) == "" || strings.TrimSpace(user) == "" {
			return fmt.Errorf("%w: %q", errBundleSigner, e)
		}
	}

	return nil
}

// minTieringOpenConns is the smallest explicit database pool a tier mover can
// share with the server: one pinned connection for the pass lock, plus a
// blob-lock transaction and the query its callback runs.
const minTieringOpenConns = 4

// validateTiering checks the storage tiering settings.
func (c *Config) validateTiering() error {
	t := c.Tiering

	if t.Batch < 1 || t.Concurrency < 1 {
		return errTieringBatch
	}

	if t.MaxBytesPerSecond < 0 || t.AccessFlushInterval < 0 || t.RefreshInterval < 0 {
		return errTieringNegative
	}

	// A pass holds one pooled connection for up to two hours (the cluster
	// advisory lock) that database.maxOpenConns does not account for.
	if t.Enabled && c.Database.MaxOpenConns > 0 && c.Database.MaxOpenConns < minTieringOpenConns {
		return errTieringPoolSize
	}

	return nil
}

// validateFederation checks the federation settings.
func (c *Config) validateFederation() error {
	f := c.Federation
	if f.PollInterval <= 0 || f.BatchSize < 1 || f.MaxBackoff <= 0 || f.RequestTimeout <= 0 || f.TombstoneRetention < 0 ||
		f.MaxPartialBytes <= 0 || f.MaxPartialAge <= 0 || f.MaxClockSkew <= 0 {
		return errFederationSettings
	}

	return nil
}

// validateRecovery checks the row journal settings.
func (c *Config) validateRecovery() error {
	j := c.Recovery.Journal

	if j.Batch < 1 || j.Concurrency < 1 {
		return errRecoveryBatch
	}

	if j.ReconcileInterval < 0 || j.Interval < 0 || (j.Enabled && j.Interval == 0) {
		return errRecoveryNegative
	}

	return nil
}

// validateBlobRetention checks the deferred blob deletion and backup lease settings.
// validateBackgroundServices checks the optional subsystems (telemetry,
// storage tiering, deferred blob deletion).
func (c *Config) validateBackgroundServices() error {
	if err := c.Telemetry.Validate(); err != nil {
		return err
	}

	if err := c.Branding.Validate(); err != nil {
		return fmt.Errorf("invalid branding configuration: %w", err)
	}

	if err := c.validateTiering(); err != nil {
		return err
	}

	if err := c.validateRecovery(); err != nil {
		return err
	}

	if err := c.validateBlobRetention(); err != nil {
		return err
	}

	if err := c.validateAudit(); err != nil {
		return err
	}

	return c.validateOSVMirror()
}

func (c *Config) validateBlobRetention() error {
	if c.BlobDeletion.Grace < 0 {
		return errBlobDeletionNegative
	}

	if c.BlobDeletion.SweepBatch < 1 {
		return errBlobDeletionBatch
	}

	if c.Backup.LeaseTTL <= 0 {
		return errBackupLeaseTTL
	}

	return nil
}

// validatePresign checks the presigned-URL settings.
func (c *Config) validatePresign() error {
	if c.Storage.PresignMinSize < 0 {
		return errPresignMinSize
	}

	if c.Storage.PresignMaxPendingUploads < 0 {
		return errPresignMaxPending
	}

	if ep := c.Storage.PresignEndpoint; ep != "" {
		u, err := url.Parse(ep)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			return errPresignEndpoint
		}
	}

	return nil
}

// Override helper functions — only override if env var is set.

// envProblems collects the invalid environment overrides of one Load. Only the
// variable name is recorded, never the value, which may be a secret.
var (
	envMu       sync.Mutex //nolint:gochecknoglobals // collector for applyEnvOverrides, whose signature docgen parses
	envProblems []string   //nolint:gochecknoglobals // guarded by envMu
)

// badEnv records an unparseable env override; Load turns it into an error.
func badEnv(key, want string) {
	envProblems = append(envProblems, fmt.Sprintf("%s (expected %s)", key, want))
}

// applyEnvChecked runs applyEnvOverrides and returns one error naming every
// variable whose value could not be parsed.
func applyEnvChecked(cfg *Config) error {
	envMu.Lock()
	defer envMu.Unlock()

	envProblems = nil
	applyEnvOverrides(cfg)

	if len(envProblems) == 0 {
		return nil
	}

	return fmt.Errorf("%w: %s", errInvalidEnv, strings.Join(envProblems, ", "))
}

func overrideString(cfg *string, key string) {
	if v, ok := os.LookupEnv(key); ok {
		*cfg = v
	}
}

// overrideParsed sets cfg from the environment variable key when it is set,
// parsing the raw value with parse. A blank value counts as unset; any other
// value that does not parse is recorded and makes Load fail, naming key only.
func overrideParsed[T any](cfg *T, key string, parse func(string) (T, error)) {
	if v, ok := os.LookupEnv(key); ok {
		if strings.TrimSpace(v) == "" {
			return
		}

		n, err := parse(v)
		if err != nil {
			var zero T

			badEnv(key, fmt.Sprintf("%T", zero))

			return
		}
		*cfg = n
	}
}

// trimmed makes parse ignore the spaces around its input.
func trimmed[T any](parse func(string) (T, error)) func(string) (T, error) {
	return func(s string) (T, error) { return parse(strings.TrimSpace(s)) }
}

func overrideInt(cfg *int, key string) { overrideParsed(cfg, key, trimmed(strconv.Atoi)) }

func overrideInt64(cfg *int64, key string) {
	overrideParsed(cfg, key, trimmed(func(s string) (int64, error) { return strconv.ParseInt(s, 10, 64) }))
}

func overrideBool(cfg *bool, key string) { overrideParsed(cfg, key, trimmed(strconv.ParseBool)) }

func overrideSlice(cfg *[]string, key string) {
	if v, ok := os.LookupEnv(key); ok {
		parts := strings.Split(v, ",")
		result := make([]string, 0, len(parts))

		for _, p := range parts {
			if p = strings.TrimSpace(p); p != "" {
				result = append(result, p)
			}
		}

		// An explicitly empty value clears the list set by YAML or defaults.
		if len(result) == 0 {
			result = nil
		}

		*cfg = result
	}
}

// overrideKeyValues merges comma-separated key=value pairs from the
// environment into dst, replacing values of keys already set (for example by
// YAML). An entry without a key makes Load fail, naming key only.
func overrideKeyValues(dst *map[string]string, key string) {
	v, ok := os.LookupEnv(key)
	if !ok {
		return
	}

	if *dst == nil {
		*dst = make(map[string]string)
	}

	for pair := range strings.SplitSeq(v, ",") {
		if pair = strings.TrimSpace(pair); pair == "" {
			continue
		}

		k, val, found := strings.Cut(pair, "=")
		if k = strings.TrimSpace(k); !found || k == "" {
			badEnv(key, "comma-separated key=value pairs")

			continue
		}

		(*dst)[k] = strings.TrimSpace(val)
	}
}

func overrideDuration(cfg *time.Duration, key string) { overrideParsed(cfg, key, time.ParseDuration) }

// validateMCP checks the MCP transport, limits and Origin allowlist entries
// when MCP is enabled.
func (c *Config) validateMCP() error {
	if !c.MCP.Enabled {
		return nil
	}

	if c.MCP.Transport != "http" {
		return errMCPTransport
	}

	if c.MCP.MaxBodyBytes <= 0 || c.MCP.RateLimitPerMinute < 0 || c.MCP.AITriggerPerMinute < 0 {
		return errMCPLimits
	}

	if !validMCPPath(c.MCP.HTTPPath) {
		return fmt.Errorf("%w: %q", errMCPHTTPPath, c.MCP.HTTPPath)
	}

	for _, o := range c.MCP.AllowedOrigins {
		u, err := url.Parse(o)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || (u.Path != "" && u.Path != "/") ||
			u.RawQuery != "" ||
			u.Fragment != "" {
			return fmt.Errorf("%w: %q", errMCPOrigin, o)
		}
	}

	return nil
}

// validMCPPath reports whether p is a usable MCP mount path: absolute, not the
// root, no trailing slash, and outside the route trees the server already owns.
func validMCPPath(p string) bool {
	if !strings.HasPrefix(p, "/") || p == "/" || strings.HasSuffix(p, "/") {
		return false
	}

	for _, reserved := range []string{"/api", "/repos", "/v2", "/federation", "/.well-known"} {
		if p == reserved || strings.HasPrefix(p, reserved+"/") {
			return false
		}
	}

	return true
}

// inPodServiceAccountFile is the path of a file of the service account volume
// Kubernetes mounts into every pod.
func inPodServiceAccountFile(name string) string {
	return "/var/run/secrets/kubernetes.io/serviceaccount/" + name
}
