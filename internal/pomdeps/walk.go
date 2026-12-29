// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package pomdeps

import (
	"context"
	"fmt"
	"slices"

	"github.com/openartifact/openartifact/internal/database/models"
)

// The bounds of one walk of the dependency edges.
const (
	// MaxPathDepth is the longest chain followed.
	MaxPathDepth = 10
	// MaxPaths is the number of chains one answer holds.
	MaxPaths = 100
	// maxPathNodes bounds the package versions one walk up expands.
	maxPathNodes = 2000
	// maxWalkDownNodes bounds the package versions a walk down reaches.
	maxWalkDownNodes = 20000
	// maxWalkRows bounds the edges read for one level.
	maxWalkRows = 5000
)

// UpStore is the part of the database Paths needs.
type UpStore interface {
	ListMavenDependentEdges(ctx context.Context, readable, names, versions []string, limit int) ([]models.MavenDependentEdge, error)
}

// DownStore is the part of the database PulledBy needs.
type DownStore interface {
	ListMavenDependencies(
		ctx context.Context,
		readable, names, versions []string,
		hostedOnly bool,
		limit int,
	) ([]models.MavenDependency, error)
}

// Transitive reports whether Maven passes a dependency declared like this on to
// the dependents of the pom that declares it.
func Transitive(scope string, optional bool) bool {
	return !optional && (scope == "compile" || scope == "runtime")
}

// packageVersion is a node of a walk; version "" is any version.
type packageVersion struct{ name, version string }

func split(frontier []packageVersion) ([]string, []string) {
	names, versions := make([]string, len(frontier)), make([]string, len(frontier))
	for i, n := range frontier {
		names[i], versions[i] = n.name, n.version
	}

	return names, versions
}

// Paths lists chains of declared dependencies from hosted packages down to the
// package name at version ("" any), one (a shortest) per hosted package
// version. Each chain starts at the hosted package and ends at the direct
// dependent of name; only the first link may be test, provided or optional.
// Only the repositories in readable are read. truncated reports that a bound was
// hit and chains may be missing.
func Paths(
	ctx context.Context, db UpStore, readable []string, name, version string,
) ([][]models.PackageDependent, bool, error) {
	var paths [][]models.PackageDependent

	truncated := false
	start := packageVersion{name, version}
	frontier := []packageVersion{start}
	// tails holds the chain from each expanded node down.
	tails := map[packageVersion][]models.PackageDependent{start: nil}
	found := map[[3]string]bool{}

	for depth := 0; len(frontier) > 0; depth++ {
		if depth == MaxPathDepth {
			return paths, true, nil
		}

		names, versions := split(frontier)

		edges, err := db.ListMavenDependentEdges(ctx, readable, names, versions, maxWalkRows)
		if err != nil {
			return nil, false, fmt.Errorf("walk dependents: %w", err)
		}

		truncated = truncated || len(edges) == maxWalkRows
		frontier = nil

		for _, e := range edges {
			d := e.Dependent
			chain := append([]models.PackageDependent{d}, tails[packageVersion{e.Target, e.TargetVersion}]...)

			if key := [3]string{d.Repository, d.Name, d.Version}; d.RepositoryType == "hosted" && !found[key] &&
				(packageVersion{d.Name, d.Version}) != start {
				if len(paths) == MaxPaths {
					return paths, true, nil
				}

				found[key] = true
				paths = append(paths, slices.Clip(chain))
			}

			node := packageVersion{d.Name, d.Version}
			if _, seen := tails[node]; seen || !Transitive(d.Scope, d.Optional) {
				continue
			}

			if len(tails) > maxPathNodes {
				truncated = true
				continue
			}

			tails[node] = chain
			frontier = append(frontier, node)
		}
	}

	return paths, truncated, nil
}

// PulledBy lists what the hosted packages named root pull in, through the
// repositories in readable only: keys are the "name@version" reached and names
// those reached without a version. truncated reports that a bound was hit.
func PulledBy(
	ctx context.Context, db DownStore, readable []string, root string,
) ([]string, []string, bool, error) {
	keys, names, truncated := []string{}, []string{}, false
	frontier := []packageVersion{{name: root}}
	seen := map[packageVersion]bool{}
	expanded := map[packageVersion]bool{}

	for depth := 0; len(frontier) > 0; depth++ {
		if depth == MaxPathDepth {
			return keys, names, true, nil
		}

		froms, versions := split(frontier)

		deps, err := db.ListMavenDependencies(ctx, readable, froms, versions, depth == 0, maxWalkRows)
		if err != nil {
			return nil, nil, false, fmt.Errorf("walk dependencies: %w", err)
		}

		truncated = truncated || len(deps) == maxWalkRows
		frontier = nil

		for _, d := range deps {
			transitive := Transitive(d.Scope, d.Optional)
			// Below the hosted package itself only what Maven passes on counts.
			if depth > 0 && !transitive {
				continue
			}

			node := packageVersion{d.Name, d.Version}
			if !seen[node] {
				if len(seen) == maxWalkDownNodes {
					truncated = true
					continue
				}

				seen[node] = true

				if d.Version == "" {
					names = append(names, d.Name)
				} else {
					keys = append(keys, d.Name+"@"+d.Version)
				}
			}

			// The hosted package's own declarations are followed whatever their
			// scope: its test and provided dependencies are part of what it builds.
			if (transitive || depth == 0) && !expanded[node] {
				expanded[node] = true
				frontier = append(frontier, node)
			}
		}
	}

	return keys, names, truncated, nil
}
