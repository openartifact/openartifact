// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package rekor_test

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/openartifact/openartifact/internal/attestation/rekor"
	"github.com/openartifact/openartifact/internal/attestation/rekortest"
)

func keysOf(t *testing.T, l *rekortest.Log) *rekor.Keys {
	t.Helper()

	blk, _ := pem.Decode([]byte(l.KeyPEM()))
	pub, err := x509.ParsePKIXPublicKey(blk.Bytes)
	require.NoError(t, err)

	return rekor.NewKeys([]rekor.Key{{ID: l.ID(), Public: pub}})
}

func entryOf(t *testing.T, wire map[string]any) rekor.Entry {
	t.Helper()

	raw, err := json.Marshal([]any{wire})
	require.NoError(t, err)

	entries, err := rekor.ParseBundleEntries(raw)
	require.NoError(t, err)
	require.Len(t, entries, 1)

	return entries[0]
}

// Every tree shape: a leaf on the left or right edge, in the middle, in a tree
// that is not a power of two.
func TestInclusionProofsOfAllTreeShapes(t *testing.T) {
	for fillers := range 20 {
		l := rekortest.New(t, fillers)
		e := entryOf(t, l.Add([]byte(`{"kind":"hashedrekord"}`), rekortest.Options{}))

		res, err := keysOf(t, l).Verify(&e)
		require.NoError(t, err, "tree of %d leaves", fillers+1)
		require.True(t, res.Proof)
	}
}

func TestVerifyEntryEvidence(t *testing.T) {
	at := time.Unix(1_700_000_000, 0).UTC()

	tests := []struct {
		name    string
		opts    rekortest.Options
		proof   bool
		timed   bool
		wantErr bool
	}{
		{"proof and set", rekortest.Options{IntegratedAt: at}, true, true, false},
		{"set only", rekortest.Options{IntegratedAt: at, NoProof: true}, false, true, false},
		{"proof only", rekortest.Options{IntegratedAt: at, NoSET: true}, true, false, false},
		{"nothing", rekortest.Options{IntegratedAt: at, NoSET: true, NoProof: true}, false, false, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			l := rekortest.New(t, 4)
			e := entryOf(t, l.Add([]byte(`{}`), tc.opts))

			res, err := keysOf(t, l).Verify(&e)
			if tc.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			require.Equal(t, tc.proof, res.Proof)

			if tc.timed {
				require.Equal(t, at, res.IntegratedAt)
			} else {
				require.True(t, res.IntegratedAt.IsZero())
			}
		})
	}
}

func TestVerifyRejectsAnotherLogsKey(t *testing.T) {
	a, b := rekortest.New(t, 3), rekortest.New(t, 3)
	e := entryOf(t, a.Add([]byte(`{}`), rekortest.Options{}))

	_, err := keysOf(t, b).Verify(&e)
	require.Error(t, err)
}

func TestLegacyBundle(t *testing.T) {
	l := rekortest.New(t, 2)
	at := time.Unix(1_700_000_000, 0).UTC()
	body := []byte(`{"kind":"hashedrekord"}`)

	e, err := rekor.ParseLegacyBundle(l.LegacyBundle(body, at))
	require.NoError(t, err)

	res, err := keysOf(t, l).Verify(&e)
	require.NoError(t, err)
	require.False(t, res.Proof)
	require.Equal(t, at, res.IntegratedAt)

	e.IntegratedTime++
	_, err = keysOf(t, l).Verify(&e)
	require.Error(t, err)

	_, err = rekor.ParseLegacyBundle(`{"SignedEntryTimestamp":"","Payload":{}}`)
	require.Error(t, err)
}

func TestBind(t *testing.T) {
	payload := []byte("signed content")
	digest := sha256.Sum256(payload)
	other := sha256.Sum256([]byte("something else"))
	sig, wrongSig := []byte("signature-bytes"), []byte("another-signature")

	tests := []struct {
		name    string
		body    []byte
		binding rekor.Binding
		ok      bool
	}{
		{
			"hashedrekord",
			rekortest.HashedRekord(digest, sig),
			rekor.Binding{Form: rekor.Blob, Digest: digest, Signatures: [][]byte{sig}},
			true,
		},
		{
			"hashedrekord other digest",
			rekortest.HashedRekord(other, sig),
			rekor.Binding{Form: rekor.Blob, Digest: digest, Signatures: [][]byte{sig}},
			false,
		},
		{
			"hashedrekord other signature",
			rekortest.HashedRekord(digest, wrongSig),
			rekor.Binding{Form: rekor.Blob, Digest: digest, Signatures: [][]byte{sig}},
			false,
		},
		{
			"hashedrekord for an envelope",
			rekortest.HashedRekord(digest, sig),
			rekor.Binding{Form: rekor.Envelope, Digest: digest, Signatures: [][]byte{sig}},
			false,
		},
		{
			"dsse",
			rekortest.DSSE(digest, wrongSig, sig),
			rekor.Binding{Form: rekor.Envelope, Digest: digest, Signatures: [][]byte{sig}},
			true,
		},
		{
			"dsse other digest",
			rekortest.DSSE(other, sig),
			rekor.Binding{Form: rekor.Envelope, Digest: digest, Signatures: [][]byte{sig}},
			false,
		},
		{
			"dsse other signature",
			rekortest.DSSE(digest, wrongSig),
			rekor.Binding{Form: rekor.Envelope, Digest: digest, Signatures: [][]byte{sig}},
			false,
		},
		{"dsse for a blob", rekortest.DSSE(digest, sig), rekor.Binding{Form: rekor.Blob, Digest: digest, Signatures: [][]byte{sig}}, false},
		{"intoto", rekortest.InToto(digest, sig), rekor.Binding{Form: rekor.Envelope, Digest: digest, Signatures: [][]byte{sig}}, true},
		{
			"intoto other signature",
			rekortest.InToto(digest, wrongSig),
			rekor.Binding{Form: rekor.Envelope, Digest: digest, Signatures: [][]byte{sig}},
			false,
		},
		{"not json", []byte("nope"), rekor.Binding{Form: rekor.Envelope, Digest: digest, Signatures: [][]byte{sig}}, false},
		{
			"unknown kind",
			[]byte(`{"kind":"rpm","spec":{}}`),
			rekor.Binding{Form: rekor.Envelope, Digest: digest, Signatures: [][]byte{sig}},
			false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := rekor.Entry{Body: tc.body}

			err := e.Bind(&tc.binding)
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

// The real entry records a signature over a digest: Bind reads what the public log stores.
func TestBindPublicLogEntry(t *testing.T) {
	e := publicEntry(t)

	var body struct {
		Spec struct {
			Data struct {
				Hash struct {
					Value string `json:"value"`
				} `json:"hash"`
			} `json:"data"`
			Signature struct {
				Content string `json:"content"`
			} `json:"signature"`
		} `json:"spec"`
	}

	require.NoError(t, json.Unmarshal(e.Body, &body))

	raw, err := hex.DecodeString(body.Spec.Data.Hash.Value)
	require.NoError(t, err)

	sig, err := base64.StdEncoding.DecodeString(body.Spec.Signature.Content)
	require.NoError(t, err)

	b := rekor.Binding{Form: rekor.Blob, Signatures: [][]byte{sig}}
	copy(b.Digest[:], raw)
	require.NoError(t, e.Bind(&b))

	b.Digest[0] ^= 1
	require.Error(t, e.Bind(&b))
}
