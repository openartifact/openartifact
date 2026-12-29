// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package models

// MavenPOMReader is the version of the pom reader: what it stores with a pom. A
// pom read by an older one is read again (1: the direct dependencies only).
const MavenPOMReader = 2

// PackageDependencySource is a pom that was read for its declared dependencies:
// the stored file of a hosted repository (FileID) or the cache entry of a proxy
// repository (CacheEntryID), exactly one of them. DependentName and
// DependentVersion are the package version the pom describes.
type PackageDependencySource struct {
	RepositoryID     string
	FileID           string
	CacheEntryID     string
	DependentName    string
	DependentVersion string
	// SHA256 is the digest of the pom that was read.
	SHA256 string
	// Incomplete is set when the pom could not be read completely: it is
	// malformed, or its property references or its dependencies exceed a limit.
	Incomplete bool
	// Model is what other poms can inherit from this one (JSON of
	// pkgdeps.POMModel); nil when the pom is unreadable.
	Model []byte
	// Refs are the "group:artifact:version" of the parents and BOMs it names.
	Refs []string
	// Unresolved is set when it names a parent or a BOM, so that it is left to be
	// resolved against the stored ones.
	Unresolved bool
}

// PackageDependency is one direct dependency of a pom.
type PackageDependency struct {
	// Name is the "group:artifact" of the dependency.
	Name string `json:"name"`
	// DeclaredVersion is the declared version or version range; "" when the pom
	// names none that could be resolved.
	DeclaredVersion string `json:"declared"`
	// ResolvedVersion is DeclaredVersion when it is one exact version, else "".
	ResolvedVersion string `json:"resolved"`
	Scope           string `json:"scope"`
	Optional        bool   `json:"optional"`
	// Via are the repositories other than the pom's own that the dependency was
	// derived from.
	Via []string `json:"-"`
	// Own is set when the pom declares it with a name the pom alone resolves;
	// OwnDeclared, OwnScope and OwnOptional are then what the pom alone states.
	Own         bool   `json:"own"`
	OwnDeclared string `json:"own_declared"`
	OwnScope    string `json:"own_scope"`
	OwnOptional bool   `json:"own_optional"`
}

// PackageDependentsOptions selects the dependents of a package.
type PackageDependentsOptions struct {
	// Readable are the ids of the repositories the caller may read; dependents of
	// no other repository are listed, nor anything derived from one.
	Readable []string
	// Name is the "group:artifact" of the dependency.
	Name string
	// Version restricts the result to dependents that declare this version or an
	// unresolved one; "" lists every declared version.
	Version string
	Limit   int
	Offset  int
}

// PackageDependent is a package version that declares a dependency.
type PackageDependent struct {
	// ID is the listing row id of a pom that declares the dependency.
	ID             string
	Repository     string
	RepositoryType string
	Name           string
	Version        string
	// DeclaredVersion is the version or range as declared, "" when unknown, and
	// ResolvedVersion the exact version, "" when unresolved.
	DeclaredVersion string
	ResolvedVersion string
	Scope           string
	Optional        bool
	// CachePath is the upstream path of the cached pom of a proxy repository,
	// the name its package page is addressed by; "" in a hosted repository.
	CachePath string
}

// MavenDependentEdge is one step up of a dependency chain: Dependent declares a
// dependency on the package version (Target, TargetVersion) that was asked for.
type MavenDependentEdge struct {
	Dependent PackageDependent
	// Target and TargetVersion name the asked package version it matches.
	Target        string
	TargetVersion string
}

// MavenDependency is one step down of a dependency chain.
type MavenDependency struct {
	Name string
	// Version is "" when unresolved.
	Version  string
	Scope    string
	Optional bool
}

// StalePOM is a read pom whose dependencies are to be resolved again.
type StalePOM struct {
	ID           string
	RepositoryID string
	Revision     int64
	Model        []byte
}

// FindingCoordinates names the package of one finding for PulledIn lookups, as
// the findings view records it.
type FindingCoordinates struct {
	RepositoryID   string
	ArtifactID     string
	PackageName    string
	PackageVersion string
}

// PulledIn is one hosted package that pulls a package version in.
type PulledIn struct {
	Repository string
	Name       string
	Version    string
	// Scope and Optional are those of the hosted package's own declaration at the
	// start of the chain.
	Scope    string
	Optional bool
	// Resolved is false when a link of the chain names no exact version.
	Resolved bool
}

// PendingHostedPOM is a stored pom of a hosted repository that was not read yet.
type PendingHostedPOM struct {
	FileID           string
	RepositoryID     string
	DependentName    string
	DependentVersion string
	SHA256           string
}

// PendingCachedPOM is a cached pom of a proxy repository that was not read yet.
type PendingCachedPOM struct {
	CacheEntryID string
	RepositoryID string
	CacheKey     string
	SHA256       string
}
