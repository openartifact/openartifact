// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package pkgdeps

import (
	"encoding/xml"
	"fmt"
	"io"
	"strings"

	"github.com/openartifact/openartifact/internal/ai/manifest"
)

// xmlLimit bounds the XML read while decoding one descriptor.
const xmlLimit = 8 << 20

type pomDep struct {
	GroupID    string `xml:"groupId"`
	ArtifactID string `xml:"artifactId"`
	Version    string `xml:"version"`
	Scope      string `xml:"scope"`
}

type pomProp struct {
	XMLName xml.Name
	Value   string `xml:",chardata"`
}

type pomDoc struct {
	XMLName xml.Name `xml:"project"`
	GroupID string   `xml:"groupId"`
	Version string   `xml:"version"`
	Parent  struct {
		GroupID string `xml:"groupId"`
		Version string `xml:"version"`
	} `xml:"parent"`
	Properties struct {
		Items []pomProp `xml:",any"`
	} `xml:"properties"`
	Managed []pomDep `xml:"dependencyManagement>dependencies>dependency"`
	Deps    []pomDep `xml:"dependencies>dependency"`
}

type ivyDoc struct {
	XMLName xml.Name `xml:"ivy-module"`
	Deps    []struct {
		Org  string `xml:"org,attr"`
		Name string `xml:"name,attr"`
		Rev  string `xml:"rev,attr"`
	} `xml:"dependencies>dependency"`
}

// MavenHooks reads the dependencies of maven (a pom).
var MavenHooks = Hooks{ //nolint:gochecknoglobals // immutable format hook value
	Parse: parseJVM,
}

// IvyHooks reads the dependencies of ivy (an ivy.xml or a pom).
var IvyHooks = Hooks{ //nolint:gochecknoglobals // immutable format hook value
	Parse: parseJVM,
}

// SBTHooks reads the dependencies of sbt, which stores its modules as maven
// does: the manifest comes from maven's rule.
var SBTHooks = Hooks{ //nolint:gochecknoglobals // immutable format hook value
	ManifestFormat: "maven",
	Parse:          parseJVM,
}

func parseJVM(filename string, parts []manifest.Part) (Result, error) {
	var body string

	for _, p := range parts {
		if p.Label == "pom.xml" || (p.Label == "" && !strings.HasSuffix(strings.ToLower(filename), ".jar")) {
			body = p.Body
			break
		}
	}

	if body == "" {
		return Result{}, nil
	}

	dec := xml.NewDecoder(io.LimitReader(strings.NewReader(body), xmlLimit))

	// The root element tells a pom from an ivy descriptor.
	for {
		tok, err := dec.Token()
		if err != nil {
			return Result{}, fmt.Errorf("pom: %w", err)
		}

		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}

		if start.Name.Local == "ivy-module" {
			var doc ivyDoc
			if err := dec.DecodeElement(&doc, &start); err != nil {
				return Result{}, fmt.Errorf("ivy.xml: %w", err)
			}

			return ivyDeps(doc), nil
		}

		var doc pomDoc
		if err := dec.DecodeElement(&doc, &start); err != nil {
			return Result{}, fmt.Errorf("pom: %w", err)
		}

		return pomDeps(&doc), nil
	}
}

func ivyDeps(doc ivyDoc) Result {
	res := Result{Deps: make([]Dep, 0, len(doc.Deps))}

	for _, d := range doc.Deps {
		v, r := versionOrRange(d.Rev)
		if v == "" && r != "" && !strings.ContainsAny(r, "[](),+*") {
			v, r = r, "" // ivy revisions are plain versions unless a range syntax is used
		}

		res.Deps = append(res.Deps, Dep{Name: d.Org + ":" + d.Name, Version: v, Range: r})
	}

	return res
}

// pomDeps lists the compile and runtime dependencies of a pom. Test, provided
// and system scopes are not part of what the package needs at run time.
func pomDeps(doc *pomDoc) Result {
	var res Result

	for _, d := range declaredPOMDeps(doc) {
		switch d.Scope {
		case "test", "provided", "system":
			continue
		}

		res.Deps = append(res.Deps, d.Dep)
	}

	return res
}

// POMDependency is one dependency a pom declares directly.
type POMDependency struct {
	Dep

	// Scope is the declared scope, "compile" when the pom names none.
	Scope string
}

// DeclaredDependencies lists the dependencies a pom declares directly under
// <dependencies>, in every scope, in declaration order and without duplicates
// (one per name and scope, the first declaration wins).
//
// Nothing is resolved beyond the pom itself: ${...} references are replaced by
// the pom's own <properties> and the project coordinates, and a version missing
// from a dependency takes the one of the pom's <dependencyManagement> entry for
// the same coordinates. A group or artifact id that still holds an unresolved
// property drops the dependency (it has no name); an unresolved version leaves
// Version and Range empty. Parent poms, imported BOMs and profiles are not read,
// <dependencyManagement> entries are not dependencies.
func DeclaredDependencies(r io.Reader) ([]POMDependency, error) {
	var doc pomDoc
	if err := xml.NewDecoder(io.LimitReader(r, xmlLimit)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("pom: %w", err)
	}

	return declaredPOMDeps(&doc), nil
}

