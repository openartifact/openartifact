// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package osv

import (
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"

	"golang.org/x/mod/semver"

	"github.com/openartifact/openartifact/internal/database/models"
)

func npmAffected(t *testing.T, versions []string, events ...[]Event) models.OSVAffected {
	t.Helper()

	var ranges []Range
	for _, e := range events {
		ranges = append(ranges, Range{Type: "SEMVER", Events: e})
	}

	raw, err := json.Marshal(ranges)
	if err != nil {
		t.Fatal(err)
	}

	return models.OSVAffected{Ecosystem: "npm", Name: "p", Ranges: raw, Versions: versions}
}

func TestNPMRange(t *testing.T) {
	in := func(v string) Event { return Event{Introduced: v} }
	fix := func(v string) Event { return Event{Fixed: v} }
	last := func(v string) Event { return Event{LastAffected: v} }

	for _, tc := range []struct {
		name     string
		versions []string
		ranges   [][]Event
		want     string
	}{
		{"introduced 0", nil, [][]Event{{in("0"), fix("4.17.5")}}, "<4.17.5"},
		{"never fixed", nil, [][]Event{{in("0")}}, "*"},
		{"last affected", nil, [][]Event{{in("1.0.0"), last("1.2.3")}}, ">=1.0.0 <=1.2.3"},
		{"reopened", nil, [][]Event{{in("0"), fix("1.0.0"), in("2.0.0"), fix("2.1.0")}}, "<1.0.0 || >=2.0.0 <2.1.0"},
		{"two ranges", nil, [][]Event{{in("1.0.0"), fix("1.5.0")}, {in("1.2.0"), fix("2.0.0")}}, ">=1.0.0 <2.0.0"},
		{"listed only", []string{"2.0.0", "1.0.0", "1.0.0", "latest"}, nil, "1.0.0 || 2.0.0"},
		{"listed outside the range", []string{"0.5.0", "3.0.0"}, [][]Event{{in("0"), fix("1.0.0")}}, "<1.0.0 || 3.0.0"},
		{"single version", nil, [][]Event{{in("1.0.0"), last("1.0.0")}}, "1.0.0"},
		{"nothing", []string{"nope"}, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := NPMRange([]models.OSVAffected{npmAffected(t, tc.versions, tc.ranges...)})
			if got != tc.want {
				t.Errorf("NPMRange = %q, want %q", got, tc.want)
			}
		})
	}
}

// satisfies evaluates the syntax NPMRange writes, as node-semver does with
// includePrerelease.
func satisfies(rng, v string) bool {
	if rng == "" {
		return false
	}

	for set := range strings.SplitSeq(rng, " || ") {
		ok := true

		for c := range strings.FieldsSeq(set) {
			if c == "*" {
				continue
			}

			op := c[:len(c)-len(strings.TrimLeft(c, "<>="))]
			cmp := semver.Compare("v"+v, "v"+c[len(op):])
			ok = ok && map[string]bool{">=": cmp >= 0, ">": cmp > 0, "<=": cmp <= 0, "<": cmp < 0, "": cmp == 0}[op]
		}

		if ok {
			return true
		}
	}

	return false
}

// TestNPMRangeAgreesWithAffects compares the range with the matcher on random
// entries: any event order, repeated and unparsable bounds, prereleases.
func TestNPMRangeAgreesWithAffects(t *testing.T) {
	pool := []string{
		"0.0.0-0", "0.0.0", "0.0.1", "1.0.0-0", "1.0.0-alpha", "1.0.0-alpha.0", "1.0.0-alpha.1",
		"1.0.0", "1.0.1-0", "1.0.1", "1.1.0", "2.0.0-rc.1", "2.0.0", "10.0.0",
	}
	bounds := append([]string{"0", "1.0", "2", "junk", "v1.1.0", "1.1.0+build"}, pool...)
	queried := append([]string{"0.0.0-alpha", "0.0.2", "1.0.0-beta", "1.5.0", "2.0.1", "11.0.0"}, pool...)
	rng := rand.New(rand.NewPCG(1, 2))
	pick := func() string { return bounds[rng.IntN(len(bounds))] }

	for range 20000 {
		var affected []models.OSVAffected

		for range 1 + rng.IntN(2) {
			var ranges [][]Event

			for range rng.IntN(3) {
				events := make([]Event, 1+rng.IntN(4))
				for i := range events {
					switch rng.IntN(3) {
					case 0:
						events[i].Introduced = pick()
					case 1:
						events[i].Fixed = pick()
					default:
						events[i].LastAffected = pick()
					}
				}

				ranges = append(ranges, events)
			}

			var listed []string
			for range rng.IntN(3) {
				listed = append(listed, pool[rng.IntN(len(pool))])
			}

			affected = append(affected, npmAffected(t, listed, ranges...))
		}

		got := NPMRange(affected)

		for _, v := range queried {
			want := false

			for _, aff := range affected {
				hit, _ := Affects(aff, v)
				want = want || hit
			}

			if satisfies(got, v) != want {
				raw, _ := json.Marshal(affected)
				t.Fatalf("range %q says %v for %s, the matcher %v: %s", got, !want, v, want, raw)
			}
		}
	}
}
