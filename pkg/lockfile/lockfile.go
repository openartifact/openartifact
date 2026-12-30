// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package lockfile reads the package versions a lockfile pins, for `oa check`:
// composer.lock, npm's package-lock.json, pnpm-lock.yaml, yarn.lock, poetry.lock,
// uv.lock, pylock.toml (PEP 751), Cargo.lock, Bundler's Gemfile.lock, NuGet's
// packages.lock.json, go.sum, SwiftPM's Package.resolved, pubspec.lock (Dart and
// Flutter), renv.lock (R) and CocoaPods' Podfile.lock. It keeps only what a client fetches from a package
// registry: local, linked, bundled and VCS or file dependencies are left out,
// since no registry serves them.
package lockfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"go.yaml.in/yaml/v3"

	"github.com/openartifact/openartifact/internal/safeyaml"
)

// Kind is the lockfile format.
type Kind string

// The lockfile formats Parse reads.
const (
	Composer Kind = "composer"
	NPM      Kind = "npm"
	PNPM     Kind = "pnpm"
	// Yarn is Yarn 1's yarn.lock or the YAML one of Yarn 2 and later. It does
	// not record development dependencies: no Dep of it is Dev.
	Yarn Kind = "yarn"
	// Poetry and UV are Python lockfiles; their names are normalized (PEP 503).
	Poetry Kind = "poetry"
	UV     Kind = "uv"
	// Pylock is PEP 751's pylock.toml (or pylock.<name>.toml), written by
	// uv export and pip lock. It may record no dependency graph
	// (GraphRecorded) and records no development dependencies.
	Pylock Kind = "pylock"
	// Cargo does not record development dependencies: no Dep of it is Dev.
	Cargo Kind = "cargo"
	// Bundler (Gemfile.lock) and NuGet (packages.lock.json) do not record
	// development dependencies either.
	Bundler Kind = "bundler"
	NuGet   Kind = "nuget"
	// GoSum is a Go module's go.sum: module versions only, with neither
	// requirers (GraphRecorded) nor test-only modules.
	GoSum Kind = "gosum"
	// Swift is SwiftPM's Package.resolved: registry pins only, with neither
	// requirers (GraphRecorded) nor development dependencies.
	Swift Kind = "swift"
	// Pub is a Dart or Flutter pubspec.lock. It records the direct development
	// dependencies but no requirers (GraphRecorded).
	Pub Kind = "pub"
	// CRAN is R's renv.lock. It records no development dependencies, and
	// requirers only since renv 1.0 (GraphRecorded).
	CRAN Kind = "cran"
	// CocoaPods is a Podfile.lock, by pod (a subspec is its pod). It records no
	// development dependencies.
	CocoaPods Kind = "cocoapods"
)

// Dep is one package version a lockfile pins. Dev reports that the lockfile
// marks it as a development dependency (only). RequiredBy names the locked
// packages that depend on it, sorted; empty when none does (the project
// requires it itself). A lockfile does not record the project's own
// requirements, so a dependency with requirers may be direct as well.
type Dep struct {
	Name       string   `json:"package"`
	Version    string   `json:"version"`
	Dev        bool     `json:"dev,omitempty"`
	RequiredBy []string `json:"required_by,omitempty"`
}

var (
	// ErrUnknownLockfile is a file name Parse cannot tell the format of.
	ErrUnknownLockfile = errors.New("unknown lockfile: expected " + fileList())
	// ErrInvalid is a lockfile that is not the document its format expects.
	ErrInvalid = errors.New("invalid lockfile")
)

// kindByFile maps each lockfile name KindOf recognizes to its format. A new
// Kind needs an entry here; the docs that list the supported lockfiles are
// checked against Files (cmd/docgen).
var kindByFile = []struct { //nolint:gochecknoglobals // read-only table
	name string
	kind Kind
}{
	{"composer.lock", Composer},
	{"package-lock.json", NPM},
	{"npm-shrinkwrap.json", NPM},
	{"pnpm-lock.yaml", PNPM},
	{"yarn.lock", Yarn},
	{"poetry.lock", Poetry},
	{"uv.lock", UV},
	{"pylock.toml", Pylock},
	{"Cargo.lock", Cargo},
	{"Gemfile.lock", Bundler},
	{"packages.lock.json", NuGet},
	{"go.sum", GoSum},
	{"Package.resolved", Swift},
	{"pubspec.lock", Pub},
	{"renv.lock", CRAN},
	{"Podfile.lock", CocoaPods},
}

// Files returns the lockfile names `oa check` reads, in a stable order: every
// name in kindByFile. Aliases such as gems.locked and pylock.<name>.toml are
// not listed.
func Files() []string {
	names := make([]string, len(kindByFile))
	for i, f := range kindByFile {
		names[i] = f.name
	}

	return names
}

