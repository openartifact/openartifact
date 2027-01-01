// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
)

// testKey is a fresh signing key with its public half, binary and armored.
func testKey(t *testing.T, name string) (*openpgp.Entity, []byte, []byte) {
	t.Helper()

	e, err := openpgp.NewEntity(name, "", name+"@example.org", nil)
	if err != nil {
		t.Fatal(err)
	}

	var bin bytes.Buffer
	if err := e.Serialize(&bin); err != nil {
		t.Fatal(err)
	}

	armored, err := armorPublicKeys(bin.Bytes())
	if err != nil {
		t.Fatal(err)
	}

	return e, bin.Bytes(), armored
}

func clearSigned(t *testing.T, e *openpgp.Entity, text string) []byte {
	t.Helper()

	var out bytes.Buffer

	w, err := clearsign.Encode(&out, e.PrivateKey, nil)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := io.WriteString(w, text); err != nil {
		t.Fatal(err)
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	return out.Bytes()
}

func serveFile(files map[string][]byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.RequestURI()]
		if !ok {
			http.NotFound(w, r)
			return
		}

		_, _ = w.Write(body)
	}
}

func debGet(f *fixture, rel string) *httptest.ResponseRecorder {
	rw := httptest.NewRecorder()
	f.svc.Serve(rw, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/repos/apt/"+rel, nil), f.repo, rel)

	return rw
}

// What a client does: take public.key from the proxy and check the InRelease it
// serves, with nothing but the proxy to talk to. The key is on another host,
// which must not see the upstream's credentials.
func TestDebProxyServesTheKeyThatVerifiesInRelease(t *testing.T) {
	signer, bin, _ := testKey(t, "upstream")

	f := newFixture(t, serveFile(map[string][]byte{"/dists/stable/InRelease": clearSigned(t, signer, "Suite: stable\n")}))
	f.repo.Format, f.repo.UpstreamURL = "deb", f.upstream.URL

	var sentAuth string

	keys := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sentAuth = r.Header.Get("Authorization")
		serveFile(map[string][]byte{"/lookup?op=get": bin})(w, r)
	}))
	defer keys.Close()

	f.repo.UpstreamUsername = "svc"
	f.repo.UpstreamKeyURLs = []string{keys.URL + "/lookup?op=get"}

	rw := debGet(f, "public.key")
	if rw.Code != http.StatusOK || rw.Header().Get("Content-Type") != pgpKeysMediaType {
		t.Fatalf("public.key: %d %q", rw.Code, rw.Header().Get("Content-Type"))
	}

	if sentAuth != "" {
		t.Errorf("the key host got credentials: %q", sentAuth)
	}

	ring, err := openpgp.ReadArmoredKeyRing(rw.Body)
	if err != nil {
		t.Fatalf("served key: %v", err)
	}

	f.repo.UpstreamUsername = ""

	block, _ := clearsign.Decode(debGet(f, "dists/stable/InRelease").Body.Bytes())
	if block == nil {
		t.Fatal("InRelease is not clearsigned")
	}

	if _, err := block.VerifySignature(ring, nil); err != nil {
		t.Errorf("InRelease does not verify with the served key: %v", err)
	}
}

func TestDebProxyPublicKeyFollowsTheSetting(t *testing.T) {
	_, _, own := testKey(t, "own")
	_, _, first := testKey(t, "first")
	_, _, second := testKey(t, "second")

	f := newFixture(t, serveFile(map[string][]byte{"/public.key": own, "/first.asc": first, "/second.asc": second}))
	f.repo.Format, f.repo.UpstreamURL = "deb", f.upstream.URL

	for _, tc := range []struct {
		name string
		urls []string
		want []byte
	}{
		{"unset mirrors the upstream's file", nil, own},
		{"set", []string{f.upstream.URL + "/first.asc"}, first},
		{"changed", []string{f.upstream.URL + "/second.asc"}, second},
		{"cleared", nil, own},
	} {
		// Not parallel: each case starts from the cache the one before it left.
		t.Run(tc.name, func(t *testing.T) {
			f.repo.UpstreamKeyURLs = tc.urls

			if rw := debGet(f, "public.key"); rw.Code != http.StatusOK || !bytes.Equal(rw.Body.Bytes(), tc.want) {
				t.Errorf("status %d, not the expected key", rw.Code)
			}
		})
	}

	hits := f.hits.Load()
	f.repo.UpstreamKeyURLs = []string{f.upstream.URL + "/first.asc"}

	if rw := debGet(f, "public.key"); rw.Code != http.StatusOK || f.hits.Load() != hits {
		t.Errorf("status %d, %d upstream requests for a cached key", rw.Code, f.hits.Load()-hits)
	}
}

