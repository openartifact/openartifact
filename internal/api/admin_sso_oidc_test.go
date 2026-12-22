// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/crypto"
	"github.com/openartifact/openartifact/internal/database/models"
)

// Public IP literals keep the SSRF validation free of DNS lookups.
const (
	testIssuer  = "https://8.8.8.8/realm"
	testAuthURL = "https://8.8.4.4/authorize"
)

func TestValidateOIDCConfig(t *testing.T) {
	const tenant = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"

	base := func(mut func(*models.OIDCConfig)) models.OIDCConfig {
		c := models.OIDCConfig{ClientID: "id", ClientSecret: "secret"}
		mut(&c)

		return c
	}

	tests := []struct {
		name    string
		cfg     models.OIDCConfig
		wantErr string // substring; empty means valid
	}{
		{"plain oidc", base(func(c *models.OIDCConfig) { c.Issuer = testIssuer }), ""},
		{"oidc needs issuer", base(func(*models.OIDCConfig) {}), "requires issuer"},
		{"unknown type", base(func(c *models.OIDCConfig) { c.Type = "saml" }), "type"},
		{"issuer must be https", base(func(c *models.OIDCConfig) { c.Issuer = "http://8.8.8.8/realm" }), "issuer"},
		{"issuer must not be private", base(func(c *models.OIDCConfig) { c.Issuer = "https://10.0.0.1/realm" }), "issuer"},
		{
			"scopes may not contain whitespace",
			base(func(c *models.OIDCConfig) { c.Issuer = testIssuer; c.Scopes = []string{"openid email"} }),
			"scopes",
		},
		{
			"graph endpoint is SSRF validated",
			base(func(c *models.OIDCConfig) { c.Issuer = testIssuer; c.GraphEndpoint = "https://169.254.169.254" }),
			"graph_endpoint",
		},
		{
			"allowed tenants must be guids",
			base(func(c *models.OIDCConfig) { c.Issuer = testIssuer; c.AllowedTenants = []string{"contoso"} }),
			"allowed_tenants",
		},
		{"dex connector", base(func(c *models.OIDCConfig) { c.Issuer = testIssuer; c.DexConnectorID = "ldap" }), ""},
		{
			"dex connector with the federated:id scope",
			base(func(c *models.OIDCConfig) {
				c.Issuer = testIssuer
				c.DexConnectorID = "ldap"
				c.Scopes = []string{"openid", "groups", "federated:id"}
			}),
			"",
		},
		{
			"dex connector with explicit scopes needs federated:id",
			base(func(c *models.OIDCConfig) {
				c.Issuer = testIssuer
				c.DexConnectorID = "ldap"
				c.Scopes = []string{"openid", "groups"}
			}),
			"federated:id",
		},
		{
			"dex connector id charset",
			base(func(c *models.OIDCConfig) { c.Issuer = testIssuer; c.DexConnectorID = "a b" }),
			"dex_connector_id",
		},
		{
			"dex connector id length",
			base(func(c *models.OIDCConfig) { c.Issuer = testIssuer; c.DexConnectorID = strings.Repeat("a", 65) }),
			"dex_connector_id",
		},
		{
			"dex connector id is not for github",
			base(func(c *models.OIDCConfig) {
				c.Type = "github"
				c.AllowedOrgs = []string{"acme"}
				c.DexConnectorID = "ldap"
			}),
			"dex_connector_id",
		},
		{
			"dex connector id is not for oauth2",
			base(func(c *models.OIDCConfig) {
				c.Type = "oauth2"
				c.AuthorizationURL = testAuthURL
				c.TokenURL = testAuthURL
				c.UserinfoURL = testAuthURL
				c.DexConnectorID = "ldap"
			}),
			"dex_connector_id",
		},
		{"guid tenants are fine", base(func(c *models.OIDCConfig) { c.Issuer = testIssuer; c.AllowedTenants = []string{tenant} }), ""},

		{"github with orgs", base(func(c *models.OIDCConfig) { c.Type = "github"; c.AllowedOrgs = []string{"acme"} }), ""},
		{"github does not need an issuer but needs orgs", base(func(c *models.OIDCConfig) { c.Type = "github" }), "allowed_orgs"},
		{
			"github org entries are logins",
			base(func(c *models.OIDCConfig) { c.Type = "github"; c.AllowedOrgs = []string{"acme/team"} }),
			"allowed_orgs",
		},
		{"github enterprise urls", base(func(c *models.OIDCConfig) {
			c.Type = "github"
			c.AllowedOrgs = []string{"acme"}
			c.AuthBaseURL = "https://8.8.8.8"
			c.APIBaseURL = "https://8.8.8.8/api/v3"
		}), ""},
		{"github api url must not be private", base(func(c *models.OIDCConfig) {
			c.Type = "github"
			c.AllowedOrgs = []string{"acme"}
			c.APIBaseURL = "https://192.168.1.1/api/v3"
		}), "api_base_url"},
		{"github needs client credentials", models.OIDCConfig{Type: "github", AllowedOrgs: []string{"acme"}}, "client_id"},

		{"oauth2 complete", base(func(c *models.OIDCConfig) {
			c.Type = "oauth2"
			c.AuthorizationURL = testAuthURL
			c.TokenURL = "https://8.8.4.4/token"
			c.UserinfoURL = "https://8.8.4.4/userinfo"
		}), ""},
		{"oauth2 requires userinfo_url", base(func(c *models.OIDCConfig) {
			c.Type = "oauth2"
			c.AuthorizationURL = testAuthURL
			c.TokenURL = "https://8.8.4.4/token"
		}), "userinfo_url"},
		{"oauth2 urls must be https", base(func(c *models.OIDCConfig) {
			c.Type = "oauth2"
			c.AuthorizationURL = "http://8.8.4.4/authorize"
			c.TokenURL = "https://8.8.4.4/token"
			c.UserinfoURL = "https://8.8.4.4/userinfo"
		}), "authorization_url"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateOIDCConfig(t.Context(), &tc.cfg)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("error = %v, want one containing %q", err, tc.wantErr)
			}
		})
	}
}

