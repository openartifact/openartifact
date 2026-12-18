// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package rekor verifies Sigstore Rekor transparency log entries offline: the
// signed entry timestamp (SET), the Merkle inclusion proof and the signed
// checkpoint it leads to, and that the entry records the very signature being
// judged. It never talks to a log: everything it checks travels in the Sigstore
// bundle (or the legacy cosign bundle annotation) next to the signature, and
// the only trust root is the log's public key.
package rekor
