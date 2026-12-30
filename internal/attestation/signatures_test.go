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
	"strings"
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

// keylessTrust trusts the identities under the CA.
func keylessTrust(ca *testCA, sans ...string) TrustConfig {
	f := &Fulcio{Roots: []string{ca.pem}}
	for _, san := range sans {
		f.Identities = append(f.Identities, Identity{Issuer: testIssuer, Subject: san})
	}

	return TrustConfig{Fulcio: f}
}

// wantSigner fails unless the one indexed row is verified as signed by san.
func wantSigner(t *testing.T, db *fakeDB, san string) {
	t.Helper()

	if row := onlyRow(t, db); !row.Verified || row.SignerIdentity != san {
		t.Fatalf("verified = %v, signer = %q (%s), want %q", row.Verified, row.SignerIdentity, row.VerifyError, san)
	}
}

const otherSAN = "https://example.com/other"

func TestKeylessResignIsJudgedAtItsOwnTime(t *testing.T) {
	ca := newTestCA(t)
	start := time.Now()
	later := start.Add(2 * time.Hour)

	keyless := func(san string, at time.Time) layerSpec {
		key, certPEM := ca.issueKey(t, san, testIssuer, at.Add(-time.Minute))
		return sigLayer(t, key, map[string]string{annotationCertificate: certPEM, annotationChain: ca.pem})
	}
	first, second := keyless(testSAN, start), keyless(otherSAN, later)

	for _, legacy := range []bool{false, true} {
		db := newFakeDB()
		s := newService(t, db)
		setTrust(t, s, keylessTrust(ca, testSAN, otherSAN))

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

		wantSigner(t, db, otherSAN)
		pushSig(t, s, db, first, second)

		s.now = func() time.Time { return later.Add(2 * time.Hour) }
		setTrust(t, s, keylessTrust(ca, otherSAN))
		reverify(t, s)
		wantSigner(t, db, otherSAN)
	}
}

// A row without recorded signature times keeps those of the signatures it holds
// when a new signature moves it to another manifest.
func TestLegacySignatureTimesSurviveAReplacement(t *testing.T) {
	ca := newTestCA(t)
	start := time.Now()
	later := start.Add(2 * time.Hour)

	keyless := func(san string, at time.Time) layerSpec {
		key, certPEM := ca.issueKey(t, san, testIssuer, at.Add(-time.Minute))
		return sigLayer(t, key, map[string]string{annotationCertificate: certPEM, annotationChain: ca.pem})
	}
	first, second := keyless(testSAN, start), keyless(otherSAN, later)

	db := newFakeDB()
	s := newService(t, db)
	setTrust(t, s, keylessTrust(ca, testSAN, otherSAN))

	s.now = func() time.Time { return start }
	pushSig(t, s, db, first)

	for _, r := range db.rows {
		r.SignatureSeen, r.CreatedAt = nil, start
	}

	s.now = func() time.Time { return later }
	pushSig(t, s, db, second)

	wantSigner(t, db, otherSAN)
	setTrust(t, s, keylessTrust(ca, testSAN))
	pushSig(t, s, db, first)

	wantSigner(t, db, testSAN)
}

// A signature that a replaced manifest carries still counts when the trust in
// the one that replaced it is removed.
func TestEarlierTrustedCarrierStillCounts(t *testing.T) {
	signerA, keyA := newSigner(t)
	signerB, keyB := newSigner(t)
	db := newFakeDB()
	s := newService(t, db)
	setTrust(t, s, TrustConfig{Keys: []string{pemPublic(t, signerA), pemPublic(t, signerB)}})

	pushSig(t, s, db, sigLayer(t, keyA, nil))
	first := onlyRow(t, db).SignerIdentity
	pushSig(t, s, db, sigLayer(t, keyB, nil))

	if onlyRow(t, db).SignerIdentity == first {
		t.Fatal("the replacement signature did not verify")
	}

	setTrust(t, s, TrustConfig{Keys: []string{pemPublic(t, signerA)}})
	reverify(t, s)
	wantSigner(t, db, first)

	setTrust(t, s, TrustConfig{})
	reverify(t, s)

	if onlyRow(t, db).Verified {
		t.Fatal("still verified without trust")
	}
}

// Reverification of a replaced manifest judges each indexed layer by what it
// holds, whatever other layers the manifest has.
func TestReverifyReplacedManifestWithMixedLayers(t *testing.T) {
	signer, key := newSigner(t)
	db := newFakeDB()
	s := newService(t, db)
	setTrust(t, s, TrustConfig{Keys: []string{pemPublic(t, signer)}})

	envelope := dsseLayer(provenanceEnvelope(t, signer, testSubject), nil)
	if err := ingestAtt(t, s, db, envelope, sigLayer(t, key, nil)); err != nil {
		t.Fatal(err)
	}

	if err := ingestAtt(t, s, db, dsseLayer([]byte("{}"), nil)); err != nil {
		t.Fatal(err)
	}

	setTrust(t, s, TrustConfig{})
	reverify(t, s)

	for _, row := range db.sorted() {
		if row.Verified {
			t.Fatalf("%s still verified without trust", row.AttestationDigest)
		}
	}
}

