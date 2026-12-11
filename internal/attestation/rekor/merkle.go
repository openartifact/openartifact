// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package rekor

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"math/bits"
)

// RFC 6962 / RFC 9162 domain separation prefixes of the Merkle tree hash.
const (
	leafPrefix = 0x00
	nodePrefix = 0x01
)

var (
	errProofIndex  = errors.New("the leaf index is outside the tree")
	errProofLength = errors.New("the audit path has the wrong length")
	errProofRoot   = errors.New("the audit path does not lead to the signed root hash")
)

func leafHash(body []byte) []byte {
	h := sha256.New()
	h.Write([]byte{leafPrefix})
	h.Write(body)

	return h.Sum(nil)
}

func nodeHash(left, right []byte) []byte {
	h := sha256.New()
	h.Write([]byte{nodePrefix})
	h.Write(left)
	h.Write(right)

	return h.Sum(nil)
}

// verifyInclusion recomputes the root of a tree of size leaves from the leaf at
// index and its audit path (RFC 9162, 2.1.3.2) and compares it with root.
func verifyInclusion(index, size uint64, leaf []byte, path [][]byte, root []byte) error {
	if index >= size {
		return errProofIndex
	}

	inner := bits.Len64(index ^ (size - 1))
	border := bits.OnesCount64(index >> uint(inner))

	if len(path) != inner+border {
		return errProofLength
	}

	res := leaf

	for i, h := range path[:inner] {
		if (index>>uint(i))&1 == 0 {
			res = nodeHash(res, h)
		} else {
			res = nodeHash(h, res)
		}
	}

	for _, h := range path[inner:] {
		res = nodeHash(h, res)
	}

	if !bytes.Equal(res, root) {
		return errProofRoot
	}

	return nil
}
