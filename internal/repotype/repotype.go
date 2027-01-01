// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package repotype is the registry of package formats and the policy derived
// from it: which formats exist, which can be served as proxy, group or
// federated repositories, and the per-format facts that more than one package
// needs (default upstream, signing, URL namespace, Package URL type, vuln
// ecosystem, version rules). It is the single policy shared by repository
// creation (reject what cannot be served) and request dispatch (serve what was
// accepted).
//
// Adding a format starts here: add one Spec to the registry, then follow the
// checklist in docs/development/README.md. internal/formats then registers the
// format's plugin (internal/format/plugin), which the server mounts from this
// Spec; a test there fails until the plugin and the Spec agree.
package repotype

import (
	"slices"
	"strings"
)

// The web UI consumes the format lists as web/src/lib/formats.generated.ts.
//go:generate go run ../../cmd/genformats -root ../..

const (
	Hosted = "hosted"
	Proxy  = "proxy"
	Group  = "group"
)

// DockerHubUpstream is the upstream of a docker proxy repository created
// without an explicit upstream_url.
const DockerHubUpstream = "https://registry-1.docker.io"

// MaxUpstreamURLs bounds the upstream_urls of one raw proxy repository.
const MaxUpstreamURLs = 256

// MaxUpstreamKeyURLs bounds upstream_key_urls of a deb proxy: the three keys of
// each supported Debian release and its security archive fit several times.
const MaxUpstreamKeyURLs = 32

// Signing is how a format's repository metadata is signed.
type Signing string

const (
	// SigningNone is a format whose metadata is not signed.
	SigningNone Signing = ""
	// SigningGPG is a format signed with an OpenPGP key (admin GPG keys can be
	// assigned to its hosted repositories).
	SigningGPG Signing = "gpg"
	// SigningRSA is a format signed with the RSA key of its own admin endpoint
	// (the APKINDEX key of apk).
	SigningRSA Signing = "rsa"
	// SigningEd25519 is a format signed with an ed25519 key of its own admin
	// endpoint (the narinfo key of nix).
	SigningEd25519 Signing = "ed25519"
)

// Versioning is the version scheme of a format; it decides what counts as a
// release and how versions compare.
type Versioning string

const (
	// VersionOpaque is a format without a snapshot or pre-release concept:
	// every version is a release (apk, conan, conda, deb, docker, pacman, raw,
	// rpm).
	VersionOpaque Versioning = ""
	// VersionMaven is the Maven scheme: "-SNAPSHOT" versions are not releases,
	// and versions compare with the Maven comparator (ivy, maven, sbt).
	VersionMaven Versioning = "maven"
	// VersionSemver is semantic versioning: a "-" pre-release part is not a
	// release (cargo, go, helm, npm, nuget, terraform).
	VersionSemver Versioning = "semver"
	// VersionPEP440 is the Python scheme: a/b/rc/dev segments are not releases.
	VersionPEP440 Versioning = "pep440"
	// VersionGem is the RubyGems scheme: a letter in the version makes it a
	// pre-release.
	VersionGem Versioning = "gem"
)

// Mount is where a format's hosted routes are served.
type Mount string

const (
	// MountShared formats are served under /repos/{repo}/..., on the one
	// subrouter every shared format registers its routes on.
	MountShared Mount = ""
	// MountGuarded formats are served on the shared /repos/{repo} subrouter too,
	// but only through the handler's guard middleware: their paths (nix
	// /<hash>.narinfo, composer /p2/...) clash with the parameter routes of the
	// other formats, so the guard serves them for repositories of the format
	// only and no route of the format is registered there.
	MountGuarded Mount = "guarded"
	// MountIsolated formats are served under /repos/<format>/{repo}/..., so the
	// format name can never be a repository name.
	MountIsolated Mount = "isolated"
	// MountDispatcher formats have no route of their own: the repository
	// dispatcher serves their hosted repositories itself (apk: free-form
	// <branch>/<repo>/<arch>/<file> paths that no route of the shared
	// subrouter can express without shadowing other formats).
	MountDispatcher Mount = "dispatcher"
	// MountOCI is the registry protocol under /v2/ (docker).
	MountOCI Mount = "oci"
)

