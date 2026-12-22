// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"maps"
	"slices"
)

// newestByName returns, ordered by name, the newest version of every package
// built for arch or for the architecture-independent anyArch. At the same
// version the architecture-specific package wins.
func newestByName[P any](
	pkgs []P, arch, anyArch string, id func(P) (name, version, pkgArch string), compare func(a, b string) int,
) []P {
	newest := make(map[string]P)

	for _, p := range pkgs {
		name, version, pkgArch := id(p)
		if pkgArch != arch && pkgArch != anyArch {
			continue
		}

		cur, ok := newest[name]
		if !ok {
			newest[name] = p
			continue
		}

		_, curVersion, curArch := id(cur)

		cmp := compare(version, curVersion)
		if cmp > 0 || (cmp == 0 && curArch == anyArch && pkgArch != anyArch) {
			newest[name] = p
		}
	}

	out := make([]P, 0, len(newest))
	for _, name := range slices.Sorted(maps.Keys(newest)) {
		out = append(out, newest[name])
	}

	return out
}
