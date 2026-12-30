// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/database/models"
)

func TestOIDCPolicyTokenKindCreate(t *testing.T) {
	tests := []struct {
		name       string
		extra      map[string]any
		wantStatus int
		wantKind   string
	}{
		{"unset means deploy tokens", nil, http.StatusCreated, models.OIDCTokenKindDeploy},
		{"deploy", map[string]any{"token_kind": "deploy"}, http.StatusCreated, models.OIDCTokenKindDeploy},
		{"access", map[string]any{"token_kind": "access"}, http.StatusCreated, models.OIDCTokenKindAccess},
		{"unknown kind", map[string]any{"token_kind": "admin"}, http.StatusBadRequest, ""},
		{"empty kind is not a kind", map[string]any{"token_kind": ""}, http.StatusCreated, models.OIDCTokenKindDeploy},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig := newDiscoveryRig(t)

			rw := rig.do(true, http.MethodPost, "/api/v1/oidc-trust-policies", discoveryPolicyBody(t, "https://8.8.8.8", tt.extra))
			if rw.Code != tt.wantStatus {
				t.Fatalf("create = %d, want %d: %s", rw.Code, tt.wantStatus, rw.Body.String())
			}

			if tt.wantStatus != http.StatusCreated {
				if len(rig.db.policies) != 0 {
					t.Fatal("a refused request created a policy")
				}

				return
			}

			var got oidcPolicyResponse
			if err := json.Unmarshal(rw.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}

			if got.TokenKind != tt.wantKind || rig.db.policies[got.ID].TokenKind != tt.wantKind {
				t.Fatalf("token kind: response %q, stored %q, want %q", got.TokenKind, rig.db.policies[got.ID].TokenKind, tt.wantKind)
			}
		})
	}
}

func TestOIDCPolicyTokenKindPatch(t *testing.T) {
	legacy := func() *models.OIDCTrustPolicy {
		return &models.OIDCTrustPolicy{
			ID: policyID, Name: "legacy", Issuer: "https://8.8.8.8", Audience: "a", ServiceAccountID: saID,
			TokenTTLSeconds: 900, Enabled: true,
			Conditions: []models.OIDCCondition{{Claim: "kubernetes.io.namespace", Patterns: []string{"team-a"}}},
		}
	}

	tests := []struct {
		name       string
		start      string
		body       string
		wantStatus int
		wantKind   string
	}{
		{"a policy that predates the setting reads as deploy", "", `{"enabled":false}`, http.StatusOK, models.OIDCTokenKindDeploy},
		{"promote to access", "", `{"token_kind":"access"}`, http.StatusOK, models.OIDCTokenKindAccess},
		{"demote to deploy", models.OIDCTokenKindAccess, `{"token_kind":"deploy"}`, http.StatusOK, models.OIDCTokenKindDeploy},
		{"an unrelated edit keeps access", models.OIDCTokenKindAccess, `{"enabled":false}`, http.StatusOK, models.OIDCTokenKindAccess},
		{
			"unknown kind is refused and changes nothing",
			models.OIDCTokenKindAccess,
			`{"token_kind":"root"}`,
			http.StatusBadRequest,
			models.OIDCTokenKindAccess,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig := newDiscoveryRig(t)

			p := legacy()
			p.TokenKind = tt.start
			rig.db.policies[policyID] = p

			rw := rig.do(true, http.MethodPatch, "/api/v1/oidc-trust-policies/"+policyID, tt.body)
			if rw.Code != tt.wantStatus {
				t.Fatalf("patch = %d, want %d: %s", rw.Code, tt.wantStatus, rw.Body.String())
			}

			if got := rig.db.policies[policyID].EffectiveTokenKind(); got != tt.wantKind {
				t.Fatalf("stored token kind = %q, want %q", got, tt.wantKind)
			}

			if tt.wantStatus == http.StatusOK {
				var resp oidcPolicyResponse
				if err := json.Unmarshal(rw.Body.Bytes(), &resp); err != nil {
					t.Fatal(err)
				}

				if resp.TokenKind != tt.wantKind {
					t.Fatalf("response token kind = %q, want %q", resp.TokenKind, tt.wantKind)
				}
			}
		})
	}
}

