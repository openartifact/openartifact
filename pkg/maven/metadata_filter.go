// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package maven

import (
	"slices"
	"strings"
)

// DropVersions removes the versions held reports from an artifact-level
// document, the way a repository that refuses them presents the artifact:
// latest and release stay when they name a version that is left, else they move
// to the newest one left (release: the newest that is no SNAPSHOT). It reports
// whether the document changed; one without a version list never does.
func (m *Metadata) DropVersions(held func(version string) bool) bool {
	v := m.Versioning
	if v == nil || len(v.Versions) == 0 {
		return false
	}

	gone := func(version string) bool {
		version = strings.TrimSpace(version)
		return version != "" && held(version)
	}

	left := slices.DeleteFunc(slices.Clone(v.Versions), gone)
	latestGone, releaseGone, versionGone := gone(v.Latest), gone(v.Release), gone(m.Version)

	if len(left) == len(v.Versions) && !latestGone && !releaseGone && !versionGone {
		return false
	}

	v.Versions = left
	latest, release := newestVersions(left)

	if latestGone {
		v.Latest = latest
	}

	if releaseGone {
		v.Release = release
	}

	// Old documents also name one version at the top.
	if versionGone {
		m.Version = ""
	}

	return true
}

// newestVersions is the highest version and the highest that is no SNAPSHOT,
// "" when there is none.
func newestVersions(versions []string) (string, string) {
	var latest, release string

	for _, v := range versions {
		v = strings.TrimSpace(v)
		if latest == "" || CompareVersions(v, latest) > 0 {
			latest = v
		}

		if !strings.HasSuffix(v, "-SNAPSHOT") && (release == "" || CompareVersions(v, release) > 0) {
			release = v
		}
	}

	return latest, release
}
