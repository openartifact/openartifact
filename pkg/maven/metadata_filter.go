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
// latest and release stay when they name an allowed version, else they move to
// the newest one left (release: the newest that is no SNAPSHOT). It reports
// whether the document changed.
func (m *Metadata) DropVersions(held func(version string) bool) bool {
	gone := func(version string) bool {
		version = strings.TrimSpace(version)
		return version != "" && held(version)
	}

	changed := false

	// Old documents also name one version at the top.
	if gone(m.Version) {
		m.Version, changed = "", true
	}

	v := m.Versioning
	if v == nil {
		return changed
	}

	left := slices.DeleteFunc(slices.Clone(v.Versions), gone)
	if len(left) != len(v.Versions) {
		v.Versions, changed = left, true
	}

	latest, release := newestVersions(left)

	if gone(v.Latest) {
		v.Latest, changed = latest, true
	}

	if gone(v.Release) {
		v.Release, changed = release, true
	}

	return changed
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
