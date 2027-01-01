// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/openartifact/openartifact/internal/database/models"
)

const suiteText = "Suite: stable\n"

func serialized(t *testing.T, entities ...*openpgp.Entity) []byte {
	t.Helper()

	var out bytes.Buffer

	for _, e := range entities {
		if err := e.Serialize(&out); err != nil {
			t.Fatal(err)
		}
	}

	return out.Bytes()
}

// expiredKey expired a day ago and signed text while it was good.
func expiredKey(t *testing.T) (*openpgp.Entity, []byte) {
	t.Helper()

	made := time.Now().Add(-48 * time.Hour)
	cfg := &packet.Config{Time: func() time.Time { return made }, KeyLifetimeSecs: 24 * 3600}

	e, err := openpgp.NewEntity("old", "", "old@example.org", cfg)
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer

	w, err := clearsign.Encode(&out, e.PrivateKey, cfg)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := w.Write([]byte(suiteText)); err != nil {
		t.Fatal(err)
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	return e, out.Bytes()
}

func detached(t *testing.T, e *openpgp.Entity, text string) []byte {
	t.Helper()

	var out bytes.Buffer
	if err := openpgp.ArmoredDetachSign(&out, e, bytes.NewReader([]byte(text)), nil); err != nil {
		t.Fatal(err)
	}

	return out.Bytes()
}

func TestCheckUpstreamKeys(t *testing.T) {
	good, goodKey, _ := testKey(t, "good")
	other, otherKey, _ := testKey(t, "other")
	old, oldInRelease := expiredKey(t)

	revoked, _, _ := testKey(t, "revoked")
	revokedInRelease := clearSigned(t, revoked, suiteText)

	if err := revoked.RevokeKey(packet.KeyCompromised, "", nil); err != nil {
		t.Fatal(err)
	}

	var both bytes.Buffer

	w, err := clearsign.EncodeMulti(&both, []*packet.PrivateKey{other.PrivateKey, good.PrivateKey}, nil)
	if err != nil {
		t.Fatal(err)
	}

	_, _ = w.Write([]byte(suiteText))

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	inRelease := clearSigned(t, good, suiteText)
	changed := bytes.Replace(inRelease, []byte("Suite: stable"), []byte("Suite: tamper"), 1)

	const stable = "/dists/stable/"

	for _, tc := range []struct {
		name   string
		key    []byte            // nil: 404
		suites map[string][]byte // fetched through the proxy before the check
		want   KeyStatus
		checks int
	}{
		{"signed by the key", goodKey, map[string][]byte{stable + "InRelease": inRelease}, KeyValid, 1},
		{
			"detached signature", goodKey,
			map[string][]byte{stable + "Release": []byte(suiteText), stable + "Release.gpg": detached(t, good, suiteText)},
			KeyValid, 1,
		},
		{"signed by several keys", goodKey, map[string][]byte{stable + "InRelease": both.Bytes()}, KeyValid, 1},
		{"nothing cached", goodKey, nil, KeyUnchecked, 0},
		{"another key", otherKey, map[string][]byte{stable + "InRelease": inRelease}, KeyMismatch, 1},
		{"changed text", goodKey, map[string][]byte{stable + "InRelease": changed}, KeyMismatch, 1},
		{"unsigned", goodKey, map[string][]byte{stable + "InRelease": []byte(suiteText)}, KeyMismatch, 1},
		{
			"one bad suite of two", goodKey,
			map[string][]byte{stable + "InRelease": inRelease, "/dists/test/InRelease": clearSigned(t, other, suiteText)},
			KeyMismatch, 2,
		},
		{"expired", serialized(t, old), map[string][]byte{stable + "InRelease": oldInRelease}, KeyExpired, 1},
		{"expired, nothing cached", serialized(t, old), nil, KeyExpired, 0},
		{"expired beside the one in use", serialized(t, old, good), map[string][]byte{stable + "InRelease": inRelease}, KeyValid, 1},
		{"revoked", serialized(t, revoked), map[string][]byte{stable + "InRelease": revokedInRelease}, KeyRevoked, 1},
		{
			"revoked outranks a mismatch", serialized(t, revoked),
			map[string][]byte{"/dists/a/InRelease": inRelease, stable + "InRelease": revokedInRelease}, KeyRevoked, 2,
		},
		{"revoked, nothing cached", serialized(t, revoked), nil, KeyRevoked, 0},
		{
			"revoked beside the one in use", serialized(t, good, revoked),
			map[string][]byte{stable + "InRelease": inRelease}, KeyRevoked, 1,
		},
		{"revoked after an expired one", serialized(t, old, revoked), nil, KeyRevoked, 0},
		{"web page", []byte("<html>"), nil, KeyNotAKey, 0},
		{"broken armor", []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----\n\n!!"), nil, KeyNotAKey, 0},
		{"missing", nil, nil, KeyNotFound, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string][]byte{}
			if tc.key != nil {
				files["/key"] = tc.key
			}

			maps.Copy(files, tc.suites)

			f := newFixture(t, serveFile(files))
			f.repo.Format, f.repo.UpstreamURL = "deb", f.upstream.URL
			f.repo.UpstreamKeyURLs = []string{f.upstream.URL + "/key"}

			for p := range tc.suites {
				if rw := debGet(f, p[1:]); rw.Code != http.StatusOK {
					t.Fatalf("%s: status %d", p, rw.Code)
				}
			}

			got, err := f.svc.CheckUpstreamKeys(context.Background(), f.repo)
			if err != nil || got.Status != tc.want || len(got.Suites) != tc.checks {
				t.Errorf("check = %+v, %v; want %s with %d suites", got, err, tc.want, tc.checks)
			}
		})
	}
}

