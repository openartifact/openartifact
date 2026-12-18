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
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/attest"
	"github.com/openartifact/openartifact/internal/attestation/rekor"
	"github.com/openartifact/openartifact/internal/attestation/rekortest"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/ociref"
)

// entriesOf marks the log entries as the bundle's tlogEntries and reads them.
func entriesOf(t *testing.T, wire ...map[string]any) []rekor.Entry {
	t.Helper()

	list := make([]any, len(wire))
	for i, w := range wire {
		list[i] = w
	}

	raw, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}

	entries, err := rekor.ParseBundleEntries(raw)
	if err != nil {
		t.Fatal(err)
	}

	return entries
}

// dsseBody is the log entry body of a DSSE envelope: its payload digest and first signature.
func dsseBody(t *testing.T, env *attest.Envelope) []byte {
	t.Helper()

	payload, err := attest.DecodeBase64(env.Payload)
	if err != nil {
		t.Fatal(err)
	}

	sig, err := attest.DecodeBase64(env.Signatures[0].Sig)
	if err != nil {
		t.Fatal(err)
	}

	return rekortest.DSSE(sha256.Sum256(payload), sig)
}

func TestVerifyTlogPolicy(t *testing.T) {
	signer, _ := newSigner(t)
	env := decodeEnv(t, provenanceEnvelope(t, signer, testSubject))
	other := decodeEnv(t, provenanceEnvelope(t, signer, "sha256:"+strings.Repeat("b", 64)))
	now := time.Now()

	log := rekortest.New(t, 5)
	foreign := rekortest.New(t, 5)

	entry := func(opts rekortest.Options) []rekor.Entry {
		return entriesOf(t, log.Add(dsseBody(t, env), opts))
	}

	tests := []struct {
		name     string
		policy   string
		entries  []rekor.Entry
		problem  string
		verified bool
		status   string
		warning  string
	}{
		{"off ignores the log", TlogOff, entry(rekortest.Options{}), "", true, "", ""},
		{"off without entries", TlogOff, nil, "", true, "", ""},
		{"warn, verified entry", TlogWarn, entry(rekortest.Options{}), "", true, models.TlogVerified, ""},
		{"warn, no entry", TlogWarn, nil, "", true, models.TlogMissing, "carries no transparency log entry"},
		{"warn, unreadable entries", TlogWarn, nil, "tlogEntries is broken", true, models.TlogInvalid, "tlogEntries is broken"},
		{
			"warn, entry of another signature", TlogWarn,
			entriesOf(t, log.Add(dsseBody(t, other), rekortest.Options{})), "", true, models.TlogInvalid, "records another",
		},
		{
			"warn, entry of an untrusted log", TlogWarn,
			entriesOf(t, foreign.Add(dsseBody(t, env), rekortest.Options{})), "", true, models.TlogInvalid, "does not trust",
		},
		{
			"warn, signed timestamp only",
			TlogWarn,
			entry(rekortest.Options{NoProof: true}),
			"",
			true,
			models.TlogSignedTimestamp,
			"no inclusion proof",
		},
		{"require, verified entry", TlogRequire, entry(rekortest.Options{}), "", true, models.TlogVerified, ""},
		{"require, inclusion proof without SET", TlogRequire, entry(rekortest.Options{NoSET: true}), "", true, models.TlogVerified, ""},
		{"require, no entry", TlogRequire, nil, "", false, models.TlogMissing, "carries no transparency log entry"},
		{
			"require, signed timestamp only",
			TlogRequire,
			entry(rekortest.Options{NoProof: true}),
			"",
			false,
			models.TlogSignedTimestamp,
			"no inclusion proof",
		},
		{
			"require, entry of another signature", TlogRequire,
			entriesOf(t, log.Add(dsseBody(t, other), rekortest.Options{})), "", false, models.TlogInvalid, "records another",
		},
		{
			"require, entry integrated in the future", TlogRequire,
			entry(rekortest.Options{IntegratedAt: now.Add(time.Hour)}), "", false, models.TlogInvalid, "in the future",
		},
		{
			"require, one good entry among bad ones",
			TlogRequire,
			append(
				entriesOf(t, foreign.Add(dsseBody(t, env), rekortest.Options{})),
				entry(rekortest.Options{})...),
			"",
			true,
			models.TlogVerified,
			"",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			trust := compile(t, TrustConfig{
				Keys: []string{pemPublic(t, signer)}, Tlog: tc.policy, RekorKeys: []string{log.KeyPEM()},
			})
			v := Verifier{Now: func() time.Time { return now }}

			out := v.VerifyEnvelope(trust, env, Material{Entries: tc.entries, EntriesProblem: tc.problem}, now)

			if out.Verified != tc.verified {
				t.Fatalf("verified = %v (%s), want %v", out.Verified, out.Reason, tc.verified)
			}

			if out.Tlog.Status != tc.status {
				t.Fatalf("tlog status = %q (%s), want %q", out.Tlog.Status, out.Tlog.Problem, tc.status)
			}

			if tc.warning == "" && out.Reason != "" {
				t.Fatalf("reason = %q, want none", out.Reason)
			}

			if !strings.Contains(out.Reason, tc.warning) {
				t.Fatalf("reason = %q, want it to contain %q", out.Reason, tc.warning)
			}
		})
	}
}

