// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	pkgcocoapods "github.com/openartifact/openartifact/pkg/cocoapods"
	"github.com/openartifact/openartifact/pkg/lockfile"
)

// metadataPath is metadataPathWith in the CocoaPods CDN's default sharding, which
// is what the path tests expect.
func metadataPath(repo string, kind lockfile.Kind, d lockfile.Dep) (string, bool) {
	return metadataPathWith(repo, kind, d, pkgcocoapods.DefaultPrefixLengths)
}
