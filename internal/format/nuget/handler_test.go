// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package nuget

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/base"
	"github.com/openartifact/openartifact/internal/storage"
)

const sampleNuspec = `<?xml version="1.0" encoding="utf-8"?>
<package>
  <metadata>
    <id>Newtonsoft.Json</id>
    <version>13.0.3</version>
    <title>Json.NET</title>
    <authors>James Newton-King</authors>
    <description>Json.NET is a popular high-performance JSON framework for .NET</description>
  </metadata>
</package>`

func createNupkg(t *testing.T, nuspecName, nuspecContent string) []byte {
	t.Helper()

	var buf bytes.Buffer

	zw := zip.NewWriter(&buf)

	w, err := zw.Create(nuspecName)
	if err != nil {
		t.Fatalf("zip create: %v", err)
	}

	_, _ = w.Write([]byte(nuspecContent))
	_ = zw.Close()

	return buf.Bytes()
}

func TestNuGetHandler_Parse(t *testing.T) {
	h := NewNuGetHandler()
	ctx := context.Background()

	data := createNupkg(t, "Newtonsoft.Json.nuspec", sampleNuspec)

	result, err := h.Parse(ctx, bytes.NewReader(data))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if result["id"] != "Newtonsoft.Json" {
		t.Errorf("id = %v, want Newtonsoft.Json", result["id"])
	}

	if result["version"] != "13.0.3" {
		t.Errorf("version = %v, want 13.0.3", result["version"])
	}

	if result["authors"] != "James Newton-King" {
		t.Errorf("authors = %v, want James Newton-King", result["authors"])
	}
}

const sampleNuspecWithDeps = `<?xml version="1.0" encoding="utf-8"?>
<package>
  <metadata>
    <id>Example.Pkg</id>
    <version>1.0.0</version>
    <dependencies>
      <dependency id="Legacy.Dep" version="1.0.0" />
      <group targetFramework="net6.0">
        <dependency id="Newtonsoft.Json" version="12.0.3" />
        <dependency id="Serilog" version="[2.10.0, 3.0.0)" />
      </group>
      <group targetFramework="netstandard2.0">
        <dependency id="Newtonsoft.Json" version="12.0.3" />
      </group>
    </dependencies>
  </metadata>
</package>`

func TestNuspecDependencies_DependencyGroups(t *testing.T) {
	data := createNupkg(t, "Example.Pkg.nuspec", sampleNuspecWithDeps)

	nuspec, err := parseNuspec(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("parseNuspec: %v", err)
	}

	groups := nuspec.Metadata.Dependencies.DependencyGroups()
	if len(groups) != 3 {
		t.Fatalf("len(groups) = %d, want 3 (ungrouped + 2 TFM groups)", len(groups))
	}

	// The ungrouped (legacy) dependency forms a group with no
	// targetFramework key at all.
	ungrouped := groups[0]
	if _, hasTFM := ungrouped["targetFramework"]; hasTFM {
		t.Errorf("ungrouped entry has targetFramework = %v, want absent", ungrouped["targetFramework"])
	}

	ungroupedDeps, ok := ungrouped["dependencies"].([]map[string]any)
	if !ok || len(ungroupedDeps) != 1 || ungroupedDeps[0]["id"] != "Legacy.Dep" || ungroupedDeps[0]["range"] != "1.0.0" {
		t.Errorf("ungrouped dependencies = %#v, want [{id: Legacy.Dep, range: 1.0.0}]", ungrouped["dependencies"])
	}

	net6 := groups[1]
	if net6["targetFramework"] != "net6.0" {
		t.Errorf("groups[1] targetFramework = %v, want net6.0", net6["targetFramework"])
	}

	net6Deps, ok := net6["dependencies"].([]map[string]any)
	if !ok || len(net6Deps) != 2 {
		t.Fatalf("net6.0 dependencies = %#v, want 2 entries", net6["dependencies"])
	}

	if net6Deps[0]["id"] != "Newtonsoft.Json" || net6Deps[0]["range"] != "12.0.3" {
		t.Errorf("net6.0 dependency[0] = %#v, want {id: Newtonsoft.Json, range: 12.0.3}", net6Deps[0])
	}

	if net6Deps[1]["id"] != "Serilog" || net6Deps[1]["range"] != "[2.10.0, 3.0.0)" {
		t.Errorf("net6.0 dependency[1] = %#v, want {id: Serilog, range: [2.10.0, 3.0.0)}", net6Deps[1])
	}

	netstd := groups[2]
	if netstd["targetFramework"] != "netstandard2.0" {
		t.Errorf("groups[2] targetFramework = %v, want netstandard2.0", netstd["targetFramework"])
	}
}