// The log's integrated time is the time a Fulcio certificate is judged at: a
// signature whose certificate expired long ago verifies when the log says it was
// made while the certificate was valid, and not otherwise.
func TestVerifyTlogTimeJudgesCertificate(t *testing.T) {
	ca := newTestCA(t)
	now := time.Now()
	issued := now.Add(-30 * time.Minute) // valid for ten minutes: long expired now
	signer, certPEM := ca.issue(t, testSAN, testIssuer, issued)
	env := decodeEnv(t, provenanceEnvelope(t, signer, testSubject))
	log := rekortest.New(t, 3)
	cfg := TrustConfig{
		Fulcio:    &Fulcio{Roots: []string{ca.pem}, Identities: []Identity{{Issuer: testIssuer, Subject: testSAN}}},
		RekorKeys: []string{log.KeyPEM()},
	}

	tests := []struct {
		name       string
		policy     string
		integrated time.Time
		noSET      bool
		verified   bool
		reason     string
	}{
		{"logged while the certificate was valid", TlogWarn, issued.Add(2 * time.Minute), false, true, ""},
		{"logged while valid, required", TlogRequire, issued.Add(2 * time.Minute), false, true, ""},
		{"logged after the certificate expired", TlogWarn, issued.Add(20 * time.Minute), false, false, "does not chain"},
		{"logged before the certificate was valid", TlogWarn, issued.Add(-time.Minute), false, false, "does not chain"},
		{"no signed time falls back to first seen", TlogWarn, issued.Add(2 * time.Minute), true, false, "does not chain"},
		{"policy off judges at first seen", TlogOff, issued.Add(2 * time.Minute), false, false, "does not chain"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := cfg
			cfg.Tlog = tc.policy
			entries := entriesOf(t, log.Add(dsseBody(t, env), rekortest.Options{IntegratedAt: tc.integrated, NoSET: tc.noSET}))

			v := Verifier{Now: func() time.Time { return now }}
			out := v.VerifyEnvelope(compile(t, cfg), env, Material{Leaf: parseCert(t, certPEM), Entries: entries}, now)

			if out.Verified != tc.verified || !strings.Contains(out.Reason, tc.reason) {
				t.Fatalf("verified = %v (%q), want %v (%q)", out.Verified, out.Reason, tc.verified, tc.reason)
			}
		})
	}
}

func TestTrustCompileTlog(t *testing.T) {
	log := rekortest.New(t, 0)
	signer, _ := newSigner(t)

	tests := []struct {
		name string
		cfg  TrustConfig
		ok   bool
	}{
		{"unset", TrustConfig{}, true},
		{"off", TrustConfig{Tlog: TlogOff}, true},
		{"off with keys", TrustConfig{Tlog: TlogOff, RekorKeys: []string{log.KeyPEM()}}, true},
		{"warn", TrustConfig{Tlog: TlogWarn, RekorKeys: []string{log.KeyPEM()}}, true},
		{"require", TrustConfig{Tlog: TlogRequire, RekorKeys: []string{log.KeyPEM()}}, true},
		{"warn without a key", TrustConfig{Tlog: TlogWarn}, false},
		{"require without a key", TrustConfig{Tlog: TlogRequire}, false},
		{"unknown policy", TrustConfig{Tlog: "always", RekorKeys: []string{log.KeyPEM()}}, false},
		{"key is not PEM", TrustConfig{Tlog: TlogWarn, RekorKeys: []string{"nope"}}, false},
		{"too many keys", TrustConfig{Tlog: TlogWarn, RekorKeys: manyKeys(t, signer, maxTrustKeys+1)}, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.cfg.Compile()
			if tc.ok != (err == nil) {
				t.Fatalf("Compile = %v, want ok = %v", err, tc.ok)
			}

			if err != nil && !errors.Is(err, ErrInvalidTrust) {
				t.Fatalf("Compile = %v, want ErrInvalidTrust", err)
			}
		})
	}
}

