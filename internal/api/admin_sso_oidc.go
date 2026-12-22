// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/crypto"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/netutil"
)

// validateOIDCConfig applies the create/patch rules to a (plaintext-secret)
// oidc_config: provider type, required fields per type, outbound-URL safety,
// tenant and organization gates, and sane claim names.
func validateOIDCConfig(ctx context.Context, cfg *models.OIDCConfig) error {
	switch cfg.Type {
	case models.OIDCTypeOIDC:
		if cfg.Issuer == "" || cfg.ClientID == "" {
			return errors.New("oidc_config requires issuer and client_id") //nolint:err113 // validation message surfaced to the admin
		}
	case models.OIDCTypeGitHub, models.OIDCTypeOAuth2:
		if cfg.ClientID == "" {
			return errors.New("oidc_config requires client_id") //nolint:err113 // validation message surfaced to the admin
		}
	default:
		return errors.New( //nolint:err113 // validation message surfaced to the admin
			`oidc_config.type must be empty, "github" or "oauth2"`,
		)
	}

	if err := validateOIDCClientAuth(cfg); err != nil {
		return err
	}

	if err := validateOIDCURLs(ctx, cfg); err != nil {
		return err
	}

	if err := validateOIDCTypeRules(cfg); err != nil {
		return err
	}

	if err := validateDexConnector(cfg); err != nil {
		return err
	}

	for name, v := range map[string]string{
		"username_claim": cfg.UsernameClaim, "email_claim": cfg.EmailClaim,
		"name_claim": cfg.NameClaim, "groups_claim": cfg.GroupsClaim,
		"hosted_domain": cfg.HostedDomain,
	} {
		if err := validateMappingName("oidc_config."+name, v); err != nil {
			return err
		}
	}

	for _, s := range cfg.Scopes {
		if s == "" || strings.ContainsAny(s, " \t\r\n") {
			return errors.New( //nolint:err113 // validation message surfaced to the admin
				"oidc_config.scopes entries must be non-empty and contain no whitespace",
			)
		}
	}

	return nil
}

// validateOIDCClientAuth checks the token endpoint authentication: the secret
// for client_secret, nothing secret for the assertion methods (the key and the
// federated source are validated instead). cfg.ClientKey is replaced by its
// canonical bundle.
func validateOIDCClientAuth(cfg *models.OIDCConfig) error {
	switch cfg.ClientAuth {
	case "", models.OIDCClientAuthSecret:
		return validateOIDCSecretAuth(cfg)
	case models.OIDCClientAuthPrivateKeyJWT, models.OIDCClientAuthFederated:
	default:
		return errors.New( //nolint:err113 // validation message surfaced to the admin
			`oidc_config.client_auth must be "client_secret", "private_key_jwt" or "federated"`,
		)
	}

	if cfg.Type == models.OIDCTypeGitHub {
		return errors.New( //nolint:err113 // validation message surfaced to the admin
			"oidc_config.client_auth must be client_secret for type github",
		)
	}

	if cfg.ClientSecret != "" {
		return errors.New( //nolint:err113 // validation message surfaced to the admin
			"oidc_config.client_secret is only valid with client_auth client_secret",
		)
	}

	if cfg.ClientAuth == models.OIDCClientAuthPrivateKeyJWT {
		return validateOIDCPrivateKeyJWT(cfg)
	}

	return validateOIDCFederated(cfg)
}

func validateOIDCSecretAuth(cfg *models.OIDCConfig) error {
	if cfg.ClientSecret == "" {
		return errors.New("oidc_config requires client_secret") //nolint:err113 // validation message surfaced to the admin
	}

	if crypto.IsEncrypted(cfg.ClientSecret) {
		return errors.New( //nolint:err113 // validation message surfaced to the admin
			"oidc_config.client_secret must be the plaintext secret",
		)
	}

	if cfg.ClientKey != "" || cfg.FederatedSource != "" || cfg.FederatedTokenFile != "" || cfg.FederatedAudience != "" {
		return errors.New( //nolint:err113 // validation message surfaced to the admin
			"oidc_config.client_key and federated_* need client_auth private_key_jwt or federated",
		)
	}

	return nil
}

func validateOIDCPrivateKeyJWT(cfg *models.OIDCConfig) error {
	if cfg.FederatedSource != "" || cfg.FederatedTokenFile != "" || cfg.FederatedAudience != "" {
		return errors.New( //nolint:err113 // validation message surfaced to the admin
			"oidc_config.federated_* is only valid with client_auth federated",
		)
	}

	if !crypto.Enabled() {
		return auth.ErrClientKeyNeedsSecretKey
	}

	if cfg.ClientKey == "" {
		return nil
	}

	if crypto.IsEncrypted(cfg.ClientKey) {
		return errors.New("oidc_config.client_key must be the plaintext PEM") //nolint:err113 // validation message surfaced to the admin
	}

	bundle, err := auth.PrepareClientKeyBundle(cfg.ClientKey)
	if err != nil {
		return fmt.Errorf("oidc_config.client_key: %w", err)
	}

	cfg.ClientKey = bundle

	return nil
}

