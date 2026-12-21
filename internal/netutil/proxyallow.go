// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package netutil

import (
	"errors"
	"net/url"
	"strings"
)

// ErrBadProxyURL is returned for a forward proxy URL that is not
// http(s)://host[:port] with no user info, path, query or fragment.
var ErrBadProxyURL = errors.New("proxy URL must be http://host[:port] or https://host[:port]")

// NormalizeProxyURL parses raw as a forward proxy address and returns its
// canonical key: lower-case scheme and host with the scheme's default port
// filled in ("http://Proxy.Corp:3128/" -> "http://proxy.corp:3128",
// "https://p" -> "https://p:443"). A single trailing "/" is tolerated; user
// info, any other path, a query or a fragment are refused.
func NormalizeProxyURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", ErrBadProxyURL
	}

	return proxyKey(u)
}

func proxyKey(u *url.URL) (string, error) {
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return "", ErrBadProxyURL
	}

	port := u.Port()
	if port == "" {
		port = "80"
		if scheme == "https" {
			port = "443"
		}
	}

	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}

	return scheme + "://" + host + ":" + port, nil
}

// ProxyAllowlist is the set of forward proxies repositories may name (the
// operator's workers.proxyUpstreamCustomProxies). The zero value and nil allow
// none.
type ProxyAllowlist struct {
	keys map[string]struct{}
}

// NewProxyAllowlist compiles entries (see NormalizeProxyURL). Blank and invalid
// entries are skipped: validate beforehand with NormalizeProxyURL to report them.
func NewProxyAllowlist(entries []string) *ProxyAllowlist {
	a := &ProxyAllowlist{keys: map[string]struct{}{}}

	for _, e := range entries {
		if key, err := NormalizeProxyURL(e); err == nil {
			a.keys[key] = struct{}{}
		}
	}

	return a
}

// Empty reports whether no proxy is allowed.
func (a *ProxyAllowlist) Empty() bool { return a == nil || len(a.keys) == 0 }

// Allows reports whether u names a listed proxy: same scheme, host and
// (defaulted) port. A u that is not a plain proxy address is never allowed.
func (a *ProxyAllowlist) Allows(u *url.URL) bool {
	if a.Empty() || u == nil {
		return false
	}

	key, err := proxyKey(u)
	if err != nil {
		return false
	}

	_, ok := a.keys[key]

	return ok
}
