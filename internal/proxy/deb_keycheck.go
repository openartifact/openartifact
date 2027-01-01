// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
	pgperrors "github.com/ProtonMail/go-crypto/openpgp/errors"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/openartifact/openartifact/internal/database/models"
)

// KeyStatus is the outcome of checking the signing key of an upstream.
type KeyStatus string

const (
	// KeyUnset: the repository names no signing key.
	KeyUnset KeyStatus = "unset"
	// KeyValid: the key verifies every suite checked.
	KeyValid KeyStatus = "valid"
	// KeyUnchecked: the key is usable, but no signed suite is cached yet.
	KeyUnchecked KeyStatus = "unchecked"
	// KeyIncomplete: the key verifies the suites checked, but not all were.
	KeyIncomplete KeyStatus = "incomplete"
	// KeyExpired: the key, or the signature made with it, has expired.
	KeyExpired KeyStatus = "expired"
	// KeyRevoked: the owner revoked the key.
	KeyRevoked KeyStatus = "revoked"
	// KeyMismatch: the key did not sign what the upstream serves.
	KeyMismatch KeyStatus = "mismatch"
	// KeyUnsupported: the file holds a public key this server cannot use.
	KeyUnsupported KeyStatus = "unsupported"
	// KeyNotAKey: the file is no OpenPGP public key.
	KeyNotAKey KeyStatus = "not_a_key"
	// KeyNotFound: the key's address answers 404.
	KeyNotFound KeyStatus = "not_found"
	// KeyUnreachable: the key could not be fetched.
	KeyUnreachable KeyStatus = "unreachable"
)

const (
	// maxKeyCheckSuites bounds the suites one check verifies.
	maxKeyCheckSuites = 10
	// maxKeyCheckPaths bounds the cached signature files searched for suites.
	maxKeyCheckPaths = 5000
	// maxKeyCheckRelease caps a Release file read for a check.
	maxKeyCheckRelease = 8 << 20
)

var errNoSignature = errors.New("no OpenPGP signature")

// UpstreamKey is one public key of an upstream's key file.
type UpstreamKey struct {
	// Fingerprint is upper-case hex, to compare with the one the vendor documents.
	Fingerprint string
	UserID      string
	// Status is KeyValid, KeyExpired or KeyRevoked.
	Status KeyStatus
	// ExpiresAt is the zero time for a key that does not expire.
	ExpiresAt time.Time
}

// KeyFileCheck is the check of one key file.
type KeyFileCheck struct {
	URL string
	// Status is KeyValid as long as one of its keys can sign.
	Status KeyStatus
	Keys   []UpstreamKey
}

// SuiteCheck is the check of the signatures of one suite. An archive signs each
// release with keys of its own.
type SuiteCheck struct {
	Suite  string
	Status KeyStatus
	// SignedBy are the fingerprints of the configured keys that signed it.
	SignedBy []string
	// Missing are the keys that signed it and are not configured. A subkey is
	// named by its own fingerprint: the signature does not tell its primary key.
	Missing []string
}

// UpstreamKeyCheck is what CheckUpstreamKeys found.
type UpstreamKeyCheck struct {
	Status KeyStatus
	Files  []KeyFileCheck
	Suites []SuiteCheck
	// Incomplete is set when a limit kept cached suites out of Suites.
	Incomplete bool
}

// CheckUpstreamKeys checks the signing keys a deb proxy repository hands its
// clients: that they can be fetched, are usable now, and made the signatures of
// the suites in the cache. It cannot tell whose keys they are: that takes
// comparing the fingerprints with the vendor's. The error is a failure of this
// server.
func (s *Service) CheckUpstreamKeys(ctx context.Context, repo *models.Repository) (UpstreamKeyCheck, error) {
	if len(repo.UpstreamKeyURLs) == 0 {
		return UpstreamKeyCheck{Status: KeyUnset}, nil
	}

	var (
		check UpstreamKeyCheck
		ring  openpgp.EntityList
		now   = time.Now()
	)

	for _, f := range s.debKeyFiles(ctx, repo) {
		fc, entities, err := checkKeyFile(f, now)
		if err != nil {
			return UpstreamKeyCheck{}, err
		}

		check.Files = append(check.Files, fc)
		ring = append(ring, entities...)
	}

	if len(ring) > 0 {
		var err error
		if check.Suites, check.Incomplete, err = s.checkSuites(ctx, repo, ring, now); err != nil {
			return UpstreamKeyCheck{}, err
		}
	}

	check.Status = overallKeyStatus(check)

	return check, nil
}

