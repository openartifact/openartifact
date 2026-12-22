// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbps

import (
	"crypto"
	"crypto/md5" //nolint:gosec // G501: the fingerprint XBPS names a key file by is an MD5
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// DefaultKeyBits is the size of a generated signing key: what xbps-rindex
// documents (openssl genrsa 4096).
const DefaultKeyBits = 4096

// ErrBadDigest reports a digest that is not a SHA-256 sum.
var ErrBadDigest = errors.New("xbps: digest is not a SHA-256 sum")

// ErrBadKey is returned for a key that is not a usable RSA key.
var ErrBadKey = errors.New("xbps: invalid RSA key")

// PublicKey describes the key of a repository as index-meta.plist carries it.
type PublicKey struct {
	// PEM is the "PUBLIC KEY" (SubjectPublicKeyInfo) PEM block.
	PEM string
	// Bits is the modulus size.
	Bits int
	// SignedBy is the free text clients show when asking to trust the key.
	SignedBy string
}

// GenerateKey returns a new RSA key of bits bits.
func GenerateKey(bits int) (*rsa.PrivateKey, error) {
	k, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		return nil, fmt.Errorf("xbps: generate key: %w", err)
	}

	return k, nil
}

// MarshalPrivateKey encodes k as a PKCS#8 "PRIVATE KEY" PEM block.
func MarshalPrivateKey(k *rsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return nil, fmt.Errorf("xbps: marshal key: %w", err)
	}

	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// ParsePrivateKey decodes a PKCS#8 or PKCS#1 PEM private key (the openssl
// genrsa output xbps-rindex takes is either, by version).
func ParsePrivateKey(pemData []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(pemData)
	if block == nil {
		return nil, fmt.Errorf("%w: not PEM", ErrBadKey)
	}

	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}

	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadKey, err)
	}

	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%w: not an RSA key", ErrBadKey)
	}

	return rk, nil
}

// Describe returns the PublicKey of k, signed by signedBy.
func Describe(k *rsa.PublicKey, signedBy string) (PublicKey, error) {
	der, err := x509.MarshalPKIXPublicKey(k)
	if err != nil {
		return PublicKey{}, fmt.Errorf("xbps: marshal public key: %w", err)
	}

	return PublicKey{
		PEM:      string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})),
		Bits:     k.N.BitLen(),
		SignedBy: signedBy,
	}, nil
}

// SignDigest signs the SHA-256 digest of a package file (RSA PKCS#1 v1.5, what
// xbps-rindex sign-pkg stores in the .sig2: the raw signature bytes).
func SignDigest(k *rsa.PrivateKey, sha256Digest []byte) ([]byte, error) {
	if len(sha256Digest) != sha256.Size {
		return nil, fmt.Errorf("%w: %d bytes, want %d", ErrBadDigest, len(sha256Digest), sha256.Size)
	}

	sig, err := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, sha256Digest)
	if err != nil {
		return nil, fmt.Errorf("xbps: sign: %w", err)
	}

	return sig, nil
}

// Fingerprint is the identity XBPS gives a public key, and names the imported
// key file after (/var/db/xbps/keys/<fingerprint>.plist): the MD5 of the
// OpenSSH wire encoding of the key, as colon-separated hex.
func Fingerprint(k *rsa.PublicKey) string {
	blob := sshString([]byte("ssh-rsa"))
	blob = append(blob, sshMpint(big.NewInt(int64(k.E)))...)
	blob = append(blob, sshMpint(k.N)...)

	sum := md5.Sum(blob) //nolint:gosec // G401: the format's fingerprint, not a security boundary

	var sb strings.Builder

	for i, b := range sum {
		if i > 0 {
			sb.WriteByte(':')
		}

		fmt.Fprintf(&sb, "%02x", b)
	}

	return sb.String()
}

func sshString(b []byte) []byte {
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(b))), b...) //nolint:gosec // G115: key material is far below 4 GiB
}

// sshMpint encodes a positive integer as an SSH mpint: big endian, with a
// leading zero when the top bit is set.
func sshMpint(n *big.Int) []byte {
	b := n.Bytes()
	if len(b) > 0 && b[0]&0x80 != 0 {
		b = append([]byte{0}, b...)
	}

	return sshString(b)
}

// Signer signs the packages of one repository and describes its key.
type Signer struct {
	key *rsa.PrivateKey
	pub PublicKey
}

// NewSigner builds the signer of key; signedBy is the text index-meta.plist
// shows clients when they are asked to trust the key.
func NewSigner(key *rsa.PrivateKey, signedBy string) (*Signer, error) {
	pub, err := Describe(&key.PublicKey, signedBy)
	if err != nil {
		return nil, err
	}

	return &Signer{key: key, pub: pub}, nil
}

// Public describes the signer's key as index-meta.plist carries it.
func (s *Signer) Public() PublicKey { return s.pub }

// Fingerprint is the fingerprint of the signer's key.
func (s *Signer) Fingerprint() string { return Fingerprint(&s.key.PublicKey) }

// Sign signs the SHA-256 digest of a package file: the content of its .sig2.
func (s *Signer) Sign(sha256Digest []byte) ([]byte, error) { return SignDigest(s.key, sha256Digest) }