// DownloadRecording is how a format records the downloads of its hosted
// repositories. A format that starts recording also needs its row in
// download_tracking (a migration).
type DownloadRecording string

const (
	// DownloadsNotRecorded: downloads leave no trace.
	DownloadsNotRecorded DownloadRecording = ""
	// DownloadsPerFile: package_files.download_count and last_downloaded_at.
	DownloadsPerFile DownloadRecording = "file"
	// DownloadsPerImage: docker_downloads, the manifest pulls of a tag or digest.
	DownloadsPerImage DownloadRecording = "image"
)

// UploadCount says who counts a write route in openartifact_uploads_total.
type UploadCount int

const (
	// CountedByMiddleware routes are counted by the metrics middleware from the
	// HTTP status, under the format's name.
	CountedByMiddleware UploadCount = iota
	// CountedByHandler routes are counted by the handler itself
	// (metrics.Registry.CountUpload): the route is shared by several formats or
	// the outcome is not the HTTP status (the presigned completion).
	CountedByHandler
	// NotAnUpload routes publish no package (yank, delete batches, upload
	// negotiation, metadata).
	NotAnUpload
)

// UploadRoute classifies one write route (PUT, POST or PATCH) of a format by
// its chi route pattern, as chi.Context.RoutePattern reports it (no trailing
// slash). A route that writes and is not listed here is a test failure, so a new
// format cannot forget to count its uploads.
type UploadRoute struct {
	Pattern string
	Count   UploadCount
	// Method is the HTTP method that uploads (CountedByMiddleware only); other
	// methods on the same route are not counted. "" is the OCI registry route,
	// which the middleware classifies by the endpoint the path addresses.
	Method string
	// Format is the owning format, set by UploadRoutes; leave it empty in a
	// Spec. It is the format label of a CountedByMiddleware route.
	Format string
}

// Spec describes one package format. Name is the repository format id: the
// value of repositories.format and of the API's format field.
type Spec struct {
	Name string
	// Proxy and Group report whether proxy or group repositories of the format
	// can be served.
	Proxy bool
	Group bool
	// NoHosted marks a format that has no hosted repositories: it can only be
	// created as a proxy (or a group of proxies). Such a format stores no package
	// rows, keeps everything in the proxy cache and registers no hosted routes
	// (huggingface).
	NoHosted bool
	// Federation reports whether hosted repositories can be federated
	// (docs/design/federation.md): the formats whose units the federation
	// codecs replicate.
	Federation bool
	// GeneratedGroupMetadata is set for formats whose groups serve metadata the
	// group worker generates from their members (apk, deb, pacman, rpm) rather
	// than resolving requests member by member.
	GeneratedGroupMetadata bool
	// GroupDeploy marks a format whose groups may name a hosted member as their
	// deploy target (repositories.deploy_target_id): a publish is one or more
	// independent requests under the repository path (PUT or POST), so a group
	// can serve it as its target. Docker (a push is a session), the REST-upload
	// formats (apk, deb, pacman, rpm) and proxy-only formats are not.
	GroupDeploy bool
	// DefaultUpstream is the upstream a proxy repository uses when none is
	// given, "" for formats without a well-known public upstream.
	DefaultUpstream string
	// Signing is how the format's metadata is signed.
	Signing Signing
	// Mount is where the format's hosted routes are served. The isolated
	// formats (MountIsolated) are served under /repos/<format>/{repo}/..., so
	// the format name can never be a repository name.
	Mount Mount
	// RestUploadEndpoint is the REST upload endpoint, relative to
	// /api/v1/repositories/{repo}/, of a format that is not uploaded through a
	// route under /repos/{repo} (deb: "debs", rpm: "packages"); "" for every
	// other format. A POST to /repos/{repo}/upload of such a repository is
	// answered with this hint.
	RestUploadEndpoint string
	// PackageSigning is set for the formats whose hosted repositories can sign
	// the packages they store, not only their metadata (rpm sign_packages).
	PackageSigning bool
	// Uploads classifies the format's write routes for the upload counter.
	Uploads []UploadRoute
	// Versioning is the version scheme.
	Versioning Versioning
	// Downloads is how the hosted repositories of the format record downloads;
	// the cleanup criterion keep_downloaded_since_days needs it.
	Downloads DownloadRecording
	// PURLType is the Package URL type of the format's packages, "" for
	// formats without one (their packages use the "generic" type).
	PURLType string
	// OSVEcosystem is the OSV ecosystem name the OSV scanner queries, "" for
	// formats OSV has no ecosystem for or names differently (swift: OSV uses
	// the source repository URL, not scope.name).
	OSVEcosystem string
	// GrypeScan reports whether grype can scan the format's packages through
	// their Package URL.
	GrypeScan bool
	// NoCuration marks a proxy format whose requests the curation gate does not
	// cover (nix, terraform): a curation_mode other than off would promise a
	// block nothing enforces, so the API refuses it.
	NoCuration bool
	// DistroScoped formats (deb, rpm, apk) are only meaningful inside a distribution
	// release: scanners need it to match advisories.
	DistroScoped bool
}