func manyKeys(t *testing.T, s *attest.Signer, n int) []string {
	t.Helper()

	out := make([]string, n)
	for i := range out {
		out[i] = pemPublic(t, s)
	}

	return out
}

func TestTrustConfigReportsTlogDefaults(t *testing.T) {
	s := newService(t, newFakeDB())

	cfg, err := s.TrustConfig(context.Background(), testRepo)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Tlog != TlogOff || cfg.RekorKeys == nil || len(cfg.RekorKeys) != 0 {
		t.Fatalf("config = %+v, want tlog off and an empty key list", cfg)
	}
}

func bundleWithEntries(t *testing.T, env *attest.Envelope, cert string, entries ...map[string]any) []byte {
	t.Helper()

	vm := map[string]any{"tlogEntries": entries}
	if cert != "" {
		blk := parseCert(t, cert)
		vm["certificate"] = map[string]any{"rawBytes": base64.StdEncoding.EncodeToString(blk.Raw)}
	} else {
		vm["publicKey"] = map[string]any{"hint": "k"}
	}

	raw, err := json.Marshal(map[string]any{
		"mediaType": attest.BundleMediaType, "verificationMaterial": vm, "dsseEnvelope": env,
	})
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

func ingestBundle(t *testing.T, s *Service, db *fakeDB, bundle []byte) {
	t.Helper()

	digest, body := db.putManifest(t, attest.BundleMediaType, testSubject, layerSpec{mediaType: attest.BundleMediaType, data: bundle})
	if err := s.Ingest(context.Background(), Event{RepositoryID: testRepo, Digest: digest, Raw: body}); err != nil {
		t.Fatal(err)
	}
}

// A keyless bundle indexed long after its certificate expired verifies from the
// log's time, keeps the entry's details on the row, and the verdict survives a
// reverification.
func TestIngestBundleUsesLogTime(t *testing.T) {
	ca := newTestCA(t)
	now := time.Now()
	issued := now.Add(-30 * time.Minute)
	signer, certPEM := ca.issue(t, testSAN, testIssuer, issued)
	env := decodeEnv(t, provenanceEnvelope(t, signer, testSubject))
	log := rekortest.New(t, 6)
	integrated := issued.Add(3 * time.Minute)

	db := newFakeDB()
	s := newService(t, db)
	s.now = func() time.Time { return now }

	setTrust(t, s, TrustConfig{
		Fulcio:    &Fulcio{Roots: []string{ca.pem}, Identities: []Identity{{Issuer: testIssuer, Subject: testSAN}}},
		Tlog:      TlogRequire,
		RekorKeys: []string{log.KeyPEM()},
	})

	ingestBundle(t, s, db, bundleWithEntries(t, env, certPEM, log.Add(dsseBody(t, env), rekortest.Options{IntegratedAt: integrated})))

	row := onlyRow(t, db)
	if !row.Verified || row.VerifyError != "" {
		t.Fatalf("row = verified %v (%s)", row.Verified, row.VerifyError)
	}

	if row.TlogStatus != models.TlogVerified || row.TlogLogIndex == nil || *row.TlogLogIndex != 1006 {
		t.Fatalf("tlog = %q index %v", row.TlogStatus, row.TlogLogIndex)
	}

	if row.TlogIntegratedAt == nil || !row.TlogIntegratedAt.Equal(integrated.Truncate(time.Second)) {
		t.Fatalf("integrated at = %v, want %v", row.TlogIntegratedAt, integrated)
	}

	s.now = func() time.Time { return now.Add(48 * time.Hour) }

	if n, err := s.Reverify(context.Background(), testRepo, testSubject, ""); err != nil || n != 1 {
		t.Fatalf("Reverify = %d, %v", n, err)
	}

	if row := onlyRow(t, db); !row.Verified {
		t.Fatalf("reverification lost the verdict: %s", row.VerifyError)
	}
}

func TestIngestBundleWithoutEntryUnderRequire(t *testing.T) {
	signer, _ := newSigner(t)
	env := decodeEnv(t, provenanceEnvelope(t, signer, testSubject))
	log := rekortest.New(t, 1)

	db := newFakeDB()
	s := newService(t, db)
	setTrust(t, s, TrustConfig{Keys: []string{pemPublic(t, signer)}, Tlog: TlogRequire, RekorKeys: []string{log.KeyPEM()}})

	ingestBundle(t, s, db, bundleWithEntries(t, env, ""))

	row := onlyRow(t, db)
	if row.Verified || row.TlogStatus != models.TlogMissing || !strings.Contains(row.VerifyError, "transparency log") {
		t.Fatalf("row = verified %v tlog %q (%s)", row.Verified, row.TlogStatus, row.VerifyError)
	}

	// The policy relaxed to warn and verified again: it verifies, with the warning kept.
	setTrust(t, s, TrustConfig{Keys: []string{pemPublic(t, signer)}, Tlog: TlogWarn, RekorKeys: []string{log.KeyPEM()}})

	if _, err := s.Reverify(context.Background(), testRepo, testSubject, ""); err != nil {
		t.Fatal(err)
	}

	row = onlyRow(t, db)
	if !row.Verified || !strings.Contains(row.VerifyError, "transparency log") {
		t.Fatalf("row = verified %v (%s)", row.Verified, row.VerifyError)
	}
}

// A cosign signature layer carries its log entry in the legacy bundle annotation.
func TestIngestCosignSignatureWithLegacyBundle(t *testing.T) {
	signer, key := newSigner(t)
	log := rekortest.New(t, 2)

	payload := []byte(`{"critical":{"image":{"docker-manifest-digest":"` + testSubject + `"}}}`)
	sum := sha256.Sum256(payload)

	sig, err := ecdsa.SignASN1(rand.Reader, key, sum[:])
	if err != nil {
		t.Fatal(err)
	}

	layer := func(ann map[string]string) layerSpec {
		ann[annotationSignature] = base64.StdEncoding.EncodeToString(sig)

		return layerSpec{mediaType: mediaTypeSimpleSign, data: payload, annotations: ann}
	}

	tests := []struct {
		name   string
		policy string
		ann    map[string]string
		want   bool
		status string
	}{
		{
			"signed entry timestamp under warn", TlogWarn,
			map[string]string{annotationBundle: log.LegacyBundle(rekortest.HashedRekord(sum, sig), time.Now())},
			true, models.TlogSignedTimestamp,
		},
		{
			"signed entry timestamp under require", TlogRequire,
			map[string]string{annotationBundle: log.LegacyBundle(rekortest.HashedRekord(sum, sig), time.Now())},
			false, models.TlogSignedTimestamp,
		},
		{"no bundle under require", TlogRequire, map[string]string{}, false, models.TlogMissing},
		{"garbage bundle under warn", TlogWarn, map[string]string{annotationBundle: "{"}, true, models.TlogInvalid},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := newFakeDB()
			s := newService(t, db)
			setTrust(t, s, TrustConfig{Keys: []string{pemPublic(t, signer)}, Tlog: tc.policy, RekorKeys: []string{log.KeyPEM()}})

			digest, body := db.putManifest(t, "", "", layer(tc.ann))

			tag := ociref.CosignTag(testSubject, ociref.KindSignature)
			if err := s.Ingest(context.Background(), Event{RepositoryID: testRepo, Tag: tag, Digest: digest, Raw: body}); err != nil {
				t.Fatal(err)
			}

			row := onlyRow(t, db)
			if row.Verified != tc.want || row.TlogStatus != tc.status {
				t.Fatalf("row = verified %v tlog %q (%s), want %v %q", row.Verified, row.TlogStatus, row.VerifyError, tc.want, tc.status)
			}
		})
	}
}

