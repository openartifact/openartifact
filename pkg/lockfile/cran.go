// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package lockfile

import "encoding/json"

// renvLock is an renv.lock: each package with where it was installed from and,
// since renv 1.0, the packages it requires.
type renvLock struct {
	Packages map[string]struct {
		Package      string    `json:"Package"`      //nolint:tagliatelle // renv's key
		Version      string    `json:"Version"`      //nolint:tagliatelle // renv's key
		Source       string    `json:"Source"`       //nolint:tagliatelle // renv's key
		Requirements *[]string `json:"Requirements"` //nolint:tagliatelle // renv's key
	} `json:"Packages"` //nolint:tagliatelle // renv's key
}

// parseCRAN reads the packages of an renv.lock installed from a package
// repository (Source "Repository"); GitHub, GitLab, Bioconductor, URL and local
// packages are not served by one. RequiredBy comes from the Requirements renv
// 1.0 and later record. renv.lock records no development dependencies.
func parseCRAN(data []byte) ([]Dep, error) {
	var lock renvLock
	if err := decode(data, &lock); err != nil {
		return nil, err
	}

	if lock.Packages == nil {
		return nil, invalid("no Packages")
	}

	by := requirers{}

	for key, p := range lock.Packages {
		name := cranName(key, p.Package)
		if p.Requirements == nil {
			continue
		}

		required := make(map[string]string, len(*p.Requirements))
		for _, r := range *p.Requirements {
			required[r] = ""
		}

		by.add(name, required)
	}

	deps := make([]Dep, 0, len(lock.Packages))

	for key, p := range lock.Packages {
		name := cranName(key, p.Package)
		if p.Source == "Repository" && name != "" && fromRegistry(p.Version, "") {
			deps = append(deps, Dep{Name: name, Version: p.Version, RequiredBy: by[name]})
		}
	}

	return deps, nil
}

// cranName is a package's name: its Package field, or its key in Packages.
func cranName(key, pkg string) string {
	if pkg != "" {
		return pkg
	}

	return key
}

// renvRecordsGraph reports whether an renv.lock lists the Requirements of its
// packages (renv 1.0 and later); one that does not has no requirers to give.
func renvRecordsGraph(data []byte) bool {
	var lock renvLock
	if json.Unmarshal(data, &lock) != nil {
		return false
	}

	for _, p := range lock.Packages {
		if p.Requirements != nil {
			return true
		}
	}

	return false
}
