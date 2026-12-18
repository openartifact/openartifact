// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package rekortest is an in-memory Rekor transparency log for tests: it
// signs entries, checkpoints and inclusion proofs the way the public log does,
// so a bundle with a log entry can be built without the network. It has no
// dependency on the verifier it is used to test.
package rekortest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"strconv"
	"testing"
	"time"
)

// Log is a transparency log with one signing key.
type Log struct {
	key    *ecdsa.PrivateKey
	der    []byte
	id     []byte
	leaves [][]byte
}

// New returns a log that already holds fillers entries, so that the inclusion
// proofs of later ones are not trivial.
func New(tb testing.TB, fillers int) *Log {
	tb.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}

	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		tb.Fatal(err)
	}

	sum := sha256.Sum256(der)
	l := &Log{key: key, der: der, id: sum[:]}

	for i := range fillers {
		l.leaves = append(l.leaves, leafHash([]byte("filler "+strconv.Itoa(i))))
	}

	return l
}

// KeyPEM is the log's public key, as a repository's trust lists it.
func (l *Log) KeyPEM() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: l.der}))
}

// ID is the log id: the hex SHA-256 of the DER public key.
func (l *Log) ID() string { return hex.EncodeToString(l.id) }

// Options shape the entry Add returns.
type Options struct {
	// IntegratedAt is the time the log integrated the entry; zero is now.
	IntegratedAt time.Time
	// NoSET leaves out the signed entry timestamp.
	NoSET bool
	// NoProof leaves out the inclusion proof.
	NoProof bool
}

func (l *Log) sign(msg []byte) []byte {
	h := sha256.Sum256(msg)

	sig, err := ecdsa.SignASN1(rand.Reader, l.key, h[:])
	if err != nil {
		panic(err)
	}

	return sig
}

// Add appends the entry body to the log and returns the tlogEntries element of a
// Sigstore bundle (v0.3) for it.
func (l *Log) Add(body []byte, o Options) map[string]any {
	at := o.IntegratedAt
	if at.IsZero() {
		at = time.Now()
	}

	index := len(l.leaves)
	l.leaves = append(l.leaves, leafHash(body))

	e := map[string]any{
		"logIndex":          strconv.Itoa(index + 1000),
		"logId":             map[string]any{"keyId": base64.StdEncoding.EncodeToString(l.id)},
		"kindVersion":       map[string]any{"kind": "x", "version": "0.0.1"},
		"integratedTime":    strconv.FormatInt(at.Unix(), 10),
		"canonicalizedBody": base64.StdEncoding.EncodeToString(body),
	}

	if !o.NoSET {
		e["inclusionPromise"] = map[string]any{
			"signedEntryTimestamp": base64.StdEncoding.EncodeToString(l.set(body, at.Unix(), int64(index+1000))),
		}
	}

	if !o.NoProof {
		e["inclusionProof"] = l.proof(index)
	}

	return e
}

func (l *Log) set(body []byte, integrated, index int64) []byte {
	msg := fmt.Sprintf(`{"body":%q,"integratedTime":%d,"logID":%q,"logIndex":%d}`,
		base64.StdEncoding.EncodeToString(body), integrated, l.ID(), index)

	return l.sign([]byte(msg))
}

func (l *Log) proof(index int) map[string]any {
	path := auditPath(index, l.leaves)
	hashes := make([]string, len(path))

	for i, h := range path {
		hashes[i] = base64.StdEncoding.EncodeToString(h)
	}

	root := treeHash(l.leaves)
	text := fmt.Sprintf("rekor.test - 1\n%d\n%s\n", len(l.leaves), base64.StdEncoding.EncodeToString(root))
	note := text + "\n— rekor.test " + base64.StdEncoding.EncodeToString(append(l.id[:4:4], l.sign([]byte(text))...)) + "\n"

	return map[string]any{
		"logIndex":   strconv.Itoa(index),
		"rootHash":   base64.StdEncoding.EncodeToString(root),
		"treeSize":   strconv.Itoa(len(l.leaves)),
		"hashes":     hashes,
		"checkpoint": map[string]any{"envelope": note},
	}
}