func checkKeyFile(f keyFile, now time.Time) (KeyFileCheck, openpgp.EntityList, error) {
	if f.err != nil {
		status, err := keyFetchStatus(f.err)
		return KeyFileCheck{URL: f.url, Status: status}, nil, err
	}

	ring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(f.armored))
	if err != nil || len(ring) == 0 {
		return KeyFileCheck{URL: f.url, Status: KeyUnsupported}, nil, nil //nolint:nilerr // the file's defect is the answer
	}

	keys := describeKeys(ring, now)
	status := keys[0].Status

	if slices.ContainsFunc(keys, func(k UpstreamKey) bool { return k.Status == KeyValid }) {
		status = KeyValid
	}

	return KeyFileCheck{URL: f.url, Status: status, Keys: keys}, ring, nil
}

// keyFetchStatus maps the error of fetching a key to its status; an error that
// is not about the key is returned.
func keyFetchStatus(err error) (KeyStatus, error) {
	switch {
	case errors.Is(err, errNoPGPKey), errors.Is(err, errSecretPGPKey), errors.Is(err, errBigPGPKey):
		return KeyNotAKey, nil
	case errors.Is(err, errNotFound):
		return KeyNotFound, nil
	case errors.Is(err, errUpstream):
		return KeyUnreachable, nil
	}

	return "", fmt.Errorf("check upstream key: %w", err)
}

// overallKeyStatus is the worst finding: a revoked key, then a file that cannot
// be served, then a suite no key verifies. An expired key next to the ones in use
// is no problem, as the key of an old release is expected to expire.
func overallKeyStatus(c UpstreamKeyCheck) KeyStatus {
	var unusable, badSuite, file KeyStatus

	for _, f := range c.Files {
		// The status of a file with a good key does not show a revoked one.
		if slices.ContainsFunc(f.Keys, func(k UpstreamKey) bool { return k.Status == KeyRevoked }) {
			return KeyRevoked
		}

		switch f.Status {
		case KeyValid:
			file = KeyUnchecked
		case KeyExpired:
			file = cmp.Or(file, KeyExpired)
		default:
			unusable = cmp.Or(unusable, f.Status)
		}
	}

	for _, suite := range c.Suites {
		if suite.Status == KeyRevoked {
			return KeyRevoked
		}

		if suite.Status != KeyValid {
			badSuite = cmp.Or(badSuite, suite.Status)
		}
	}

	if status := cmp.Or(unusable, badSuite); status != "" {
		return status
	}

	if c.Incomplete {
		return KeyIncomplete
	}

	if len(c.Suites) > 0 {
		return KeyValid
	}

	return file
}

func describeKeys(ring openpgp.EntityList, now time.Time) []UpstreamKey {
	keys := make([]UpstreamKey, 0, len(ring))

	for _, e := range ring {
		k := UpstreamKey{Fingerprint: fingerprint(e.PrimaryKey.Fingerprint), Status: KeyValid}

		if id := e.PrimaryIdentity(); id != nil {
			k.UserID = id.Name

			if sig := id.SelfSignature; sig != nil && sig.KeyLifetimeSecs != nil && *sig.KeyLifetimeSecs != 0 {
				k.ExpiresAt = e.PrimaryKey.CreationTime.Add(time.Duration(*sig.KeyLifetimeSecs) * time.Second)
			}
		}

		if e.Revoked(now) {
			k.Status = KeyRevoked
		} else if _, ok := e.SigningKey(now); !ok {
			k.Status = KeyExpired
		}

		keys = append(keys, k)
	}

	return keys
}

// checkSuites verifies the cached InRelease of each suite, or its Release with
// Release.gpg when it has no InRelease, as apt does. It reads the cache only. The
// result is true when a limit left suites out.
func (s *Service) checkSuites(
	ctx context.Context, repo *models.Repository, ring openpgp.EntityList, now time.Time,
) ([]SuiteCheck, bool, error) {
	keys, err := s.db.ListCachedReleaseSignatures(ctx, repo.ID, maxKeyCheckPaths+1)
	if err != nil {
		return nil, false, fmt.Errorf("check upstream key: list cached suites: %w", err)
	}

	incomplete := len(keys) > maxKeyCheckPaths
	keys = keys[:min(len(keys), maxKeyCheckPaths)]

	var checks []SuiteCheck

	for _, key := range keys {
		dir, inline := strings.CutSuffix(key, "/InRelease")
		if !inline {
			dir = strings.TrimSuffix(key, "/Release.gpg")
			if slices.Contains(keys, dir+"/InRelease") {
				continue
			}
		}

		signed, sig, err := s.cachedSignature(ctx, repo, dir, inline)
		if errors.Is(err, errCachedGone) {
			continue
		}

		if err != nil && !errors.Is(err, errNoSignature) {
			return nil, false, err
		}

		// Only here is it known that there is one more suite to check.
		if len(checks) == maxKeyCheckSuites {
			return checks, true, nil
		}

		check := SuiteCheck{Status: KeyMismatch}
		if err == nil {
			check = checkSignatures(ring, signed, sig, now)
		}

		check.Suite = strings.TrimPrefix(dir, "dists/")
		checks = append(checks, check)
	}

	return checks, incomplete, nil
}

