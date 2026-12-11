// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package rekor

import (
	"crypto"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/attest"
)

// Key is a trusted log public key. ID is the hex SHA-256 of its DER encoding,
// the log id entries name it by.
type Key struct {
	ID     string
	Public crypto.PublicKey
}

// Keys is the set of logs a repository trusts.
type Keys struct {
	byID map[string]crypto.PublicKey
}

// NewKeys returns the trust in the given logs.
func NewKeys(keys []Key) *Keys {
	k := &Keys{byID: make(map[string]crypto.PublicKey, len(keys))}
	for _, key := range keys {
		k.byID[key.ID] = key.Public
	}

	return k
}

// Result is what a verified entry proves.
type Result struct {
	// LogIndex is the global index of the entry.
	LogIndex int64
	// IntegratedAt is the time the log signed it integrated the entry at; zero
	// when the entry carries no signed entry timestamp, so no authenticated time.
	IntegratedAt time.Time
	// Proof is true when an inclusion proof under a signed checkpoint verified;
	// false when only the signed entry timestamp did.
	Proof bool
}

// Errors of Verify.
var (
	errUnknownLog         = errors.New("the entry is from a log the repository does not trust")
	errNoEvidence         = errors.New("the entry carries neither a signed entry timestamp nor an inclusion proof")
	errSET                = errors.New("the signed entry timestamp does not verify")
	errNoCheckpoint       = errors.New("the inclusion proof has no signed checkpoint")
	errCheckpoint         = errors.New("the checkpoint is not signed by the log")
	errCheckpointFmt      = errors.New("the checkpoint is malformed")
	errCheckpointMismatch = errors.New("the checkpoint does not match the inclusion proof")
	errProofShape         = errors.New("the inclusion proof is malformed")
)

// maxProofHashes bounds the audit path: a tree of 2^63 leaves has 63 levels.
const maxProofHashes = 64

// Verify checks one entry against the trusted logs: the log id must name a
// trusted key, the signed entry timestamp (when present) must verify, and the
// inclusion proof (when present) must lead from the entry to a root the log
// signed in a checkpoint. At least one of the two must be present. It does not
// judge the time against a clock and does not check that the entry is about a
// signature: see Entry.Bind.
func (k *Keys) Verify(e *Entry) (Result, error) {
	pub, ok := k.byID[hex.EncodeToString(e.LogID)]
	if !ok {
		return Result{}, errUnknownLog
	}

	if len(e.SET) == 0 && e.Proof == nil {
		return Result{}, errNoEvidence
	}

	res := Result{LogIndex: e.LogIndex}

	if len(e.SET) > 0 {
		if !attest.VerifySignature(pub, setMessage(e), e.SET) {
			return Result{}, errSET
		}

		res.IntegratedAt = time.Unix(e.IntegratedTime, 0).UTC()
	}

	if e.Proof != nil {
		if err := verifyProof(pub, e); err != nil {
			return Result{}, err
		}

		res.Proof = true
	}

	return res, nil
}

// setMessage is what the log signs for a signed entry timestamp: the canonical
// (sorted keys, no whitespace) JSON of the entry's body, integrated time, log
// id and log index.
func setMessage(e *Entry) []byte {
	var b strings.Builder

	b.WriteString(`{"body":"`)
	b.WriteString(base64.StdEncoding.EncodeToString(e.Body))
	b.WriteString(`","integratedTime":`)
	b.WriteString(strconv.FormatInt(e.IntegratedTime, 10))
	b.WriteString(`,"logID":"`)
	b.WriteString(hex.EncodeToString(e.LogID))
	b.WriteString(`","logIndex":`)
	b.WriteString(strconv.FormatInt(e.LogIndex, 10))
	b.WriteString(`}`)

	return []byte(b.String())
}

func verifyProof(pub crypto.PublicKey, e *Entry) error {
	p := e.Proof

	if p.LogIndex < 0 || p.TreeSize <= 0 || len(p.Hashes) > maxProofHashes {
		return errProofShape
	}

	if p.Checkpoint == "" {
		return errNoCheckpoint
	}

	if err := verifyInclusion(uint64(p.LogIndex), uint64(p.TreeSize), leafHash(e.Body), p.Hashes, p.Root); err != nil {
		return fmt.Errorf("inclusion proof: %w", err)
	}

	return verifyCheckpoint(pub, p)
}

// verifyCheckpoint reads a signed note (origin, tree size and root hash lines, a
// blank line, then "— <name> <base64 of a 4 byte key hint and the signature>"
// lines), checks the log's signature over the text and that it commits to the
// tree the proof is about.
func verifyCheckpoint(pub crypto.PublicKey, p *Proof) error {
	i := strings.LastIndex(p.Checkpoint, "\n\n")
	if i < 0 {
		return errCheckpointFmt
	}

	text, sigs := p.Checkpoint[:i+1], p.Checkpoint[i+2:]

	if !checkpointSigned(pub, []byte(text), sigs) {
		return errCheckpoint
	}

	lines := strings.Split(text, "\n")
	if len(lines) < 4 {
		return errCheckpointFmt
	}

	size, err := strconv.ParseInt(lines[1], 10, 64)
	if err != nil {
		return errCheckpointFmt
	}

	root, err := base64.StdEncoding.DecodeString(lines[2])
	if err != nil {
		return errCheckpointFmt
	}

	if size != p.TreeSize || subtle.ConstantTimeCompare(root, p.Root) != 1 {
		return errCheckpointMismatch
	}

	return nil
}

// signaturePrefix starts every signature line of a signed note (an em dash and a space).
const signaturePrefix = "— "

func checkpointSigned(pub crypto.PublicKey, text []byte, sigs string) bool {
	for line := range strings.SplitSeq(sigs, "\n") {
		rest, ok := strings.CutPrefix(line, signaturePrefix)
		if !ok {
			continue
		}

		_, enc, ok := strings.Cut(rest, " ")
		if !ok {
			continue
		}

		raw, err := base64.StdEncoding.DecodeString(enc)
		if err != nil || len(raw) <= 4 {
			continue
		}

		if attest.VerifySignature(pub, text, raw[4:]) {
			return true
		}
	}

	return false
}