func TestCheckUpstreamKeyUnsetAndUnreachable(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	f.repo.Format = "deb"

	if got, err := f.svc.CheckUpstreamKeys(context.Background(), f.repo); err != nil || got.Status != KeyUnset || f.hits.Load() != 0 {
		t.Errorf("unset: %+v, %v, %d requests", got, err, f.hits.Load())
	}

	f.repo.UpstreamKeyURLs = []string{f.upstream.URL + "/key"}

	if got, err := f.svc.CheckUpstreamKeys(context.Background(), f.repo); err != nil || got.Status != KeyUnreachable {
		t.Errorf("down: %+v, %v", got, err)
	}
}

// The details let an administrator compare the key with the vendor's.
func TestCheckUpstreamKeyDescribesTheKeys(t *testing.T) {
	old, _ := expiredKey(t)
	f := newFixture(t, serveFile(map[string][]byte{"/key": serialized(t, old)}))
	f.repo.Format, f.repo.UpstreamKeyURLs = "deb", []string{f.upstream.URL + "/key"}

	got, err := f.svc.CheckUpstreamKeys(context.Background(), f.repo)
	if err != nil || len(got.Files) != 1 || len(got.Files[0].Keys) != 1 {
		t.Fatalf("check = %+v, %v", got, err)
	}

	k := got.Files[0].Keys[0]
	if len(k.Fingerprint) != 40 || k.UserID != "old <old@example.org>" || k.Status != KeyExpired || !k.ExpiresAt.Before(time.Now()) ||
		k.ExpiresAt.IsZero() {
		t.Errorf("key = %+v", k)
	}
}

// Each release has its own keys: the check names the keys that signed a suite
// and the ones the repository lacks, and one bad key file of several counts.
func TestCheckUpstreamKeysOfSeveralReleases(t *testing.T) {
	a, aKey, _ := testKey(t, "bookworm")
	b, bKey, _ := testKey(t, "trixie")
	old, _ := expiredKey(t)

	revoked, _, _ := testKey(t, "revoked")
	if err := revoked.RevokeKey(packet.KeyCompromised, "", nil); err != nil {
		t.Fatal(err)
	}

	f := newFixture(t, serveFile(map[string][]byte{
		"/a": aKey, "/b": bKey, "/old": serialized(t, old), "/revoked": serialized(t, revoked), "/page": []byte("<html>"),
		"/dists/bookworm/InRelease": clearSigned(t, a, suiteText), "/dists/trixie/InRelease": clearSigned(t, b, suiteText),
	}))
	f.repo.Format, f.repo.UpstreamURL = "deb", f.upstream.URL

	for _, suite := range []string{"bookworm", "trixie"} {
		debGet(f, "dists/"+suite+"/InRelease")
	}

	check := func(t *testing.T, files ...string) UpstreamKeyCheck {
		t.Helper()

		f.repo.UpstreamKeyURLs = nil
		for _, name := range files {
			f.repo.UpstreamKeyURLs = append(f.repo.UpstreamKeyURLs, f.upstream.URL+"/"+name)
		}

		got, err := f.svc.CheckUpstreamKeys(context.Background(), f.repo)
		if err != nil || len(got.Files) != len(files) {
			t.Fatalf("check = %+v, %v", got, err)
		}

		return got
	}

	for _, tc := range []struct {
		name  string
		files []string
		want  KeyStatus
	}{
		{"a key for each release", []string{"a", "b"}, KeyValid},
		{"one release without its key", []string{"a"}, KeyMismatch},
		{"an expired key beside the ones in use", []string{"old", "a", "b"}, KeyValid},
		{"one file is a web page", []string{"a", "b", "page"}, KeyNotAKey},
		{"one file is missing", []string{"a", "b", "none"}, KeyNotFound},
		{"revoked outranks a web page", []string{"page", "a", "b", "revoked"}, KeyRevoked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := check(t, tc.files...); got.Status != tc.want {
				t.Errorf("%v: %s, want %s", tc.files, got.Status, tc.want)
			}
		})
	}

	got := check(t, "a").Suites
	if len(got) != 2 || got[0].Status != KeyValid || got[1].Status != KeyMismatch {
		t.Fatalf("suites = %+v", got)
	}

	if want := []string{fingerprint(a.PrimaryKey.Fingerprint)}; !slices.Equal(got[0].SignedBy, want) || got[0].Missing != nil {
		t.Errorf("bookworm = %+v, want signed by %v", got[0], want)
	}

	if want := []string{fingerprint(b.PrimaryKey.Fingerprint)}; !slices.Equal(got[1].Missing, want) || got[1].SignedBy != nil {
		t.Errorf("trixie = %+v, want %v missing", got[1], want)
	}
}

