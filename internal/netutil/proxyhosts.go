// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package netutil

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// ErrBadProxyHostPattern is returned for a ProxyHosts pattern that is not a
// host name, an IP literal, or a domain suffix.
var ErrBadProxyHostPattern = errors.New("proxy host pattern must be a host name, *.domain or .domain")

// ProxyHosts is the set of upstream hosts that go through the forward proxy
// when only some of them should. A nil *ProxyHosts matches every host, so the
// zero configuration keeps the all-or-nothing behavior of EnvProxy.
//
// A pattern is one of:
//   - a host name or IP literal ("repo.corp.example", "10.0.0.5"): that host only;
//   - "*.domain" or ".domain" ("*.corp.example"): every subdomain of domain, at
//     any depth, but not domain itself (list it separately to include it).
//
// Matching ignores case and a trailing dot, never involves the port, and never
// resolves anything: it looks at the name the request carries, which is also
// what a forward proxy is given.
type ProxyHosts struct {
	exact    map[string]struct{}
	suffixes []string // ".domain", lower case
}

// ValidateProxyHostPattern reports whether pattern is accepted by
// NewProxyHosts.
func ValidateProxyHostPattern(pattern string) error {
	_, _, err := parseProxyHostPattern(pattern)

	return err
}

// NewProxyHosts compiles patterns (see ProxyHosts). Blank entries are
// skipped, as is any pattern ValidateProxyHostPattern refuses: validate
// beforehand to report those. No usable pattern yields nil, which matches
// every host.
func NewProxyHosts(patterns []string) *ProxyHosts {
	p := &ProxyHosts{exact: map[string]struct{}{}}

	for _, raw := range patterns {
		host, suffix, err := parseProxyHostPattern(raw)
		if err != nil {
			continue
		}

		if suffix {
			p.suffixes = append(p.suffixes, host)
		} else {
			p.exact[host] = struct{}{}
		}
	}

	if len(p.exact) == 0 && len(p.suffixes) == 0 {
		return nil
	}

	return p
}

// Match reports whether requests to host (a host name or IP literal, without
// port) go through the forward proxy.
func (p *ProxyHosts) Match(host string) bool {
	if p == nil {
		return true
	}

	host = normalizeProxyHost(host)
	if _, ok := p.exact[host]; ok {
		return true
	}

	// An IP literal has no parent domain: "*.0.0.1" must not match 127.0.0.1.
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}

	for _, s := range p.suffixes {
		if strings.HasSuffix(host, s) {
			return true
		}
	}

	return false
}

func normalizeProxyHost(host string) string {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")

	return strings.Trim(host, "[]")
}

// parseProxyHostPattern returns the normalized host (for a suffix pattern,
// ".domain") and whether the pattern is a suffix.
func parseProxyHostPattern(raw string) (string, bool, error) {
	p := normalizeProxyHost(raw)
	if p == "" {
		return "", false, fmt.Errorf("%w: %q", ErrBadProxyHostPattern, raw)
	}

	if _, err := netip.ParseAddr(p); err == nil {
		return p, false, nil
	}

	suffix := false

	switch {
	case strings.HasPrefix(p, "*."):
		p, suffix = p[1:], true
	case strings.HasPrefix(p, "."):
		suffix = true
	}

	name := strings.TrimPrefix(p, ".")
	if name == "" || strings.HasPrefix(name, ".") || strings.Contains(name, "..") ||
		strings.ContainsAny(name, "*:/@?#\\ \t") {
		return "", false, fmt.Errorf("%w: %q", ErrBadProxyHostPattern, raw)
	}

	return p, suffix, nil
}
