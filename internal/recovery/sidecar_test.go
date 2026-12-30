// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package recovery

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/crypto"
	formatstorage "github.com/openartifact/openartifact/internal/format/storage"
)

const (
	testID  = "6f1f4a9e-9d0b-4f55-8f8e-0c2f0a6d3b11"
	testRow = `{"id":"` + testID + `","path":"a/b.txt"}`
)

func fileTable(t *testing.T) *Table {
	t.Helper()

	tbl, ok := NewRegistry().Lookup("package_files")
	if !ok {
		t.Fatal("package_files is not journaled")
	}

	return tbl
}

func sha(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

func TestSidecarRoundTrip(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 600, time.UTC)

	data, id, err := EncodeSidecar(fileTable(t), testID, 68, at, []byte(testRow))
	if err != nil {
		t.Fatal(err)
	}

	if id != sha(data) || !LooksLikeSidecar(data) || !strings.HasPrefix(string(data), `{"openartifact_sidecar":2,`) {
		t.Fatalf("encoded sidecar = %s (id %s)", data, id)
	}

	sc, tbl, err := NewRegistry().DecodeSidecar(id, data)
	if err != nil {
		t.Fatal(err)
	}

	if tbl.Name != "package_files" || sc.Key != testID || !sc.WrittenAt.Equal(at) || sc.Schema != 68 || string(sc.Row) != testRow {
		t.Fatalf("decoded = %+v table %s", sc, tbl.Name)
	}
}

func TestDecodeSidecarRejects(t *testing.T) {
	good, goodID, err := EncodeSidecar(fileTable(t), testID, 68, time.Now(), []byte(testRow))
	if err != nil {
		t.Fatal(err)
	}

	mk := func(doc string) ([]byte, string) { return []byte(doc), sha([]byte(doc)) }

	tests := []struct {
		name string
		data []byte
		id   string
		want error
	}{
		{"wrong id", good, strings.Repeat("0", 64), ErrSidecarDigest},
		{"truncated", good[:len(good)-3], sha(good[:len(good)-3]), ErrSidecarFormat},
		{"not a sidecar", []byte(`{"hello":1}`), sha([]byte(`{"hello":1}`)), ErrSidecarFormat},
		{"oversize", make([]byte, MaxSidecarBytes+1), goodID, ErrSidecarTooLarge},
	}

	for name, doc := range map[string]struct {
		doc  string
		want error
	}{
		"future version": {`{"openartifact_sidecar":3,"table":"package_files","key":"` + testID + `","row":` + testRow + `}`, ErrSidecarVersion},
		"zero version":   {`{"openartifact_sidecar":0,"table":"package_files","key":"` + testID + `","row":` + testRow + `}`, ErrSidecarVersion},
		"legacy version": {`{"openartifact_sidecar":1,"table":"raw_artifacts","key":"` + testID + `","row":` + testRow + `}`, ErrSidecarLegacy},
		"unknown table":  {`{"openartifact_sidecar":2,"table":"users","key":"` + testID + `","row":` + testRow + `}`, ErrSidecarTable},
		"key mismatch":   {`{"openartifact_sidecar":2,"table":"package_files","key":"` + strings.Replace(testID, "6f", "7f", 1) + `","row":` + testRow + `}`, ErrSidecarKey},
		"bad key shape":  {`{"openartifact_sidecar":2,"table":"package_files","key":"not-a-uuid","row":{"id":"not-a-uuid"}}`, ErrSidecarKey},
		"row not object": {`{"openartifact_sidecar":2,"table":"package_files","key":"` + testID + `","row":[1]}`, ErrSidecarRow},
		"null key column": {
			`{"openartifact_sidecar":2,"table":"docker_blob_images","key":"[\"` + testID + `\",\"\",\"sha256:abc\"]",` +
				`"row":{"repository_id":"` + testID + `","image":null,"digest":"sha256:abc"}}`,
			ErrSidecarKey,
		},
	} {
		d, id := mk(doc.doc)
		tests = append(tests, struct {
			name string
			data []byte
			id   string
			want error
		}{name, d, id, doc.want})
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := NewRegistry().DecodeSidecar(tc.id, tc.data); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestSidecarMetadataMarker(t *testing.T) {
	tests := []struct {
		name string
		meta map[string]string
		want bool
	}{
		{"as written", SidecarMetadata("package_files", "x"), true},
		{"s3 lower-cased", map[string]string{"oakind": "sidecar"}, true},
		{"azure canonicalised", map[string]string{"Oakind": "sidecar"}, true},
		{"other kind", map[string]string{"oakind": "blob"}, false},
		{"none", nil, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsSidecarMeta(tc.meta); got != tc.want {
				t.Fatalf("IsSidecarMeta(%v) = %v", tc.meta, got)
			}
		})
	}
}

func TestSplitKey(t *testing.T) {
	composite, ok := NewRegistry().Lookup("docker_manifest_refs")
	if !ok {
		t.Fatal("docker_manifest_refs missing")
	}

	blobImages, ok := NewRegistry().Lookup("docker_blob_images")
	if !ok {
		t.Fatal("docker_blob_images missing")
	}

	tests := []struct {
		name  string
		table *Table
		key   string
		ok    bool
	}{
		{"uuid", fileTable(t), testID, true},
		{"upper-case uuid", fileTable(t), strings.ToUpper(testID), false},
		{"uuid with suffix", fileTable(t), testID + "x", false},
		{"composite", composite, `["` + testID + `","manifest","sha256:abc"]`, true},
		{"composite wrong arity", composite, `["` + testID + `"]`, false},
		{"composite bad uuid", composite, `["zz","manifest","sha256:abc"]`, false},
		{"indexed marker", composite, `["` + testID + `","indexed",""]`, true},
		{"empty kind", composite, `["` + testID + `","","sha256:abc"]`, false},
		{"empty blob ref digest", composite, `["` + testID + `","blob",""]`, false},
		{"empty manifest ref digest", composite, `["` + testID + `","manifest",""]`, false},
		{"null digest", composite, `["` + testID + `","indexed",null]`, false},
		{"default image", blobImages, `["` + testID + `","","sha256:abc"]`, true},
		{"empty blob digest", blobImages, `["` + testID + `","app",""]`, false},
		{"empty uuid", fileTable(t), "", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := tc.table.SplitKey(tc.key); ok != tc.ok {
				t.Fatalf("SplitKey(%q) ok = %v", tc.key, ok)
			}
		})
	}
}

