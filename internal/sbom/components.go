// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package sbom

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
)

// ErrUnreadable is returned by ReadComponents for a stored document that is not
// well-formed for its format.
var ErrUnreadable = errors.New("sbom: document is not readable")

// Component is one package a stored SBOM document names.
type Component struct {
	Name     string   `json:"name"`
	Version  string   `json:"version,omitempty"`
	PURL     string   `json:"purl,omitempty"`
	Licenses []string `json:"licenses,omitempty"`
	// CPE is the first CPE the document gives the package.
	CPE string `json:"-"`
}

// maxTextLine bounds one line of an SPDX tag-value document.
const maxTextLine = 1 << 20

const spdxNoLicense = "NOASSERTION"

// ReadComponents lists the packages of a stored SBOM document of the given
// format ("cyclonedx", "spdx-json", "spdx3-json" or "spdx", the formats of
// SBOMResult.Format), in document order. At most limit are returned; truncated
// says the document names more. The document is read as a stream, so only the
// returned components are held in memory, and reading stops as soon as the
// answer is known.
func ReadComponents(r io.Reader, format string, limit int) ([]Component, bool, error) {
	var (
		comps     []Component
		truncated bool
		err       error
	)

	switch format {
	case "cyclonedx":
		comps, truncated, err = readJSONArray(r, "components", limit, cdxEntry)
	case "spdx-json":
		comps, truncated, err = readJSONArray(r, "packages", limit, spdxEntry)
	case "spdx3-json":
		comps, truncated, err = readJSONArray(r, "@graph", limit, spdx3Entry)
	case "spdx":
		comps, truncated, err = readTagValue(r, limit)
	default:
		return nil, false, fmt.Errorf("%w: unknown format %q", ErrUnreadable, format)
	}

	if err != nil {
		return nil, false, err
	}

	return comps, truncated, nil
}

// readJSONArray streams the top-level object of a JSON document to the array
// stored under key and converts its elements with conv (which reports false for
// an element that is not a component).
func readJSONArray(
	r io.Reader, key string, limit int, conv func(json.RawMessage) (Component, bool, error),
) ([]Component, bool, error) {
	dec := json.NewDecoder(r)

	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, false, fmt.Errorf("%w: not a JSON object", ErrUnreadable)
	}

	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, false, fmt.Errorf("%w: %w", ErrUnreadable, err)
		}

		if k, _ := tok.(string); k == key {
			return readArray(dec, limit, conv)
		}

		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil, false, fmt.Errorf("%w: %w", ErrUnreadable, err)
		}
	}

	return nil, false, nil
}

func readArray(dec *json.Decoder, limit int, conv func(json.RawMessage) (Component, bool, error)) ([]Component, bool, error) {
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return nil, false, fmt.Errorf("%w: component list is not an array", ErrUnreadable)
	}

	comps := []Component{}

	for dec.More() {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, false, fmt.Errorf("%w: %w", ErrUnreadable, err)
		}

		c, ok, err := conv(raw)
		if err != nil {
			return nil, false, err
		}

		if !ok {
			continue
		}

		if len(comps) >= limit {
			return comps, true, nil
		}

		comps = append(comps, c)
	}

	return comps, false, nil
}

func cdxEntry(raw json.RawMessage) (Component, bool, error) {
	var e struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		PURL    string `json:"purl"`
		CPE     string `json:"cpe"`
		// Trivy states the source package of an operating system package here,
		// not in the Package URL.
		Properties []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"properties"`
		Licenses []struct {
			License *struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"license"`
			Expression string `json:"expression"`
		} `json:"licenses"`
	}

	if err := json.Unmarshal(raw, &e); err != nil {
		return Component{}, false, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}

	c := Component{Name: e.Name, Version: e.Version, PURL: e.PURL, CPE: e.CPE}

	src := map[string]string{}

	for _, p := range e.Properties {
		if key, ok := strings.CutPrefix(p.Name, "aquasecurity:trivy:Src"); ok {
			src[key] = p.Value
		}
	}

	c.addSource(src["Name"], trivySourceVersion(src["Epoch"], src["Version"], src["Release"]))

	for _, l := range e.Licenses {
		switch {
		case l.Expression != "":
			c.Licenses = append(c.Licenses, l.Expression)
		case l.License != nil && l.License.ID != "":
			c.Licenses = append(c.Licenses, l.License.ID)
		case l.License != nil && l.License.Name != "":
			c.Licenses = append(c.Licenses, l.License.Name)
		}
	}

	return c, true, nil
}

func spdxEntry(raw json.RawMessage) (Component, bool, error) {
	//nolint:tagliatelle // the SPDX 2.3 JSON schema names its properties in camelCase
	var e struct {
		Name             string `json:"name"`
		VersionInfo      string `json:"versionInfo"`
		LicenseConcluded string `json:"licenseConcluded"`
		LicenseDeclared  string `json:"licenseDeclared"`
		SourceInfo       string `json:"sourceInfo"`
		ExternalRefs     []struct {
			Type    string `json:"referenceType"`
			Locator string `json:"referenceLocator"`
		} `json:"externalRefs"`
	}

	if err := json.Unmarshal(raw, &e); err != nil {
		return Component{}, false, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}

	c := Component{Name: e.Name, Version: e.VersionInfo}

	for _, ref := range e.ExternalRefs {
		switch {
		case ref.Type == "purl" && c.PURL == "":
			c.PURL = ref.Locator
		case isSPDXCPE(ref.Type) && c.CPE == "":
			c.CPE = ref.Locator
		}
	}

	c.addSource(trivySourceInfo(e.SourceInfo))
	c.Licenses = spdxLicenses(e.LicenseConcluded, e.LicenseDeclared)

	return c, true, nil
}

