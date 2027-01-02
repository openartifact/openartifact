// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"path"
	"strings"
)

// CachedPackage is the package a cached file belongs to, as its cache key names it.
type CachedPackage struct {
	Name    string
	Version string
	// Arch is the architecture or platform of the file; empty for the formats
	// (and files) whose keys name none.
	Arch string
}

// cachedOnlyCoordinates are the parsers used for the list only: of the formats
// without Hooks.Coordinates, and of deb, whose hook leaves out the packages some
// repositories keep below dists/. They accept package files alone, so
// Hooks.IsMetadata is not asked.
var cachedOnlyCoordinates = map[string]func(key string) (string, string, bool){ //nolint:gochecknoglobals // constant lookup table
	"ansible":  ansibleFileCoordinates,
	"composer": composerFileCoordinates,
	"conda":    condaFileCoordinates,
	"deb":      debFileCoordinates,
}

// KeysNamePackages reports whether the cache keys of the format name packages,
// so that CachedPackageOf can find any.
func KeysNamePackages(format string) bool {
	return cachedCoordinates(format) != nil
}

func cachedCoordinates(format string) func(key string) (string, string, bool) {
	if parse, found := coordinateParsers[format]; found {
		return parse
	}

	if parse, found := cachedOnlyCoordinates[format]; found {
		return parse
	}

	h, _ := hooks.Lookup(format)

	return h.Coordinates
}

// CachedPackageOf names the package of the file cached under key. ok is false
// for indexes, signatures and every other file that is no part of a package.
func CachedPackageOf(format, key string) (CachedPackage, bool) {
	parse := cachedCoordinates(format)
	if parse == nil || key == "" || strings.ContainsAny(key, "\x00\\") {
		return CachedPackage{}, false
	}

	_, filesOnly := cachedOnlyCoordinates[format]
	if h, found := hooks.Lookup(format); !filesOnly && found && h.IsMetadata != nil && h.IsMetadata(key) {
		return CachedPackage{}, false
	}

	name, version, ok := parse(key)
	if !ok || name == "" || version == "" {
		return CachedPackage{}, false
	}

	return CachedPackage{Name: name, Version: version, Arch: keyArch(format, key)}, true
}

// keyArch is the architecture of a package file its parser accepted. The switch
// reads the file name grammar of each format, which no other code shares.
func keyArch(format, key string) string {
	file := path.Base(key)

	switch format {
	case "deb":
		stem := strings.TrimSuffix(file, path.Ext(file))
		return stem[strings.LastIndexByte(stem, '_')+1:]
	case "rpm", "xbps":
		stem := strings.TrimSuffix(file, path.Ext(file))
		return stem[strings.LastIndexByte(stem, '.')+1:]
	case "apk", "conda":
		return path.Base(path.Dir(key))
	case "pacman":
		stem, _, _ := strings.Cut(file, ".pkg.tar.")
		return stem[strings.LastIndexByte(stem, '-')+1:]
	case "pypi":
		stem, wheel := strings.CutSuffix(file, ".whl")
		if !wheel {
			return ""
		}

		return stem[strings.LastIndexByte(stem, '-')+1:]
	default:
		return ""
	}
}

// ansibleFileCoordinates parses "api/v3/artifacts/collections/NS-NAME-VERSION.tar.gz";
// neither a namespace nor a name holds a hyphen.
func ansibleFileCoordinates(key string) (string, string, bool) {
	stem, found := strings.CutSuffix(path.Base(key), ".tar.gz")
	parts := strings.SplitN(stem, "-", 3)

	if !found || len(parts) != 3 {
		return "", "", false
	}

	return parts[0] + "." + parts[1], parts[2], true
}

// composerFileCoordinates parses "dists/VENDOR/NAME/VERSION/REF.zip".
func composerFileCoordinates(key string) (string, string, bool) {
	parts := strings.Split(key, "/")
	if len(parts) != 5 {
		return "", "", false
	}

	return parts[1] + "/" + parts[2], parts[3], true
}

// condaFileCoordinates parses "SUBDIR/NAME-VERSION-BUILD.conda" (or .tar.bz2).
// The build stays in the version: builds of one version are different packages.
func condaFileCoordinates(key string) (string, string, bool) {
	file := path.Base(key)

	stem, found := strings.CutSuffix(file, ".conda")
	if !found {
		stem, found = strings.CutSuffix(file, ".tar.bz2")
	}

	rest, build, hasBuild := cutLastDash(stem)
	name, version, hasVersion := cutLastDash(rest)

	return name, version + "-" + build, found && hasBuild && hasVersion && strings.Contains(key, "/")
}
