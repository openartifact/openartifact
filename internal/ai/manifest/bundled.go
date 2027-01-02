// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package manifest

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/openartifact/openartifact/internal/limitio"
)

const (
	// MaxBundled bounds the dependencies Bundled returns.
	MaxBundled = 500
	// maxBundledMeta bounds the metadata read of one dependency.
	maxBundledMeta = 1 << 20
	// maxNestedJar bounds a jar inside a package, which is read into memory.
	maxNestedJar = 64 << 20
	// maxJarDepth is how deep jars are opened: a jar in a war in an ear.
	maxJarDepth = 3
)

// BundledDep is a dependency whose files are inside a package.
type BundledDep struct {
	// Format is the package format of the dependency: npm, pypi or maven.
	Format string
	// Name is its name as that format writes it ("@scope/name", "group:artifact").
	Name    string
	Version string
	// Paths are the directories or jars that hold it.
	Paths []string
}

// BundledDeps are the dependencies inside a package.
type BundledDeps struct {
	Deps []BundledDep
	// Truncated says that the package was not read to its end, or holds more.
	Truncated bool
}

// errDistroPackage stops the reading of a package of a Linux distribution.
var errDistroPackage = errors.New("manifest: a distribution package")

// Bundled finds the dependencies a package carries inside it: npm modules below
// node_modules, Python distributions below another package, and the Maven
// artifacts in a jar, war or ear. Each is told by its own metadata, never by a
// file name. ErrUnsupported when the package is no archive, or one of a Linux
// distribution: those fix vulnerabilities without changing the version, so a
// look-up by version would be wrong.
func Bundled(ctx context.Context, src Source) (*BundledDeps, error) {
	found := &bundledFinder{index: map[string]int{}}
	l := &lister{left: maxListBytes}
	l.visit = func(name string, r io.Reader) error { return found.visit(l, strings.TrimPrefix(name, "./"), r, "", 0) }

	err := l.list(ctx, src)
	if errors.Is(err, errDistroPackage) {
		return nil, ErrUnsupported
	}

	if err != nil {
		return nil, err
	}

	found.Truncated = found.Truncated || l.Truncated

	return &found.BundledDeps, nil
}

// wantsBundled reports whether the content of a file can name a dependency.
func wantsBundled(name string) bool {
	switch path.Base(name) {
	case "package.json", "METADATA", "PKG-INFO", "pom.properties", ".PKGINFO":
		return true
	}

	return isJar(name)
}

func isJar(name string) bool {
	return hasSuffixFold(name, ".jar") || hasSuffixFold(name, ".war")
}

type bundledFinder struct {
	BundledDeps

	index map[string]int
}

func (b *bundledFinder) add(format, name, version, where string) {
	name, version = strings.TrimSpace(name), strings.TrimSpace(version)
	if name == "" || version == "" || strings.ContainsAny(name+version, " \t\r\n$@{}") && format != "npm" {
		return
	}

	key := format + " " + name + " " + version

	i, ok := b.index[key]
	if !ok {
		if len(b.Deps) >= MaxBundled {
			b.Truncated = true
			return
		}

		i = len(b.Deps)
		b.index[key] = i
		b.Deps = append(b.Deps, BundledDep{Format: format, Name: name, Version: version})
	}

	if d := &b.Deps[i]; !slices.Contains(d.Paths, where) && len(d.Paths) < 10 {
		d.Paths = append(d.Paths, where)
	}
}

// visit reads one file of the package, or of the jar at path jar inside it.
func (b *bundledFinder) visit(l *lister, name string, r io.Reader, jar string, depth int) error {
	if name == ".PKGINFO" && jar == "" {
		return errDistroPackage
	}

	dir := path.Dir(name)
	where := dir

	if jar != "" {
		where = jar
	}

	switch base := path.Base(name); {
	case base == "package.json" && isNodeModule(dir):
		var m struct{ Name, Version string }

		if json.Unmarshal(readMeta(r), &m) == nil {
			b.add("npm", m.Name, m.Version, where)
		}
	case base == "METADATA" && strings.HasSuffix(dir, ".dist-info") && strings.Contains(dir, "/"),
		base == "PKG-INFO" && strings.HasSuffix(dir, ".egg-info") && strings.Count(dir, "/") > 1:
		h := headers(readMeta(r), ":")
		b.add("pypi", h["Name"], h["Version"], where)
	case base == "pom.properties" && strings.Contains("/"+name, "/META-INF/maven/"):
		if h := headers(readMeta(r), "="); h["groupId"] != "" && h["artifactId"] != "" {
			b.add("maven", h["groupId"]+":"+h["artifactId"], h["version"], where)
		}
	case isJar(name):
		if depth >= maxJarDepth {
			b.Truncated = true
			return nil
		}

		return b.openJar(l, name, r, jar, depth)
	}

	return nil
}

// openJar reads a jar inside the package. One that is damaged or too large is
// passed over, and the result marked as incomplete.
func (b *bundledFinder) openJar(l *lister, name string, r io.Reader, outer string, depth int) error {
	data, err := limitio.ReadAll(r, maxNestedJar, errJarTooLarge)
	if errors.Is(err, errJarTooLarge) {
		b.Truncated = true
		return nil
	}

	if err != nil {
		return err //nolint:wrapcheck // names the limit or the read that failed
	}

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		b.Truncated = true
		return nil //nolint:nilerr // see above
	}

	where := name
	if outer != "" {
		where = outer // the file the package lists
	}

	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !wantsBundled(f.Name) {
			continue
		}

		rc, err := f.Open()
		if err != nil {
			b.Truncated = true
			continue
		}

		err = b.visit(l, f.Name, bounded{l: l, r: rc}, where, depth+1)
		_ = rc.Close()

		if err != nil {
			return err
		}
	}

	return nil
}

var errJarTooLarge = errors.New("manifest: nested jar too large")

// isNodeModule reports whether dir is the directory of a module:
// node_modules/name or node_modules/@scope/name.
func isNodeModule(dir string) bool {
	parent, name := path.Split(dir)
	parent = strings.TrimSuffix(parent, "/")

	if scope := path.Base(parent); strings.HasPrefix(scope, "@") {
		parent = path.Dir(parent)
	}

	return name != "" && !strings.HasPrefix(name, "@") && path.Base(parent) == "node_modules"
}

// readMeta reads a metadata file; what is over the limit is left out.
func readMeta(r io.Reader) []byte {
	data, _ := io.ReadAll(io.LimitReader(r, maxBundledMeta)) // a cut document names nothing

	return data
}

// headers reads the "key<sep>value" lines up to the first empty one.
func headers(data []byte, sep string) map[string]string {
	out := map[string]string{}

	for line := range strings.Lines(string(data)) {
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}

		if k, v, ok := strings.Cut(line, sep); ok && !strings.HasPrefix(line, "#") {
			if _, seen := out[k]; !seen {
				out[k] = strings.TrimSpace(v)
			}
		}
	}

	return out
}