// specs is the registry, in alphabetical order (the order of the format pickers).
// Treat it as read-only.
//
//nolint:gochecknoglobals // immutable registry
var specs = [...]Spec{
	{
		Name: "ansible", GroupDeploy: true, Uploads: ansibleUploads,
		Proxy: true, Group: true, DefaultUpstream: "https://galaxy.ansible.com", Versioning: VersionSemver,
	},
	{
		Name: "apk", Downloads: DownloadsPerFile, Mount: MountDispatcher, Uploads: apkUploads,
		Proxy: true, Group: true, GeneratedGroupMetadata: true, Signing: SigningRSA,
		PURLType: "apk", OSVEcosystem: "Alpine", GrypeScan: true, DistroScoped: true,
	},
	{
		Name: "cargo", Downloads: DownloadsPerFile, GroupDeploy: true, Uploads: cargoUploads,
		Proxy: true, Group: true, Federation: true, DefaultUpstream: "https://index.crates.io",
		Versioning: VersionSemver, PURLType: "cargo", OSVEcosystem: "crates.io", GrypeScan: true,
	},
	{
		Name: "cocoapods", Proxy: true, NoHosted: true, DefaultUpstream: "https://cdn.cocoapods.org",
		Versioning: VersionGem, PURLType: "cocoapods",
	},
	{
		Name: "composer", GroupDeploy: true, Mount: MountGuarded,
		Proxy: true, Group: true, DefaultUpstream: "https://repo.packagist.org",
		Versioning: VersionSemver, PURLType: "composer", OSVEcosystem: "Packagist", GrypeScan: true,
	},
	{
		Name: "conan", GroupDeploy: true, Uploads: conanUploads,
		Proxy: true, Group: true, DefaultUpstream: "https://center2.conan.io", PURLType: "conan",
	},
	{
		Name: "conda", Downloads: DownloadsPerFile, GroupDeploy: true, Uploads: condaUploads,
		Proxy: true, Group: true, PURLType: "conda",
	},
	{
		Name: "cran", Uploads: cranUploads,
		Proxy: true, Group: true, Mount: MountIsolated, DefaultUpstream: "https://cloud.r-project.org",
		PURLType: "cran", OSVEcosystem: "CRAN",
	},
	{
		Name: "deb", RestUploadEndpoint: "debs", Uploads: debUploads,
		Proxy: true, Group: true, GeneratedGroupMetadata: true, Signing: SigningGPG,
		PURLType: "deb", OSVEcosystem: "Debian", GrypeScan: true, DistroScoped: true,
	},
	{
		Name: "docker", Downloads: DownloadsPerImage, Mount: MountOCI, Uploads: dockerUploads,
		Proxy: true, Group: true, Federation: true,
		DefaultUpstream: DockerHubUpstream, PURLType: "docker",
	},
	{
		Name: "gitlfs", Downloads: DownloadsPerFile, Mount: MountIsolated, Uploads: gitlfsUploads,
	},
	{
		Name: "go", GroupDeploy: true, Uploads: goUploads,
		Proxy: true, Group: true, Federation: true, DefaultUpstream: "https://proxy.golang.org",
		Versioning: VersionSemver, PURLType: "golang", OSVEcosystem: "Go", GrypeScan: true,
	},
	{
		Name: "helm", GroupDeploy: true, Uploads: helmUploads,
		Proxy: true, Group: true, Federation: true,
		Versioning: VersionSemver, PURLType: "helm",
	},
	{
		Name: "huggingface", Proxy: true, Group: true, NoHosted: true, DefaultUpstream: "https://huggingface.co",
		PURLType: "huggingface",
	},
	{
		Name: "ivy", GroupDeploy: true, Uploads: ivyUploads,
		Proxy: true, Group: true, Mount: MountIsolated, Versioning: VersionMaven, PURLType: "maven",
	},
	{
		Name: "maven", Downloads: DownloadsPerFile, GroupDeploy: true, Uploads: mavenUploads,
		Proxy: true, Group: true, Federation: true, Mount: MountIsolated,
		Versioning: VersionMaven, PURLType: "maven", OSVEcosystem: "Maven", GrypeScan: true,
	},
	{
		Name: "nix", Downloads: DownloadsPerFile, GroupDeploy: true, NoCuration: true, Mount: MountGuarded, Signing: SigningEd25519,
		Proxy: true, Group: true, DefaultUpstream: "https://cache.nixos.org",
	},
	{
		Name: "npm", Downloads: DownloadsPerFile, GroupDeploy: true, Uploads: npmUploads,
		Proxy: true, Group: true, Federation: true,
		Versioning: VersionSemver, PURLType: "npm", OSVEcosystem: "npm", GrypeScan: true,
	},
	{
		Name: "nuget", Downloads: DownloadsPerFile, GroupDeploy: true, Uploads: nugetUploads,
		Proxy: true, Group: true, Federation: true, DefaultUpstream: "https://api.nuget.org/v3/index.json",
		Versioning: VersionSemver, PURLType: "nuget", OSVEcosystem: "NuGet", GrypeScan: true,
	},
	{
		Name: "p2", NoHosted: true, Proxy: true, Mount: MountIsolated,
	},
	{
		Name: "pacman", Uploads: pacmanUploads,
		Proxy: true, Group: true, GeneratedGroupMetadata: true, DefaultUpstream: "https://geo.mirror.pkgbuild.com",
		Signing: SigningGPG, PURLType: "alpm",
	},
	{
		Name: "pub", Uploads: pubUploads,
		Proxy: true, Group: true, Mount: MountIsolated, DefaultUpstream: "https://pub.dev",
		Versioning: VersionSemver, PURLType: "pub", OSVEcosystem: "Pub", GrypeScan: true,
	},
	{
		Name: "pypi", Downloads: DownloadsPerFile, GroupDeploy: true, Uploads: pypiUploads,
		Proxy: true, Group: true, Federation: true, DefaultUpstream: "https://pypi.org/simple",
		Versioning: VersionPEP440, PURLType: "pypi", OSVEcosystem: "PyPI", GrypeScan: true,
	},
	{
		Name: "raw", GroupDeploy: true, Uploads: rawUploads,
		Proxy: true, Group: true, Federation: true, Mount: MountIsolated,
	},
	{
		Name: "rpm", RestUploadEndpoint: "packages", PackageSigning: true, Uploads: rpmUploads,
		Proxy: true, Group: true, GeneratedGroupMetadata: true, Signing: SigningGPG,
		PURLType: "rpm", OSVEcosystem: "Red Hat", GrypeScan: true, DistroScoped: true,
	},
	{
		Name: "rubygems", GroupDeploy: true, Uploads: rubygemsUploads,
		Proxy: true, Group: true, DefaultUpstream: "https://rubygems.org",
		Versioning: VersionGem, PURLType: "gem", OSVEcosystem: "RubyGems", GrypeScan: true,
	},
	{
		Name: "sbt", GroupDeploy: true, Uploads: sbtUploads,
		Proxy: true, Group: true, Mount: MountIsolated, Versioning: VersionMaven, PURLType: "maven",
	},
	{
		Name: "swift", Mount: MountIsolated, Uploads: swiftUploads,
		Proxy: true, Group: true, Versioning: VersionSemver, PURLType: "swift",
	},
	{
		Name: "terraform", Downloads: DownloadsPerFile, GroupDeploy: true, NoCuration: true, Uploads: terraformUploads,
		Proxy: true, Group: true, DefaultUpstream: "https://registry.terraform.io",
		Signing: SigningGPG, Versioning: VersionSemver,
	},
	{
		Name: "xbps", Mount: MountIsolated, Uploads: xbpsUploads,
		Proxy: true, DefaultUpstream: "https://repo-default.voidlinux.org/current", Signing: SigningRSA,
	},
}

