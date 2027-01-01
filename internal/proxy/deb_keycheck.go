// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"bytes"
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
	// maxKeyCheckPaths bounds the cached paths searched for suites.
	maxKeyCheckPaths = 5000
	// maxKeyCheckRelease caps a Release file read for a check.
	maxKeyCheckRelease = 8 << 20
)

var errNoSignature = errors.New("no OpenPGP signature")

// UpstreamKey is one public key of the upstream's key file.
type UpstreamKey struct {
	// Fingerprint is upper-case hex, to compare with the one the vendor documents.
	Fingerprint string
	UserID      string
	// Status is KeyValid, KeyExpired or KeyRevoked.
	Status KeyStatus
	// ExpiresAt is the zero time for a key that does not expire.
	ExpiresAt time.Time
}

// SuiteCheck is the check of one suite's signature.
type SuiteCheck struct {
	Suite  string
	Status KeyStatus
}

// UpstreamKeyCheck is what CheckUpstreamKey found.
type UpstreamKeyCheck struct {
	Status KeyStatus
	Keys   []UpstreamKey
	Suites []SuiteCheck
}

// CheckUpstreamKey checks the signing key a deb proxy repository hands its
// clients: that it can be fetched, is usable now, and made the signatures of the
// suites in the cache. It cannot tell whose key it is: that takes comparing the
// fingerprint with the vendor's. The error is a failure of this server.
func (s *Service) CheckUpstreamKey(ctx context.Context, repo *models.Repository) (UpstreamKeyCheck, error) {
	if repo.UpstreamKeyURL == "" {
		return UpstreamKeyCheck{Status: KeyUnset}, nil
	}

	armored, _, err := parseDoc(ctx, s, repo, s.debKeyDoc(repo), func(body []byte, _ *resolution) ([]byte, error) {
		return bytes.Clone(body), nil
	})
	if err != nil {
		status, ferr := keyFetchStatus(err)
		return UpstreamKeyCheck{Status: status}, ferr
	}

	ring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(armored))
	if err != nil || len(ring) == 0 {
		return UpstreamKeyCheck{Status: KeyUnsupported}, nil //nolint:nilerr // the key's defect is the answer
	}

	now := time.Now()
	check := UpstreamKeyCheck{Keys: describeKeys(ring, now)}

	if check.Suites, err = s.checkSuites(ctx, repo, ring, now); err != nil {
		return UpstreamKeyCheck{}, err
	}

	check.Status = overallKeyStatus(check)

	return check, nil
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

// overallKeyStatus is the first problem of a suite, a revoked key before any
// other; without suites the key is unchecked as long as one of its keys can sign.
func overallKeyStatus(c UpstreamKeyCheck) KeyStatus {
	if slices.ContainsFunc(c.Suites, func(s SuiteCheck) bool { return s.Status == KeyRevoked }) {
		return KeyRevoked
	}

	for _, suite := range c.Suites {
		if suite.Status != KeyValid {
			return suite.Status
		}
	}

	if len(c.Suites) > 0 {
		return KeyValid
	}

	if slices.ContainsFunc(c.Keys, func(k UpstreamKey) bool { return k.Status == KeyValid }) {
		return KeyUnchecked
	}

	return c.Keys[0].Status
}

func describeKeys(ring openpgp.EntityList, now time.Time) []UpstreamKey {
	keys := make([]UpstreamKey, 0, len(ring))

	for _, e := range ring {
		k := UpstreamKey{Fingerprint: strings.ToUpper(hex.EncodeToString(e.PrimaryKey.Fingerprint)), Status: KeyValid}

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
// Release.gpg when it has no InRelease, as apt does. It reads the cache only.
func (s *Service) checkSuites(
	ctx context.Context, repo *models.Repository, ring openpgp.EntityList, now time.Time,
) ([]SuiteCheck, error) {
	keys, err := s.db.ListCachedProxyKeys(ctx, repo.ID, "dists/", maxKeyCheckPaths)
	if err != nil {
		return nil, fmt.Errorf("check upstream key: list cached suites: %w", err)
	}

	var checks []SuiteCheck

	for _, key := range keys {
		dir, inline := strings.CutSuffix(key, "/InRelease")
		if !inline {
			var detached bool

			dir, detached = strings.CutSuffix(key, "/Release.gpg")
			if !detached || slices.Contains(keys, dir+"/InRelease") || !slices.Contains(keys, dir+"/Release") {
				continue
			}
		}

		if len(checks) == maxKeyCheckSuites {
			break
		}

		signed, sig, err := s.cachedSignature(ctx, repo, dir, inline)
		if errors.Is(err, errCachedGone) {
			continue
		}

		if err != nil && !errors.Is(err, errNoSignature) {
			return nil, err
		}

		status := KeyMismatch
		if err == nil {
			status = signatureStatus(ring, signed, sig, now)
		}

		checks = append(checks, SuiteCheck{Suite: strings.TrimPrefix(dir, "dists/"), Status: status})
	}

	return checks, nil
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

// signatureStatus checks signed against the signature packets sigs. An archive
// signs with several keys while it replaces one, so one good signature is
// enough; otherwise a known key that is no longer good says more than an unknown
// one.
func signatureStatus(ring openpgp.EntityList, signed, sigs []byte, now time.Time) KeyStatus {
	status := KeyMismatch
	or := packet.NewOpaqueReader(bytes.NewReader(sigs))

	for {
		p, err := or.Next()
		if err != nil {
			return status
		}

		var one bytes.Buffer
		if err := p.Serialize(&one); err != nil {
			return status
		}

		_, err = openpgp.CheckDetachedSignature(ring, bytes.NewReader(signed), &one,
			&packet.Config{Time: func() time.Time { return now }})

		switch {
		case err == nil:
			return KeyValid
		case errors.Is(err, pgperrors.ErrKeyRevoked):
			status = KeyRevoked
		case errors.Is(err, pgperrors.ErrKeyExpired), errors.Is(err, pgperrors.ErrSignatureExpired):
			if status != KeyRevoked {
				status = KeyExpired
			}
		}
	}
}
