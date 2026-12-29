// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package vuln

import (
	"regexp"
	"strings"

	pkgapk "github.com/M0Rf30/pkgformat/apk"
)

const (
	ecosystemAPK = "apk"
	alpineID     = "alpine"
	// alpineOSVPrefix starts the OSV ecosystem of one Alpine release
	// ("Alpine:v3.20").
	alpineOSVPrefix = "Alpine:v"
)

// alpineReleases are the releases advisories exist for. Any other one (a newer
// release, "edge") would match nothing and read as clean, so it counts as
// unknown; extend the table when Alpine publishes a release.
//
//nolint:gochecknoglobals // immutable lookup table
var alpineReleases = map[string]bool{
	"3.2": true, "3.3": true, "3.4": true, "3.5": true, "3.6": true, "3.7": true,
	"3.8": true, "3.9": true, "3.10": true, "3.11": true, "3.12": true, "3.13": true,
	"3.14": true, "3.15": true, "3.16": true, "3.17": true, "3.18": true, "3.19": true,
	"3.20": true, "3.21": true, "3.22": true, "3.23": true, "3.24": true, "3.25": true,
}

// alpineVersion is "3.20" or "3.20.3", optionally spelled "v3.20" (a repository
// branch) or "alpine-3.20.3" (a distro qualifier). A pre-release
// ("3.22.0_alpha20250108", an edge image) does not match.
var alpineVersion = regexp.MustCompile(`^(?:alpine-|v)?(\d+\.\d+)(?:\.\d+)?$`)

// AlpineDistro returns the distro ("alpine-3.20") of a distro qualifier or
// repository branch naming an Alpine release, or "" when it names none or one
// without advisories.
func AlpineDistro(s string) string {
	m := alpineVersion.FindStringSubmatch(s)
	if m == nil || !alpineReleases[m[1]] {
		return ""
	}

	return alpineID + "-" + m[1]
}

// alpineRelease returns the release ("3.20") of an apk package's distro, ""
// when the distro is not a known Alpine release.
func alpineRelease(distro string) string {
	d := AlpineDistro(distro)
	if d == "" || !strings.HasPrefix(distro, alpineID+"-") {
		return ""
	}

	return strings.TrimPrefix(d, alpineID+"-")
}

// AlpineEcosystem returns the OSV ecosystem ("Alpine:v3.20") of the distro of
// an apk package, "" when its release is unknown.
func AlpineEcosystem(distro string) string {
	release := alpineRelease(distro)
	if release == "" {
		return ""
	}

	return alpineOSVPrefix + release
}

// alpineSource is the name Alpine advisories are written against: the source
// (origin) package, which subpackages such as libssl3 share.
func alpineSource(p Package) string {
	if p.Source != "" {
		return p.Source
	}

	return p.Name
}

// apkScanRefusal is why no scanner can match an apk package, or nil.
func apkScanRefusal(scanner string, p Package) *ScanError {
	switch {
	case alpineRelease(p.Distro) == "":
		return newScanError(scanner, FailureRelease, errDistroRequired)
	case !pkgapk.ValidVersion(p.Version):
		return newScanError(scanner, FailureVersion, errNoPURL)
	}

	return nil
}
