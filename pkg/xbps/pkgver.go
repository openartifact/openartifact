// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbps

import (
	"strings"
)

// isRevision reports whether s is what follows the last "_" of a package
// version (lib/util.c is_revision): digits, and underscores for names such as
// perl-Digest-1.17_01_1.
func isRevision(s string) bool {
	if s == "" {
		return false
	}

	for i := range len(s) {
		if (s[i] < '0' || s[i] > '9') && s[i] != '_' {
			return false
		}
	}

	return true
}

// SplitPkgver splits a pkgver, "name-version_revision", into the package name
// and the version with its revision ("version_revision"), as xbps_pkg_name and
// xbps_pkg_version do. ok is false when pkgver has no valid version part.
func SplitPkgver(pkgver string) (string, string, bool) {
	dash := strings.LastIndexByte(pkgver, '-')
	if dash <= 0 {
		return "", "", false
	}

	ver := pkgver[dash+1:]

	for i := range len(ver) {
		if ver[i] == '_' {
			break
		}

		if ver[i] < '0' || ver[i] > '9' {
			continue
		}

		us := strings.IndexByte(ver[i+1:], '_')
		if us < 0 || !isRevision(ver[i+1+us+1:]) {
			return "", "", false
		}

		return pkgver[:dash], ver, true
	}

	return "", "", false
}

// Dewey version components that are not numbers (lib/external/dewey.c).
const (
	deweyAlpha = -3
	deweyBeta  = -2
	deweyRC    = -1
	deweyDot   = 0
)

// deweyVersion is a parsed version: its components and the XBPS revision.
type deweyVersion struct {
	v        []int
	revision int
}

var deweyModifiers = []struct { //nolint:gochecknoglobals // read-only table
	name  string
	value int
}{
	{"alpha", deweyAlpha},
	{"beta", deweyBeta},
	{"pre", deweyRC},
	{"rc", deweyRC},
	{"pl", deweyDot},
	{".", deweyDot},
}

func parseDewey(s string) deweyVersion {
	var out deweyVersion

	for len(s) > 0 {
		s = out.component(s)
	}

	return out
}

// component consumes one component of s and returns the rest (mkcomponent).
func (d *deweyVersion) component(s string) string {
	if s[0] >= '0' && s[0] <= '9' {
		n, i := 0, 0
		for ; i < len(s) && s[i] >= '0' && s[i] <= '9'; i++ {
			n = n*10 + int(s[i]-'0')
		}

		d.v = append(d.v, n)

		return s[i:]
	}

	for _, m := range deweyModifiers {
		if len(s) >= len(m.name) && strings.EqualFold(s[:len(m.name)], m.name) {
			d.v = append(d.v, m.value)
			return s[len(m.name):]
		}
	}

	if s[0] == '_' {
		n, i := 0, 1
		for ; i < len(s) && s[i] >= '0' && s[i] <= '9'; i++ {
			n = n*10 + int(s[i]-'0')
		}

		d.revision = n

		return s[i:]
	}

	// Setting bit 0x20 lowercases an ASCII letter and maps no other byte to one.
	if c := s[0] | 0x20; c >= 'a' && c <= 'z' {
		d.v = append(d.v, deweyDot, int(c-'a')+1)
	}

	return s[1:]
}

// CompareVersions compares two versions, "version_revision" without the
// package name, the way xbps_cmpver does: it returns -1, 0 or 1.
func CompareVersions(a, b string) int {
	x, y := parseDewey(a), parseDewey(b)

	for i := range max(len(x.v), len(y.v)) {
		var xv, yv int
		if i < len(x.v) {
			xv = x.v[i]
		}

		if i < len(y.v) {
			yv = y.v[i]
		}

		if xv != yv {
			return sign(xv - yv)
		}
	}

	return sign(x.revision - y.revision)
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	default:
		return 0
	}
}
