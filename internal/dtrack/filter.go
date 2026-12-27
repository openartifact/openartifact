// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package dtrack

import (
	"strings"

	"github.com/openartifact/openartifact/internal/curation"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/ocipath"
	"github.com/openartifact/openartifact/internal/trash"
)

// digestPrefix starts a docker manifest digest.
const digestPrefix = "sha256:"

// filtered reports whether any filter limits automatic pushes.
func (s Settings) filtered() bool {
	return s.ReleasesOnly || s.NamePattern != "" || s.VersionPattern != ""
}

// allows reports whether the filters let artifactID of repo be pushed
// automatically. The patterns are curation globs; the name pattern is compared
// the way curation compares package names, and for docker with the image name
// without the repository. ReleasesOnly is the rule of immutable_releases, by
// which every docker tag is a release. A docker image named only by its digest has no
// version to judge, so any filter leaves it out.
func (s Settings) allows(repo *models.Repository, artifactID string) bool {
	if !s.filtered() {
		return true
	}

	name, version := artifactNameVersion(artifactID)

	if repo.Format == dockerFormat {
		if version == "" || strings.HasPrefix(version, digestPrefix) {
			return false
		}

		_, name = ocipath.SplitName(name) // "" for the default image
	}

	if s.ReleasesOnly && !trash.IsRelease(repo.Format, version) {
		return false
	}

	if s.NamePattern != "" &&
		!curation.Glob(curation.NormalizePackage(repo.Format, s.NamePattern), curation.NormalizePackage(repo.Format, name)) {
		return false
	}

	return s.VersionPattern == "" || curation.Glob(s.VersionPattern, version)
}