func validateOIDCFederated(cfg *models.OIDCConfig) error {
	if cfg.ClientKey != "" {
		return errors.New( //nolint:err113 // validation message surfaced to the admin
			"oidc_config.client_key is only valid with client_auth private_key_jwt",
		)
	}

	switch cfg.FederatedSource {
	case models.OIDCFederatedFile:
		if !filepath.IsAbs(cfg.FederatedTokenFile) {
			return errors.New( //nolint:err113 // validation message surfaced to the admin
				"oidc_config.federated_token_file must be an absolute path for federated_source file",
			)
		}

		if cfg.FederatedAudience != "" {
			return errors.New( //nolint:err113 // validation message surfaced to the admin
				"oidc_config.federated_audience is only valid for federated_source aws_sts",
			)
		}
	case models.OIDCFederatedAWS:
		if cfg.FederatedAudience == "" {
			return errors.New( //nolint:err113 // validation message surfaced to the admin
				"oidc_config.federated_audience is required for federated_source aws_sts",
			)
		}

		if cfg.FederatedTokenFile != "" {
			return errors.New( //nolint:err113 // validation message surfaced to the admin
				"oidc_config.federated_token_file is only valid for federated_source file",
			)
		}
	default:
		return errors.New( //nolint:err113 // validation message surfaced to the admin
			`oidc_config.federated_source must be "file" or "aws_sts" for client_auth federated`,
		)
	}

	return nil
}

// validateOIDCURLs requires every configured URL to be https (http only for
// loopback) and to pass the outbound SSRF validation; the issuer is mandatory
// for a standards-compliant provider and url fields mandatory for "oauth2".
func validateOIDCURLs(ctx context.Context, cfg *models.OIDCConfig) error {
	urls := []struct{ field, value string }{
		{"issuer", cfg.Issuer},
		{"authorization_url", cfg.AuthorizationURL},
		{"token_url", cfg.TokenURL},
		{"userinfo_url", cfg.UserinfoURL},
		{"auth_base_url", cfg.AuthBaseURL},
		{"api_base_url", cfg.APIBaseURL},
		{"graph_endpoint", cfg.GraphEndpoint},
	}

	if cfg.Type == models.OIDCTypeOAuth2 {
		for _, u := range urls[1:4] {
			if u.value == "" {
				return fmt.Errorf( //nolint:err113 // validation message surfaced to the admin
					"oidc_config.%s is required for type oauth2",
					u.field,
				)
			}
		}
	}

	for _, u := range urls {
		if u.value == "" {
			continue
		}

		if err := requireHTTPSIdentityURL(u.value); err != nil {
			return fmt.Errorf("oidc_config.%s: %w", u.field, err)
		}

		if err := netutil.ValidateOutboundURLContext(ctx, u.value); err != nil {
			return fmt.Errorf("oidc_config.%s: %w", u.field, err)
		}
	}

	return nil
}

// validateOIDCTypeRules checks the gates that make a provider safe to enable:
// allowed_orgs for GitHub, allowed_tenants for Entra multi-tenant authorities.
func validateOIDCTypeRules(cfg *models.OIDCConfig) error {
	if cfg.Type == models.OIDCTypeGitHub {
		if len(cfg.AllowedOrgs) == 0 {
			return errors.New( //nolint:err113 // validation message surfaced to the admin
				"oidc_config.allowed_orgs is required for type github",
			)
		}

		for _, o := range cfg.AllowedOrgs {
			if o == "" || strings.ContainsAny(o, " \t\r\n/") {
				return errors.New( //nolint:err113 // validation message surfaced to the admin
					"oidc_config.allowed_orgs entries must be organization logins",
				)
			}
		}
	}

	if cfg.Type == models.OIDCTypeOIDC && auth.IsEntraMultiTenantAuthority(cfg.Issuer) && len(cfg.AllowedTenants) == 0 {
		return errors.New( //nolint:err113 // validation message surfaced to the admin
			"oidc_config.allowed_tenants is required for a multi-tenant Entra authority (common, organizations, consumers)",
		)
	}

	for _, t := range cfg.AllowedTenants {
		if !auth.IsEntraGUID(t) {
			return errors.New( //nolint:err113 // validation message surfaced to the admin
				"oidc_config.allowed_tenants entries must be tenant IDs (GUIDs)",
			)
		}
	}

	return nil
}

// validateDexConnector checks dex_connector_id: a Dex-only field (type ""),
// a plain connector id, and, when scopes are explicit, the federated:id scope
// without which Dex sends no connector in the ID token and every login would
// be denied.
func validateDexConnector(cfg *models.OIDCConfig) error {
	if cfg.DexConnectorID == "" {
		return nil
	}

	if cfg.Type != models.OIDCTypeOIDC {
		return errors.New( //nolint:err113 // validation message surfaced to the admin
			"oidc_config.dex_connector_id is only valid for a standards-compliant provider (empty type)",
		)
	}

	if !auth.ValidDexConnectorID(cfg.DexConnectorID) {
		return errors.New( //nolint:err113 // validation message surfaced to the admin
			"oidc_config.dex_connector_id must be 1 to 64 characters of letters, digits, '_' and '-'",
		)
	}

	if len(cfg.Scopes) > 0 && !slices.Contains(cfg.Scopes, auth.DexFederatedIDScope) {
		return errors.New( //nolint:err113 // validation message surfaced to the admin
			"oidc_config.scopes must include federated:id when dex_connector_id is set",
		)
	}

	return nil
}
