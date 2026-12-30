// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"strings"

	"github.com/openartifact/openartifact/internal/curation"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/quarantine"
	"github.com/openartifact/openartifact/internal/repotype"
)

// ProxyServer answers a GET or HEAD for a cached file of a proxy repository,
// applying every gate of the format's protocol (proxy.Service).
type ProxyServer interface {
	ServeCached(w http.ResponseWriter, r *http.Request, repo *models.Repository, key string)
}

// WithProxy makes package downloads from proxy repositories apply the same
// curation and minimum-age rules as the format's protocol.
func (h *RepositoriesHandler) WithProxy(p ProxyServer) *RepositoriesHandler {
	h.proxy = p
	return h
}

// downloadRefused applies the gates of the native protocol to the download of
// blob through the web API; it answers the request and reports true when one
// refuses it.
func (h *RepositoriesHandler) downloadRefused(
	w http.ResponseWriter,
	r *http.Request,
	repo *models.Repository,
	blob *models.ComponentBlob,
) bool {
	if quarantine.Enforce(w, r, h.db, repo.ID, downloadQuarantineKeys(r, blob)...) {
		return true
	}

	curates := (repo.CurationMode != "" && repo.CurationMode != curation.ModeOff) || repo.MinAgeHours > 0
	// A docker image can be held through a quarantined manifest referencing it,
	// which only the registry protocol resolves.
	if repo.RepoType != repotype.Proxy || (!curates && repo.Format != "docker") {
		return false
	}

	if h.proxy == nil {
		writeError(w, http.StatusForbidden, "forbidden", "this file is only available through the repository's package protocol")
		return true
	}

	// The rules are those of the protocol request for the same cached file, so
	// that request is made (HEAD: no content) and its refusal passed on.
	probe := r.Clone(r.Context())
	probe.Method = http.MethodHead
	probe.RequestURI = ""
	probe.Header = make(http.Header)

	res := &refusalRecorder{header: make(http.Header)}
	h.proxy.ServeCached(res, probe, repo, blob.Filename)

	if res.status < http.StatusBadRequest {
		return false
	}

	reason := strings.TrimSpace(string(res.body))
	if reason == "" {
		reason = "the repository refuses this file"
	}

	writeError(w, res.status, "forbidden", reason)

	return true
}

// downloadQuarantineKeys are the names the artifact behind a package row may
// have been quarantined under: the row id the web UI scans by, and the paths
// and ids the format's protocol checks.
func downloadQuarantineKeys(r *http.Request, blob *models.ComponentBlob) []string {
	keys := []string{blob.ID, blob.AltID, blob.Filename, blob.Path, r.URL.Path}

	if blob.Version != "" {
		keys = append(keys, blob.Name+"@"+blob.Version, blob.Name+"/"+blob.Version)
	}

	// A docker row is a tag: its name is the image and its filename the digest.
	if blob.Format == "docker" {
		keys = append(keys, blob.Name+"/manifests/"+blob.Version, blob.Name+"/manifests/"+blob.Filename)
	}

	return quarantine.PathKeys(keys...)
}

// refusalRecorder keeps the status of a response and the start of its body,
// the reason of a refusal.
type refusalRecorder struct {
	header http.Header
	status int
	body   []byte
}

const maxRefusalReason = 4 << 10

func (s *refusalRecorder) Header() http.Header { return s.header }

func (s *refusalRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
}

func (s *refusalRecorder) Write(b []byte) (int, error) {
	s.WriteHeader(http.StatusOK)

	if room := maxRefusalReason - len(s.body); room > 0 {
		s.body = append(s.body, b[:min(room, len(b))]...)
	}

	return len(b), nil
}
