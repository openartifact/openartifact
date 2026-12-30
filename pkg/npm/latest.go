// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package npm

import (
	"cmp"
	"iter"
	"strings"
)

// Latest picks the version "latest" stands for among versions, a sequence of
// version numbers and whether each is deprecated ("" when it is empty).
// Non-deprecated stable releases win over non-deprecated prereleases, which win
// over deprecated versions; within a tier the highest semver precedence wins. A
// prerelease therefore never becomes latest while a stable release exists.
func Latest(versions iter.Seq2[string, bool]) string {
	var (
		best     string
		bestRank = -1
	)

	for version, deprecated := range versions {
		rank := 0
		if !deprecated {
			rank = 2
		}

		if !isPrerelease(version) {
			rank++
		}

		if rank > bestRank || (rank == bestRank && CompareVersions(version, best) > 0) {
			best, bestRank = version, rank
		}
	}

	return best
}

func isPrerelease(v string) bool {
	v, _, _ = strings.Cut(v, "+")
	_, pre, _ := strings.Cut(v, "-")

	return pre != ""
}

// CompareVersions implements semver 2.0.0 precedence (build metadata ignored).
func CompareVersions(a, b string) int {
	aNums, aPre := semverParts(a)
	bNums, bPre := semverParts(b)

	for i := range 3 {
		if c := compareNumeric(aNums[i], bNums[i]); c != 0 {
			return c
		}
	}

	switch {
	case aPre == "" && bPre == "":
		return 0
	case aPre == "":
		return 1
	case bPre == "":
		return -1
	}

	ai, bi := strings.Split(aPre, "."), strings.Split(bPre, ".")
	for i := 0; i < len(ai) && i < len(bi); i++ {
		if c := ComparePrerelease(ai[i], bi[i]); c != 0 {
			return c
		}
	}

	return cmp.Compare(len(ai), len(bi))
}

// semverParts splits v into its major, minor and patch parts and the
// prerelease. Each part is kept as a canonical decimal string (no leading
// zeros, "0" when empty or not a number) so arbitrarily large components
// compare exactly instead of saturating a fixed-width integer.
func semverParts(v string) ([3]string, string) {
	v, _, _ = strings.Cut(strings.TrimPrefix(strings.TrimSpace(v), "v"), "+")
	v, pre, _ := strings.Cut(v, "-")
	parts := strings.SplitN(v, ".", 3)

	nums := [3]string{"0", "0", "0"}

	for i := 0; i < 3 && i < len(parts); i++ {
		nums[i] = canonicalDecimal(parts[i])
	}

	return nums, pre
}

// canonicalDecimal returns s without leading zeros, or "0" when s is empty or
// contains a non-digit.
func canonicalDecimal(s string) string {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return "0"
		}
	}

	if s = strings.TrimLeft(s, "0"); s == "" {
		return "0"
	}

	return s
}

// compareNumeric orders two canonical decimal strings by value: the longer
// one is larger, equal lengths compare lexically.
func compareNumeric(a, b string) int {
	if c := cmp.Compare(len(a), len(b)); c != 0 {
		return c
	}

	return strings.Compare(a, b)
}
