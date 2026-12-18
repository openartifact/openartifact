// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package attestation

import (
	"crypto"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"errors"
	"fmt"
	"time"

	"github.com/openartifact/openartifact/internal/attest"
	"github.com/openartifact/openartifact/internal/attestation/rekor"
	"github.com/openartifact/openartifact/internal/database/models"
)

// Sigstore certificate extensions that record the OIDC issuer: the legacy raw
// string and the DER UTF8String form.
const (
	oidIssuerRawArc = 1
	oidIssuerDERArc = 8
)

// oidIssuer returns the Sigstore issuer extension OID that ends in arc.
func oidIssuer(arc int) asn1.ObjectIdentifier {
	return asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, arc}
}

// maxClockSkew is how far ahead of the clock a log's integrated time may be before it is not believed.
const maxClockSkew = 5 * time.Minute

// Material is what travels with a signature besides the signature itself: the
// certificate of a keyless signature (leaf first) and the chain that came with
// it, and the transparency log entries of the bundle.
type Material struct {
	Leaf  *x509.Certificate
	Chain []*x509.Certificate
	// Entries are the log entries the signature came with; EntriesProblem says
	// why entries that were present could not be read.
	Entries        []rekor.Entry
	EntriesProblem string
}

// Tlog is the outcome of checking the log entry of a signature. Status is one of
// the models.Tlog* values, empty when the repository's policy is off and the
// log was not looked at.
type Tlog struct {
	Status   string
	LogIndex int64
	// IntegratedAt is the time the log signed it integrated the entry at; zero
	// unless a signed entry timestamp verified.
	IntegratedAt time.Time
	// Problem says why the entry is not a verified one with an inclusion proof.
	Problem string
}

// Outcome is the result of verifying one signature. Signer and Issuer name the
// certificate's identity even when it did not verify (what the signature claims),
// or the key id of a static key that did.
//
// Reason says why the signature did not verify; with the repository's tlog
// policy warn it also carries the warning about the log entry of a signature
// that did.
type Outcome struct {
	Verified bool
	Signer   string
	Issuer   string
	Reason   string
	Tlog     Tlog
}

// Verifier checks signatures against a Trust. The zero value is ready to use.
type Verifier struct {
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

func (v *Verifier) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}

	return time.Now()
}

// Errors reported (as Outcome.Reason) for signatures that do not verify.
var (
	errNoTrust    = errors.New("the repository trusts no key and no Fulcio identity")
	errNoMatch    = errors.New("the signature matches no trusted key")
	errCertSig    = errors.New("the signature does not match the certificate's key")
	errIdentity   = errors.New("the certificate identity is not trusted")
	errNoFulcio   = errors.New("the signature carries a certificate but the repository trusts no Fulcio root")
	errSubjectDig = errors.New("the signed statement does not cover the image digest")

	errTlogNone   = errors.New("the signature carries no transparency log entry")
	errTlogFuture = errors.New("the log entry claims an integrated time in the future")
	errTlogProof  = errors.New("the log entry has a signed entry timestamp but no inclusion proof")
)

// VerifyEnvelope checks a DSSE envelope. at is the time the signature is judged
// at when the repository does not check the transparency log or the signature
// has no log time: the first time it was seen (Fulcio certificates live minutes).
func (v *Verifier) VerifyEnvelope(t *Trust, env *attest.Envelope, mat Material, at time.Time) Outcome {
	payload, _ := attest.DecodeBase64(env.Payload)
	b := rekor.Binding{Form: rekor.Envelope, Digest: sha256.Sum256(payload)}

	for _, sg := range env.Signatures {
		if raw, err := attest.DecodeBase64(sg.Sig); err == nil {
			b.Signatures = append(b.Signatures, raw)
		}
	}

	return v.verify(t, mat, at, &b, func(pub crypto.PublicKey) bool {
		_, err := attest.Verify(env, pub)
		return err == nil
	})
}

// VerifyBlob checks a detached signature over payload, the form of a cosign
// ".sig" layer.
func (v *Verifier) VerifyBlob(t *Trust, payload, sig []byte, mat Material, at time.Time) Outcome {
	b := rekor.Binding{Form: rekor.Blob, Digest: sha256.Sum256(payload), Signatures: [][]byte{sig}}

	return v.verify(t, mat, at, &b, func(pub crypto.PublicKey) bool {
		return attest.VerifySignature(pub, payload, sig)
	})
}

func (v *Verifier) verify(t *Trust, mat Material, at time.Time, b *rekor.Binding, check func(crypto.PublicKey) bool) Outcome {
	var out Outcome

	if mat.Leaf != nil {
		out.Signer, out.Issuer = certIdentity(mat.Leaf)
	}

	if t.Empty() {
		out.Reason = errNoTrust.Error()
		return out
	}

	out.Tlog = v.checkTlog(t, mat, b)
	if !out.Tlog.IntegratedAt.IsZero() {
		at = out.Tlog.IntegratedAt
	}

	reason := errNoMatch

	if mat.Leaf != nil {
		err := v.verifyCert(t, mat, at, check)
		if err == nil {
			out.Verified = true
			applyTlogPolicy(t, &out)

			return out
		}

		reason = err
	}

	for _, k := range t.keys {
		if check(k.pub) {
			out.Verified, out.Signer = true, keyIdentity(k.id)
			applyTlogPolicy(t, &out)

			return out
		}
	}

	out.Reason = reason.Error()

	return out
}