// Requiring the log on the source repository holds provenance that was indexed
// before the policy was set, without a reverification.
func TestCheckProvenanceRequiresLoggedProvenance(t *testing.T) {
	log := rekortest.New(t, 0)
	const dst = "22222222-2222-2222-2222-222222222222"

	tests := []struct {
		name   string
		policy string
		status string
		want   error
	}{
		{"log not required, never checked", TlogOff, "", nil},
		{"log required, verified entry", TlogRequire, models.TlogVerified, nil},
		{"log required, indexed without a check", TlogRequire, "", ErrProvenanceRequired},
		{"log required, timestamp only", TlogRequire, models.TlogSignedTimestamp, ErrProvenanceRequired},
		{"log only warned about", TlogWarn, models.TlogMissing, nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := newFakeDB()
			s := newService(t, db)
			setTrust(t, s, TrustConfig{RequireVerifiedProvenance: true, Tlog: tc.policy, RekorKeys: []string{log.KeyPEM()}})

			db.rows["r"] = &models.OCIAttestation{
				RepositoryID: testRepo, SubjectDigest: testSubject, Kind: models.AttestationKindAttestation,
				PredicateType: PredicateSLSAv02, Verified: true, TlogStatus: tc.status,
			}

			if err := s.CheckProvenance(context.Background(), testRepo, dst, testSubject); !errors.Is(err, tc.want) {
				t.Fatalf("CheckProvenance = %v, want %v", err, tc.want)
			}
		})
	}
}
