// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package manifest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/ulikunitz/xz"

	"github.com/openartifact/openartifact/internal/apktest"
)

func xzBytes(t *testing.T, data []byte) []byte {
	t.Helper()

	var b bytes.Buffer

	w, err := xz.NewWriter(&b)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	return b.Bytes()
}

func TestList(t *testing.T) {
	files := []file{{"./pkg/a.txt", "abc"}, {"pkg/sub/b.txt", "de"}}
	both := []string{"pkg/a.txt 3", "pkg/sub/b.txt 2"}

	rpmFile, err := os.ReadFile("../../../testdata/rpm/hello.rpm")
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name string
		data []byte
		want []string
	}{
		{"tar", tarBytes(t, files), both},
		{"tar.gz", tarGz(t, files), both},
		{"tar.xz", xzBytes(t, tarBytes(t, files)), both},
		{"tar.zst", zstdBytes(t, tarBytes(t, files)), both},
		{"zip", zipBytes(t, []file{{"pkg/a.txt", "abc"}, {"pkg/sub/b.txt", "de"}}), both},
		{"gem", tarBytes(t, []file{{"metadata.gz", "m"}, {"data.tar.gz", string(tarGz(t, files))}}), append([]string{"metadata.gz 1"}, both...)},
		{"conda", zipBytes(t, []file{{"metadata.json", "{}"}, {"pkg-x.tar.zst", string(zstdBytes(t, tarBytes(t, files)))}}), append([]string{"metadata.json 2"}, both...)},
		{"a data.tar.gz outside a gem", tarBytes(t, []file{{"data.tar.gz", "x"}}), []string{"data.tar.gz 1"}},
		{"rpm", rpmFile, []string{"/usr/share/hello/hello.txt 3"}},
		{"deb", debBytes(t, "Package: x\nVersion: 1\nArchitecture: all\n"), []string{"usr/bin/x 3"}},
		{"apk", apktest.Build(t, apktest.Options{Name: "x", Files: map[string]string{"usr/bin/x": "bin"}}), []string{".PKGINFO 217", "usr/bin/x 3"}},
		{"an empty package", tarGz(t, nil), nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := List(t.Context(), memSource("raw", "any.name", tt.data))
			if err != nil || got.Truncated {
				t.Fatalf("List = %+v, %v", got, err)
			}

			if lines := fileLines(got); !slices.Equal(lines, tt.want) {
				t.Errorf("files = %q, want %q", lines, tt.want)
			}
		})
	}
}

func fileLines(l *Listing) []string {
	var out []string
	for _, f := range l.Files {
		out = append(out, fmt.Sprintf("%s %d", f.Path, f.Size))
	}

	return out
}

func TestListRefuses(t *testing.T) {
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	for _, tt := range []struct {
		name string
		ctx  context.Context //nolint:containedctx // a case of the table
		data []byte
		want error
	}{
		{"a text file", t.Context(), []byte("<project/>"), ErrUnsupported},
		{"an empty file", t.Context(), nil, ErrUnsupported},
		{"a compressed file that is no tar", t.Context(), gzipBytes(t, []byte("text")), ErrUnsupported},
		{"a cancelled request", cancelled, tarBytes(t, []file{{"a", "b"}}), context.Canceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := List(tt.ctx, memSource("raw", "x", tt.data)); !errors.Is(err, tt.want) {
				t.Errorf("List = %+v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

// TestListIsBounded: the limit counts over nested archives, and what was read
// before it is still listed.
func TestListIsBounded(t *testing.T) {
	inner := tarBytes(t, []file{{"a", "1"}, {"b", string(make([]byte, 4096))}, {"c", "3"}})
	l := &lister{left: 3000}

	if err := l.stream(bytes.NewReader(gzipBytes(t, inner))); !errors.Is(err, ErrTooLarge) || len(l.Files) != 2 {
		t.Errorf("stream = %v with %d files, want ErrTooLarge after 2", err, len(l.Files))
	}

	many := make([]file, MaxListedFiles+1)
	for i := range many {
		many[i] = file{fmt.Sprintf("f%d", i), ""}
	}

	got, err := List(t.Context(), memSource("raw", "x", zipBytes(t, many)))
	if err != nil || !got.Truncated || len(got.Files) != MaxListedFiles {
		t.Errorf("List of too many files = %v, %v", got != nil && got.Truncated, err)
	}
}
