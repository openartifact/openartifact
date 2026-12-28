// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package sbom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/pkgdeps"
)

// ErrNoSBOM means nothing lists what an artifact of a release is made of.
var ErrNoSBOM = errors.New("artifact has no SBOM")

// ErrReleaseTooLarge means the merged document of a release would exceed
// maxReleaseComponents.
var ErrReleaseTooLarge = errors.New("merged release SBOM is too large")

// ErrInvalidBOM means a document is not a CycloneDX JSON BOM.
var ErrInvalidBOM = errors.New("not a CycloneDX JSON BOM")

const (
	// maxReleaseComponents bounds the components of a merged release SBOM.
	maxReleaseComponents = 200_000
	// releaseRootRef is the bom-ref of the release itself.
	releaseRootRef = "urn:openartifact:bundle"
)

// ValidateCycloneDX checks the structure of a CycloneDX JSON document: its
// format marker, a spec version of 1.2 to 1.6 and that every component is an
// object with a name. It does not validate against the schema. It returns the
// spec version and the number of top-level components.
func ValidateCycloneDX(doc []byte) (string, int, error) {
	var bom struct {
		BOMFormat   string `json:"bomFormat"`   //nolint:tagliatelle // CycloneDX names
		SpecVersion string `json:"specVersion"` //nolint:tagliatelle // CycloneDX names
		Components  []*struct {
			Name string `json:"name"`
		} `json:"components"`
	}

	if err := json.Unmarshal(doc, &bom); err != nil {
		return "", 0, fmt.Errorf("%w: invalid JSON", ErrInvalidBOM)
	}

	if bom.BOMFormat != "CycloneDX" {
		return "", 0, fmt.Errorf(`%w: bomFormat must be "CycloneDX"`, ErrInvalidBOM)
	}

	if !slices.Contains([]string{"1.2", "1.3", CycloneDX14, CycloneDX15, CycloneDX16}, bom.SpecVersion) {
		return "", 0, fmt.Errorf("%w: specVersion must be 1.2 to 1.6", ErrInvalidBOM)
	}

	for i, c := range bom.Components {
		if c == nil || c.Name == "" {
			return "", 0, fmt.Errorf("%w: components[%d] has no name", ErrInvalidBOM, i)
		}
	}

	return bom.SpecVersion, len(bom.Components), nil
}

// ReleaseArtifact is one artifact of a release.
type ReleaseArtifact struct {
	Format     string
	ArtifactID string
	Name       string
	Version    string
	// SHA256 is the digest the release pins.
	SHA256 string
}

// ReleasePart is what one artifact adds to the SBOM of a release: itself and
// what it depends on.
type ReleasePart struct {
	subject cdxComponent
	deps    []Dep
}

// releaseInput is the Input of an artifact of a release: its identity is the
// one given, never re-derived from the artifact id.
func (g *Generator) releaseInput(
	ctx context.Context, repoID string, a ReleaseArtifact, metadata map[string]any,
) (*Input, error) {
	in := newInput(a.Format, a.ArtifactID, metadata)
	in.Name, in.Version = a.Name, a.Version
	in.PURL = generatePURL(a.Format, a.Name, a.Version)
	in.SHA256 = a.SHA256

	if err := g.load(ctx, repoID, in); err != nil {
		return nil, err
	}

	in.SHA256 = a.SHA256

	return in, nil
}

func (in *Input) releasePart() ReleasePart {
	return ReleasePart{subject: in.cdxComponent(), deps: in.Deps}
}

// ImagePart is the part of a container image: comps are the packages its own
// SBOM lists; without any, the "dependencies" property is used. ErrNoSBOM
// means the image has neither.
func (g *Generator) ImagePart(
	ctx context.Context, repoID string, a ReleaseArtifact, metadata map[string]any, comps []Component,
) (ReleasePart, error) {
	in, err := g.releaseInput(ctx, repoID, a, metadata)
	if err != nil {
		return ReleasePart{}, err
	}

	if len(comps) > 0 {
		in.Deps = componentDeps(comps, in.PURL)
	} else if _, listed := metadata["dependencies"].([]any); !listed {
		return ReleasePart{}, ErrNoSBOM
	}

	return in.releasePart(), nil
}

// PackagePart is the part of a package artifact: the dependencies its stored
// package file declares and those of its "dependencies" property. ErrNoSBOM
// means neither source exists.
func (g *Generator) PackagePart(
	ctx context.Context, repoID string, a ReleaseArtifact, metadata map[string]any,
) (ReleasePart, error) {
	in, err := g.releaseInput(ctx, repoID, a, metadata)
	if err != nil {
		return ReleasePart{}, err
	}

	_, listed := metadata["dependencies"].([]any)

	file, err := g.releaseFile(ctx, repoID, a)
	if err != nil {
		return ReleasePart{}, err
	}

	read := false

	if file != nil && g.blobs != nil {
		if read, err = g.loadPackageDeps(ctx, repoID, in, file); err != nil {
			return ReleasePart{}, err
		}
	}

	if !read && !listed {
		return ReleasePart{}, ErrNoSBOM
	}

	return in.releasePart(), nil
}