// declaredPOMDeps is the shared core of pomDeps and DeclaredDependencies.
func declaredPOMDeps(doc *pomDoc) []POMDependency {
	props := map[string]string{}

	for _, p := range doc.Properties.Items {
		props[p.XMLName.Local] = strings.TrimSpace(p.Value)
	}

	version := doc.Version
	if version == "" {
		version = doc.Parent.Version
	}

	group := doc.GroupID
	if group == "" {
		group = doc.Parent.GroupID
	}

	for _, k := range []string{"project.version", "pom.version", "version"} {
		props[k] = version
	}

	for _, k := range []string{"project.groupId", "pom.groupId", "groupId"} {
		props[k] = group
	}

	props["project.parent.version"] = doc.Parent.Version
	props["parent.version"] = doc.Parent.Version

	resolve := func(s string) string { return expandProps(strings.TrimSpace(s), props) }

	managed := map[string]string{}

	for _, m := range doc.Managed {
		managed[resolve(m.GroupID)+":"+resolve(m.ArtifactID)] = resolve(m.Version)
	}

	var (
		out  []POMDependency
		seen = map[string]struct{}{}
	)

	for _, d := range doc.Deps {
		g, a := resolve(d.GroupID), resolve(d.ArtifactID)
		if g == "" || a == "" || strings.Contains(g+a, "${") {
			continue
		}

		scope := strings.TrimSpace(d.Scope)
		if scope == "" {
			scope = "compile"
		}

		if _, dup := seen[g+":"+a+"@"+scope]; dup {
			continue
		}

		seen[g+":"+a+"@"+scope] = struct{}{}

		v := resolve(d.Version)
		if v == "" {
			v = managed[g+":"+a]
		}

		dep := Dep{Name: g + ":" + a}

		switch {
		case strings.Contains(v, "${"):
			// an unresolved property is not a version
		case strings.ContainsAny(v, "[](),"):
			dep.Range = v
		default:
			dep.Version = v
		}

		out = append(out, POMDependency{Dep: dep, Scope: scope})
	}

	return out
}

// expandProps substitutes ${name} references, repeating for properties that
// refer to other properties (bounded, so a cycle cannot loop).
func expandProps(s string, props map[string]string) string {
	for range 8 {
		start := strings.Index(s, "${")
		if start < 0 {
			return s
		}

		end := strings.Index(s[start:], "}")
		if end < 0 {
			return s
		}

		val, ok := props[s[start+2:start+end]]
		if !ok {
			return s
		}

		s = s[:start] + val + s[start+end+1:]
	}

	return s
}

type nuspecDoc struct {
	XMLName xml.Name `xml:"package"`
	Deps    []struct {
		ID      string `xml:"id,attr"`
		Version string `xml:"version,attr"`
	} `xml:"metadata>dependencies>dependency"`
	Groups []struct {
		Deps []struct {
			ID      string `xml:"id,attr"`
			Version string `xml:"version,attr"`
		} `xml:"dependency"`
	} `xml:"metadata>dependencies>group"`
}

// NuGetHooks reads the dependencies of nuget.
var NuGetHooks = Hooks{ //nolint:gochecknoglobals // immutable format hook value
	Parse: func(_ string, parts []manifest.Part) (Result, error) { return parseNuGet(parts) },
}

func parseNuGet(parts []manifest.Part) (Result, error) {
	body, ok := part(parts, ".nuspec")
	if !ok {
		return Result{}, nil
	}

	var doc nuspecDoc
	if err := xml.NewDecoder(io.LimitReader(strings.NewReader(body), xmlLimit)).Decode(&doc); err != nil {
		return Result{}, fmt.Errorf(".nuspec: %w", err)
	}

	var res Result

	add := func(id, version string) {
		d := Dep{Name: id}
		version = strings.TrimSpace(version)

		// "[1.2.3]" pins a version; a bare "1.2.3" is a minimum.
		if inner, ok := strings.CutPrefix(version, "["); ok {
			if inner, ok = strings.CutSuffix(inner, "]"); ok && !strings.Contains(inner, ",") {
				d.Version = strings.TrimSpace(inner)
			}
		}

		if d.Version == "" {
			d.Range = version
		}

		res.Deps = append(res.Deps, d)
	}

	for _, d := range doc.Deps {
		add(d.ID, d.Version)
	}

	for _, g := range doc.Groups {
		for _, d := range g.Deps {
			add(d.ID, d.Version)
		}
	}

	return res, nil
}
