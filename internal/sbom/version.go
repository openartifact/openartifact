// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package sbom

import (
	"strconv"
	"strings"
	"unicode"

	pkgapk "github.com/M0Rf30/pkgformat/apk"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/pkg/gemversion"
	"github.com/openartifact/openartifact/pkg/maven"
	"github.com/openartifact/openartifact/pkg/nuget"
	"github.com/openartifact/openartifact/pkg/pyversion"
)

// versionAtLeast reports whether version >= fixed. ok is false when the two
// cannot be compared reliably (non-numeric leading component), in which case
// callers must not claim the vulnerability is fixed. Formats with their own
// ordering (maven, pypi, gem, nuget, deb, rpm, pacman) use it; everything else compares dot/dash separated tokens
// numerically, with a trailing alphabetic tail ("rc1", "beta") sorting before
// the bare release.
func versionAtLeast(format, version, fixed string) (bool, bool) {
	version, fixed = strings.TrimSpace(version), strings.TrimSpace(fixed)
	if version == "" || fixed == "" || version == "unknown" {
		return false, false
	}

	name := strings.ToLower(format)
	s, _ := repotype.Lookup(name)

	switch {
	case s.Versioning == repotype.VersionMaven:
		return maven.CompareVersions(version, fixed) >= 0, true
	case s.Versioning == repotype.VersionPEP440:
		if !pyversion.Valid(version) || !pyversion.Valid(fixed) {
			return false, false
		}

		return pyversion.Compare(version, fixed) >= 0, true
	case s.Versioning == repotype.VersionGem:
		if !gemValid(version) || !gemValid(fixed) {
			return false, false
		}

		return gemversion.Compare(version, fixed) >= 0, true
	case name == "nuget":
		if _, ok := nuget.Normalize(version); !ok {
			return false, false
		}

		if _, ok := nuget.Normalize(fixed); !ok {
			return false, false
		}

		return nuget.CompareStrings(version, fixed) >= 0, true
	case name == "deb":
		return dpkgCompare(version, fixed) >= 0, true
	case name == "rpm", name == "pacman":
		return rpmAtLeast(version, fixed)
	case name == "apk":
		// apk orders "_rc"/"_p" suffixes and "-rN" releases its own way.
		return apkAtLeast(version, fixed)
	}

	a, aok := versionTokens(version)
	b, bok := versionTokens(fixed)

	if !aok || !bok {
		return false, false
	}

	return compareTokens(a, b) >= 0, true
}

// rpmAtLeast is versionAtLeast for rpm and pacman versions. Without the
// installed release the same upstream version says nothing about a fix made in
// a release.
func rpmAtLeast(version, fixed string) (bool, bool) {
	c := rpmCompare(version, fixed)
	if c == 0 && !hasRelease(version) && hasRelease(fixed) {
		return false, false
	}

	return c >= 0, true
}

// hasRelease reports whether an rpm or pacman version carries a release.
func hasRelease(v string) bool {
	_, v = splitEpoch(v)

	return strings.Contains(v, "-")
}

// fixedByAny handles scanners that list one fixed version per release line
// ("5.3.18, 5.2.20"): the artifact is fixed when it is at least the fix of its
// own line, the one sharing the longest version prefix with it. 5.3.10 is newer
// than 5.2.20 and still vulnerable. When several fixes are equally close (none
// is for the artifact's line) it has to be at least all of them, and a fix that
// does not share the major version says nothing about it. A fix of the
// version's epoch that matches its upstream version as well as any other does
// outranks the fixes of other epochs.
func fixedByAny(format, version, fixedIn string) bool {
	var fixes []string

	for f := range strings.SplitSeq(fixedIn, ",") {
		if f = strings.TrimSpace(f); f != "" {
			fixes = append(fixes, f)
		}
	}

	if len(fixes) == 1 {
		ge, ok := versionAtLeast(format, version, fixes[0])

		return ok && ge
	}

	fixes = sameEpochLine(version, fixes)
	closest, fixed := 0, false

	for _, f := range fixes {
		n := commonPrefix(version, f)
		if n == 0 || n < closest {
			continue
		}

		ge, ok := versionAtLeast(format, version, f)

		if n > closest {
			closest, fixed = n, true
		}

		fixed = fixed && ok && ge
	}

	return fixed
}