func TestRegistryShape(t *testing.T) {
	pacman := descriptors{"pacman": {SideTables: []formatstorage.SideTable{{Name: "pacman_files"}}}}
	seen := map[string]bool{}

	for _, tbl := range newRegistry(pacman).Tables() {
		if seen[tbl.Name] {
			t.Errorf("table %s listed twice", tbl.Name)
		}

		seen[tbl.Name] = true

		if _, dup := NotJournaled[tbl.Name]; dup {
			t.Errorf("table %s is both journaled and exempt", tbl.Name)
		}

		if len(tbl.Key) == 0 {
			t.Errorf("table %s has no key", tbl.Name)
		}
	}

	for name, why := range NotJournaled {
		if why == "" {
			t.Errorf("exempt table %s has no reason", name)
		}
	}
}

// TestRegistryFollowsDescriptors: side tables come from the registered storage
// descriptors, right after their parent package_files and before the docker
// tables, once each, with the excluded columns of the descriptor.
func TestRegistryFollowsDescriptors(t *testing.T) {
	bare := newRegistry(nil)
	if _, ok := bare.Lookup("rpm_files"); ok {
		t.Fatal("rpm_files is journaled without a registered format")
	}

	reg := newRegistry(descriptors{
		"rpm": {SideTables: []formatstorage.SideTable{
			{Name: "rpm_files", Exclude: []string{"rpm_extra"}},
			{Name: "package_files"}, // a core table: ignored
		}},
		"rpm2": {SideTables: []formatstorage.SideTable{{Name: "rpm_files"}}}, // shared: once
	})
	names := reg.Names()

	if reg.Len() != bare.Len()+1 {
		t.Fatalf("registry has %d tables, want %d: %v", reg.Len(), bare.Len()+1, names)
	}

	rpm, ok := reg.Lookup("rpm_files")
	if !ok || !slices.Equal(rpm.Exclude, []string{"rpm_extra"}) || len(rpm.Key) != 1 || rpm.Key[0].Name != "id" {
		t.Fatalf("rpm_files entry = %+v", rpm)
	}

	if !slices.Equal(names[slices.Index(names, "package_files"):][:3], []string{"package_files", "package_tags", "rpm_files"}) ||
		slices.Index(names, "rpm_files") > slices.Index(names, "docker_blobs") {
		t.Fatalf("side table is not between package_tags and the docker tables: %v", names)
	}

	if files, _ := reg.Lookup(
		"package_files",
	); files == nil ||
		!slices.Equal(files.Exclude, []string{"download_count", "last_downloaded_at", "arrived_at"}) ||
		!slices.Equal(files.BlobRefs, []string{"blob_id"}) {
		t.Fatalf("package_files entry = %+v", files)
	}
}

