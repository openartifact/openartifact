// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/netutil"
)

const (
	errUpstreamProxyAdmin = "only an administrator can change a repository's upstream proxy"
	errUpstreamProxyType  = "upstream_proxy_* fields are only valid for proxy repositories"
	errUpstreamProxyMode  = "upstream_proxy_mode must be one of: inherit, direct, proxy, custom"
	errUpstreamProxyEnv   = "upstream_proxy_mode proxy needs workers.proxyUpstreamEnvProxy to be enabled"
	errUpstreamProxyURL   = "upstream_proxy_url is required for upstream_proxy_mode custom"
	errUpstreamProxyOther = "upstream_proxy_url, upstream_proxy_username and upstream_proxy_password " +
		"are only valid with upstream_proxy_mode custom"
	errUpstreamProxyList = "upstream_proxy_url is not allowed: it must match an entry of workers.proxyUpstreamCustomProxies"
	errUpstreamProxyCred = "upstream proxy credentials need an https upstream_proxy_url; " +
		"use https, or clear upstream_proxy_username and upstream_proxy_password"
)

// upstreamProxyInput is the upstream_proxy_* part of a create or update
// request; a nil field was not sent.
type upstreamProxyInput struct {
	mode, url, username, password *string
}

// any reports whether the request sets any of the fields.
func (in upstreamProxyInput) any() bool {
	return in.mode != nil || in.url != nil || in.username != nil || in.password != nil
}

// WithUpstreamCustomProxies sets the forward proxies a repository may name
// (workers.proxyUpstreamCustomProxies).
func (h *RepositoriesHandler) WithUpstreamCustomProxies(entries []string) *RepositoriesHandler {
	h.customProxies = netutil.NewProxyAllowlist(entries)

	return h
}

// applyUpstreamProxy applies in to repo (a proxy repository: the caller has
// checked the type and the actor) and reports whether the request is valid;
// when it is not, the error response is written.
//
// A mode other than custom clears the proxy URL, username and password. In
// custom mode a changed URL or username drops the stored password unless the
// request sends it again, as for the upstream credentials: the password was
// set for another proxy or user.
func (h *RepositoriesHandler) applyUpstreamProxy(w http.ResponseWriter, repo *models.Repository, in upstreamProxyInput, op string) bool {
	mode := repo.UpstreamProxyMode
	if mode == "" {
		mode = models.UpstreamProxyInherit
	}

	if in.mode != nil {
		mode = *in.mode
	}

	if !slices.Contains([]string{
		models.UpstreamProxyInherit, models.UpstreamProxyDirect, models.UpstreamProxyEnv, models.UpstreamProxyCustom,
	}, mode) {
		writeError(w, http.StatusBadRequest, "validation_failed", errUpstreamProxyMode)
		return false
	}

	if mode != models.UpstreamProxyCustom {
		if derefString(in.url) != "" || derefString(in.username) != "" || derefString(in.password) != "" {
			writeError(w, http.StatusBadRequest, "validation_failed", errUpstreamProxyOther)
			return false
		}

		if mode == models.UpstreamProxyEnv && !h.upstreamEnvProxy {
			writeError(w, http.StatusBadRequest, "validation_failed", errUpstreamProxyEnv)
			return false
		}

		repo.UpstreamProxyMode = mode
		repo.UpstreamProxyURL, repo.UpstreamProxyUsername, repo.UpstreamProxyPasswordEnc = "", "", ""

		return true
	}

	proxyURL, msg := h.customProxyURL(repo, in)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", msg)
		return false
	}

	username := repo.UpstreamProxyUsername
	if in.username != nil {
		username = *in.username
	}

	enc := repo.UpstreamProxyPasswordEnc
	if proxyURL != repo.UpstreamProxyURL || username != repo.UpstreamProxyUsername {
		enc = ""
	}

	if in.password != nil {
		var ok bool

		if enc, ok = h.protectUpstreamPassword(w, op, *in.password); !ok {
			return false
		}
	}

	// Proxy-Authorization travels in the clear to a plain-http proxy (it is
	// sent before the TLS session with the upstream starts).
	if (username != "" || enc != "") && !netutil.IsHTTPSOrLoopbackURL(proxyURL) {
		writeError(w, http.StatusBadRequest, "validation_failed", errUpstreamProxyCred)
		return false
	}

	repo.UpstreamProxyMode, repo.UpstreamProxyURL, repo.UpstreamProxyUsername, repo.UpstreamProxyPasswordEnc =
		mode, proxyURL, username, enc

	return true
}

// customProxyURL is the custom proxy URL repo ends up with after in (the stored
// one unless in sets it), or the validation message refusing it: it is
// required, and must be on the operator's allowlist.
func (h *RepositoriesHandler) customProxyURL(repo *models.Repository, in upstreamProxyInput) (string, string) {
	proxyURL := repo.UpstreamProxyURL
	if in.url != nil {
		proxyURL = strings.TrimSuffix(strings.TrimSpace(*in.url), "/")
	}

	if proxyURL == "" {
		return "", errUpstreamProxyURL
	}

	if u, err := url.Parse(proxyURL); err != nil || !h.customProxies.Allows(u) {
		return "", errUpstreamProxyList
	}

	return proxyURL, ""
}
