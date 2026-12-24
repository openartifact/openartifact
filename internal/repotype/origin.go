// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package repotype

import (
	"net/url"
	"regexp"
	"strings"
)

// originHostRe allows what a host name, an IP address and a port consist of.
// url.Parse also accepts characters that a shell expands, like $(id), and the
// host ends up in the commands the web UI offers to copy.
var originHostRe = regexp.MustCompile(`^[A-Za-z0-9._:\[\]-]+$`)

// UpstreamOriginHost returns the host, with its port, of an upstream_urls entry.
// It returns false unless raw is only an http(s) scheme and a host.
func UpstreamOriginHost(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil ||
		strings.Trim(u.Path, "/") != "" || strings.ContainsAny(raw, "?#") || !originHostRe.MatchString(u.Host) {
		return "", false
	}

	return u.Host, true
}
