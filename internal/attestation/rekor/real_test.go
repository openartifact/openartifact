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
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/openartifact/openartifact/internal/attestation/rekor"
)

// publicRekorKey is the key of the public Sigstore log (rekor.sigstore.dev).
func publicRekorKey(t *testing.T) *rekor.Keys {
	t.Helper()

	doc, err := os.ReadFile("testdata/rekor.sigstore.dev.pub")
	require.NoError(t, err)

	blk, _ := pem.Decode(doc)
	require.NotNil(t, blk)

	pub, err := x509.ParsePKIXPublicKey(blk.Bytes)
	require.NoError(t, err)

	sum := sha256.Sum256(blk.Bytes)

	return rekor.NewKeys([]rekor.Key{{ID: hex.EncodeToString(sum[:]), Public: pub}})
}

// publicEntry is entry 100000000 of the public log, as `GET /api/v1/log/entries?logIndex=` answers it.
func publicEntry(t *testing.T) rekor.Entry {
	t.Helper()

	raw, err := os.ReadFile("testdata/entry-100000000.json")
	require.NoError(t, err)

	var doc map[string]struct {
		Body           string `json:"body"`
		IntegratedTime int64  `json:"integratedTime"`
		LogID          string `json:"logID"`
		LogIndex       int64  `json:"logIndex"`
		Verification   struct {
			SET   string `json:"signedEntryTimestamp"`
			Proof struct {
				Checkpoint string   `json:"checkpoint"`
				Hashes     []string `json:"hashes"`
				LogIndex   int64    `json:"logIndex"`
				RootHash   string   `json:"rootHash"`
				TreeSize   int64    `json:"treeSize"`
			} `json:"inclusionProof"`
		} `json:"verification"`
	}

	require.NoError(t, json.Unmarshal(raw, &doc))
	require.Len(t, doc, 1)

	for _, w := range doc {
		body, err := base64.StdEncoding.DecodeString(w.Body)
		require.NoError(t, err)

		logID, err := hex.DecodeString(w.LogID)
		require.NoError(t, err)

		set, err := base64.StdEncoding.DecodeString(w.Verification.SET)
		require.NoError(t, err)

		root, err := hex.DecodeString(w.Verification.Proof.RootHash)
		require.NoError(t, err)

		p := &rekor.Proof{
			LogIndex: w.Verification.Proof.LogIndex, TreeSize: w.Verification.Proof.TreeSize, Root: root,
			Checkpoint: w.Verification.Proof.Checkpoint,
		}

		for _, h := range w.Verification.Proof.Hashes {
			b, err := hex.DecodeString(h)
			require.NoError(t, err)

			p.Hashes = append(p.Hashes, b)
		}

		return rekor.Entry{LogIndex: w.LogIndex, LogID: logID, IntegratedTime: w.IntegratedTime, Body: body, SET: set, Proof: p}
	}

	return rekor.Entry{}
}

func TestVerifyPublicLogEntry(t *testing.T) {
	keys, e := publicRekorKey(t), publicEntry(t)

	res, err := keys.Verify(&e)
	require.NoError(t, err)
	require.True(t, res.Proof)
	require.Equal(t, int64(100000000), res.LogIndex)
	require.Equal(t, time.Unix(1717601566, 0).UTC(), res.IntegratedAt)
}

func TestVerifyRejectsTamperedEntry(t *testing.T) {
	keys := publicRekorKey(t)

	tests := []struct {
		name   string
		mutate func(e *rekor.Entry)
	}{
		{"integrated time", func(e *rekor.Entry) { e.IntegratedTime++ }},
		{"log index", func(e *rekor.Entry) { e.LogIndex++ }},
		{"body", func(e *rekor.Entry) { e.Body = append(append([]byte{}, e.Body...), ' ') }},
		{"set", func(e *rekor.Entry) { e.SET = append([]byte{}, e.SET...); e.SET[len(e.SET)-1] ^= 1 }},
		{"proof leaf index", func(e *rekor.Entry) { p := *e.Proof; p.LogIndex++; e.Proof = &p }},
		{"proof hash", func(e *rekor.Entry) {
			p := *e.Proof
			p.Hashes = append([][]byte{}, p.Hashes...)
			p.Hashes[3] = append([]byte{}, p.Hashes[3]...)
			p.Hashes[3][0] ^= 1
			e.Proof = &p
		}},
		{"proof short", func(e *rekor.Entry) { p := *e.Proof; p.Hashes = p.Hashes[1:]; e.Proof = &p }},
		{"proof root", func(e *rekor.Entry) {
			p := *e.Proof
			p.Root = append([]byte{}, p.Root...)
			p.Root[0] ^= 1
			e.Proof = &p
		}},
		{"no checkpoint", func(e *rekor.Entry) { p := *e.Proof; p.Checkpoint = ""; e.Proof = &p }},
		{"checkpoint size", func(e *rekor.Entry) {
			p := *e.Proof
			p.TreeSize++
			e.Proof = &p
		}},
		{"unknown log", func(e *rekor.Entry) { e.LogID = make([]byte, 32) }},
		{"no evidence", func(e *rekor.Entry) { e.SET, e.Proof = nil, nil }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := publicEntry(t)
			tc.mutate(&e)

			_, err := keys.Verify(&e)
			require.Error(t, err)
		})
	}
}

func TestVerifyAcceptsEvidenceAlone(t *testing.T) {
	keys := publicRekorKey(t)

	withoutProof := publicEntry(t)
	withoutProof.Proof = nil

	res, err := keys.Verify(&withoutProof)
	require.NoError(t, err)
	require.False(t, res.Proof)
	require.False(t, res.IntegratedAt.IsZero())

	withoutSET := publicEntry(t)
	withoutSET.SET = nil

	res, err = keys.Verify(&withoutSET)
	require.NoError(t, err)
	require.True(t, res.Proof)
	require.True(t, res.IntegratedAt.IsZero(), "an inclusion proof alone authenticates no time")
}
