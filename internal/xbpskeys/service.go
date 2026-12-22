// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package xbpskeys manages the RSA keys that sign the packages of XBPS (Void
// Linux) repositories. xbps-install refuses a remote repository whose index
// carries no public key, and a package without a valid .sig2 made with it; the
// client asks its user to trust the key (and keeps it under /var/db/xbps/keys)
// the first time it syncs the repository.
//
// Every xbps repository has at most one key. It is generated on first use, and
// its private half is sealed with internal/crypto (AES-256-GCM under
// OPENARTIFACT_SECRET_KEY) and never handed out again. Without
// OPENARTIFACT_SECRET_KEY no key is stored: the index is served without one,
// which clients refuse.
package xbpskeys

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/crypto"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/pkg/logger"
	"github.com/openartifact/openartifact/pkg/xbps"
)

// ErrSecretKeyRequired is returned when a key would have to be stored but
// OPENARTIFACT_SECRET_KEY is not set.
var ErrSecretKeyRequired = errors.New("OPENARTIFACT_SECRET_KEY must be set to store xbps signing keys")

var errKeyVanished = errors.New("xbps signing key vanished after a concurrent insert")

// Store is the slice of the database the service uses.
type Store interface {
	GetXbpsSigningKey(ctx context.Context, repoID string) (*models.XbpsSigningKey, error)
	CreateXbpsSigningKeyIfAbsent(ctx context.Context, k *models.XbpsSigningKey) (bool, error)
}

// Service resolves and creates the signing keys.
type Service struct {
	db  Store
	log *logger.Logger
}

// New builds the service.
func New(db Store, log *logger.Logger) *Service {
	return &Service{db: db, log: log}
}

// SignerForRepo returns the signer of the repository's packages, generating the
// key on first use. It returns nil (and no error) when no secret key is
// configured: the repository is then unsigned.
func (s *Service) SignerForRepo(ctx context.Context, repo *models.Repository) (*xbps.Signer, error) {
	key, err := s.ensure(ctx, repo)
	if err != nil {
		if errors.Is(err, ErrSecretKeyRequired) {
			return nil, nil //nolint:nilnil // nil signer means unsigned
		}

		return nil, err
	}

	plain, err := crypto.Decrypt(string(key.PrivateKeyEnc))
	if err != nil {
		return nil, fmt.Errorf("decrypting xbps signing key of repository %s: %w", repo.ID, err)
	}

	rsaKey, err := xbps.ParsePrivateKey([]byte(plain))
	if err != nil {
		return nil, fmt.Errorf("loading xbps signing key of repository %s: %w", repo.ID, err)
	}

	return xbps.NewSigner(rsaKey, signedBy(repo.Name))
}

// signedBy is the text xbps-install shows when it asks to trust the key.
func signedBy(repoName string) string { return "OpenArtifact repository " + repoName }

// ensure returns the stored key of the repository, creating it when absent.
// Concurrent callers (replicas) converge on one key: the insert is
// conditional and the loser reads the winner's row.
func (s *Service) ensure(ctx context.Context, repo *models.Repository) (*models.XbpsSigningKey, error) {
	key, err := s.db.GetXbpsSigningKey(ctx, repo.ID)
	if err != nil {
		return nil, fmt.Errorf("loading xbps signing key: %w", err)
	}

	if key != nil {
		return key, nil
	}

	if !crypto.Enabled() {
		return nil, ErrSecretKeyRequired
	}

	fresh, err := generate(repo)
	if err != nil {
		return nil, err
	}

	created, err := s.db.CreateXbpsSigningKeyIfAbsent(ctx, fresh)
	if err != nil {
		return nil, fmt.Errorf("storing xbps signing key: %w", err)
	}

	if created {
		s.log.Infow("xbps signing key generated", "repo_id", repo.ID, "fingerprint", fresh.Fingerprint)
		return fresh, nil
	}

	key, err = s.db.GetXbpsSigningKey(ctx, repo.ID)
	if err != nil {
		return nil, fmt.Errorf("loading xbps signing key: %w", err)
	}

	if key == nil {
		return nil, errKeyVanished
	}

	return key, nil
}

// generate builds a new key of the repository: public half in clear, private
// half sealed.
func generate(repo *models.Repository) (*models.XbpsSigningKey, error) {
	rsaKey, err := xbps.GenerateKey(xbps.DefaultKeyBits)
	if err != nil {
		return nil, fmt.Errorf("generating xbps signing key: %w", err)
	}

	signer, err := xbps.NewSigner(rsaKey, signedBy(repo.Name))
	if err != nil {
		return nil, fmt.Errorf("building xbps signer: %w", err)
	}

	priv, err := xbps.MarshalPrivateKey(rsaKey)
	if err != nil {
		return nil, fmt.Errorf("exporting xbps private key: %w", err)
	}

	sealed, err := crypto.Encrypt(string(priv))
	if err != nil {
		return nil, fmt.Errorf("sealing xbps private key: %w", err)
	}

	if !crypto.IsEncrypted(sealed) {
		return nil, ErrSecretKeyRequired
	}

	now := time.Now().UTC()

	return &models.XbpsSigningKey{
		RepositoryID:  repo.ID,
		Fingerprint:   signer.Fingerprint(),
		PublicKeyPEM:  strings.TrimSpace(signer.Public().PEM) + "\n",
		PrivateKeyEnc: []byte(sealed),
		CreatedBy:     "system",
		CreatedAt:     now,
		UpdatedAt:     now,
	}, nil
}