// Multi-tenant Entra authorities cannot be validated end to end here (the host
// would need DNS), so the gate itself is exercised directly.
func TestValidateOIDCTypeRules_EntraMultiTenantRequiresAllowedTenants(t *testing.T) {
	const tenant = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"

	for _, authority := range []string{
		"https://login.microsoftonline.com/common/v2.0",
		"https://login.microsoftonline.com/organizations/v2.0/",
		"https://login.microsoftonline.com/consumers/v2.0",
	} {
		t.Run(authority, func(t *testing.T) {
			cfg := models.OIDCConfig{Issuer: authority}
			if err := validateOIDCTypeRules(&cfg); err == nil || !strings.Contains(err.Error(), "allowed_tenants") {
				t.Fatalf("a multi-tenant authority without allowed_tenants must be rejected, got %v", err)
			}

			cfg.AllowedTenants = []string{tenant}
			if err := validateOIDCTypeRules(&cfg); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}

	single := models.OIDCConfig{Issuer: "https://login.microsoftonline.com/" + tenant + "/v2.0"}
	if err := validateOIDCTypeRules(&single); err != nil {
		t.Errorf("a single-tenant authority needs no allow-list: %v", err)
	}
}

func TestMergeOIDCPatch(t *testing.T) {
	stored := json.RawMessage(`{"issuer":"` + testIssuer + `","client_id":"id","client_secret":"old-secret","scopes":["openid"]}`)

	t.Run("untouched fields and the secret survive", func(t *testing.T) {
		merged, err := mergeOIDCPatch(t.Context(), stored, json.RawMessage(`{"hosted_domain":"example.com","require_email_verified":true}`))
		if err != nil {
			t.Fatalf("merge: %v", err)
		}

		var cfg models.OIDCConfig
		if err := json.Unmarshal(merged, &cfg); err != nil {
			t.Fatalf("decode: %v", err)
		}

		if cfg.Issuer != testIssuer || cfg.ClientSecret == "" || cfg.HostedDomain != "example.com" || !cfg.RequireEmailVerified {
			t.Errorf("merged = %+v", cfg)
		}
	})

	t.Run("switching to github enforces its rules on the merged result", func(t *testing.T) {
		if _, err := mergeOIDCPatch(
			t.Context(),
			stored,
			json.RawMessage(`{"type":"github"}`),
		); err == nil ||
			!strings.Contains(err.Error(), "allowed_orgs") {
			t.Fatalf("expected an allowed_orgs error, got %v", err)
		}

		if _, err := mergeOIDCPatch(t.Context(), stored, json.RawMessage(`{"type":"github","allowed_orgs":["acme"]}`)); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("clearing hosted_domain with an empty string works", func(t *testing.T) {
		withHD := json.RawMessage(`{"issuer":"` + testIssuer + `","client_id":"id","client_secret":"s","hosted_domain":"example.com"}`)

		merged, err := mergeOIDCPatch(t.Context(), withHD, json.RawMessage(`{"hosted_domain":""}`))
		if err != nil {
			t.Fatalf("merge: %v", err)
		}

		if strings.Contains(string(merged), "example.com") {
			t.Errorf("hosted_domain not cleared: %s", merged)
		}
	})

	t.Run("a non-object patch is rejected", func(t *testing.T) {
		if _, err := mergeOIDCPatch(t.Context(), stored, json.RawMessage(`[]`)); err == nil {
			t.Fatal("expected an error")
		}
	})
}

func TestValidateOIDCConfig_ClientAuth(t *testing.T) {
	enableSecretEncryption(t)

	base := func(mut func(*models.OIDCConfig)) models.OIDCConfig {
		c := models.OIDCConfig{Issuer: testIssuer, ClientID: "id"}
		mut(&c)

		return c
	}

	tests := []struct {
		name    string
		cfg     models.OIDCConfig
		wantErr string // substring; empty means valid
	}{
		{"default needs the secret", base(func(*models.OIDCConfig) {}), "client_secret"},
		{"explicit client_secret", base(func(c *models.OIDCConfig) { c.ClientAuth = "client_secret"; c.ClientSecret = "s" }), ""},
		{"unknown method", base(func(c *models.OIDCConfig) { c.ClientAuth = "tls_client_auth" }), "client_auth"},
		{"private_key_jwt needs no secret", base(func(c *models.OIDCConfig) { c.ClientAuth = "private_key_jwt" }), ""},
		{
			"private_key_jwt rejects a secret",
			base(func(c *models.OIDCConfig) { c.ClientAuth = "private_key_jwt"; c.ClientSecret = "s" }),
			"client_secret is only valid",
		},
		{
			"private_key_jwt rejects garbage key material",
			base(func(c *models.OIDCConfig) { c.ClientAuth = "private_key_jwt"; c.ClientKey = "not a pem" }),
			"client_key",
		},
		{
			"private_key_jwt rejects federated fields",
			base(func(c *models.OIDCConfig) { c.ClientAuth = "private_key_jwt"; c.FederatedAudience = "api://x" }),
			"federated",
		},
		{"key material needs private_key_jwt", base(func(c *models.OIDCConfig) { c.ClientSecret = "s"; c.ClientKey = "k" }), "client_key"},
		{
			"federated file",
			base(func(c *models.OIDCConfig) {
				c.ClientAuth, c.FederatedSource, c.FederatedTokenFile = "federated", "file", "/var/run/secrets/token"
			}),
			"",
		},
		{
			"federated file needs an absolute path",
			base(func(c *models.OIDCConfig) {
				c.ClientAuth, c.FederatedSource, c.FederatedTokenFile = "federated", "file", "../token"
			}),
			"absolute",
		},
		{
			"federated aws needs an audience",
			base(func(c *models.OIDCConfig) { c.ClientAuth, c.FederatedSource = "federated", "aws_sts" }),
			"federated_audience",
		},
		{
			"federated aws",
			base(func(c *models.OIDCConfig) {
				c.ClientAuth, c.FederatedSource, c.FederatedAudience = "federated", "aws_sts", "api://AzureADTokenExchange"
			}),
			"",
		},
		{"federated needs a source", base(func(c *models.OIDCConfig) { c.ClientAuth = "federated" }), "federated_source"},
		{
			"federated rejects a secret",
			base(func(c *models.OIDCConfig) {
				c.ClientAuth, c.FederatedSource, c.FederatedTokenFile, c.ClientSecret = "federated", "file", "/t", "s"
			}),
			"client_secret is only valid",
		},
		{
			"github only supports the secret",
			models.OIDCConfig{
				Type: "github", ClientID: "id", AllowedOrgs: []string{"acme"}, ClientAuth: "private_key_jwt",
			},
			"github",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateOIDCConfig(t.Context(), &tc.cfg)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("error = %v, want one containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestMergeOIDCPatch_ClientAuthSwitchDropsOldCredentials(t *testing.T) {
	enableSecretEncryption(t)

	stored := json.RawMessage(`{"issuer":"` + testIssuer + `","client_id":"id","client_secret":"old-secret"}`)

	merged, err := mergeOIDCPatch(t.Context(), stored, json.RawMessage(`{"client_auth":"private_key_jwt"}`))
	if err != nil {
		t.Fatalf("merge: %v", err)
	}

	var cfg models.OIDCConfig
	if err := json.Unmarshal(merged, &cfg); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if cfg.ClientSecret != "" || cfg.ClientAuth != "private_key_jwt" {
		t.Errorf("the old secret must not survive the switch: %+v", cfg)
	}

	back, err := mergeOIDCPatch(t.Context(), merged, json.RawMessage(`{"client_auth":"client_secret"}`))
	if err == nil || !strings.Contains(err.Error(), "client_secret") {
		t.Fatalf("switching back without a secret must fail, got %s, %v", back, err)
	}
}

func TestMergeOIDCPatch_FederatedSourceSwitchDropsOldSetting(t *testing.T) {
	const base = `"issuer":"` + testIssuer + `","client_id":"id","client_auth":"federated",`

	file := `{` + base + `"federated_source":"file","federated_token_file":"/run/token"}`
	sts := `{` + base + `"federated_source":"aws_sts","federated_audience":"api://x"}`

	for _, tc := range []struct{ name, stored, patch, source, file, audience string }{
		{"file to aws_sts", file, `{"federated_source":"aws_sts","federated_audience":"api://x"}`, "aws_sts", "", "api://x"},
		{"aws_sts to file", sts, `{"federated_source":"file","federated_token_file":"/run/token"}`, "file", "/run/token", ""},
		{"same source keeps its setting", file, `{"federated_source":"file"}`, "file", "/run/token", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			merged, err := mergeOIDCPatch(t.Context(), json.RawMessage(tc.stored), json.RawMessage(tc.patch))
			if err != nil {
				t.Fatalf("merge: %v", err)
			}

			var cfg models.OIDCConfig
			if err := json.Unmarshal(merged, &cfg); err != nil {
				t.Fatalf("decode: %v", err)
			}

			if cfg.FederatedSource != tc.source || cfg.FederatedTokenFile != tc.file || cfg.FederatedAudience != tc.audience {
				t.Errorf("merged = %+v", cfg)
			}
		})
	}

	t.Run("new source without its setting", func(t *testing.T) {
		if _, err := mergeOIDCPatch(t.Context(), json.RawMessage(file), json.RawMessage(`{"federated_source":"aws_sts"}`)); err == nil {
			t.Error("accepted aws_sts without an audience")
		}
	})
}

func TestSSOProviderToResponse_NeverReturnsClientKey(t *testing.T) {
	raw := json.RawMessage(`{"issuer":"` + testIssuer + `","client_id":"id","client_auth":"private_key_jwt","client_key":"PEM-SECRET"}`)

	resp := ssoProviderToResponse(&models.SSOProvider{Kind: "oidc", OIDCConfig: raw})

	b, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	if strings.Contains(string(b), "PEM-SECRET") {
		t.Fatalf("client_key leaked: %s", b)
	}

	if resp.OIDCConfig["has_client_key"] != true || resp.OIDCConfig["client_auth"] != "private_key_jwt" {
		t.Errorf("oidc_config = %v", resp.OIDCConfig)
	}
}

func enableSecretEncryption(t *testing.T) {
	t.Helper()

	if err := crypto.Init(strings.Repeat("s", 32)); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = crypto.Init("") })
}

// Without OPENARTIFACT_SECRET_KEY a signing key would be stored in plaintext:
// private_key_jwt is refused on create and on update, the other methods work.
func TestPrivateKeyJWTNeedsSecretKey(t *testing.T) {
	cfg := models.OIDCConfig{Issuer: testIssuer, ClientID: "id", ClientAuth: "private_key_jwt"}
	if err := validateOIDCConfig(t.Context(), &cfg); !errors.Is(err, auth.ErrClientKeyNeedsSecretKey) {
		t.Errorf("create: err = %v", err)
	}

	stored := json.RawMessage(`{"issuer":"` + testIssuer + `","client_id":"id","client_secret":"old-secret"}`)
	if _, err := mergeOIDCPatch(t.Context(), stored, json.RawMessage(`{"client_auth":"private_key_jwt"}`)); !errors.Is(
		err, auth.ErrClientKeyNeedsSecretKey) {
		t.Errorf("patch: err = %v", err)
	}

	cfg = models.OIDCConfig{Issuer: testIssuer, ClientID: "id", ClientSecret: "s"}
	if err := validateOIDCConfig(t.Context(), &cfg); err != nil {
		t.Errorf("client_secret: %v", err)
	}
}

// Sending the stored private key again must not sign a new certificate: the
// identity provider trusts the one it was given. Another key, or the same key
// with its own certificate, does replace the stored bundle.
func TestMergeOIDCPatch_SameBareKeyKeepsCertificate(t *testing.T) {
	enableSecretEncryption(t)

	bareKey := func() string {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}

		return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	}

	patchKey := func(stored json.RawMessage, key string) (json.RawMessage, string) {
		patch, err := json.Marshal(map[string]string{"client_auth": "private_key_jwt", "client_key": key})
		if err != nil {
			t.Fatal(err)
		}

		merged, err := mergeOIDCPatch(t.Context(), stored, patch)
		if err != nil {
			t.Fatalf("merge: %v", err)
		}

		var cfg models.OIDCConfig
		if err := json.Unmarshal(merged, &cfg); err != nil {
			t.Fatal(err)
		}

		bundle, err := crypto.Decrypt(cfg.ClientKey)
		if err != nil || !crypto.IsEncrypted(cfg.ClientKey) {
			t.Fatalf("client_key is not stored encrypted: %v", err)
		}

		return merged, bundle
	}

	first := bareKey()
	stored, bundle := patchKey(json.RawMessage(`{"issuer":"`+testIssuer+`","client_id":"id","client_secret":"s"}`), first)

	if _, again := patchKey(stored, first); again != bundle {
		t.Error("the same key got a new certificate")
	}

	if _, other := patchKey(stored, bareKey()); other == bundle {
		t.Error("a different key was ignored")
	}

	otherCert, err := auth.PrepareClientKeyBundle(first)
	if err != nil {
		t.Fatal(err)
	}

	if _, got := patchKey(stored, otherCert); got != otherCert {
		t.Error("a certificate supplied with the key was ignored")
	}
}