//nolint:gochecknoglobals // immutable index over specs
var byName = func() map[string]int {
	m := make(map[string]int, len(specs))
	for i := range specs {
		m[specs[i].Name] = i
	}

	return m
}()

// Lookup returns the Spec of the format and whether it is registered. The name
// is matched exactly (formats are lower case).
func Lookup(name string) (Spec, bool) {
	i, ok := byName[name]
	if !ok {
		return Spec{}, false
	}

	return specs[i], true
}

// Downloads is how the format records downloads, DownloadsNotRecorded for
// unknown formats.
func Downloads(format string) DownloadRecording {
	s, _ := Lookup(format)

	return s.Downloads
}

// Valid reports whether name is a registered format: the values the
// chk_repo_format constraint of the repositories table accepts.
func Valid(name string) bool {
	_, ok := byName[name]

	return ok
}

// Names returns the registered format ids in display (alphabetical) order.
func Names() []string {
	names := make([]string, len(specs))
	for i := range specs {
		names[i] = specs[i].Name
	}

	return names
}

// SortedNames returns the registered format ids in alphabetical order, the
// order of error messages and API enums.
func SortedNames() []string {
	names := Names()
	slices.Sort(names)

	return names
}

// ProxySupported reports whether proxy repositories of format can be served:
// the formats whose upstream files are mirrored by path, and docker, which is
// pulled through the OCI distribution protocol.
func ProxySupported(format string) bool {
	s, _ := Lookup(format)

	return s.Proxy
}

