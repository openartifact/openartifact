// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"path"
	"strings"

	pkgansible "github.com/openartifact/openartifact/pkg/ansible"
	pkgconda "github.com/openartifact/openartifact/pkg/conda"
	pkgmaven "github.com/openartifact/openartifact/pkg/maven"
	pkgpub "github.com/openartifact/openartifact/pkg/pub"
)

// sidecarSuffixes are the checksum, signature and metadata files that belong to
// the version of the file they are named after.
//
//nolint:gochecknoglobals // constant table
var sidecarSuffixes = []string{
	".sha1",
	".sha256",
	".sha512",
	".md5",
	".asc",
	".sig",
	".prov",
	".metadata",
}

// CachedFileVersion is the package version the file cached under key belongs
// to; ok is false for an index, a metadata document, and for formats whose
// cache keys name no version (docker, huggingface, nix, raw, ...).
func CachedFileVersion(format, key string) (string, string, bool) {
	for _, suffix := range sidecarSuffixes {
		if base, found := strings.CutSuffix(key, suffix); found {
			key = base
			break
		}
	}

	// go: the .mod and .info of a version go with its .zip.
	if format == "go" {
		if ext := path.Ext(key); ext == ".mod" || ext == ".info" {
			key = strings.TrimSuffix(key, ext) + ".zip"
		}
	}

	if pkg, version := keyCoordinates(format, key); pkg != "" && version != "" {
		return pkg, version, true
	}

	return fileNameVersion(format, key)
}

// fileNameVersion covers the formats that have no coordinates hook but keep the
// version in the key of a package file.
func fileNameVersion(format, key string) (string, string, bool) {
	segs := strings.Split(key, "/")

	switch format {
	case "composer":
		// dists/<vendor>/<name>/<version>/<ref>.zip
		if len(segs) == 5 && segs[0]+"/" == composerDistDir {
			return segs[1] + "/" + segs[2], segs[3], true
		}
	case "terraform":
		return terraformFileVersion(segs)
	case "ansible":
		if file, found := strings.CutPrefix(key, ansibleArtifactDir); found {
			if ns, name, version, ok := pkgansible.ParseFileName(file); ok {
				return ns + "." + name, version, true
			}
		}
	case "pub":
		if file, found := strings.CutPrefix(key, pkgpub.ArchivesDir); found {
			return pkgpub.ParseArchiveName(file)
		}
	case "conda":
		if f, ok := pkgconda.ParseFilename(path.Base(key)); ok {
			return f.Name, f.Version, true
		}
	}

	return "", "", false
}

// terraformFileVersion reads a Terraform proxy cache key. The repository name
// is the namespace, so the keys carry none:
// providers/<type>/<version>/..., modules/<name>/<system>/<version>/<file>.
// versions, indexes and other metadata have no version segment.
func terraformFileVersion(segs []string) (string, string, bool) {
	if len(segs) >= 4 && segs[0] == "providers" && segs[1] != "" && segs[2] != "" && segs[2] != "versions" {
		return segs[1], segs[2], true
	}

	if len(segs) >= 5 && segs[0] == "modules" && segs[1] != "" && segs[2] != "" && segs[3] != "" && segs[3] != "versions" {
		return segs[1] + "/" + segs[2], segs[3], true
	}

	return "", "", false
}

// VersionFilePrefix is a prefix of the cache key of every file of version of
// pkg in a proxy of format; empty when the keys share none.
func VersionFilePrefix(format, pkg, version string) string {
	switch format {
	case mavenFormat:
		if dir, ok := pkgmaven.PackageDir(pkg); ok {
			return dir + "/" + version + "/"
		}
	case "nuget":
		return "v3/package/" + strings.ToLower(pkg) + "/" + strings.ToLower(version) + "/"
	}

	if prefixOf, found := cacheKeyPrefixes[format]; found {
		if prefix, ok := prefixOf(pkg); ok {
			return prefix
		}
	}

	return ""
}

// IsVersionFile reports whether the file cached under key belongs to version of
// pkg.
func IsVersionFile(format, pkg, version, key string) bool {
	switch format {
	case mavenFormat, "nuget":
		// The version has its own directory: everything in it is its file.
		prefix := VersionFilePrefix(format, pkg, version)

		return prefix != "" && strings.HasPrefix(key, prefix)
	case "pypi":
		v, ok := cachedKeyVersion(format, pkg, strings.TrimSuffix(key, ".metadata"))

		return ok && v == version
	}

	name, v, ok := CachedFileVersion(format, key)
	if !ok || v != version {
		return false
	}

	// crates.io names are case-insensitive.
	if format == "cargo" {
		return strings.EqualFold(name, pkg)
	}

	return name == pkg
}