// A limit that leaves suites out must show: the ones not checked may have
// another key.
func TestCheckUpstreamKeysReportsSuitesLeftOut(t *testing.T) {
	good, goodKey, _ := testKey(t, "good")
	other, _, _ := testKey(t, "other")
	signed, foreign := clearSigned(t, good, suiteText), clearSigned(t, other, suiteText)

	for _, tc := range []struct {
		name       string
		good       int // suites signed by the key
		foreign    int // suites after them signed by another
		index      int // cached index files of the first suite
		gpgOnly    int // signature files with no Release, before the suites
		want       KeyStatus
		suites     int
		incomplete bool
	}{
		{"as many suites as the limit", maxKeyCheckSuites, 0, 0, 0, KeyValid, maxKeyCheckSuites, false},
		{"one suite more", maxKeyCheckSuites, 1, 0, 0, KeyIncomplete, maxKeyCheckSuites, true},
		{"a bad suite and more than the limit", 0, maxKeyCheckSuites + 1, 0, 0, KeyMismatch, maxKeyCheckSuites, true},
		{"index files do not count", 1, 1, maxKeyCheckPaths, 0, KeyMismatch, 2, false},
		{"too many signature files", 1, 0, 0, maxKeyCheckPaths, KeyIncomplete, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string][]byte{"/key": goodKey}

			for i := range tc.good + tc.foreign {
				body := signed
				if i >= tc.good {
					body = foreign
				}

				files[fmt.Sprintf("/dists/s%02d/InRelease", i)] = body
			}

			f := newFixture(t, serveFile(files))
			f.repo.Format, f.repo.UpstreamURL = "deb", f.upstream.URL
			f.repo.UpstreamKeyURLs = []string{f.upstream.URL + "/key"}

			for p := range files {
				if p != "/key" {
					debGet(f, p[1:])
				}
			}

			cached := func(key string) {
				if err := f.db.UpsertProxyCacheEntry(context.Background(), &models.ProxyCacheEntry{
					RepositoryID: f.repo.ID, CacheKey: key, StatusCode: http.StatusOK, BlobKey: "x", ExpiresAt: time.Now().Add(time.Hour),
					Upstream: models.ProxyUpstream{URL: f.repo.UpstreamURL},
				}); err != nil {
					t.Fatal(err)
				}
			}

			for i := range tc.index {
				cached(fmt.Sprintf("dists/s00/main/by-hash/%05d", i))
			}

			for i := range tc.gpgOnly {
				cached(fmt.Sprintf("dists/a%05d/Release.gpg", i))
			}

			got, err := f.svc.CheckUpstreamKeys(context.Background(), f.repo)
			if err != nil || got.Status != tc.want || len(got.Suites) != tc.suites || got.Incomplete != tc.incomplete {
				t.Errorf("status %s, %d suites, incomplete %v, error %v; want %s, %d, %v",
					got.Status, len(got.Suites), got.Incomplete, err, tc.want, tc.suites, tc.incomplete)
			}
		})
	}
}