// HostedSupported reports whether hosted repositories of format can be created:
// every format but the proxy-only ones (Spec.NoHosted). An unknown format is not.
func HostedSupported(format string) bool {
	s, ok := Lookup(format)

	return ok && !s.NoHosted
}

// HostedFormats lists the formats that have hosted repositories for error messages.
func HostedFormats() string { return list(func(s Spec) bool { return !s.NoHosted }) }

// GroupSupported reports whether group repositories of format can be served.
// Groups resolve members by path (and merge Maven metadata, npm packuments,
// NuGet registrations, PyPI project pages, Go version lists, Conan revision
// lists and searches and the RubyGems compact index; ivy, raw and sbt groups
// answer from the first member that has the file), for docker by OCI
// manifest/blob, and for apk, deb, pacman and rpm by generating the
// Release/Packages indexes, repodata or databases of the group from all
// members (internal/worker's GroupMetadataWorker) and serving each package
// from the member that owns it.
func GroupSupported(format string) bool {
	s, _ := Lookup(format)

	return s.Group
}

// GroupDeploySupported reports whether a group of format may name a hosted
// member as its deploy target (Spec.GroupDeploy).
func GroupDeploySupported(format string) bool {
	s, _ := Lookup(format)

	return s.GroupDeploy
}

// GeneratedGroupMetadata reports whether the groups of format serve metadata
// the group worker generates from their members (apk, deb, pacman and rpm)
// rather than resolving requests member by member.
func GeneratedGroupMetadata(format string) bool {
	s, _ := Lookup(format)

	return s.GeneratedGroupMetadata
}