// An archive signs each release with keys of its own: one public.key has to
// verify them all.
func TestDebProxyServesTheKeysOfEveryRelease(t *testing.T) {
	old, oldKey, _ := testKey(t, "bookworm")
	current, _, currentKey := testKey(t, "trixie")
	files := map[string][]byte{
		"/12.gpg": oldKey, "/13.asc": currentKey,
		"/dists/bookworm/InRelease": clearSigned(t, old, suiteText),
		"/dists/trixie/InRelease":   clearSigned(t, current, suiteText),
	}

	f := newFixture(t, serveFile(files))
	f.repo.Format, f.repo.UpstreamURL = "deb", f.upstream.URL
	f.repo.UpstreamKeyURLs = []string{f.upstream.URL + "/12.gpg", f.upstream.URL + "/13.asc"}

	rw := debGet(f, "public.key")
	if n := bytes.Count(rw.Body.Bytes(), []byte("-----BEGIN PGP")); n != 1 {
		t.Errorf("%d armored blocks, want 1: gpg --dearmor reads one", n)
	}

	etag := rw.Header().Get("ETag")

	ring, err := openpgp.ReadArmoredKeyRing(rw.Body)
	if err != nil || len(ring) != 2 {
		t.Fatalf("ring of %d keys, %v", len(ring), err)
	}

	for _, suite := range []string{"bookworm", "trixie"} {
		block, _ := clearsign.Decode(debGet(f, "dists/"+suite+"/InRelease").Body.Bytes())
		if _, err := block.VerifySignature(ring, nil); err != nil {
			t.Errorf("%s: %v", suite, err)
		}
	}

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/repos/apt/public.key", nil)
	req.Header.Set("If-None-Match", etag)

	again := httptest.NewRecorder()
	if f.svc.Serve(again, req, f.repo, "public.key"); etag == "" || again.Code != http.StatusNotModified {
		t.Errorf("revalidation with %q: status %d, want 304", etag, again.Code)
	}

	// Half a keyring would break the clients of the other release.
	f.repo.UpstreamKeyURLs = append(f.repo.UpstreamKeyURLs, f.upstream.URL+"/missing.asc")
	if rw := debGet(f, "public.key"); rw.Code != http.StatusNotFound {
		t.Errorf("with a key file missing: status %d, want 404", rw.Code)
	}
}

// The upstream must not be able to plant the key through the mirrored tree.
func TestDebProxyKeyEntryIsNotAMirroredPath(t *testing.T) {
	_, _, armored := testKey(t, "k")
	f := newFixture(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(armored) })
	f.repo.Format, f.repo.UpstreamURL = "deb", f.upstream.URL
	f.repo.UpstreamKeyURLs = []string{f.upstream.URL + "/k.asc"}

	key := f.svc.debKeyDoc(f.repo, f.repo.UpstreamKeyURLs[0]).key
	for _, rel := range []string{key, "/" + key} {
		if rw := debGet(f, rel); rw.Code != http.StatusNotFound && f.db.entry(f.repo.ID, key) != nil {
			t.Errorf("request path %q filled the key entry (status %d)", rel, rw.Code)
		}
	}
}

func TestDebProxyRefusesWhatIsNoPublicKey(t *testing.T) {
	signer, bin, armored := testKey(t, "k")

	var secret bytes.Buffer
	if err := signer.SerializePrivate(&secret, nil); err != nil {
		t.Fatal(err)
	}

	for name, body := range map[string][]byte{
		"html":            []byte("<!DOCTYPE html><title>Sign in</title>"),
		"empty":           {},
		"secret key":      secret.Bytes(),
		"cut short":       bin[:len(bin)-5],
		"damaged armor":   armored[:len(armored)/2],
		"over the limit":  bytes.Repeat([]byte("x"), maxPGPKeyFile+1),
		"signed document": clearSigned(t, signer, "Suite: stable\n"),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) })
			f.repo.Format, f.repo.UpstreamURL = "deb", f.upstream.URL
			f.repo.UpstreamKeyURLs = []string{f.upstream.URL + "/k.asc"}

			if rw := debGet(f, "public.key"); rw.Code != http.StatusBadGateway {
				t.Errorf("status %d, want 502", rw.Code)
			}

			if e := f.db.entry(f.repo.ID, f.svc.debKeyDoc(f.repo, f.repo.UpstreamKeyURLs[0]).key); e != nil {
				t.Errorf("the refused file was cached: %+v", e)
			}
		})
	}
}

// Some vendors publish several armored blocks in one file, of which gpg
// --dearmor would read the first.
func TestArmorPublicKeysJoinsBlocks(t *testing.T) {
	_, binA, a := testKey(t, "a")
	_, binB, b := testKey(t, "b")

	want, err := armorPublicKeys(append(bytes.Clone(binA), binB...))
	if err != nil {
		t.Fatal(err)
	}

	got, err := armorPublicKeys([]byte("vendor keys\n" + string(a) + "\n" + string(b)))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("joined blocks differ from the joined keyring (error %v)", err)
	}

	ring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(got))
	if err != nil || len(ring) != 2 || strings.Count(string(got), "BEGIN PGP") != 1 {
		t.Errorf("%d keys, error %v", len(ring), err)
	}
}