func TestNuspecDependencies_DependencyGroupsEmpty(t *testing.T) {
	data := createNupkg(t, "Newtonsoft.Json.nuspec", sampleNuspec)

	nuspec, err := parseNuspec(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("parseNuspec: %v", err)
	}

	if groups := nuspec.Metadata.Dependencies.DependencyGroups(); len(groups) != 0 {
		t.Errorf("groups = %#v, want none for a nuspec with no <dependencies>", groups)
	}
}

func TestNuGetHandler_Parse_RequireLicenseAcceptance(t *testing.T) {
	cases := []struct {
		name, element string
		want          bool
	}{
		{"true", "<requireLicenseAcceptance>true</requireLicenseAcceptance>", true},
		{"mixed case padded", "<requireLicenseAcceptance> True </requireLicenseAcceptance>", true},
		{"false", "<requireLicenseAcceptance>false</requireLicenseAcceptance>", false},
		{"absent", "", false},
		{"junk", "<requireLicenseAcceptance>maybe</requireLicenseAcceptance>", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nuspec := `<package><metadata><id>A</id><version>1.0.0</version>` + tc.element + `</metadata></package>`
			data := createNupkg(t, "A.nuspec", nuspec)

			result, err := NewNuGetHandler().Parse(context.Background(), bytes.NewReader(data))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}

			got, ok := result["requireLicenseAcceptance"].(bool)
			if !ok || got != tc.want {
				t.Errorf("requireLicenseAcceptance = %v, want bool %v", result["requireLicenseAcceptance"], tc.want)
			}
		})
	}
}

// meteredStore counts the bytes read from the blobs it opens.
type meteredStore struct {
	*storage.FilesystemStore

	read int64
}

func (s *meteredStore) Get(ctx context.Context, id string) (io.ReadCloser, error) {
	rc, err := s.FilesystemStore.Get(ctx, id)

	return s.count(rc), err
}

func (s *meteredStore) GetFrom(ctx context.Context, id string, offset int64) (io.ReadCloser, error) {
	rc, err := s.FilesystemStore.GetFrom(ctx, id, offset)

	return s.count(rc), err
}

func (s *meteredStore) count(rc io.ReadCloser) io.ReadCloser {
	if rc == nil {
		return nil
	}

	return struct {
		io.Reader
		io.Closer
	}{readerFunc(func(p []byte) (int, error) {
		n, err := rc.Read(p)
		s.read += int64(n)

		return n, err
	}), rc}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// TestStoredNuspecReadsOnlyWhatItNeeds: the nuspec of a large stored package is
// extracted from its directory and entry, not from the whole package.
func TestStoredNuspecReadsOnlyWhatItNeeds(t *testing.T) {
	asset := make([]byte, 16<<20)
	_, _ = rand.Read(asset)

	var buf bytes.Buffer

	zw := zip.NewWriter(&buf)

	for name, body := range map[string][]byte{"lib/asset.bin": asset, "demo.nuspec": []byte("<package/>")} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}

		_, _ = w.Write(body)
	}

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	fs, err := storage.NewFilesystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256(buf.Bytes())

	key, err := fs.Put(t.Context(), bytes.NewReader(buf.Bytes()), map[string]string{"sha256": hex.EncodeToString(sum[:])})
	if err != nil {
		t.Fatal(err)
	}

	metered := &meteredStore{FilesystemStore: fs}

	for _, tc := range []struct {
		name  string
		store storage.BlobStore
		most  int64
	}{
		{name: "ranged reads", store: metered, most: 256 << 10},
		// Without ranges: at most one skipped prefix, then one whole copy.
		{name: "ranges ignored", store: struct{ storage.BlobStore }{metered}, most: 2*int64(buf.Len()) + 256<<10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			metered.read = 0
			h := NewHTTPHandler(nil, nil, tc.store, "")

			w := httptest.NewRecorder()
			h.serveNuspec(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/demo.nuspec", nil), "demo",
				&models.NuGetPackage{BlobKey: key, PackageSize: int64(buf.Len())})

			if w.Code != http.StatusOK || w.Body.String() != "<package/>" {
				t.Fatalf("status %d, body %q", w.Code, w.Body.String())
			}

			if metered.read > tc.most {
				t.Fatalf("read %d of %d bytes", metered.read, buf.Len())
			}
		})
	}
}

// TestReadNuspecBoundsDirectory: a package whose directory is larger than any
// real one is refused before the directory is loaded.
func TestReadNuspecBoundsDirectory(t *testing.T) {
	var buf bytes.Buffer

	zw := zip.NewWriter(&buf)
	name := string(bytes.Repeat([]byte("a"), 1000))

	for i := range maxNuspecReadBytes/1000 + 100 {
		if _, err := zw.CreateRaw(&zip.FileHeader{Name: name + strconv.Itoa(i)}); err != nil {
			t.Fatal(err)
		}
	}

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := readNuspec(bytes.NewReader(buf.Bytes())); !errors.Is(err, base.ErrContentTooLarge) {
		t.Fatalf("err = %v, want ErrContentTooLarge", err)
	}
}