// FederationSupported reports whether hosted repositories of format can be
// federated (docs/design/federation.md): the formats whose units the
// federation codecs (internal/federation) replicate.
func FederationSupported(format string) bool {
	s, _ := Lookup(format)

	return s.Federation
}

// DefaultUpstreamURL is the upstream a proxy repository of format uses when
// none is given, "" for formats without a well-known public upstream.
func DefaultUpstreamURL(format string) string {
	s, _ := Lookup(format)

	return s.DefaultUpstream
}

// Isolated reports whether format is served under /repos/<format>/{repo}/...
// (the isolated namespaces) instead of /repos/{repo}/....
func Isolated(format string) bool {
	s, _ := Lookup(format)

	return s.Mount == MountIsolated
}

// MountOf is where format's hosted routes are served; MountShared for an
// unknown format.
func MountOf(format string) Mount {
	s, _ := Lookup(format)

	return s.Mount
}

// RestUploadEndpoint is the REST upload endpoint of format (Spec.RestUploadEndpoint),
// "" when the format is uploaded through its native routes.
func RestUploadEndpoint(format string) string {
	s, _ := Lookup(format)

	return s.RestUploadEndpoint
}

// PackageSigning reports whether hosted repositories of format can sign the
// packages they store (Spec.PackageSigning).
func PackageSigning(format string) bool {
	s, _ := Lookup(format)

	return s.PackageSigning
}

// GeneratedGroupMetadataFormats returns the formats whose groups serve
// generated metadata (GeneratedGroupMetadata), sorted by name.
func GeneratedGroupMetadataFormats() []string {
	var out []string

	for i := range specs {
		if specs[i].GeneratedGroupMetadata {
			out = append(out, specs[i].Name)
		}
	}

	return out
}

// ReservedName reports names that can never be repository names: they collide
// with Vue router pages (/repos/new, /repos/settings, /repos/trash) or with the
// isolated /repos/<format>/{name} namespaces, which would make the repository's
// own pages and native URLs unreachable. Every path that creates a repository
// (API, declarative manifests, backup restore) applies it.
func ReservedName(name string) bool {
	switch name = strings.ToLower(name); name {
	case "new", "settings", "trash":
		return true
	}

	return Isolated(name)
}

// GPGSigned reports whether hosted repositories of format are signed with an
// OpenPGP key an admin can assign.
func GPGSigned(format string) bool {
	s, _ := Lookup(format)

	return s.Signing == SigningGPG
}

// GPGFormats lists the formats signed with an OpenPGP key for error messages.
func GPGFormats() string { return list(func(s Spec) bool { return s.Signing == SigningGPG }) }

// ProxyFormats lists the proxy-capable formats for error messages.
func ProxyFormats() string { return list(func(s Spec) bool { return s.Proxy }) }

// GroupFormats lists the group-capable formats for error messages.
func GroupFormats() string { return list(func(s Spec) bool { return s.Group }) }

// GroupDeployFormats lists the formats whose groups can have a deploy target for error messages.
func GroupDeployFormats() string { return list(func(s Spec) bool { return s.GroupDeploy }) }

// FederationFormats lists the federation-capable formats for error messages.
func FederationFormats() string { return list(func(s Spec) bool { return s.Federation }) }

// list joins the names of the formats selected by keep, sorted.
func list(keep func(Spec) bool) string {
	var names []string

	for i := range specs {
		if keep(specs[i]) {
			names = append(names, specs[i].Name)
		}
	}

	slices.Sort(names)

	return strings.Join(names, ", ")
}
