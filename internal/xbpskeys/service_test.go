// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbpskeys

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/openartifact/openartifact/internal/crypto"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/formattest"
)

type memStore struct {
	mu   sync.Mutex
	keys map[string]*models.XbpsSigningKey
}

func (m *memStore) GetXbpsSigningKey(_ context.Context, repoID string) (*models.XbpsSigningKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.keys[repoID], nil
}

func (m *memStore) CreateXbpsSigningKeyIfAbsent(_ context.Context, k *models.XbpsSigningKey) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.keys[k.RepositoryID]; ok {
		return false, nil
	}

	m.keys[k.RepositoryID] = k

	return true, nil
}

func TestSignerForRepoWithoutSecretKeyIsUnsigned(t *testing.T) {
	svc := New(&memStore{keys: map[string]*models.XbpsSigningKey{}}, formattest.NewLogger(t))

	signer, err := svc.SignerForRepo(context.Background(), &models.Repository{ID: "r1", Name: "void"})
	if err != nil || signer != nil {
		t.Errorf("signer = %v, err = %v; want nil, nil", signer, err)
	}
}

func TestSignerForRepoKeyIsStableAndSealed(t *testing.T) {
	if err := crypto.Init(strings.Repeat("k", 32)); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = crypto.Init("") })

	st := &memStore{keys: map[string]*models.XbpsSigningKey{}}
	svc := New(st, formattest.NewLogger(t))
	repo := &models.Repository{ID: "r1", Name: "void"}

	first, err := svc.SignerForRepo(context.Background(), repo)
	if err != nil || first == nil {
		t.Fatalf("first signer = %v, %v", first, err)
	}

	second, err := svc.SignerForRepo(context.Background(), repo)
	if err != nil || second.Fingerprint() != first.Fingerprint() {
		t.Errorf("the key changed between calls: %v", err)
	}

	row := st.keys["r1"]
	if row.Fingerprint != first.Fingerprint() || strings.Contains(string(row.PrivateKeyEnc), "PRIVATE KEY") {
		t.Errorf(
			"stored key: fingerprint %q, private half in clear: %v",
			row.Fingerprint,
			strings.Contains(string(row.PrivateKeyEnc), "PRIVATE KEY"),
		)
	}

	if !strings.Contains(first.Public().PEM, "PUBLIC KEY") || !strings.Contains(first.Public().SignedBy, "void") {
		t.Errorf("public = %+v", first.Public())
	}
}