// checkTlog verifies the log entries a signature came with and keeps the best:
// one whose inclusion proof verified over one with only a signed entry timestamp.
// An entry counts only when it records this signature. With the policy off the
// log is not looked at.
func (v *Verifier) checkTlog(t *Trust, mat Material, b *rekor.Binding) Tlog {
	if t.tlog == "" || t.tlog == TlogOff {
		return Tlog{}
	}

	if len(mat.Entries) == 0 {
		if mat.EntriesProblem != "" {
			return Tlog{Status: models.TlogInvalid, Problem: mat.EntriesProblem}
		}

		return Tlog{Status: models.TlogMissing, Problem: errTlogNone.Error()}
	}

	var best, failed Tlog

	for i := range mat.Entries {
		got, err := v.checkEntry(t, &mat.Entries[i], b)
		if err != nil {
			if failed.Problem == "" {
				failed = Tlog{Status: models.TlogInvalid, Problem: fmt.Sprintf("entry %d: %s", i, err)}
			}

			continue
		}

		if best.Status == "" || got.Status == models.TlogVerified && best.Status != models.TlogVerified {
			best = got
		}
	}

	if best.Status == "" {
		return failed
	}

	return best
}

func (v *Verifier) checkEntry(t *Trust, e *rekor.Entry, b *rekor.Binding) (Tlog, error) {
	res, err := t.rekor.Verify(e)
	if err != nil {
		return Tlog{}, err
	}

	if err := e.Bind(b); err != nil {
		return Tlog{}, err
	}

	if res.IntegratedAt.After(v.now().Add(maxClockSkew)) {
		return Tlog{}, errTlogFuture
	}

	tl := Tlog{Status: models.TlogVerified, LogIndex: res.LogIndex, IntegratedAt: res.IntegratedAt}

	if !res.Proof {
		tl.Status, tl.Problem = models.TlogSignedTimestamp, errTlogProof.Error()
	}

	return tl, nil
}

// applyTlogPolicy turns the log result of a signature that verified into the
// repository's verdict: warn keeps it and reports a problem, require refuses it
// unless the log entry verified with an inclusion proof.
func applyTlogPolicy(t *Trust, out *Outcome) {
	if out.Tlog.Problem == "" {
		return
	}

	out.Reason = "transparency log: " + out.Tlog.Problem

	if t.tlog == TlogRequire {
		out.Verified = false
	}
}

// verifyCert accepts a keyless signature: the certificate chains to a trusted
// Fulcio root at time at, names a trusted identity, and its key made the signature.
func (v *Verifier) verifyCert(t *Trust, mat Material, at time.Time, check func(crypto.PublicKey) bool) error {
	if t.roots == nil {
		return errNoFulcio
	}

	inter := x509.NewCertPool()
	for _, c := range mat.Chain {
		inter.AddCert(c)
	}

	_, err := mat.Leaf.Verify(x509.VerifyOptions{
		Roots:         t.roots,
		Intermediates: inter,
		CurrentTime:   at,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning},
	})
	if err != nil {
		return fmt.Errorf("certificate does not chain to a trusted Fulcio root at %s: %w", at.UTC().Format(time.RFC3339), err)
	}

	signer, issuer := certIdentity(mat.Leaf)
	if !t.matches(issuer, certSANs(mat.Leaf)) {
		return fmt.Errorf("%w: %s issued by %s", errIdentity, signer, issuer)
	}

	if !check(mat.Leaf.PublicKey) {
		return errCertSig
	}

	return nil
}

// certSANs lists the identities a certificate carries: URIs and e-mail addresses.
func certSANs(c *x509.Certificate) []string {
	sans := make([]string, 0, len(c.URIs)+len(c.EmailAddresses))

	for _, u := range c.URIs {
		sans = append(sans, u.String())
	}

	return append(sans, c.EmailAddresses...)
}

// certIdentity returns the first SAN and the OIDC issuer extension of a
// Sigstore certificate.
func certIdentity(c *x509.Certificate) (string, string) {
	var subject string
	if sans := certSANs(c); len(sans) > 0 {
		subject = sans[0]
	}

	var issuer string

	for _, e := range c.Extensions {
		switch {
		case e.Id.Equal(oidIssuer(oidIssuerDERArc)):
			var s string
			if _, err := asn1.Unmarshal(e.Value, &s); err == nil {
				return subject, s
			}
		case e.Id.Equal(oidIssuer(oidIssuerRawArc)):
			issuer = string(e.Value)
		}
	}

	return subject, issuer
}