// sameEpochLine returns the fixes of the version's epoch (an omitted epoch is 0)
// when their upstream versions are as close to it as that of any fix, else all.
func sameEpochLine(version string, fixes []string) []string {
	epoch, rest := splitEpoch(strings.TrimSpace(version))
	upstream, _ := splitLast(rest)

	var same []string

	best, bestSame := 0, 0

	for _, f := range fixes {
		e, r := splitEpoch(f)
		u, _ := splitLast(r)
		n := commonPrefix(upstream, u)
		best = max(best, n)

		if e == epoch {
			same = append(same, f)
			bestSame = max(bestSame, n)
		}
	}

	if bestSame > 0 && bestSame == best {
		return same
	}

	return fixes
}

// commonPrefix is the number of leading components two versions share, 0 when
// one of them does not start with a number.
func commonPrefix(a, b string) int {
	// An epoch is not part of the release line; sameEpochLine weighs it.
	_, a = splitEpoch(strings.TrimSpace(a))
	_, b = splitEpoch(strings.TrimSpace(b))
	x, aok := versionTokens(a)
	y, bok := versionTokens(b)

	if !aok || !bok {
		return 0
	}

	n := 0
	for n < min(len(x), len(y)) && x[n] == y[n] {
		n++
	}

	return n
}

type vtoken struct {
	num   int
	alpha string
	isNum bool
}

func versionTokens(v string) ([]vtoken, bool) {
	v = strings.TrimLeft(v, "vV")
	if v == "" || !unicode.IsDigit(rune(v[0])) {
		return nil, false
	}

	var toks []vtoken

	for _, f := range strings.FieldsFunc(v, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		// split "rc1" into "rc", 1
		for f != "" {
			i := 0
			isDigit := unicode.IsDigit(rune(f[0]))

			for i < len(f) && unicode.IsDigit(rune(f[i])) == isDigit {
				i++
			}

			part := f[:i]
			f = f[i:]

			if isDigit {
				n, err := strconv.Atoi(part)
				if err != nil {
					return nil, false
				}

				toks = append(toks, vtoken{num: n, isNum: true})
			} else {
				toks = append(toks, vtoken{alpha: strings.ToLower(part)})
			}
		}
	}

	return toks, len(toks) > 0
}

func compareTokens(a, b []vtoken) int {
	for i := range max(len(a), len(b)) {
		switch {
		case i >= len(a):
			return -tailOrder(b[i:])
		case i >= len(b):
			return tailOrder(a[i:])
		}

		x, y := a[i], b[i]

		switch {
		case x.isNum && y.isNum:
			if x.num != y.num {
				return cmpInt(x.num, y.num)
			}
		case x.isNum != y.isNum:
			// a release number beats a pre-release label at the same position
			if x.isNum {
				return 1
			}

			return -1
		default:
			if c := strings.Compare(x.alpha, y.alpha); c != 0 {
				return c
			}
		}
	}

	return 0
}

// tailOrder is +1 when the extra tokens make the longer version newer
// (a further number, "1.0" < "1.0.1"), -1 when they mark a pre-release
// ("1.0.0-rc1" < "1.0.0"), 0 for trailing zeros. The first token that is not a
// zero decides: zeros before a label do not make the version newer ("1.0.0-rc"
// is older than "1.0").
func tailOrder(rest []vtoken) int {
	for _, t := range rest {
		switch {
		case !t.isNum:
			return -1
		case t.num != 0:
			return 1
		}
	}

	return 0
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}

	return 0
}

// apkAtLeast is versionAtLeast for apk versions.
func apkAtLeast(version, fixed string) (bool, bool) {
	if !pkgapk.ValidVersion(version) || !pkgapk.ValidVersion(fixed) {
		return false, false
	}

	return pkgapk.CompareVersions(version, fixed) >= 0, true
}
