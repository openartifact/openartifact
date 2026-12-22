// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"context"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/pkg/logger"
)

type ssoRestoreDB struct {
	*fakeDB

	created map[string]*models.SSOProvider
}

func (d *ssoRestoreDB) CreateSSOProvider(_ context.Context, p *models.SSOProvider) error {
	d.created[p.Slug] = p

	return nil
}

// The archive carries neither the signing key nor the workload identity, and the
// target would use its own instead: such a provider must not serve sign-ins
// until an administrator enables it.
func TestRestoreSSOProviders_AssertionProvidersComeBackDisabled(t *testing.T) {
	db := &ssoRestoreDB{fakeDB: newFakeDB("dst"), created: map[string]*models.SSOProvider{}}

	log, err := logger.New("error", "json", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	e := &Engine{db: db, log: log}

	archive := `[
		{"slug":"secret","kind":"oidc","enabled":true,"oidc_config":{"client_id":"c"}},
		{"slug":"jwt","kind":"oidc","enabled":true,"oidc_config":{"client_id":"c","client_auth":"private_key_jwt"}},
		{"slug":"federated","kind":"oidc","enabled":true,"oidc_config":{"client_auth":"federated","federated_source":"file"}},
		{"slug":"saml","kind":"saml","enabled":true,"saml_config":{}}
	]`

	if err := e.restoreSSOProviders(context.Background(), strings.NewReader(archive), nil); err != nil {
		t.Fatal(err)
	}

	for slug, want := range map[string]bool{"secret": true, "jwt": false, "federated": false, "saml": true} {
		t.Run(slug, func(t *testing.T) {
			p := db.created[slug]
			if p == nil || p.Enabled != want {
				t.Errorf("restored %+v, want enabled = %v", p, want)
			}
		})
	}
}
