// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package attestation

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"maps"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/ociref"
)

const signedPayload = `{"critical":{"image":{"docker-manifest-digest":"` + testSubject + `"}},"optional":null}`

// sigLayer signs the payload of testSubject, as one "cosign sign" does.
func sigLayer(t *testing.T, key *ecdsa.PrivateKey, ann map[string]string) layerSpec {
	t.Helper()

	sum := sha256.Sum256([]byte(signedPayload))

	sig, err := ecdsa.SignASN1(rand.Reader, key, sum[:])
	if err != nil {
		t.Fatal(err)
	}

	all := map[string]string{annotationSignature: base64.StdEncoding.EncodeToString(sig)}
	maps.Copy(all, ann)

	return layerSpec{mediaType: mediaTypeSimpleSign, data: []byte(signedPayload), annotations: all}
}

// pushSig points the ".sig" tag at a manifest with the layers and ingests it.
func pushSig(t *testing.T, s *Service, db *fakeDB, layers ...layerSpec) {
	t.Helper()

	digest, body := db.putManifest(t, "", "", layers...)
	tag := ociref.CosignTag(testSubject, ociref.KindSignature)
	db.tags[tag] = digest

	if err := s.Ingest(context.Background(), Event{RepositoryID: testRepo, Tag: tag, Digest: digest, Raw: body}); err != nil {
		t.Fatal(err)
	}
}

func reverify(t *testing.T, s *Service) {
	t.Helper()

	if _, err := s.Reverify(context.Background(), testRepo, testSubject, nil); err != nil {
		t.Fatal(err)
	}
}

func TestUntrustedSignatureDoesNotHideATrustedOne(t *testing.T) {
	trusted, key := newSigner(t)
	_, otherKey := newSigner(t)
	good, bad := sigLayer(t, key, nil), sigLayer(t, otherKey, nil)

	tests := []struct {
		name   string
		pushes [][]layerSpec
	}{
		{"trusted first, appended", [][]layerSpec{{good}, {good, bad}}},
		{"untrusted first, appended", [][]layerSpec{{bad}, {bad, good}}},
		{"both in one manifest", [][]layerSpec{{good, bad}}},
		{"tag replaced by the untrusted one", [][]layerSpec{{good}, {bad}}},
		{"untrusted pushed before", [][]layerSpec{{bad}, {good}}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := newFakeDB()
			s := newService(t, db)
			setTrust(t, s, TrustConfig{Keys: []string{pemPublic(t, trusted)}})

			for _, layers := range tc.pushes {
				pushSig(t, s, db, layers...)
			}

			reverify(t, s)

			if row := onlyRow(t, db); !row.Verified {
				t.Fatalf("not verified: %s", row.VerifyError)
			}

			// Removing the trust reaches the row wherever its signature is.
			setTrust(t, s, TrustConfig{})
			reverify(t, s)

			if onlyRow(t, db).Verified {
				t.Fatal("still verified without trust")
			}
		})
	}
}

func TestKeylessResignIsJudgedAtItsOwnTime(t *testing.T) {
	ca := newTestCA(t)
	start := time.Now()
	later := start.Add(2 * time.Hour)

	keyless := func(at time.Time) layerSpec {
		key, certPEM := ca.issueKey(t, testSAN, testIssuer, at.Add(-time.Minute))
		return sigLayer(t, key, map[string]string{annotationCertificate: certPEM, annotationChain: ca.pem})
	}
	first, second := keyless(start), keyless(later)

	for _, legacy := range []bool{false, true} {
		db := newFakeDB()
		s := newService(t, db)
		setTrust(
			t,
			s,
			TrustConfig{Fulcio: &Fulcio{Roots: []string{ca.pem}, Identities: []Identity{{Issuer: testIssuer, Subject: testSAN}}}},
		)

		s.now = func() time.Time { return start }
		pushSig(t, s, db, first)

		if legacy { // a row indexed before signature times were recorded
			for _, r := range db.rows {
				r.SignatureSeen, r.CreatedAt = nil, start
			}
		}

		// The new signature alone replaces the tag: only its own time verifies it.
		s.now = func() time.Time { return later }
		pushSig(t, s, db, second)

		if row := onlyRow(t, db); !row.Verified {
			t.Fatalf("legacy=%v: re-signed image not verified: %s", legacy, row.VerifyError)
		}

		pushSig(t, s, db, first, second)

		s.now = func() time.Time { return later.Add(2 * time.Hour) }
		reverify(t, s)

		if row := onlyRow(t, db); !row.Verified {
			t.Fatalf("legacy=%v: reverification failed: %s", legacy, row.VerifyError)
		}
	}
}

// A row without recorded signature times keeps those of the signatures it holds
// when a new signature moves it to another manifest.
func TestLegacySignatureTimesSurviveAReplacement(t *testing.T) {
	const otherSAN = "https://example.com/other"

	ca := newTestCA(t)
	start := time.Now()
	later := start.Add(2 * time.Hour)

	keyless := func(san string, at time.Time) layerSpec {
		key, certPEM := ca.issueKey(t, san, testIssuer, at.Add(-time.Minute))
		return sigLayer(t, key, map[string]string{annotationCertificate: certPEM, annotationChain: ca.pem})
	}
	first, second := keyless(testSAN, start), keyless(otherSAN, later)
	trust := func(sans ...string) TrustConfig {
		f := &Fulcio{Roots: []string{ca.pem}}
		for _, san := range sans {
			f.Identities = append(f.Identities, Identity{Issuer: testIssuer, Subject: san})
		}

		return TrustConfig{Fulcio: f}
	}

	db := newFakeDB()
	s := newService(t, db)
	setTrust(t, s, trust(testSAN, otherSAN))

	s.now = func() time.Time { return start }
	pushSig(t, s, db, first)

	for _, r := range db.rows {
		r.SignatureSeen, r.CreatedAt = nil, start
	}

	s.now = func() time.Time { return later }
	pushSig(t, s, db, second)

	setTrust(t, s, trust(testSAN))
	pushSig(t, s, db, first)

	if row := onlyRow(t, db); !row.Verified {
		t.Fatalf("earlier signature not verified: %s", row.VerifyError)
	}
}
