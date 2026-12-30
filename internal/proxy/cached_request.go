// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/lazyre"
	"github.com/openartifact/openartifact/internal/ocipath"
	pkgcocoapods "github.com/openartifact/openartifact/pkg/cocoapods"
)

// ServeCached answers r, a GET or HEAD, with the answer of the repository's
// protocol to the request for the file cached under key, so every rule of that
// request applies. Cached documents no request path names are answered 200:
// no per-release rule covers them.
func (s *Service) ServeCached(w http.ResponseWriter, r *http.Request, repo *models.Repository, key string) {
	if repo.Format == "docker" {
		r.URL = &url.URL{Path: "/v2/" + repo.Name + "/" + key}
		s.ServeOCI(w, r, repo, ocipath.Parse(repo.Name+"/"+key))

		return
	}

	path, ok, err := s.requestPath(r.Context(), repo, key)
	switch {
	case err != nil:
		s.writeResolveError(w, r, err)
	case !ok:
		w.WriteHeader(http.StatusOK)
	default:
		r.URL = &url.URL{Path: "/repos/" + repo.Name + "/" + path}
		s.Serve(w, r, repo, path)
	}
}

// requestPath is the request path that serves the file cached under key. Most
// formats cache a file under the path it is requested at; ok is false for a
// document that is served under no path of its own.
func (s *Service) requestPath(ctx context.Context, repo *models.Repository, key string) (string, bool, error) {
	switch repo.Format {
	case "cocoapods":
		return s.cocoapodsRequestPath(ctx, repo, key)
	case "huggingface":
		path, ok := hfRequestPath(key)
		return path, ok, nil
	case "terraform":
		path, ok := tfRequestPath(key)
		return path, ok, nil
	case "npm":
		return strings.TrimPrefix(key, npmPackumentKey("", true)), true, nil
	case "swift":
		return key, !strings.HasPrefix(key, swiftIdentsDir), nil
	default:
		return key, !strings.HasPrefix(key, models.ProxySidecarPrefix), nil
	}
}

// cocoapodsRequestPath adds the upstream's shard directories to an archive key.
func (s *Service) cocoapodsRequestPath(ctx context.Context, repo *models.Repository, key string) (string, bool, error) {
	name, version, ok := pkgcocoapods.ParseArchiveKey(key)
	if !ok {
		return key, true, nil
	}

	lengths, err := s.cocoapodsPrefixLengths(ctx, repo)
	if err != nil {
		return "", false, err
	}

	parts := strings.Split(key, "/")

	return pkgcocoapods.DownloadPath(
		pkgcocoapods.ShardDir(name, lengths), name, version, parts[len(parts)-2], parts[len(parts)-1],
	), true, nil
}

// hfFileKeyRE splits the key of a file or of its metadata: kind, id, commit and
// path.
var hfFileKeyRE = lazyre.New(`^(?:` + regexp.QuoteMeta(hfFileDir) + `|` + regexp.QuoteMeta(hfMetaDir) +
	`)(models|datasets|spaces)/(.+?)/([0-9a-f]{40})/(.+)$`)

func hfRequestPath(key string) (string, bool) {
	m := hfFileKeyRE().FindStringSubmatch(key)
	if m == nil {
		return "", false
	}

	prefix := ""
	if m[1] != "models" {
		prefix = m[1] + "/"
	}

	return prefix + m[2] + "/resolve/" + m[3] + "/" + m[4], true
}

// tfRequestPath maps the keys of module and provider documents and archives to
// the registry path that gates them. The discovery document and a provider's
// checksum files have none.
func tfRequestPath(key string) (string, bool) {
	p := strings.Split(key, "/")

	switch {
	case p[0] == "modules" && len(p) == 4: // name/system/versions
		return strings.Join(p[1:], "/"), true
	case p[0] == "modules" && len(p) == 5: // name/system/version/file
		return p[1] + "/" + p[2] + "/" + p[3] + "/download", true
	case p[0] == "providers" && len(p) == 3: // type/versions
		return p[1] + "/versions", true
	case p[0] == "providers" && len(p) == 6: // type/version/download/os/arch
		return strings.Join(p[1:], "/"), true
	case p[0] == "providers" && len(p) == 5: // type/version/os_arch/file
		osName, arch, ok := strings.Cut(p[3], "_")
		return p[1] + "/" + p[2] + "/download/" + osName + "/" + arch, ok
	default:
		return "", false
	}
}