// reverifyUnreadable reverifies, which reports what it cannot read.
func reverifyUnreadable(t *testing.T, s *Service) {
	t.Helper()

	if _, err := s.Reverify(context.Background(), testRepo, testSubject, nil); err == nil {
		t.Fatal("the unreadable object is not reported")
	}
}

// loseManifest makes the stored body of the manifest of the only row unreadable,
// or with other set that of the other carrier.
func loseManifest(t *testing.T, db *fakeDB, other bool) {
	t.Helper()

	row := onlyRow(t, db)

	for digest, m := range db.manifests {
		if (m.ID == row.ManifestID) != other {
			delete(db.blobs, strings.TrimPrefix(digest, "sha256:"))
			return
		}
	}

	t.Fatal("no such manifest")
}

// loseCarrier is loseManifest as a test case step.
func loseCarrier(other bool) func(*testing.T, *fakeDB) {
	return func(t *testing.T, db *fakeDB) {
		t.Helper()
		loseManifest(t, db, other)
	}
}

// What cannot be read does not keep a row verified, and another carrier that
// can be read and verifies does.
func TestUnreadableObjectsDoNotKeepAVerdict(t *testing.T) {
	signerA, keyA := newSigner(t)
	signerB, keyB := newSigner(t)
	both := TrustConfig{Keys: []string{pemPublic(t, signerA), pemPublic(t, signerB)}}
	onlyA := TrustConfig{Keys: []string{pemPublic(t, signerA)}}

	for _, tc := range []struct {
		name     string
		trust    TrustConfig // after the object is lost
		lose     func(*testing.T, *fakeDB)
		verified bool
	}{
		{"earlier carrier", TrustConfig{}, loseCarrier(true), false},
		{"current carrier", TrustConfig{}, loseCarrier(false), false},
		{"current carrier, earlier trusted", onlyA, loseCarrier(false), true},
		{"envelope", both, func(_ *testing.T, db *fakeDB) {
			for _, r := range db.rows {
				delete(db.blobs, r.PayloadBlob)
			}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newFakeDB()
			s := newService(t, db)
			setTrust(t, s, both)
			pushSig(t, s, db, sigLayer(t, keyA, nil))
			pushSig(t, s, db, sigLayer(t, keyB, nil))

			setTrust(t, s, tc.trust)
			tc.lose(t, db)
			reverifyUnreadable(t, s)

			if row := onlyRow(t, db); row.Verified != tc.verified {
				t.Fatalf("verified = %v (%s), want %v", row.Verified, row.VerifyError, tc.verified)
			}
		})
	}
}

// A push of another manifest stores its verdict when the row's own manifest,
// whose signatures have no recorded times, cannot be read.
func TestUnreadableRowManifestDoesNotKeepAVerdictOnPush(t *testing.T) {
	signer, key := newSigner(t)
	_, otherKey := newSigner(t)
	db := newFakeDB()
	s := newService(t, db)
	setTrust(t, s, TrustConfig{Keys: []string{pemPublic(t, signer)}})
	pushSig(t, s, db, sigLayer(t, key, nil))

	current := onlyRow(t, db).ManifestID

	setTrust(t, s, TrustConfig{})
	loseManifest(t, db, false)

	digest, body := db.putManifest(t, "", "", sigLayer(t, otherKey, nil))
	db.tags[ociref.CosignTag(testSubject, ociref.KindSignature)] = digest

	err := s.Ingest(context.Background(), Event{
		RepositoryID: testRepo, Tag: ociref.CosignTag(testSubject, ociref.KindSignature), Digest: digest, Raw: body,
	})
	if err == nil {
		t.Fatal("the unreadable manifest is not reported")
	}

	if row := onlyRow(t, db); row.Verified || row.ManifestID != current {
		t.Fatalf("verified = %v on manifest %s, want unverified on %s", row.Verified, row.ManifestID, current)
	}
}

// A time judged in an attempt that a concurrent ingest overtook is not stored.
func TestRejectedAttemptLeavesNoSignatureTime(t *testing.T) {
	ca := newTestCA(t)
	start := time.Now()
	key, certPEM := ca.issueKey(t, testSAN, testIssuer, start)
	signature := sigLayer(t, key, map[string]string{annotationCertificate: certPEM, annotationChain: ca.pem})
	_, unrelated := newSigner(t)

	db := newFakeDB()
	s := newService(t, db)
	setTrust(t, s, keylessTrust(ca, testSAN))

	// This server's clock is behind the certificate, the concurrent one is not.
	s.now = func() time.Time { return start.Add(-time.Hour) }
	concurrent := newService(t, db)
	concurrent.now = func() time.Time { return start.Add(time.Minute) }
	db.beforeUpsert = func() { pushSig(t, concurrent, db, signature, sigLayer(t, unrelated, nil)) }

	pushSig(t, s, db, signature)

	s.now = func() time.Time { return start.Add(2 * time.Hour) }
	reverify(t, s)
	wantSigner(t, db, testSAN)
}

