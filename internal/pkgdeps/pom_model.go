// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package pkgdeps

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	pkgmaven "github.com/openartifact/openartifact/pkg/maven"
)

// What a pom declares, resolved as far as the poms at hand allow: the reader of
// a single pom (ReadPOM) and the resolution of its parents, properties,
// dependencyManagement and imported BOMs (ResolvePOM).

const (
	// maxParentDepth bounds the parent chain of one pom.
	maxParentDepth = 16
	// maxResolvedPOMs bounds the parents and BOMs one resolution reads.
	maxResolvedPOMs = 100
	// maxManagedEntries bounds the dependencyManagement entries one resolution
	// looks at, imported ones included.
	maxManagedEntries = 50000
)

// POMModel is what of one pom the resolution needs. It is stored with the pom,
// so that another pom can inherit from it or import it without reading it again.
type POMModel struct {
	GroupID    string            `json:"g,omitempty"`
	ArtifactID string            `json:"a,omitempty"`
	Version    string            `json:"v,omitempty"`
	Parent     *POMCoordinates   `json:"parent,omitempty"`
	Properties map[string]string `json:"props,omitempty"`
	Managed    []POMEntry        `json:"managed,omitempty"`
	Deps       []POMEntry        `json:"deps,omitempty"`
}

// POMCoordinates name another pom.
type POMCoordinates struct {
	GroupID    string `json:"g" xml:"groupId"`
	ArtifactID string `json:"a" xml:"artifactId"`
	Version    string `json:"v" xml:"version"`
}

// POMEntry is one <dependency> element as written.
type POMEntry struct {
	GroupID    string `json:"g"           xml:"groupId"`
	ArtifactID string `json:"a"           xml:"artifactId"`
	Version    string `json:"v,omitempty" xml:"version"`
	Scope      string `json:"s,omitempty" xml:"scope"`
	Type       string `json:"t,omitempty" xml:"type"`
	Classifier string `json:"c,omitempty" xml:"classifier"`
	Optional   string `json:"o,omitempty" xml:"optional"`
}

// POMDependency is one dependency of a pom.
type POMDependency struct {
	Dep

	// Scope is the declared or managed scope, "compile" when none says.
	Scope    string
	Optional bool
	// Via are the repositories, other than the pom's own, whose poms this
	// dependency was derived from.
	Via []string
}

// POMLookup returns the stored pom of a package version and the repository it
// is in, or a nil model when there is none.
type POMLookup func(group, artifact, version string) (model *POMModel, repositoryID string, err error)

// ResolvedPOM is the result of ResolvePOM.
type ResolvedPOM struct {
	// Deps are the dependencies of the pom, its own and the inherited ones,
	// without duplicates of name and scope.
	Deps []POMDependency
	// Refs are the "group:artifact:version" of the parents and imported BOMs the
	// resolution looked for, found or not.
	Refs []string
	// Truncated is set when the pom has more stored parents than are followed,
	// so inherited dependencies may be missing.
	Truncated bool
}

// ReadPOM reads the model of a pom.
func ReadPOM(r io.Reader) (*POMModel, error) {
	var doc struct {
		XMLName    xml.Name        `xml:"project"`
		GroupID    string          `xml:"groupId"`
		ArtifactID string          `xml:"artifactId"`
		Version    string          `xml:"version"`
		Parent     *POMCoordinates `xml:"parent"`
		Properties struct {
			Items []pomProp `xml:",any"`
		} `xml:"properties"`
		Managed []POMEntry `xml:"dependencyManagement>dependencies>dependency"`
		Deps    []POMEntry `xml:"dependencies>dependency"`
	}

	dec := xml.NewDecoder(io.LimitReader(r, xmlLimit))
	dec.CharsetReader = pkgmaven.CharsetReader

	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("pom: %w", err)
	}

	m := &POMModel{
		GroupID: strings.TrimSpace(doc.GroupID), ArtifactID: strings.TrimSpace(doc.ArtifactID),
		Version: strings.TrimSpace(doc.Version), Parent: doc.Parent, Managed: trimEntries(doc.Managed), Deps: trimEntries(doc.Deps),
	}

	if p := m.Parent; p != nil {
		p.GroupID, p.ArtifactID, p.Version = strings.TrimSpace(p.GroupID), strings.TrimSpace(p.ArtifactID), strings.TrimSpace(p.Version)
	}

	if len(doc.Properties.Items) > 0 {
		m.Properties = make(map[string]string, len(doc.Properties.Items))
		for _, p := range doc.Properties.Items {
			m.Properties[p.XMLName.Local] = strings.TrimSpace(p.Value)
		}
	}

	return m, nil
}

func trimEntries(entries []POMEntry) []POMEntry {
	for i := range entries {
		e := &entries[i]
		for _, f := range []*string{&e.GroupID, &e.ArtifactID, &e.Version, &e.Scope, &e.Type, &e.Classifier, &e.Optional} {
			*f = strings.TrimSpace(*f)
		}
	}

	return entries
}

