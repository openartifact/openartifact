// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package sbom

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// layerPropertyRe matches the CycloneDX properties that name the image layer a
// package was found in, as Syft and Trivy write them.
var layerPropertyRe = regexp.MustCompile(`^(?:syft:location:\d+:layerID|aquasecurity:trivy:Layer(?:DiffID|Digest))$`)

// layerStatementRe matches an SPDX comment that names an image layer: that of a
// file (BuildKit, Syft) or of a package (Trivy).
var layerStatementRe = regexp.MustCompile(`^(?:layerID|LayerDiffID|LayerDigest): *(sha256:[0-9a-f]{64})$`)

// evidentBy starts the comment of the SPDX relationship between a package and a
// file that proves it is installed.
const evidentBy = "evident-by:"

// containsFile is the type of the relationship between a package and a file it
// installed. The evidence alone is not enough: for an Alpine package it is only
// the package database, which the last install rewrote.
const containsFile = "CONTAINS"

// Key identifies a component across documents: its Package URL, else its name
// and version.
func (c Component) Key() string {
	if c.PURL != "" {
		return c.PURL
	}

	return c.Name + "@" + c.Version
}

// ReadComponentLayers returns the image layers a stored SBOM document found each
// component in, by Component.Key. The layers are in no particular order, and a
// component the document states no layer for is left out. Only CycloneDX and
// SPDX 2.x JSON record layers; the result is empty for the other formats.
func ReadComponentLayers(r io.Reader, format string) (map[string][]string, error) {
	out := map[string][]string{}

	switch format {
	case "cyclonedx":
		return out, eachElement(r, map[string]func(json.RawMessage) error{
			"components": func(raw json.RawMessage) error { return cdxLayers(raw, out) },
		})
	case "spdx-json":
		d := spdxLayerDoc{layers: out, keys: map[string]string{}, files: map[string]string{}, evidence: map[string][]string{}}

		err := eachElement(r, map[string]func(json.RawMessage) error{
			"packages": d.addPackage, "files": d.addFile, "relationships": d.addRelationship,
		})
		if err != nil {
			return nil, err
		}

		d.join()
	}

	return out, nil
}

// eachElement streams the top-level object of a JSON document and hands every
// element of the arrays named in visit to its function.
func eachElement(r io.Reader, visit map[string]func(json.RawMessage) error) error {
	dec := json.NewDecoder(r)

	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return fmt.Errorf("%w: not a JSON object", ErrUnreadable)
	}

	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("%w: %w", ErrUnreadable, err)
		}

		key, _ := tok.(string)

		fn := visit[key]
		if fn == nil {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return fmt.Errorf("%w: %w", ErrUnreadable, err)
			}

			continue
		}

		if err := visitArray(dec, fn); err != nil {
			return err
		}
	}

	return nil
}

func visitArray(dec *json.Decoder, fn func(json.RawMessage) error) error {
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnreadable, err)
	}

	if tok == nil {
		return nil // null
	}

	if tok != json.Delim('[') {
		return fmt.Errorf("%w: not an array", ErrUnreadable)
	}

	for dec.More() {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return fmt.Errorf("%w: %w", ErrUnreadable, err)
		}

		if err := fn(raw); err != nil {
			return err
		}
	}

	if _, err := dec.Token(); err != nil {
		return fmt.Errorf("%w: %w", ErrUnreadable, err)
	}

	return nil
}

func cdxLayers(raw json.RawMessage, out map[string][]string) error {
	c, _, err := cdxEntry(raw)
	if err != nil {
		return err
	}

	var e struct {
		Properties []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"properties"`
	}

	if err := json.Unmarshal(raw, &e); err != nil {
		return fmt.Errorf("%w: %w", ErrUnreadable, err)
	}

	for _, p := range e.Properties {
		if p.Value != "" && layerPropertyRe.MatchString(p.Name) {
			out[c.Key()] = append(out[c.Key()], p.Value)
		}
	}

	return nil
}

// spdxLayerDoc collects the parts of an SPDX document that tie a package to a
// layer: Trivy states the layer on the package; BuildKit and Syft state it on
// the files that prove the package, which relationships connect to it.
type spdxLayerDoc struct {
	layers map[string][]string
	// keys is the component key of a package and files the layer of a file, by
	// SPDX id; evidence lists the files that prove a package
	// or that it installed.
	keys, files map[string]string
	evidence    map[string][]string
}

func (d *spdxLayerDoc) addPackage(raw json.RawMessage) error {
	c, _, err := spdxEntry(raw)
	if err != nil {
		return err
	}

	//nolint:tagliatelle // the SPDX 2.3 JSON schema names its properties in camelCase
	var e struct {
		ID           string   `json:"SPDXID"`
		Attributions []string `json:"attributionTexts"`
		Annotations  []struct {
			Comment string `json:"comment"`
		} `json:"annotations"`
	}

	if err := json.Unmarshal(raw, &e); err != nil {
		return fmt.Errorf("%w: %w", ErrUnreadable, err)
	}

	d.keys[e.ID] = c.Key()

	for _, a := range e.Annotations {
		e.Attributions = append(e.Attributions, a.Comment)
	}

	for _, text := range e.Attributions {
		if m := layerStatementRe.FindStringSubmatch(text); m != nil {
			d.layers[c.Key()] = append(d.layers[c.Key()], m[1])
		}
	}

	return nil
}

func (d *spdxLayerDoc) addFile(raw json.RawMessage) error {
	var e struct {
		ID      string `json:"SPDXID"` //nolint:tagliatelle // SPDX 2.3 JSON schema
		Comment string `json:"comment"`
	}

	if err := json.Unmarshal(raw, &e); err != nil {
		return fmt.Errorf("%w: %w", ErrUnreadable, err)
	}

	if m := layerStatementRe.FindStringSubmatch(e.Comment); m != nil {
		d.files[e.ID] = m[1]
	}

	return nil
}

func (d *spdxLayerDoc) addRelationship(raw json.RawMessage) error {
	//nolint:tagliatelle // the SPDX 2.3 JSON schema names its properties in camelCase
	var e struct {
		From    string `json:"spdxElementId"`
		To      string `json:"relatedSpdxElement"`
		Type    string `json:"relationshipType"`
		Comment string `json:"comment"`
	}

	if err := json.Unmarshal(raw, &e); err != nil {
		return fmt.Errorf("%w: %w", ErrUnreadable, err)
	}

	if e.Type == containsFile || strings.HasPrefix(e.Comment, evidentBy) {
		d.evidence[e.From] = append(d.evidence[e.From], e.To)
	}

	return nil
}

// join adds the layers of the files that prove a package to those the package
// states itself, each layer once per component.
func (d *spdxLayerDoc) join() {
	// Packages can share a component key, so the sets outlive one package.
	seen := map[string]map[string]struct{}{}

	for pkg, files := range d.evidence {
		key, ok := d.keys[pkg]
		if !ok {
			continue
		}

		known := seen[key]
		if known == nil {
			known = make(map[string]struct{}, len(d.layers[key]))
			for _, layer := range d.layers[key] {
				known[layer] = struct{}{}
			}

			seen[key] = known
		}

		for _, f := range files {
			layer := d.files[f]
			if layer == "" {
				continue
			}

			if _, dup := known[layer]; !dup {
				known[layer] = struct{}{}
				d.layers[key] = append(d.layers[key], layer)
			}
		}
	}
}
