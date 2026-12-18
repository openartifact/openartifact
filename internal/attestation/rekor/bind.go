// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package rekor

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/openartifact/openartifact/internal/attest"
)

// Form says what was signed, and so which entry kinds can record it.
type Form int

const (
	// Blob is a detached signature over a blob (a cosign signature layer): a hashedrekord entry.
	Blob Form = iota
	// Envelope is a DSSE envelope: a dsse or intoto entry.
	Envelope
)

// Binding is what an entry must say to be about a given signature.
type Binding struct {
	Form Form
	// Digest is the SHA-256 of the signed blob, or of the decoded payload of the DSSE envelope.
	Digest [sha256.Size]byte
	// Signatures are the raw signatures of the blob or the envelope.
	Signatures [][]byte
}

var (
	errBodyFormat    = errors.New("the entry body is not a Rekor entry")
	errBodyKind      = errors.New("the entry is of a kind that does not record this signature")
	errBodyDigest    = errors.New("the entry records another digest than the signed content")
	errBodySignature = errors.New("the entry records another signature than the one being verified")
)

type bodyDoc struct {
	Kind string          `json:"kind"`
	Spec json.RawMessage `json:"spec"`
}

type hashDoc struct {
	Algorithm string `json:"algorithm"`
	Value     string `json:"value"`
}

type hashedRekordSpec struct {
	Data struct {
		Hash hashDoc `json:"hash"`
	} `json:"data"`
	Signature struct {
		Content []byte `json:"content"`
	} `json:"signature"`
}

type dsseSpec struct {
	PayloadHash hashDoc `json:"payloadHash"`
	Signatures  []struct {
		Signature []byte `json:"signature"`
	} `json:"signatures"`
}

type intotoSpec struct {
	Content struct {
		PayloadHash hashDoc `json:"payloadHash"`
		Envelope    struct {
			Signatures []struct {
				Sig []byte `json:"sig"`
			} `json:"signatures"`
		} `json:"envelope"`
	} `json:"content"`
}

// Bind checks that the entry records the signature of b: the kind of the entry
// matches how it was signed, its hash is the digest of the signed content and
// one of its signatures is one of b's. Without it a valid entry of another
// signature would vouch for this one.
func (e *Entry) Bind(b *Binding) error {
	var doc bodyDoc
	if err := json.Unmarshal(e.Body, &doc); err != nil {
		return fmt.Errorf("%w: %w", errBodyFormat, err)
	}

	var (
		hash hashDoc
		sigs [][]byte
	)

	switch {
	case doc.Kind == "hashedrekord" && b.Form == Blob:
		var s hashedRekordSpec
		if err := json.Unmarshal(doc.Spec, &s); err != nil {
			return fmt.Errorf("%w: %w", errBodyFormat, err)
		}

		hash, sigs = s.Data.Hash, [][]byte{s.Signature.Content}
	case doc.Kind == "dsse" && b.Form == Envelope:
		var s dsseSpec
		if err := json.Unmarshal(doc.Spec, &s); err != nil {
			return fmt.Errorf("%w: %w", errBodyFormat, err)
		}

		hash = s.PayloadHash
		for _, sg := range s.Signatures {
			sigs = append(sigs, sg.Signature)
		}
	case doc.Kind == "intoto" && b.Form == Envelope:
		var s intotoSpec
		if err := json.Unmarshal(doc.Spec, &s); err != nil {
			return fmt.Errorf("%w: %w", errBodyFormat, err)
		}

		hash = s.Content.PayloadHash
		for _, sg := range s.Content.Envelope.Signatures {
			sigs = append(sigs, sg.Sig)
		}
	default:
		return fmt.Errorf("%w: %q", errBodyKind, doc.Kind)
	}

	if !strings.EqualFold(hash.Algorithm, "sha256") || !strings.EqualFold(hash.Value, hex.EncodeToString(b.Digest[:])) {
		return errBodyDigest
	}

	if !sameSignature(sigs, b.Signatures) {
		return errBodySignature
	}

	return nil
}

// sameSignature reports whether a recorded signature is one of the wanted ones.
// An intoto entry records the base64 text of the DSSE signature rather than its
// bytes, so a recorded value counts when its base64 decoding is the signature too.
func sameSignature(recorded, want [][]byte) bool {
	for _, r := range recorded {
		inner, err := attest.DecodeBase64(string(r))

		for _, w := range want {
			if bytes.Equal(r, w) || (err == nil && bytes.Equal(inner, w)) {
				return true
			}
		}
	}

	return false
}
