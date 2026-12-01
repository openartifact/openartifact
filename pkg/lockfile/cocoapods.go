// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package lockfile

import "strings"

// podfileLock is a Podfile.lock: PODS lists each pod (or subspec) with its
// version, either "Name (1.0)" or a one-key map from it to the pods it
// requires ("Other (~> 2.0)"); EXTERNAL SOURCES names the pods installed from
// a path, git or a podspec URL.
type podfileLock struct {
	Pods     []any          `yaml:"PODS"`             //nolint:tagliatelle // CocoaPods' key
	External map[string]any `yaml:"EXTERNAL SOURCES"` //nolint:tagliatelle // CocoaPods' key
}

// parseCocoaPods reads the pods of a Podfile.lock that come from a spec
// repository, by pod: a subspec ("Firebase/Core") is its pod ("Firebase"), and
// a pod's own subspecs are not its requirers. Pods under EXTERNAL SOURCES are
// not served by a spec repository. Podfile.lock records no development
// dependencies.
func parseCocoaPods(data []byte) ([]Dep, error) {
	var lock podfileLock
	if err := decodeYAML(data, &lock); err != nil {
		return nil, err
	}

	if lock.Pods == nil {
		return nil, invalid("no PODS")
	}

	type pod struct{ name, version string }

	var pods []pod

	by := requirers{}

	for _, entry := range lock.Pods {
		head, requires := podEntry(entry)
		name, version := podSpec(head)

		if name == "" {
			continue
		}

		pods = append(pods, pod{name, version})

		required := map[string]string{}
		for _, r := range requires {
			if dep, _ := podSpec(r); dep != "" && dep != name {
				required[dep] = ""
			}
		}

		by.add(name, required)
	}

	deps := make([]Dep, 0, len(pods))

	for _, p := range pods {
		if _, external := lock.External[p.name]; !external && fromRegistry(p.version, "") {
			deps = append(deps, Dep{Name: p.name, Version: p.version, RequiredBy: by[p.name]})
		}
	}

	return deps, nil
}

// podEntry splits one PODS entry into its "Name (version)" and the
// requirements listed under it.
func podEntry(entry any) (string, []string) {
	switch e := entry.(type) {
	case string:
		return e, nil
	case map[string]any:
		if len(e) != 1 {
			return "", nil
		}

		for head, list := range e {
			items, _ := list.([]any)

			requires := make([]string, 0, len(items))
			for _, it := range items {
				if s, ok := it.(string); ok {
					requires = append(requires, s)
				}
			}

			return head, requires
		}
	}

	return "", nil
}

// podSpec reads "Name/Sub (version)" as the pod "Name" and the text in
// parentheses ("" when there is none).
func podSpec(s string) (string, string) {
	name, rest, _ := strings.Cut(strings.TrimSpace(s), " (")
	name, _, _ = strings.Cut(name, "/")
	version, _, _ := strings.Cut(rest, ")")

	return strings.TrimSpace(name), strings.TrimSpace(version)
}
