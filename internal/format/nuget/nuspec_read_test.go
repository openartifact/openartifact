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

	store := &meteredStore{FilesystemStore: fs}
	h := NewHTTPHandler(nil, nil, store, "")

	w := httptest.NewRecorder()
	h.serveNuspec(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/demo.nuspec", nil), "demo",
		&models.NuGetPackage{BlobKey: key, PackageSize: int64(buf.Len())})

	if w.Code != http.StatusOK || w.Body.String() != "<package/>" {
		t.Fatalf("status %d, body %q", w.Code, w.Body.String())
	}

	if store.read > 256<<10 {
		t.Fatalf("read %d of %d bytes", store.read, buf.Len())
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