// pushLosing pushes a signature manifest while another cannot be read.
func pushLosing(t *testing.T, s *Service, db *fakeDB, layers ...layerSpec) {
	t.Helper()

	digest, body := db.putManifest(t, "", "", layers...)
	tag := ociref.CosignTag(testSubject, ociref.KindSignature)
	db.tags[tag] = digest

	if err := s.Ingest(context.Background(), Event{RepositoryID: testRepo, Tag: tag, Digest: digest, Raw: body}); err == nil {
		t.Fatal("the unreadable manifest is not reported")
	}
}

// Another carrier counts while the row's manifest cannot be read, and the times
// that manifest still has to give are kept.
func TestUnreadableRowManifestKeepsUnrecordedTimes(t *testing.T) {
	ca := newTestCA(t)
	start := time.Now()
	later := start.Add(2 * time.Hour)
	keyless := func(san string, at time.Time) layerSpec {
		key, certPEM := ca.issueKey(t, san, testIssuer, at.Add(-time.Minute))
		return sigLayer(t, key, map[string]string{annotationCertificate: certPEM, annotationChain: ca.pem})
	}

	db := newFakeDB()
	s := newService(t, db)
	setTrust(t, s, keylessTrust(ca, testSAN, otherSAN))

	s.now = func() time.Time { return start }
	pushSig(t, s, db, keyless(testSAN, start))

	for _, r := range db.rows {
		r.SignatureSeen, r.CreatedAt = nil, start
	}

	current := onlyRow(t, db).ManifestID

	var key string

	for digest, m := range db.manifests {
		if m.ID == current {
			key = strings.TrimPrefix(digest, "sha256:")
		}
	}

	body := db.blobs[key]
	delete(db.blobs, key)

	s.now = func() time.Time { return later }
	pushLosing(t, s, db, keyless(otherSAN, later))

	inPlace := func() {
		t.Helper()
		wantSigner(t, db, otherSAN)

		if row := onlyRow(t, db); row.ManifestID != current || row.SignatureSeen != nil {
			t.Fatalf("manifest = %s, times = %v, want %s and none", row.ManifestID, row.SignatureSeen, current)
		}
	}
	inPlace()
	reverifyUnreadable(t, s)
	inPlace()

	db.blobs[key] = body

	setTrust(t, s, keylessTrust(ca, testSAN))
	reverify(t, s)
	wantSigner(t, db, testSAN)
}

// A push of an untrusted manifest does not hide another trusted carrier while
// the row's manifest cannot be read.
func TestUnreadableRowManifestLeavesOtherCarriersCounting(t *testing.T) {
	signerA, keyA := newSigner(t)
	signerB, keyB := newSigner(t)
	_, untrusted := newSigner(t)
	db := newFakeDB()
	s := newService(t, db)
	setTrust(t, s, TrustConfig{Keys: []string{pemPublic(t, signerA), pemPublic(t, signerB)}})
	pushSig(t, s, db, sigLayer(t, keyA, nil))
	pushSig(t, s, db, sigLayer(t, keyB, nil))

	setTrust(t, s, TrustConfig{Keys: []string{pemPublic(t, signerA)}})
	loseManifest(t, db, false)
	pushLosing(t, s, db, sigLayer(t, untrusted, nil))

	if row := onlyRow(t, db); !row.Verified {
		t.Fatalf("not verified: %s", row.VerifyError)
	}
}

// An unverified row whose manifest cannot be read keeps its reason, until
// another carrier verifies.
func TestUnreadableUnverifiedRowIsJudgedFromOtherCarriers(t *testing.T) {
	signerA, keyA := newSigner(t)
	_, keyB := newSigner(t)
	db := newFakeDB()
	s := newService(t, db)
	setTrust(t, s, TrustConfig{})
	pushSig(t, s, db, sigLayer(t, keyA, nil))
	pushSig(t, s, db, sigLayer(t, keyB, nil))

	reason := onlyRow(t, db).VerifyError
	loseManifest(t, db, false)
	reverifyUnreadable(t, s)

	if row := onlyRow(t, db); row.Verified || row.VerifyError != reason {
		t.Fatalf("verified = %v, reason = %q, want %q", row.Verified, row.VerifyError, reason)
	}

	setTrust(t, s, TrustConfig{Keys: []string{pemPublic(t, signerA)}})
	reverifyUnreadable(t, s)

	if row := onlyRow(t, db); !row.Verified {
		t.Fatalf("not verified: %s", row.VerifyError)
	}
}