var errCachedGone = errors.New("cached file is gone")

// cachedSignature is the signed text of the suite at dir and the signature
// packets over it. errNoSignature means the upstream's file carries none.
func (s *Service) cachedSignature(
	ctx context.Context, repo *models.Repository, dir string, inline bool,
) ([]byte, []byte, error) {
	if inline {
		data, err := s.readCached(ctx, repo, dir+"/InRelease")
		if err != nil {
			return nil, nil, err
		}

		block, _ := clearsign.Decode(data)
		if block == nil {
			return nil, nil, errNoSignature
		}

		sig, err := io.ReadAll(block.ArmoredSignature.Body)
		if err != nil {
			return nil, nil, errNoSignature
		}

		return block.Bytes, sig, nil
	}

	signed, err := s.readCached(ctx, repo, dir+"/Release")
	if err != nil {
		return nil, nil, err
	}

	data, err := s.readCached(ctx, repo, dir+"/Release.gpg")
	if err != nil {
		return nil, nil, err
	}

	block, err := armor.Decode(bytes.NewReader(data))
	if err != nil {
		return signed, data, nil //nolint:nilerr // not armored: a binary signature
	}

	sig, err := io.ReadAll(block.Body)
	if err != nil {
		return nil, nil, errNoSignature
	}

	return signed, sig, nil
}

// readCached reads a file of the cache, expired or not, without asking the
// upstream.
func (s *Service) readCached(ctx context.Context, repo *models.Repository, key string) ([]byte, error) {
	entry, err := s.db.GetProxyCacheEntry(ctx, repo.ID, key)
	if err != nil {
		return nil, fmt.Errorf("check upstream key: look up %s: %w", key, err)
	}

	if entry == nil || entry.BlobKey == "" {
		return nil, errCachedGone
	}

	if err := s.packuments.Acquire(ctx); err != nil {
		return nil, fmt.Errorf("check upstream key: %w", err)
	}
	defer s.packuments.Release()

	data, err := s.readBlobCapped(ctx, entry.BlobKey, "deb release", maxKeyCheckRelease)
	if err != nil {
		return nil, fmt.Errorf("check upstream key: read %s: %w", key, err)
	}

	return data, nil
}

// checkSignatures checks signed against the signature packets sigs. An archive
// signs a release with several keys, and while it replaces one with both, so one
// good signature is enough, as it is for apt; otherwise a known key that is no
// longer good says more than an unknown one.
func checkSignatures(ring openpgp.EntityList, signed, sigs []byte, now time.Time) SuiteCheck {
	check := SuiteCheck{Status: KeyMismatch}
	or := packet.NewOpaqueReader(bytes.NewReader(sigs))

	for {
		p, err := or.Next()
		if err != nil {
			return check
		}

		var one bytes.Buffer
		if err := p.Serialize(&one); err != nil {
			return check
		}

		signer, err := openpgp.CheckDetachedSignature(ring, bytes.NewReader(signed), &one,
			&packet.Config{Time: func() time.Time { return now }})

		switch {
		case err == nil:
			check.Status = KeyValid
			check.SignedBy = append(check.SignedBy, fingerprint(signer.PrimaryKey.Fingerprint))
		case errors.Is(err, pgperrors.ErrUnknownIssuer):
			if id := issuer(p); id != "" {
				check.Missing = append(check.Missing, id)
			}
		case check.Status == KeyValid:
		case errors.Is(err, pgperrors.ErrKeyRevoked):
			check.Status = KeyRevoked
		case check.Status == KeyRevoked:
		case errors.Is(err, pgperrors.ErrKeyExpired), errors.Is(err, pgperrors.ErrSignatureExpired):
			check.Status = KeyExpired
		}
	}
}

// issuer is the fingerprint of the key that made the signature p, or its key ID
// when the signature has no more, or "".
func issuer(p *packet.OpaquePacket) string {
	parsed, err := p.Parse()
	if err != nil {
		return ""
	}

	sig, ok := parsed.(*packet.Signature)

	switch {
	case !ok:
		return ""
	case len(sig.IssuerFingerprint) > 0:
		return fingerprint(sig.IssuerFingerprint)
	case sig.IssuerKeyId != nil:
		return fmt.Sprintf("%016X", *sig.IssuerKeyId)
	}

	return ""
}

func fingerprint(b []byte) string { return strings.ToUpper(hex.EncodeToString(b)) }