// HasReferences reports whether the model names a parent or an imported BOM, so
// that resolving it can give more than the pom alone.
func (m *POMModel) HasReferences() bool {
	return m.Parent != nil || slices.ContainsFunc(m.Managed, isImport)
}

func isImport(e POMEntry) bool { return e.Scope == "import" && e.Type == "pom" }

func entryKey(group, artifact, typ, classifier string) string {
	if typ == "" {
		typ = "jar"
	}

	return group + ":" + artifact + ":" + typ + ":" + classifier
}

// pomLevel is a pom of a parent chain and the repositories needed to know it.
type pomLevel struct {
	model *POMModel
	via   []string
}

// managedEntry is an effective dependencyManagement entry. Maven manages no
// optional flag.
type managedEntry struct {
	version, scope string
	via            []string
	// uncertain is set when a pom that is missing could decide otherwise.
	uncertain bool
}

type pomResolver struct {
	repo    string
	lookup  POMLookup
	refs    map[string]struct{}
	budget  int
	poms    int
	managed int
	err     error
}

// union adds the repositories of more to via, leaving out the pom's own.
func (r *pomResolver) union(via []string, more ...string) []string {
	for _, id := range more {
		if id != "" && id != r.repo && !slices.Contains(via, id) {
			via = append(slices.Clip(via), id)
		}
	}

	return via
}

// load reads the pom of a reference; nil when it is not stored or cannot be named.
func (r *pomResolver) load(group, artifact, version string) (*POMModel, string) {
	if group == "" || artifact == "" || version == "" || strings.Contains(group+artifact+version, "${") {
		return nil, ""
	}

	ref := group + ":" + artifact + ":" + version
	if len(ref) > maxExpandedValue {
		return nil, ""
	}

	r.refs[ref] = struct{}{}

	if r.lookup == nil || r.err != nil || r.poms >= maxResolvedPOMs {
		return nil, ""
	}

	r.poms++

	model, repo, err := r.lookup(group, artifact, version)
	if err != nil {
		r.err = err
		return nil, ""
	}

	return model, repo
}

// chain is the pom and its stored parents, the pom first. incomplete is set when
// a parent is missing.
func (r *pomResolver) chain(m *POMModel, via []string) ([]pomLevel, bool) {
	levels := []pomLevel{{model: m, via: via}}
	seen := map[POMCoordinates]bool{}

	for cur := m; cur.Parent != nil; {
		c := *cur.Parent
		// CI friendly versions name the parent by a property of the child or of
		// the pom that declares the parent.
		props := maps.Clone(cur.Properties)
		if props == nil {
			props = map[string]string{}
		}

		maps.Copy(props, m.Properties)

		if v, ok := expandProps(c.Version, mapProps(props)); ok {
			c.Version = v
		}

		if seen[c] || len(levels) > maxParentDepth {
			return levels, true
		}

		seen[c] = true

		parent, repo := r.load(c.GroupID, c.ArtifactID, c.Version)
		if parent == nil {
			return levels, true
		}

		via = r.union(via, repo)
		levels = append(levels, pomLevel{model: parent, via: via})
		cur = parent
	}

	return levels, false
}

func mapProps(m map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := m[name]
		return v, ok
	}
}

// effective is the interpolation context of a parent chain.
type effective struct {
	r     *pomResolver
	props map[string]string
	// origin is, per property, the repositories needed to know its value.
	origin map[string][]string
}

func (r *pomResolver) effective(levels []pomLevel) *effective {
	e := &effective{r: r, props: map[string]string{}, origin: map[string][]string{}}

	for _, l := range slices.Backward(levels) {
		for k, v := range l.model.Properties {
			e.props[k], e.origin[k] = v, l.via
		}
	}

	child := levels[0].model
	doc := pomDoc{ArtifactID: child.ArtifactID, GroupID: child.GroupID, Version: child.Version}

	if p := child.Parent; p != nil {
		doc.Parent.GroupID, doc.Parent.Version = p.GroupID, p.Version
	}

	for k, v := range pomProperties(&doc) {
		// The coordinates of the project win over a property of that name.
		e.props[k] = v
		delete(e.origin, k)
	}

	return e
}

// expand substitutes the properties of s, adding the repositories they come
// from to via. A value past the expansion limits fails the resolution.
func (e *effective) expand(s string, via *[]string) string {
	if !strings.Contains(s, "${") || e.r.err != nil {
		return s
	}

	out, ok := expandProps(s, func(name string) (string, bool) {
		v, found := e.props[name]
		if found {
			*via = e.r.union(*via, e.origin[name]...)
		}

		return v, found
	})
	if e.r.budget -= len(out); !ok || e.r.budget < 0 {
		e.r.err = ErrExpansionLimit
		return s
	}

	return out
}

