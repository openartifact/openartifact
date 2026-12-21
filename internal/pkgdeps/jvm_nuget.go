// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package pkgdeps

import (
	"encoding/xml"
	"errors"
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
	XMLName    xml.Name `xml:"project"`
	GroupID    string   `xml:"groupId"`
	ArtifactID string   `xml:"artifactId"`
	Version    string   `xml:"version"`
	Parent     struct {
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

		res, err := pomDeps(&doc)
		if err != nil {
			return Result{}, fmt.Errorf("pom: %w", err)
		}

		return res, nil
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
func pomDeps(doc *pomDoc) (Result, error) {
	var res Result

	declared, err := declaredPOMDeps(doc, func(scope string) bool { return !excludedScope(scope) })
	if err != nil {
		return Result{}, err
	}

	for _, d := range declared {
		res.Deps = append(res.Deps, d.Dep)
	}

	return res, nil
}

// excludedScope reports a scope whose dependencies are not needed at run time.
func excludedScope(scope string) bool {
	switch scope {
	case "test", "provided", "system":
		return true
	}

	return false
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

	return declaredPOMDeps(&doc, nil)
}

// ErrExpansionLimit means the property references of a pom expand to more than
// maxExpandedValue bytes in one value or maxExpandedTotal bytes in all.
var ErrExpansionLimit = errors.New("pom property references expand too far")

const (
	// maxExpandedValue bounds one group id, artifact id or version after its
	// property references are substituted; real coordinates are far shorter.
	maxExpandedValue = 1 << 10
	// maxExpandedTotal bounds everything the substitutions of one pom produce.
	maxExpandedTotal = 4 << 20
)

// pomProperties are the properties of a pom a ${...} reference can name: its own
// <properties>, and its project coordinates under the names Maven accepts.
func pomProperties(doc *pomDoc) map[string]string {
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

	for _, k := range []string{"project.artifactId", "pom.artifactId", "artifactId"} {
		props[k] = doc.ArtifactID
	}

	props["project.parent.version"] = doc.Parent.Version
	props["parent.version"] = doc.Parent.Version

	return props
}

// declaredDep is a dependency of the given name at the version v as a pom
// declares it: a range, a plain version, or neither when v holds an unresolved
// property.
func declaredDep(name, v string) Dep {
	switch {
	case strings.Contains(v, "${"):
		return Dep{Name: name} // an unresolved property is not a version
	case strings.ContainsAny(v, "[](),"):
		return Dep{Name: name, Range: v}
	default:
		return Dep{Name: name, Version: v}
	}
}

// declaredPOMDeps is the shared core of pomDeps and DeclaredDependencies. keep
// selects the scopes to list (nil: all); a dependency of another scope is not
// expanded, so an oversized value in it cannot fail the dependencies that are kept.
func declaredPOMDeps(doc *pomDoc, keep func(scope string) bool) ([]POMDependency, error) {
	props := pomProperties(doc)

	budget := maxExpandedTotal

	var limitErr error

	// resolve substitutes the references of one value. Past a limit it stops
	// expanding (the value keeps its references, so it is dropped as unresolved)
	// and the extraction fails once all values are visited.
	resolve := func(s string) string {
		s = strings.TrimSpace(s)
		if limitErr != nil || !strings.Contains(s, "${") {
			return s
		}

		out, ok := expandProps(s, props)
		if budget -= len(out); !ok || budget < 0 {
			limitErr = ErrExpansionLimit
			return s
		}

		return out
	}

	managed := map[string]string{}

	for _, m := range doc.Managed {
		managed[resolve(m.GroupID)+":"+resolve(m.ArtifactID)] = resolve(m.Version)
	}

	var (
		out  []POMDependency
		seen = map[string]struct{}{}
	)

	for _, d := range doc.Deps {
		scope := strings.TrimSpace(d.Scope)
		if scope == "" {
			scope = "compile"
		}

		if keep != nil && !keep(scope) {
			continue
		}

		g, a := resolve(d.GroupID), resolve(d.ArtifactID)
		if g == "" || a == "" || strings.Contains(g+a, "${") {
			continue
		}

		if _, dup := seen[g+":"+a+"@"+scope]; dup {
			continue
		}

		seen[g+":"+a+"@"+scope] = struct{}{}

		v := resolve(d.Version)
		if v == "" {
			v = managed[g+":"+a]
		}

		out = append(out, POMDependency{Dep: declaredDep(g+":"+a, v), Scope: scope})
	}

	if limitErr != nil {
		return nil, limitErr
	}

	return out, nil
}

// expandProps substitutes ${name} references, repeating for properties that
// refer to other properties (bounded, so a cycle cannot loop). ok is false when
// the value would grow past maxExpandedValue; nothing that long is built.
func expandProps(s string, props map[string]string) (string, bool) {
	for range 8 {
		start := strings.Index(s, "${")
		if start < 0 {
			return s, true
		}

		end := strings.Index(s[start:], "}")
		if end < 0 {
			return s, true
		}

		val, ok := props[s[start+2:start+end]]
		if !ok {
			return s, true
		}

		if len(s)-(end+1)+len(val) > maxExpandedValue {
			return s, false
		}

		s = s[:start] + val + s[start+end+1:]
	}

	return s, true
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
