// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package sbom

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

const (
	cpeField = `(?::(?:(?:\?*|\*?)(?:[a-zA-Z0-9\-._]|\\[^\w\s])+(?:\?*|\*?)|[*\-]))`
	cpeLang  = `:(?:[a-zA-Z]{2,3}(?:-(?:[a-zA-Z]{2}|[0-9]{3}))?|[*\-])`
)

// cpeRe is the CPE syntax the CycloneDX schema accepts: a consumer that
// validates a BOM refuses the whole document for one malformed CPE.
var cpeRe = regexp.MustCompile(
	`^(?:cpe:/[AHOaho]?(?::[A-Za-z0-9._\-~%]*){0,6}|cpe:2\.3:[aho*\-]` + cpeField + `{5}` + cpeLang + cpeField + `{4})$`)

// GenerateImageCycloneDX builds the CycloneDX SBOM of a container image from the
// packages its own SBOM lists (comps). It carries no vulnerabilities.
func (g *Generator) GenerateImageCycloneDX(
	ctx context.Context,
	repoID, artifactID, format string,
	metadata map[string]any,
	comps []Component,
	spec string,
) (*SBOMResult, error) {
	if !CycloneDXVersionSupported(spec) {
		return nil, fmt.Errorf("%w: CycloneDX %q", ErrUnsupportedSpec, spec)
	}

	in, err := g.loadInput(ctx, repoID, format, artifactID, metadata, g.load)
	if err != nil {
		return nil, err
	}

	in.Scan, in.Decisions = nil, nil // both are rendered as vulnerabilities
	in.Deps = componentDeps(comps, in.PURL)

	return g.renderCycloneDX(in, spec)
}

// componentDeps converts the packages of an SBOM. It leaves out nameless ones
// and any that repeats a bom-ref, root (the image's own) included.
func componentDeps(comps []Component, root string) []Dep {
	deps := make([]Dep, 0, len(comps))
	seen := map[string]struct{}{root: {}}

	for _, c := range comps {
		clean := func(s string) string { return strings.TrimSpace(spdxSafe(s)) }

		d := Dep{Name: clean(c.Name), Version: clean(c.Version), PURL: clean(c.PURL), Licenses: classifyLicenses(c.Licenses)}
		if cpeRe.MatchString(c.CPE) {
			d.CPE = c.CPE
		}

		if _, dup := seen[d.ref()]; dup || d.Name == "" {
			continue
		}

		seen[d.ref()] = struct{}{}

		deps = append(deps, d)
	}

	return deps
}
