// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package models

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
}

// PackageDependency is one direct dependency a pom declares.
type PackageDependency struct {
	// Name is the "group:artifact" of the dependency.
	Name string
	// DeclaredVersion is the declared version or version range; "" when the pom
	// names none that could be resolved from itself.
	DeclaredVersion string
	Scope           string
}

// PackageDependentsOptions selects the dependents of a package in a repository.
type PackageDependentsOptions struct {
	RepoID string
	// Name is the "group:artifact" of the dependency.
	Name string
	// Version restricts the result to dependents that declare exactly this
	// version; "" lists every declared version.
	Version string
	Limit   int
	Offset  int
}

// PackageDependent is a package version that declares a dependency.
type PackageDependent struct {
	// ID is the listing row id of a pom that declares the dependency.
	ID              string
	Name            string
	Version         string
	DeclaredVersion string
	Scope           string
	// CachePath is the upstream path of the cached pom of a proxy repository,
	// the name its package page is addressed by; "" in a hosted repository.
	CachePath string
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
