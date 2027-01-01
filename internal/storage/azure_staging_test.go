// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package storage

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
)

func gzipBytes(t *testing.T, plain string) []byte {
	t.Helper()

	var buf bytes.Buffer

	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(plain)); err != nil {
		t.Fatal(err)
	}

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes()
}

// A staged blob is read as it is stored, whatever Content-Encoding it has, and
// the promoted blob holds the bytes its sha256 names.
func TestAzureStagingKeepsTheStoredBytes(t *testing.T) {
	t.Parallel()

	for name, cfg := range map[string]StorageConfig{"default client": {}, "guarded client": {SafeDial: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, s := newAzureFixture(t, fakeAzureOptions{})

			client := newStreamingHTTPClient(cfg.dialGuardedTransport())
			if cfg.SafeDial {
				// The guard refuses the loopback address of the fake: keep only
				// the compression setting of its transport.
				guarded, ok := cfg.dialGuardedTransport().(*http.Transport)
				if !ok {
					t.Fatal("not an http.Transport")
				}

				client = &http.Client{Transport: &http.Transport{DisableCompression: guarded.DisableCompression}}
			}

			s.client = client
			stored := gzipBytes(t, "content")
			id := uuid.NewString()

			put, err := s.PresignStagingPut(t.Context(), id, int64(len(stored)), time.Hour)
			if err != nil {
				t.Fatal(err)
			}

			put.Headers["x-ms-blob-content-encoding"] = "gzip"

			if r := f.upload(t, put, stored); r.status != http.StatusCreated {
				t.Fatalf("upload = %d", r.status)
			}

			obj, err := s.StatStaging(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}

			rc, err := s.OpenStaging(t.Context(), id, obj.Version)
			if err != nil {
				t.Fatal(err)
			}

			got, err := io.ReadAll(rc)
			_ = rc.Close()

			if err != nil || !bytes.Equal(got, stored) || obj.Size != int64(len(stored)) {
				t.Fatalf("read %d bytes (%v), want the %d stored ones", len(got), err, len(stored))
			}

			sum := sha256Hex(got)
			if err := s.PromoteStaging(t.Context(), id, sum, obj.Version, nil); err != nil {
				t.Fatal(err)
			}

			if rc, err = s.Get(t.Context(), sum); err != nil {
				t.Fatal(err)
			}

			blob, err := io.ReadAll(rc)
			_ = rc.Close()

			if err != nil || sha256Hex(blob) != sum {
				t.Errorf("the promoted blob has %d bytes with another sha256 (%v)", len(blob), err)
			}
		})
	}
}