// Only administrators write trust policies, the token kind included.
func TestOIDCPolicyTokenKindNeedsAdmin(t *testing.T) {
	rig := newDiscoveryRig(t)

	body := discoveryPolicyBody(t, "https://8.8.8.8", map[string]any{"token_kind": "access"})
	if rw := rig.do(false, http.MethodPost, "/api/v1/oidc-trust-policies", body); rw.Code == http.StatusCreated {
		t.Fatalf("a non-admin created an access-token policy: %d", rw.Code)
	}

	if len(rig.db.policies) != 0 {
		t.Fatal("a non-admin request created a policy")
	}

	rig.db.policies[policyID] = &models.OIDCTrustPolicy{
		ID: policyID, Name: "p", Issuer: "https://8.8.8.8", Audience: "a", ServiceAccountID: saID, TokenTTLSeconds: 900,
		Conditions: []models.OIDCCondition{{Claim: "sub", Patterns: []string{"x"}}},
	}

	if rw := rig.do(false, http.MethodPatch, "/api/v1/oidc-trust-policies/"+policyID, `{"token_kind":"access"}`); rw.Code == http.StatusOK {
		t.Fatalf("a non-admin promoted a policy to access tokens: %d", rw.Code)
	}

	if got := rig.db.policies[policyID].EffectiveTokenKind(); got != models.OIDCTokenKindDeploy {
		t.Fatalf("token kind = %q after a refused request", got)
	}
}

// A policy that issues access tokens is called out in the audit trail when it is
// created, and so is every change of the kind.
func TestOIDCPolicyTokenKindIsAudited(t *testing.T) {
	rig := newDiscoveryRig(t)
	drain := rig.capture()

	rw := rig.do(true, http.MethodPost, "/api/v1/oidc-trust-policies",
		discoveryPolicyBody(t, "https://8.8.8.8", map[string]any{"token_kind": "access"}))
	if rw.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rw.Code, rw.Body.String())
	}

	var created oidcPolicyResponse
	if err := json.Unmarshal(rw.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	for _, body := range []string{`{"token_kind":"deploy"}`, `{"enabled":false}`} {
		if rw := rig.do(true, http.MethodPatch, "/api/v1/oidc-trust-policies/"+created.ID, body); rw.Code != http.StatusOK {
			t.Fatalf("patch %s = %d: %s", body, rw.Code, rw.Body.String())
		}
	}

	rows := drain()
	if len(rows) != 3 {
		t.Fatalf("%d audit rows, want 3: %+v", len(rows), rows)
	}

	for i, want := range []struct{ action, text string }{
		{audit.ActionOIDCPolicyCreated, "issues access tokens"},
		{audit.ActionOIDCPolicyUpdated, "token kind changed from access to deploy"},
		{audit.ActionOIDCPolicyUpdated, ""},
	} {
		details := string(rows[i].DetailsJSON)

		if rows[i].Action != want.action || !strings.Contains(details, want.text) {
			t.Errorf("row %d = %s %s, want %s with %q", i, rows[i].Action, details, want.action, want.text)
		}
	}

	if strings.Contains(string(rows[2].DetailsJSON), "token kind") {
		t.Errorf("an edit that leaves the kind alone mentions it: %s", rows[2].DetailsJSON)
	}
}

// A policy saved before the owner rule can still be disabled, but not have its
// conditions changed to another unpinned one.
func TestOIDCPolicyPatchOfUnpinnedPolicy(t *testing.T) {
	rig := newDiscoveryRig(t)
	rig.db.policies[policyID] = &models.OIDCTrustPolicy{
		ID: policyID, Name: "old", Issuer: "https://gitlab.com", Audience: "a", ServiceAccountID: saID,
		TokenTTLSeconds: 900, Enabled: true,
		Discovery:  models.OIDCDiscovery{Mode: models.OIDCDiscoveryAnonymous},
		Conditions: []models.OIDCCondition{{Claim: "sub", Patterns: []string{"project_path:*"}}},
	}

	path := "/api/v1/oidc-trust-policies/" + policyID

	if rw := rig.do(true, http.MethodPatch, path, `{"enabled":false}`); rw.Code != http.StatusOK {
		t.Fatalf("disable = %d: %s", rw.Code, rw.Body)
	}

	body := `{"conditions":[{"claim":"sub","patterns":["project_path:a*"]}]}`
	if rw := rig.do(true, http.MethodPatch, path, body); rw.Code != http.StatusBadRequest {
		t.Fatalf("new unpinned conditions = %d, want 400", rw.Code)
	}
}
