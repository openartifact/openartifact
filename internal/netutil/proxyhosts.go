// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package netutil

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"golang.org/x/net/idna"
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
// what a forward proxy is given. Internationalized names are compared in their
// ASCII (punycode) form, and an IP literal by its address, so "[2001:db8::1]"
// and "2001:db8:0:0:0:0:0:1" are the same entry.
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

	host, isIP := normalizeProxyHost(host)
	if _, ok := p.exact[host]; ok {
		return true
	}

	// An IP literal has no parent domain: "*.0.0.1" must not match 127.0.0.1.
	if isIP {
		return false
	}

	for _, s := range p.suffixes {
		if strings.HasSuffix(host, s) {
			return true
		}
	}

	return false
}

// normalizeProxyHost returns the form in which hosts are stored and compared,
// and whether it is an IP literal: an address in its canonical text (brackets
// removed, IPv4-mapped IPv6 unmapped), a name in lower case and ASCII.
func normalizeProxyHost(host string) (string, bool) {
	host = strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	host = strings.TrimSuffix(host, ".")

	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Unmap().String(), true
	}

	// A name IDNA refuses (an underscore, say) is kept as it is: it can only
	// match an entry written the same way. The conversion maps look-alikes
	// (an ideographic full stop, full-width digits) onto ASCII, so its result
	// may end in a dot or be an IP literal and is normalized again.
	if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		host = strings.TrimSuffix(ascii, ".")
		if ip, err := netip.ParseAddr(host); err == nil {
			return ip.Unmap().String(), true
		}
	}

	return host, false
}

// badProxyHostChars cannot appear in a host name pattern: a port, scheme, path,
// credentials, another wildcard or white space is a configuration error.
const badProxyHostChars = "*:/@?#\\ \t"

// parseProxyHostPattern returns the normalized host (for a suffix pattern,
// ".domain") and whether the pattern is a suffix.
func parseProxyHostPattern(raw string) (string, bool, error) {
	p := strings.TrimSpace(raw)
	suffix := false

	switch {
	case strings.HasPrefix(p, "*."):
		p, suffix = p[2:], true
	case strings.HasPrefix(p, "."):
		p, suffix = p[1:], true
	}

	name, isIP := normalizeProxyHost(p)
	if isIP && !suffix {
		return name, false, nil
	}

	// Checked before and after normalization: IDNA may map a look-alike
	// character onto one of these.
	if strings.ContainsAny(p, badProxyHostChars) {
		return "", false, fmt.Errorf("%w: %q", ErrBadProxyHostPattern, raw)
	}

	if name == "" || strings.HasPrefix(name, ".") || strings.Contains(name, "..") ||
		strings.ContainsAny(name, badProxyHostChars) {
		return "", false, fmt.Errorf("%w: %q", ErrBadProxyHostPattern, raw)
	}

	if suffix {
		name = "." + name
	}

	return name, suffix, nil
}