// LegacyBundle is the value of the "dev.sigstore.cosign/bundle" annotation
// cosign writes: the signed entry timestamp over the entry, no inclusion proof.
func (l *Log) LegacyBundle(body []byte, integrated time.Time) string {
	index := int64(len(l.leaves) + 1000)
	l.leaves = append(l.leaves, leafHash(body))

	doc, err := json.Marshal(map[string]any{
		"SignedEntryTimestamp": base64.StdEncoding.EncodeToString(l.set(body, integrated.Unix(), index)),
		"Payload": map[string]any{
			"body": base64.StdEncoding.EncodeToString(body), "integratedTime": integrated.Unix(),
			"logIndex": index, "logID": l.ID(),
		},
	})
	if err != nil {
		panic(err)
	}

	return string(doc)
}

// HashedRekord is the body of the entry of a detached signature over a blob.
func HashedRekord(blobSHA256 [32]byte, sig []byte) []byte {
	return mustJSON(map[string]any{
		"apiVersion": "0.0.1", "kind": "hashedrekord",
		"spec": map[string]any{
			"data":      map[string]any{"hash": map[string]any{"algorithm": "sha256", "value": hex.EncodeToString(blobSHA256[:])}},
			"signature": map[string]any{"content": base64.StdEncoding.EncodeToString(sig)},
		},
	})
}

// DSSE is the body of a dsse entry: the digest of the decoded payload and the signatures.
func DSSE(payloadSHA256 [32]byte, sigs ...[]byte) []byte {
	var list []map[string]any
	for _, s := range sigs {
		list = append(list, map[string]any{"signature": base64.StdEncoding.EncodeToString(s), "verifier": "x"})
	}

	return mustJSON(map[string]any{
		"apiVersion": "0.0.1", "kind": "dsse",
		"spec": map[string]any{
			"payloadHash": map[string]any{"algorithm": "sha256", "value": hex.EncodeToString(payloadSHA256[:])},
			"signatures":  list,
		},
	})
}

// InToto is the body of an intoto (0.0.2) entry, which records the base64 text
// of a DSSE signature rather than its bytes.
func InToto(payloadSHA256 [32]byte, sigs ...[]byte) []byte {
	var list []map[string]any
	for _, s := range sigs {
		text := base64.StdEncoding.EncodeToString(s)
		list = append(list, map[string]any{"sig": base64.StdEncoding.EncodeToString([]byte(text)), "publicKey": "x"})
	}

	return mustJSON(map[string]any{
		"apiVersion": "0.0.2", "kind": "intoto",
		"spec": map[string]any{"content": map[string]any{
			"payloadHash": map[string]any{"algorithm": "sha256", "value": hex.EncodeToString(payloadSHA256[:])},
			"envelope":    map[string]any{"signatures": list},
		}},
	})
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}

	return b
}

func leafHash(body []byte) []byte {
	h := sha256.New()
	h.Write([]byte{0})
	h.Write(body)

	return h.Sum(nil)
}

func nodeHash(l, r []byte) []byte {
	h := sha256.New()
	h.Write([]byte{1})
	h.Write(l)
	h.Write(r)

	return h.Sum(nil)
}

// treeHash is the Merkle tree hash of leaf hashes (RFC 6962, 2.1).
func treeHash(leaves [][]byte) []byte {
	switch len(leaves) {
	case 0:
		sum := sha256.Sum256(nil)
		return sum[:]
	case 1:
		return leaves[0]
	}

	k := split(len(leaves))

	return nodeHash(treeHash(leaves[:k]), treeHash(leaves[k:]))
}

// split is the largest power of two smaller than n.
func split(n int) int {
	k := 1
	for k<<1 < n {
		k <<= 1
	}

	return k
}

// auditPath is the inclusion proof of leaf m (RFC 6962, 2.1.1).
func auditPath(m int, leaves [][]byte) [][]byte {
	if len(leaves) <= 1 {
		return nil
	}

	k := split(len(leaves))
	if m < k {
		return append(auditPath(m, leaves[:k]), treeHash(leaves[k:]))
	}

	return append(auditPath(m-k, leaves[k:]), treeHash(leaves[:k]))
}
