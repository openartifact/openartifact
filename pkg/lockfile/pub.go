// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package lockfile

// pubLock is a pubspec.lock: every package with how the project depends on it
// (direct main, direct dev, direct overridden, transitive) and its source.
type pubLock struct {
	Packages map[string]struct {
		Dependency string `yaml:"dependency"`
		Source     string `yaml:"source"`
		Version    string `yaml:"version"`
	} `yaml:"packages"`
	SDKs map[string]string `yaml:"sdks"`
}

// parsePub reads the hosted packages of a pubspec.lock; SDK (flutter,
// sky_engine), path and git packages are not served by a package repository.
// A package the project lists under dev_dependencies is Dev; one only those
// pull in is marked transitive like any other, so it is not. pubspec.lock
// records no dependency graph.
func parsePub(data []byte) ([]Dep, error) {
	var lock pubLock
	if err := decodeYAML(data, &lock); err != nil {
		return nil, err
	}

	if lock.Packages == nil && lock.SDKs == nil {
		return nil, invalid("no packages and no sdks")
	}

	deps := make([]Dep, 0, len(lock.Packages))

	for name, p := range lock.Packages {
		if p.Source == "hosted" && name != "" && fromRegistry(p.Version, "") {
			deps = append(deps, Dep{Name: name, Version: p.Version, Dev: p.Dependency == "direct dev"})
		}
	}

	return deps, nil
}
