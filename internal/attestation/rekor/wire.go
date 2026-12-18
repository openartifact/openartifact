// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package rekor

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

// maxEntries bounds how many log entries of one bundle are read.
const maxEntries = 16

// Int64 is an integer that protobuf JSON writes as a string and other writers
// as a number.
type Int64 int64

// UnmarshalJSON reads "123" or 123.
func (i *Int64) UnmarshalJSON(b []byte) error {
	s := string(bytes.Trim(bytes.TrimSpace(b), `"`))

	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return fmt.Errorf("not an integer: %q", s) //nolint:err113 // reported to the user verbatim
	}

	*i = Int64(n)

	return nil
}

// Entry is a transparency log entry as a Sigstore bundle or a legacy cosign
// bundle carries it. Nothing in it is trusted until Keys.Verify checked it.
type Entry struct {
	// LogIndex is the global index of the entry in the log.
	LogIndex int64
	// LogID is the id of the log: the SHA-256 of its DER public key.
	LogID []byte
	// IntegratedTime is the Unix time the log claims to have integrated the entry at;
	// it is only a fact when SET verifies.
	IntegratedTime int64
	// Body is the canonicalized entry: the JSON document the log stored.
	Body []byte
	// SET is the signed entry timestamp, the log's promise to include the entry; nil when absent.
	SET []byte
	// Proof is the inclusion proof; nil when absent.
	Proof *Proof
}

// Proof is the audit path of an entry and the signed checkpoint that anchors it.
type Proof struct {
	// LogIndex is the index of the leaf in the tree the checkpoint covers (not the global index of a sharded log).
	LogIndex int64
	TreeSize int64
	Root     []byte
	Hashes   [][]byte
	// Checkpoint is the signed note ("origin, size, root hash" and the log's signature).
	Checkpoint string
}

// Wire is one element of the tlogEntries of a Sigstore bundle (v0.3).
type Wire struct {
	LogIndex Int64 `json:"logIndex"`
	LogID    *struct {
		KeyID []byte `json:"keyId"`
	} `json:"logId"`
	IntegratedTime   Int64 `json:"integratedTime"`
	InclusionPromise *struct {
		SignedEntryTimestamp []byte `json:"signedEntryTimestamp"`
	} `json:"inclusionPromise"`
	InclusionProof *struct {
		LogIndex   Int64    `json:"logIndex"`
		RootHash   []byte   `json:"rootHash"`
		TreeSize   Int64    `json:"treeSize"`
		Hashes     [][]byte `json:"hashes"`
		Checkpoint *struct {
			Envelope string `json:"envelope"`
		} `json:"checkpoint"`
	} `json:"inclusionProof"`
	CanonicalizedBody []byte `json:"canonicalizedBody"`
}

// Entry converts the wire form.
func (w *Wire) Entry() Entry {
	e := Entry{LogIndex: int64(w.LogIndex), IntegratedTime: int64(w.IntegratedTime), Body: w.CanonicalizedBody}

	if w.LogID != nil {
		e.LogID = w.LogID.KeyID
	}

	if w.InclusionPromise != nil {
		e.SET = w.InclusionPromise.SignedEntryTimestamp
	}

	if p := w.InclusionProof; p != nil {
		e.Proof = &Proof{LogIndex: int64(p.LogIndex), TreeSize: int64(p.TreeSize), Root: p.RootHash, Hashes: p.Hashes}
		if p.Checkpoint != nil {
			e.Proof.Checkpoint = p.Checkpoint.Envelope
		}
	}

	return e
}

// ParseBundleEntries reads the tlogEntries array of a Sigstore bundle.
func ParseBundleEntries(raw json.RawMessage) ([]Entry, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}

	var wire []Wire
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil, fmt.Errorf("read tlogEntries: %w", err)
	}

	if len(wire) > maxEntries {
		wire = wire[:maxEntries]
	}

	out := make([]Entry, 0, len(wire))
	for i := range wire {
		out = append(out, wire[i].Entry())
	}

	return out, nil
}

// legacyBundle is the "dev.sigstore.cosign/bundle" annotation cosign (before
// Sigstore bundles) puts on a signature layer: the signed entry timestamp and
// the log entry it covers, without an inclusion proof.
type legacyBundle struct {
	SignedEntryTimestamp []byte `json:"SignedEntryTimestamp"`
	Payload              struct {
		Body           []byte `json:"body"`
		IntegratedTime Int64  `json:"integratedTime"`
		LogIndex       Int64  `json:"logIndex"`
		LogID          string `json:"logID"`
	} `json:"Payload"`
}

var errLegacyBundle = errors.New("the cosign bundle holds no signed entry timestamp or entry")

// ParseLegacyBundle reads the value of the "dev.sigstore.cosign/bundle" annotation.
func ParseLegacyBundle(doc string) (Entry, error) {
	var b legacyBundle
	if err := json.Unmarshal([]byte(doc), &b); err != nil {
		return Entry{}, fmt.Errorf("read the cosign bundle: %w", err)
	}

	if len(b.SignedEntryTimestamp) == 0 || len(b.Payload.Body) == 0 {
		return Entry{}, errLegacyBundle
	}

	id, err := hex.DecodeString(b.Payload.LogID)
	if err != nil {
		return Entry{}, fmt.Errorf("read the cosign bundle: logID: %w", err)
	}

	return Entry{
		LogIndex:       int64(b.Payload.LogIndex),
		LogID:          id,
		IntegratedTime: int64(b.Payload.IntegratedTime),
		Body:           b.Payload.Body,
		SET:            b.SignedEntryTimestamp,
	}, nil
}
