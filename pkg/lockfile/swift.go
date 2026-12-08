// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package lockfile

// swiftResolved is a Package.resolved of SwiftPM 5.6 and later (version 2 or
// 3). Version 1 keeps its pins under object.pins and has no registry pins.
type swiftResolved struct {
	Version *int `json:"version"`
	Pins    []struct {
		Identity string `json:"identity"`
		Kind     string `json:"kind"`
		State    struct {
			Version string `json:"version"`
		} `json:"state"`
	} `json:"pins"`
}

// parseSwift reads the registry pins of a Package.resolved, under their
// identity ("scope.name", lower case, which the registry matches). Pins from
// git (remoteSourceControl, localSourceControl) and local packages are not
// served by a registry. Package.resolved records neither which package
// requires which nor development dependencies.
func parseSwift(data []byte) ([]Dep, error) {
	var doc swiftResolved
	if err := decode(data, &doc); err != nil {
		return nil, err
	}

	if doc.Version == nil {
		return nil, invalid("no version")
	}

	var deps []Dep

	for _, p := range doc.Pins {
		if p.Kind == "registry" && p.Identity != "" && fromRegistry(p.State.Version, "") {
			deps = append(deps, Dep{Name: p.Identity, Version: p.State.Version})
		}
	}

	return deps, nil
}