// TestRegistryRejectsOddIdentifiers: a descriptor names SQL identifiers, and a
// name that is not a plain one never reaches a statement.
func TestRegistryRejectsOddIdentifiers(t *testing.T) {
	for name, st := range map[string]formatstorage.SideTable{
		"table":          {Name: "x; DROP TABLE blobs"},
		"excluded field": {Name: "x_files", Exclude: []string{`a"b`}},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("NewRegistry accepted a descriptor with a non-identifier name")
				}
			}()

			newRegistry(descriptors{"bad": {SideTables: []formatstorage.SideTable{st}}})
		})
	}
}

func TestReportExitCode(t *testing.T) {
	tests := []struct {
		name string
		rep  *Report
		want int
	}{
		{"clean", &Report{}, ExitOK},
		{"unrecoverable only", &Report{UnrecoverableCount: 2, MissingBlobCount: 2}, ExitIncomplete},
		{"failure", &Report{FailureCount: 1}, ExitFailed},
		{"invalid sidecar", &Report{SidecarsInvalid: 1}, ExitFailed},
		{"failure wins", &Report{FailureCount: 1, UnrecoverableCount: 1}, ExitFailed},
		{"unsupported sidecars are not errors", &Report{SidecarsUnsupported: 5}, ExitOK},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.rep.ExitCode(); got != tc.want {
				t.Fatalf("ExitCode = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestIDSet(t *testing.T) {
	a, b, c := strings.Repeat("0a", 32), strings.Repeat("5b", 32), strings.Repeat("ff", 32)

	// Listed out of order: finish sorts.
	s := idSet{sorted: true}
	for _, id := range []string{b, a, c, "not-hex"} {
		s.add(id)
	}

	s.finish()

	if s.len() != 3 || !s.has(a) || !s.has(b) || !s.has(c) || s.has(strings.Repeat("11", 32)) || s.has("zz") {
		t.Fatalf("idSet wrong: len=%d", s.len())
	}
}

func TestSidecarAuthentic(t *testing.T) {
	t.Cleanup(func() { _ = crypto.Init("") })

	tbl, ok := NewRegistry().Lookup("repositories")
	if !ok {
		t.Fatal("repositories is not journaled")
	}

	const key = "33333333-3333-4333-8333-333333333333"

	encode := func(secret string) (string, []byte) {
		if err := crypto.Init(secret); err != nil {
			t.Fatal(err)
		}

		data, id, err := EncodeSidecar(tbl, key, 1, time.Now(), []byte(`{"id":"`+key+`","name":"libs"}`))
		if err != nil {
			t.Fatal(err)
		}

		return id, data
	}

	_, unsigned := encode("")
	_, other := encode("another-secret-key-value")
	id, signed := encode("the-server-secret-key")

	if !SidecarAuthentic(signed) {
		t.Fatal("own sidecar refused")
	}

	if _, _, err := NewRegistry().DecodeSidecar(id, signed); err != nil {
		t.Fatalf("decode a signed sidecar: %v", err)
	}

	for _, tt := range []struct {
		name string
		data []byte
	}{
		{"unsigned", unsigned},
		{"other key", other},
		{"edited", bytes.Replace(signed, []byte("libs"), []byte("evil"), 1)},
		{"empty", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if SidecarAuthentic(tt.data) {
				t.Error("accepted")
			}
		})
	}
}