// releaseFile is the file to read the dependencies of a release artifact from:
// the pinned file itself when it carries the manifest, else the descriptor of
// its package (a .pom beside a jar).
func (g *Generator) releaseFile(ctx context.Context, repoID string, a ReleaseArtifact) (*packageFile, error) {
	searcher, ok := g.db.(database.ComponentSearcher)
	if !ok {
		return nil, nil //nolint:nilnil // the store cannot list packages
	}

	comps, _, err := searcher.SearchComponents(ctx, repoID, database.ComponentListOptions{
		Name: a.Name, Query: a.Version, Page: 1, Limit: maxHashLookup,
	})
	if err != nil {
		return nil, fmt.Errorf("resolve artifact: %w", err)
	}

	for _, c := range comps {
		if c.Version == a.Version && strings.EqualFold(c.SHA256, a.SHA256) && pkgdeps.Eligible(c.Format, c.Filename) {
			return &packageFile{Format: c.Format, Filename: c.Filename, SHA256: c.SHA256}, nil
		}
	}

	return pickPackageFile(comps, a.Version), nil
}

// ReleaseCycloneDX merges the parts of a release into one CycloneDX document
// about name and version: one component per purl (name@version without one),
// and a dependency graph from the release to its artifacts and from each
// artifact to its dependencies.
func (g *Generator) ReleaseCycloneDX(name, version string, parts []ReleasePart) (*SBOMResult, error) {
	m := releaseMerge{index: map[string]int{}, edges: map[string]map[string]struct{}{}}

	// Artifacts first: their entry is richer than the one another artifact's
	// dependency list has for them.
	for _, p := range parts {
		m.add(p.subject)
		m.depend(releaseRootRef, p.subject.BOMRef)
	}

	for _, p := range parts {
		for _, d := range p.deps {
			m.add(d.cdxLibrary())
			m.depend(p.subject.BOMRef, d.ref())
		}

		if len(m.components) > maxReleaseComponents {
			return nil, ErrReleaseTooLarge
		}
	}

	root := cdxComponent{Type: "application", BOMRef: releaseRootRef, Name: name, Version: version}
	bom := &cdxBOM{
		BOMFormat:    "CycloneDX",
		SpecVersion:  DefaultCycloneDX,
		SerialNumber: "urn:uuid:" + uuid.NewString(),
		Version:      1,
		Metadata: cdxMetadata{
			Timestamp: g.now().UTC().Format(time.RFC3339),
			Tools:     g.cdxTools(DefaultCycloneDX),
			Component: &root,
		},
		Components: append([]cdxComponent{}, m.components...),
	}

	bom.Dependencies = append(bom.Dependencies, m.dependency(releaseRootRef))
	for _, c := range m.components {
		bom.Dependencies = append(bom.Dependencies, m.dependency(c.BOMRef))
	}

	return finishJSON("cyclonedx", DefaultCycloneDX, "application/json", bom, len(m.components))
}

// releaseMerge collects the components and dependency edges of a release.
type releaseMerge struct {
	components []cdxComponent
	index      map[string]int
	// conflicting marks components two artifacts give different digests for.
	conflicting map[string]bool
	edges       map[string]map[string]struct{}
}

func (m *releaseMerge) add(c cdxComponent) {
	i, ok := m.index[c.BOMRef]
	if !ok {
		m.index[c.BOMRef] = len(m.components)
		m.components = append(m.components, c)

		return
	}

	have := &m.components[i]

	if have.CPE == "" {
		have.CPE = c.CPE
	}

	if len(have.Licenses) == 0 {
		have.Licenses = c.Licenses
	}

	switch {
	case len(c.Hashes) == 0 || m.conflicting[c.BOMRef]:
	case len(have.Hashes) == 0:
		have.Hashes = c.Hashes
	case !slices.Equal(have.Hashes, c.Hashes):
		if m.conflicting == nil {
			m.conflicting = map[string]bool{}
		}

		have.Hashes, m.conflicting[c.BOMRef] = nil, true
	}
}

func (m *releaseMerge) depend(from, to string) {
	if from == to {
		return
	}

	if m.edges[from] == nil {
		m.edges[from] = map[string]struct{}{}
	}

	m.edges[from][to] = struct{}{}
}

func (m *releaseMerge) dependency(ref string) cdxDependency {
	d := cdxDependency{Ref: ref}
	for to := range m.edges[ref] {
		d.DependsOn = append(d.DependsOn, to)
	}

	slices.Sort(d.DependsOn)

	return d
}
