// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/presign"
	"github.com/openartifact/openartifact/pkg/xbps"
)

// xbpsIndexMaxTTL caps how long an <arch>-repodata is served without
// revalidation, whatever the repository TTL: a repository drops the package
// versions its index no longer lists, so an index older than a sync round names
// files that are gone and every install from it fails with a 404.
const xbpsIndexMaxTTL = 5 * time.Minute

// isXbpsIndex reports whether key names the index of an architecture of an XBPS
// repository ("x86_64-repodata", "aarch64-repodata"; "-stagedata" is its
// staging counterpart).
func isXbpsIndex(key string) bool {
	name := key[strings.LastIndexByte(key, '/')+1:]

	return len(name) > len(xbps.RepodataSuffix) &&
		(strings.HasSuffix(name, xbps.RepodataSuffix) || strings.HasSuffix(name, "-stagedata"))
}

// xbpsCoordinates names the package of a "<pkgver>.<arch>.xbps" download:
// package = pkgname, version = "version_revision". Signatures and indexes are
// not gated.
func xbpsCoordinates(key string) (string, string, bool) {
	pkgver, _, ok := xbps.ParsePackageFileName(keyName(key))
	if !ok {
		return "", "", false
	}

	return xbps.SplitPkgver(pkgver)
}

// XbpsHooks is the proxy hooks of the xbps format. Package files have no
// immutable rule: a repository may republish a file name, so they use the
// repository TTL; xbps-install checks them against the index and their
// signature itself.
var XbpsHooks = Hooks{ //nolint:gochecknoglobals // format hook table
	IsMetadata:  isXbpsIndex,
	PackageExts: []string{xbps.PackageSuffix},
	CapTTL: func(key string, ttl time.Duration) time.Duration {
		if isXbpsIndex(key) {
			return min(ttl, xbpsIndexMaxTTL)
		}

		return ttl
	},
	WriteEntry: func(
		_ *Service, w http.ResponseWriter, r *http.Request, repo *models.Repository, entry *models.ProxyCacheEntry, key string, _ io.Reader,
	) bool {
		return isXbpsIndex(key) && answerNotModified(w, r, repo.Public, entry)
	},
	BlobPath:    presign.XbpsBlobPath,
	Coordinates: xbpsCoordinates,
}
