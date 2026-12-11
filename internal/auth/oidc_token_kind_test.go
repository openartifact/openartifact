// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

// An unset token kind is what every policy had before the setting existed:
// deploy. Validation writes it back so the stored row always names a kind.
func TestValidateOIDCPolicyDefaultsToDeployTokens(t *testing.T) {
	p := &models.OIDCTrustPolicy{
		Name: "publish", Issuer: "https://gitlab.acme.example", Audience: "https://oa.example",
		Conditions: []models.OIDCCondition{{Claim: "sub", Patterns: []string{"project_path:acme/*"}}},
	}

	if err := ValidateOIDCPolicy(p); err != nil {
		t.Fatal(err)
	}

	if p.TokenKind != models.OIDCTokenKindDeploy {
		t.Errorf("token kind = %q, want %q", p.TokenKind, models.OIDCTokenKindDeploy)
	}
}

// The kinds a policy may name are the kinds of API token: the exchange hands the
// policy's value to CreateToken as it is.
func TestOIDCTokenKindsAreTheTokenKinds(t *testing.T) {
	if models.OIDCTokenKindDeploy != TokenKindDeploy || models.OIDCTokenKindAccess != TokenKindAccess {
		t.Fatalf("policy kinds %q/%q differ from token kinds %q/%q",
			models.OIDCTokenKindDeploy, models.OIDCTokenKindAccess, TokenKindDeploy, TokenKindAccess)
	}

	for _, kind := range []string{models.OIDCTokenKindDeploy, models.OIDCTokenKindAccess} {
		if _, _, err := NewTokenSecret(kind); err != nil {
			t.Errorf("NewTokenSecret(%q): %v", kind, err)
		}
	}
}

// What the token kind buys: the same service account, holding a global manage
// target, reaches the management API with an access token and never with a
// deploy token. Repository access is the same for both.
func TestExchangedTokenKindDecidesManagementAccess(t *testing.T) {
	account := "service-account"
	manageAll := scopeTarget("manage-all", ".*", ".*", "read", "write", "manage")
	e := NewEvaluator(&scopeMockDB{all: []*models.PermissionTarget{manageAll}, assigned: []*models.PermissionTarget{manageAll}}, nil, false)

	for _, tt := range []struct {
		kind   string
		action string
		want   bool
	}{
		{TokenKindAccess, "manage", true},
		{TokenKindAccess, "write", true},
		{TokenKindDeploy, "manage", false},
		{TokenKindDeploy, "write", true},
	} {
		p := Principal{UserID: &account, Username: "ci", Credential: CredentialBearerToken, TokenKind: tt.kind}

		got, err := e.Evaluate(context.Background(), p, "", "", tt.action)
		if err != nil {
			t.Fatal(err)
		}

		if got != tt.want {
			t.Errorf("%s token, %s: allowed = %v, want %v", tt.kind, tt.action, got, tt.want)
		}
	}
}