// trivySourceInfo returns the source package of Trivy's SPDX statement "built
// package from: <name> <version>" and its version, "" for any other text.
func trivySourceInfo(info string) (string, string) {
	info = strings.TrimSuffix(strings.TrimPrefix(info, "<text>"), "</text>")

	rest, ok := strings.CutPrefix(info, "built package from: ")
	if !ok {
		return "", ""
	}

	name, version, _ := strings.Cut(rest, " ")

	return name, version
}

// trivySourceVersion joins the parts Trivy splits the version of a source
// package into, "" when it states none.
func trivySourceVersion(epoch, version, release string) string {
	if version == "" {
		return ""
	}

	if epoch != "" && epoch != "0" {
		version = epoch + ":" + version
	}

	if release != "" {
		version += "-" + release
	}

	return version
}

// addSource records in the Package URL of an apk or deb component the source
// package it was built from, when the document states it elsewhere (Trivy) and
// it is not the package itself. Alpine and Debian advisories name the source
// package, so without it the advisories of a subpackage (libssl3 of openssl)
// are missed, and the SBOM built from these components keeps it. A deb also
// records the version of its source package, which can be another one.
func (c *Component) addSource(source, version string) {
	deb := strings.HasPrefix(c.PURL, "pkg:deb/")
	if source == "" || !deb && !strings.HasPrefix(c.PURL, "pkg:apk/") {
		return
	}

	// A rebuilt deb ("1.0-1+b1") has the name of its source but not its version.
	if source == c.Name && (!deb || version == "" || version == c.Version) {
		return
	}

	sep := "?"

	if _, query, found := strings.Cut(c.PURL, "?"); found {
		sep = "&"

		if q, err := url.ParseQuery(query); err != nil || q.Get("upstream") != "" || q.Get("origin") != "" {
			return
		}
	}

	if deb && version != "" {
		source += "@" + version
	}

	c.PURL += sep + "upstream=" + url.QueryEscape(source)
}

// isSPDXCPE reports whether an SPDX 2.x external reference type is a CPE.
func isSPDXCPE(t string) bool { return t == "cpe23Type" || t == "cpe22Type" }

// spdxLicenses is the concluded license, else the declared one; NOASSERTION and
// NONE state nothing.
func spdxLicenses(concluded, declared string) []string {
	for _, l := range []string{concluded, declared} {
		if l != "" && l != spdxNoLicense && l != "NONE" {
			return []string{l}
		}
	}

	return nil
}

func spdx3Entry(raw json.RawMessage) (Component, bool, error) {
	//nolint:tagliatelle // the SPDX 3.0 JSON-LD properties are named by the spec
	var e struct {
		Type    string `json:"type"`
		Name    string `json:"name"`
		Version string `json:"software_packageVersion"`
		PURL    string `json:"software_packageUrl"`
		IDs     []struct {
			Type  string `json:"externalIdentifierType"`
			Value string `json:"identifier"`
		} `json:"externalIdentifier"`
	}

	if err := json.Unmarshal(raw, &e); err != nil {
		return Component{}, false, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}

	if e.Type != "software_Package" {
		return Component{}, false, nil
	}

	c := Component{Name: e.Name, Version: e.Version, PURL: e.PURL}

	for _, id := range e.IDs {
		if id.Type == "cpe23" || id.Type == "cpe22" {
			c.CPE = id.Value
			break
		}
	}

	return c, true, nil
}

// externalRef applies the fields of an SPDX tag-value ExternalRef line (category,
// type, locator). A nil c, a line before the first package, is ignored.
func (c *Component) externalRef(fields []string) {
	if c == nil || len(fields) != 3 {
		return
	}

	switch {
	case fields[1] == "purl":
		c.PURL = fields[2]
	case isSPDXCPE(fields[1]) && c.CPE == "":
		c.CPE = fields[2]
	}
}

// readTagValue reads the packages of an SPDX tag-value document: each
// PackageName line starts one.
func readTagValue(r io.Reader, limit int) ([]Component, bool, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), maxTextLine)

	comps := []Component{}

	var (
		cur                   *Component
		concluded, declared   string
		source, sourceVersion string
		flush                 = func() {
			if cur != nil {
				cur.addSource(source, sourceVersion)
				cur.Licenses = spdxLicenses(concluded, declared)
				comps = append(comps, *cur)
			}

			cur, concluded, declared, source, sourceVersion = nil, "", "", "", ""
		}
	)

	for sc.Scan() {
		tag, value, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}

		value = strings.TrimSpace(value)

		switch tag {
		case "PackageName":
			flush()

			if len(comps) >= limit {
				return comps, true, nil
			}

			cur = &Component{Name: value}
		case "PackageVersion":
			if cur != nil {
				cur.Version = value
			}
		case "PackageLicenseConcluded":
			concluded = value
		case "PackageLicenseDeclared":
			declared = value
		case "PackageSourceInfo":
			source, sourceVersion = trivySourceInfo(value)
		case "ExternalRef":
			cur.externalRef(strings.Fields(value))
		}
	}

	if err := sc.Err(); err != nil {
		return nil, false, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}

	flush()

	return comps, false, nil
}
