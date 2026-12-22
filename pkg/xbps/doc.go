// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package xbps reads and writes the formats of the XBPS package manager of
// Void Linux: the property-list documents (props.plist of a package, the
// index of a repository), the .xbps package archive, the <arch>-repodata
// archive and the RSA signatures of packages.
//
// The formats follow the reference implementation, github.com/void-linux/xbps
// (lib/repo.c, bin/xbps-rindex, lib/verifysig.c).
package xbps
