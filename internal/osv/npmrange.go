// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package osv

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/semver"

	"github.com/openartifact/openartifact/internal/database/models"
)

// lowestVersion is the lowest semantic version there is.
const lowestVersion = "v0.0.0-0"

// NPMRange returns the versions Affects reports for any of the npm affected
// entries of one package, as a range node-semver evaluates to the same verdict
// with includePrerelease (how npm and pnpm test an audit answer): comparator
// sets joined by "||", "*" for every version, "" when no version of the npm
// registry can be affected.
//
// The ranges are not translated event by event. The matcher's answer only
// changes at the versions the events name, so it is asked at each of them and
// at the version right after it, and the answers are joined: whatever it makes
// of an odd range (an unparsable bound, a reopened interval), the result says
// the same.
func NPMRange(affected []models.OSVAffected) string {
	var (
		ranges []Range
		bounds []string
		listed []string
	)

	for _, aff := range affected {
		var rs []Range
		if len(aff.Ranges) > 0 && json.Unmarshal(aff.Ranges, &rs) != nil {
			rs = nil
		}

		ranges = append(ranges, rs...)
		listed = append(listed, aff.Versions...)
	}

	for _, r := range ranges {
		for _, e := range r.Events {
			v := e.version()
			if v == "" {
				continue
			}

			if v == "0" {
				v = "0.0.0"
			}

			if c := semver.Canonical(semverForm(v)); c != "" {
				bounds = append(bounds, c)
			}
		}
	}

	slices.SortFunc(bounds, semver.Compare)
	bounds = slices.CompactFunc(bounds, func(a, b string) bool { return semver.Compare(a, b) == 0 })

	contains := func(v string) bool {
		return slices.ContainsFunc(ranges, func(r Range) bool {
			in, _ := r.contains("npm", strings.TrimPrefix(v, "v"))
			return in
		})
	}

	sets := intervals(bounds, contains)
	if len(sets) == 1 && sets[0] == "*" {
		return "*"
	}

	// Listed versions the ranges do not already hold. Only a full semantic
	// version can equal an installed one.
	var extra []string

	for _, v := range listed {
		v = strings.TrimSpace(v)
		full := "v" + v

		if semver.Canonical(full)+semver.Build(full) != full || contains(full) {
			continue
		}

		extra = append(extra, v)
	}

	slices.SortFunc(extra, func(a, b string) int { return semver.Compare("v"+a, "v"+b) })

	return strings.Join(append(sets, slices.Compact(extra)...), " || ")
}

// intervals returns the comparator sets covering the versions contains accepts.
// contains must be constant between two neighbouring bounds (sorted, unique).
func intervals(bounds []string, contains func(string) bool) []string {
	var (
		out     []string
		open    bool   // inside an accepted interval
		lower   string // its lower comparator, "" from the lowest version on
		upper   string // the upper comparator it has if it ends here
		segment = func(in bool, from, to string) {
			switch {
			case in && !open:
				open, lower = true, from
			case !in && open:
				open = false
				out = append(out, comparators(lower, upper))
			}

			if in {
				upper = to
			}
		}
	)

	if len(bounds) == 0 {
		return nil
	}

	// Below the first bound.
	if bounds[0] != lowestVersion {
		segment(contains(lowestVersion), "", "<"+bounds[0][1:])
	}

	for i, b := range bounds {
		segment(contains(b), ">="+b[1:], "<="+b[1:])

		next := successor(b)

		var to string

		if i+1 < len(bounds) {
			if semver.Compare(next, bounds[i+1]) >= 0 {
				continue
			}

			to = "<" + bounds[i+1][1:]
		}

		segment(contains(next), ">"+b[1:], to)
	}

	if open {
		out = append(out, comparators(lower, upper))
	}

	return out
}

func comparators(lower, upper string) string {
	switch {
	case lower == "" && upper == "":
		return "*"
	case lower == "":
		return upper
	case upper == "":
		return lower
	case strings.HasPrefix(lower, ">=") && strings.HasPrefix(upper, "<=") && lower[2:] == upper[2:]:
		return lower[2:]
	default:
		return lower + " " + upper
	}
}

// successor returns the lowest semantic version above the canonical version v.
func successor(v string) string {
	if semver.Prerelease(v) != "" {
		return v + ".0"
	}

	i := strings.LastIndexByte(v, '.') + 1

	patch, err := strconv.ParseUint(v[i:], 10, 63)
	if err != nil {
		// A patch number beyond any real one: nothing lies in between.
		return v
	}

	return v[:i] + strconv.FormatUint(patch+1, 10) + "-0"
}
