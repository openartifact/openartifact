// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package homebrew holds the grammar of a Homebrew mirror: the paths brew asks
// for, the checks of the documents they name, and the release a bottle states.
package homebrew

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/openartifact/openartifact/internal/lazyre"
)

// maxBottleHead bounds what is decompressed to reach the first entry of a bottle.
// archive/tar limits one extension header to 1 MiB, but not how many precede an
// entry; an ordinary bottle needs a few KiB.
const maxBottleHead = 4 << 20

// ErrDocument marks a document that is not what its path says.
var ErrDocument = errors.New("invalid homebrew document")

// Kind is what a path names.
type Kind int

const (
	// KindAPI is a JSON document of the package index (api/...).
	KindAPI Kind = iota
	// KindManifest is the OCI manifest or index that describes bottles.
	KindManifest
	// KindBlob is a bottle, addressed by its sha256.
	KindBlob
)

// Path is a parsed repository path.
type Path struct {
	Kind Kind
	// Image is the image of a manifest or bottle below its tap: "openssl/3".
	Image string
	// SHA256 is the hex digest the file must have, "" when the path names none
	// (an API document, a manifest by tag).
	SHA256 string
}

var (
	apiRE = lazyre.New(`^api/(?:[A-Za-z0-9_-]+/){0,3}[A-Za-z0-9][A-Za-z0-9@+._-]*\.json$`)
	ociRE = lazyre.New(`^v2/homebrew/[a-z0-9-]+/((?:[a-z0-9][a-z0-9._-]*/)*[a-z0-9][a-z0-9._-]*)/` +
		`(?:(manifests|blobs)/sha256:([0-9a-f]{64})|manifests/[A-Za-z0-9_][A-Za-z0-9._-]{0,127})$`)
)

// ParsePath parses a path below the repository root: "api/<document>.json" as on
// formulae.brew.sh, and "v2/homebrew/<tap>/<image>/{manifests,blobs}/<ref>" as on
// ghcr.io. Packages of other ghcr.io owners are not part of a Homebrew mirror.
func ParsePath(rel string) (Path, bool) {
	rel = strings.TrimPrefix(rel, "/")

	if apiRE().MatchString(rel) {
		return Path{Kind: KindAPI}, true
	}

	m := ociRE().FindStringSubmatch(rel)
	if m == nil {
		return Path{}, false
	}

	p := Path{Kind: KindManifest, Image: m[1], SHA256: m[3]}
	if m[2] == "blobs" {
		p.Kind = KindBlob
	}

	return p, true
}

// IsSigned reports whether path names an API document in a signed envelope.
func IsSigned(path string) bool { return strings.HasSuffix(path, ".jws.json") }

// VerifyAPI checks that body is an API document: JSON, and for a signed one the
// envelope with a payload and a signature. brew itself checks the signature,
// against the key it ships with.
func VerifyAPI(body []byte, signed bool) error {
	if !signed {
		if !json.Valid(body) {
			return fmt.Errorf("%w: not JSON", ErrDocument)
		}

		return nil
	}

	var doc struct {
		Payload    json.RawMessage   `json:"payload"`
		Signatures []json.RawMessage `json:"signatures"`
	}

	if err := json.Unmarshal(body, &doc); err != nil {
		return fmt.Errorf("%w: %w", ErrDocument, err)
	}

	if len(doc.Payload) == 0 || len(doc.Signatures) == 0 {
		return fmt.Errorf("%w: no signed payload", ErrDocument)
	}

	return nil
}

// VerifyManifest checks that body is an OCI manifest or index.
func VerifyManifest(body []byte) error {
	var doc struct {
		SchemaVersion int `json:"schemaVersion"` //nolint:tagliatelle // OCI manifest field name
	}

	if err := json.Unmarshal(body, &doc); err != nil {
		return fmt.Errorf("%w: %w", ErrDocument, err)
	}

	if doc.SchemaVersion != 2 {
		return fmt.Errorf("%w: not an OCI manifest", ErrDocument)
	}

	return nil
}

// BottleRelease reads the formula and version of a bottle of image from its
// archive, whose entries all lie below "<formula>/<version>/". The path of a
// bottle only has its digest. ok is false for an archive that does not say, or
// that says it is another image's.
func BottleRelease(r io.Reader, image string) (string, string, bool) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return "", "", false
	}

	head, err := tar.NewReader(io.LimitReader(gz, maxBottleHead)).Next()
	if err != nil {
		return "", "", false
	}

	parts := strings.Split(strings.TrimPrefix(head.Name, "./"), "/")
	if len(parts) < 2 || parts[1] == "" || parts[1] == ".." || !strings.EqualFold(imageName(parts[0]), image) {
		return "", "", false
	}

	return parts[0], parts[1], true
}

// imageName is the image name Homebrew gives a formula: "openssl@3" is
// "openssl/3" and "gtk+3" is "gtkx3".
func imageName(formula string) string {
	return strings.NewReplacer("@", "/", "+", "x").Replace(formula)
}