// management is the effective dependencyManagement of a chain: the entries of
// the nearest pom win, and every explicit entry wins over an imported one.
func (r *pomResolver) management(levels []pomLevel, incomplete bool, stack map[string]bool) map[string]managedEntry {
	ctx := r.effective(levels)
	out := map[string]managedEntry{}

	type imported struct {
		entry POMEntry
		via   []string
	}

	var imports []imported

	for _, l := range levels {
		level := map[string]managedEntry{}

		for _, m := range l.model.Managed {
			if r.managed++; r.managed > maxManagedEntries {
				incomplete = true
				break
			}

			if isImport(m) {
				imports = append(imports, imported{entry: m, via: l.via})
				continue
			}

			via := l.via
			g, a := ctx.expand(m.GroupID, &via), ctx.expand(m.ArtifactID, &via)
			key := entryKey(g, a, m.Type, m.Classifier)
			level[key] = managedEntry{
				version: ctx.expand(m.Version, &via), scope: ctx.expand(m.Scope, &via), via: via,
			}
		}

		for k, v := range level {
			if _, ok := out[k]; !ok {
				out[k] = v
			}
		}
	}

	// A missing pom before an import could have decided what it decides.
	uncertain := incomplete

	for _, imp := range imports {
		via := imp.via
		g, a, v := ctx.expand(imp.entry.GroupID, &via), ctx.expand(imp.entry.ArtifactID, &via), ctx.expand(imp.entry.Version, &via)
		ref := g + ":" + a + ":" + v

		if stack[ref] {
			continue
		}

		bom, repo := r.load(g, a, v)
		if bom == nil {
			uncertain = true
			continue
		}

		stack[ref] = true
		bomLevels, bomIncomplete := r.chain(bom, r.union(via, repo))

		for k, m := range r.management(bomLevels, bomIncomplete, stack) {
			if _, ok := out[k]; !ok {
				m.uncertain = m.uncertain || uncertain
				out[k] = m
			}
		}

		delete(stack, ref)

		uncertain = uncertain || bomIncomplete
	}

	return out
}

// declaredDep is a dependency of the given name at the version v as a pom
// declares it: a range, a plain version, or neither when v holds an unresolved
// property or only asks for the newest version.
func declaredDep(name, v string) Dep {
	switch {
	case strings.Contains(v, "${"), v == "LATEST", v == "RELEASE":
		return Dep{Name: name}
	case strings.ContainsAny(v, "[](),"):
		return Dep{Name: name, Range: v}
	default:
		return Dep{Name: name, Version: v}
	}
}

// ResolvePOM lists the dependencies of a pom of the repository repositoryID, in
// every scope, resolved with the parents and imported BOMs lookup finds (nil:
// none). Nothing is guessed: a version a missing pom could decide stays empty,
// and a dependency whose group or artifact id cannot be resolved is left out.
// Profiles are not read, and dependencyManagement entries are not dependencies.
func ResolvePOM(m *POMModel, repositoryID string, lookup POMLookup) (ResolvedPOM, error) {
	r := &pomResolver{
		repo:   repositoryID,
		lookup: lookup,
		refs:   map[string]struct{}{},
		budget: maxExpandedTotal,
	}

	levels, incomplete := r.chain(m, nil)
	ctx := r.effective(levels)
	managed := r.management(levels, incomplete, map[string]bool{})

	var out ResolvedPOM

	declared := map[string]bool{} // by key, in nearer poms
	seen := map[string]bool{}     // by name and scope

	for _, l := range levels {
		var here []string

		for _, d := range l.model.Deps {
			via := l.via
			g, a := ctx.expand(d.GroupID, &via), ctx.expand(d.ArtifactID, &via)

			if g == "" || a == "" || strings.Contains(g+a, "${") {
				continue
			}

			key := entryKey(g, a, d.Type, d.Classifier)
			if declared[key] {
				continue // overridden by a nearer pom
			}

			here = append(here, key)
			mg, isManaged := managed[key]
			version := ctx.expand(d.Version, &via)

			if version == "" && isManaged {
				via = r.union(via, mg.via...)

				if !mg.uncertain {
					version = mg.version
				}
			}

			scope := ctx.expand(d.Scope, &via)
			if scope == "" && isManaged && !mg.uncertain && mg.scope != "" {
				scope, via = mg.scope, r.union(via, mg.via...)
			}

			if scope == "" {
				scope = "compile"
			}

			optional := ctx.expand(d.Optional, &via)

			if seen[g+":"+a+"@"+scope] {
				continue
			}

			seen[g+":"+a+"@"+scope] = true

			out.Deps = append(out.Deps, POMDependency{
				Dep: declaredDep(g+":"+a, version), Scope: scope, Optional: optional == "true", Via: via,
			})
		}

		for _, k := range here {
			declared[k] = true
		}
	}

	out.Refs = slices.Sorted(maps.Keys(r.refs))
	out.Truncated = len(levels) > maxParentDepth && levels[len(levels)-1].model.Parent != nil

	if r.err != nil && !errors.Is(r.err, ErrExpansionLimit) {
		return ResolvedPOM{}, fmt.Errorf("resolve pom: %w", r.err)
	}

	return out, r.err
}