// fileList renders Files as "a, b or c".
func fileList() string {
	names := Files()

	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

// KindOf returns the format of a lockfile from its file name.
func KindOf(path string) (Kind, error) {
	base := filepath.Base(path)
	if pylockName(base) {
		return Pylock, nil
	}

	for _, f := range kindByFile {
		if f.name == base {
			return f.kind, nil
		}
	}

	if base == "gems.locked" {
		return Bundler, nil
	}

	return "", fmt.Errorf("%w: %s", ErrUnknownLockfile, base)
}

// Parse reads the dependencies of a lockfile of the given kind, sorted by name
// then version, each name and version once (a version is Dev only when every
// occurrence of it is).
func Parse(kind Kind, data []byte) ([]Dep, error) {
	var (
		deps []Dep
		err  error
	)

	switch kind {
	case Composer:
		deps, err = parseComposer(data)
	case NPM:
		deps, err = parseNPM(data)
	case PNPM:
		deps, err = parsePNPM(data)
	case Yarn:
		deps, err = parseYarn(data)
	case Poetry:
		deps, err = parsePoetry(data)
	case UV:
		deps, err = parseUV(data)
	case Pylock:
		deps, err = parsePylock(data)
	case Cargo:
		deps, err = parseCargo(data)
	case Bundler:
		deps, err = parseBundler(data)
	case NuGet:
		deps, err = parseNuGet(data)
	case GoSum:
		deps, err = parseGoSum(data)
	case Swift:
		deps, err = parseSwift(data)
	case Pub:
		deps, err = parsePub(data)
	case CRAN:
		deps, err = parseCRAN(data)
	case CocoaPods:
		deps, err = parseCocoaPods(data)
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnknownLockfile, kind)
	}

	if err != nil {
		return nil, err
	}

	return normalize(deps), nil
}

// DevRecorded reports whether a lockfile of kind says which dependencies are
// development-only, so that leaving them out means something: yarn.lock,
// Cargo.lock, Gemfile.lock, packages.lock.json, pylock.toml, go.sum,
// Package.resolved, renv.lock and Podfile.lock never do, a poetry.lock only when
// Poetry 2 (or a Poetry before 1.5) wrote it.
func DevRecorded(kind Kind, data []byte) bool {
	switch kind {
	case Yarn, Cargo, Bundler, NuGet, Pylock, GoSum, Swift, CRAN, CocoaPods:
		return false
	case Poetry:
		return poetryRecordsDev(data)
	default:
		return true
	}
}

// GraphRecorded reports whether a lockfile of kind says which locked package
// requires which, so that a Dep without RequiredBy is one the project requires
// itself: every format does, except a pylock.toml without dependency lists
// (what uv export and pip lock write), an renv.lock without Requirements (renv
// before 1.0), go.sum, Package.resolved and pubspec.lock.
func GraphRecorded(kind Kind, data []byte) bool {
	switch kind {
	case Pylock:
		return pylockRecordsGraph(data)
	case CRAN:
		return renvRecordsGraph(data)
	case GoSum, Swift, Pub:
		return false
	default:
		return true
	}
}

// pylockName reports whether name is a PEP 751 lockfile name: pylock.toml, or
// pylock.<name>.toml with a name of its own (no dot).
func pylockName(name string) bool {
	if name == "pylock.toml" {
		return true
	}

	middle, ok := strings.CutPrefix(name, "pylock.")
	if !ok {
		return false
	}

	middle, ok = strings.CutSuffix(middle, ".toml")

	return ok && middle != "" && !strings.Contains(middle, ".")
}

// requirers inverts a dependency map: for each required name, the names of the
// packages that require it.
type requirers map[string][]string

func (r requirers) add(requirer string, required map[string]string) {
	for name := range required {
		r[name] = append(r[name], requirer)
	}
}

// decode reads data as one JSON object into v.
func decode(data []byte, v any) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return fmt.Errorf("%w: not a JSON object", ErrInvalid)
	}

	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return nil
}

// decodeTOML reads data as one TOML document into v.
func decodeTOML(data []byte, v any) error {
	if err := toml.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return nil
}

// invalid is ErrInvalid with why.
func invalid(why string) error { return fmt.Errorf("%w: %s", ErrInvalid, why) }

// decodeYAML reads data as one YAML mapping into v.
func decodeYAML(data []byte, v any) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	var budget safeyaml.Budget

	return decodeYAMLMapping(&doc, &budget, v)
}

// decodeYAMLMapping reads a YAML document, which must be a mapping, into v.
// budget is the alias allowance of the whole file.
func decodeYAMLMapping(doc *yaml.Node, budget *safeyaml.Budget, v any) error {
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return fmt.Errorf("%w: not a YAML mapping", ErrInvalid)
	}

	if err := budget.Check(doc); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if err := doc.Content[0].Decode(v); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return nil
}

// normalize sorts deps and merges repeated name and version pairs: a version
// is Dev only when every occurrence is, and its RequiredBy is the union.
func normalize(deps []Dep) []Dep {
	type key struct{ name, version string }

	type entry struct {
		dev bool
		by  map[string]bool
	}

	merged := make(map[key]*entry, len(deps))
	for _, d := range deps {
		k := key{d.Name, d.Version}

		e, seen := merged[k]
		if !seen {
			e = &entry{dev: d.Dev, by: map[string]bool{}}
			merged[k] = e
		}

		e.dev = e.dev && d.Dev
		for _, r := range d.RequiredBy {
			if r != "" && r != d.Name {
				e.by[r] = true
			}
		}
	}

	out := make([]Dep, 0, len(merged))
	for k, e := range merged {
		d := Dep{Name: k.name, Version: k.version, Dev: e.dev}
		for r := range e.by {
			d.RequiredBy = append(d.RequiredBy, r)
		}

		sort.Strings(d.RequiredBy)
		out = append(out, d)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}

		return out[i].Version < out[j].Version
	})

	return out
}
