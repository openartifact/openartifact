// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package presign

import (
	"os"
	"testing"
)

// TestMain registers the blob-path classifier of every proxy format that has
// one, as plugin.Register does at startup in the server.
func TestMain(m *testing.M) {
	for format, blobPath := range map[string]func(string) bool{
		"ansible":   AnsibleBlobPath,
		"cargo":     CargoBlobPath,
		"cocoapods": CocoaPodsBlobPath,
		"homebrew":  HomebrewBlobPath,
		"composer":  ComposerBlobPath,
		"conan":     ConanBlobPath,
		"conda":     CondaBlobPath,
		"cran":      CRANBlobPath,
		"deb":       DebBlobPath,
		"go":        GoBlobPath,
		"helm":      HelmBlobPath,
		"maven":     MavenBlobPath,
		"nix":       NixBlobPath,
		"npm":       NPMBlobPath,
		"nuget":     NuGetBlobPath,
		"pacman":    PacmanBlobPath,
		"pub":       PubBlobPath,
		"pypi":      PyPIBlobPath,
		"raw":       RawBlobPath,
		"rpm":       RPMBlobPath,
		"rubygems":  RubyGemsBlobPath,
		"terraform": TerraformBlobPath,
		"xbps":      XbpsBlobPath,
	} {
		Register(format, blobPath)
	}

	os.Exit(m.Run())
}
