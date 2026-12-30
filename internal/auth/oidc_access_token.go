// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	gooidc "github.com/coreos/go-oidc/v3/oidc"

	"github.com/openartifact/openartifact/internal/database/models"
)

// ErrAccessTokenNotAccepted means a bearer credential is not an OIDC access
// token this server accepts (unknown issuer, wrong audience, unknown user…).
var ErrAccessTokenNotAccepted = errors.New("oidc access token not accepted")

// OIDCIssuersStore is the part of the database OIDCIssuers needs.
type OIDCIssuersStore interface {
	ListEnabledSSOProviders(ctx context.Context) ([]*models.SSOProvider, error)
}

// OIDCIssuers returns the issuer URL of every enabled OIDC provider. It is
// what the protected-resource metadata advertises as authorization servers.
func OIDCIssuers(ctx context.Context, db OIDCIssuersStore) ([]string, error) {
	rows, err := db.ListEnabledSSOProviders(ctx)
	if err != nil {
		return nil, fmt.Errorf("list sso providers: %w", err)
	}

	issuers := make([]string, 0, len(rows))

	for _, row := range rows {
		cfg, ok := oidcRowConfig(row)
		if ok && cfg.Issuer != "" && !slices.Contains(issuers, cfg.Issuer) {
			issuers = append(issuers, cfg.Issuer)
		}
	}

	return issuers, nil
}

func oidcRowConfig(row *models.SSOProvider) (models.OIDCConfig, bool) {
	var cfg models.OIDCConfig

	if row == nil || row.Kind != "oidc" || json.Unmarshal(row.OIDCConfig, &cfg) != nil {
		return cfg, false
	}

	// Plain OAuth 2.0 providers (github, oauth2) issue no JWT access tokens.
	return cfg, cfg.Type == models.OIDCTypeOIDC
}

// unverifiedIssuer reads the iss claim of a compact JWT without verifying it.
// The value only selects which provider's keys verify the token afterwards.
func unverifiedIssuer(raw string) (string, bool) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 { //nolint:mnd // header.payload.signature
		return "", false
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false
	}

	var claims struct {
		Iss string `json:"iss"`
	}

	if json.Unmarshal(payload, &claims) != nil || claims.Iss == "" {
		return "", false
	}

	return claims.Iss, true
}

// VerifyOIDCAccessTokenStore is the part of the database VerifyOIDCAccessToken needs.
type VerifyOIDCAccessTokenStore interface {
	linkedUserStore
	ListEnabledSSOProviders(ctx context.Context) ([]*models.SSOProvider, error)
}

// VerifyOIDCAccessToken validates a JWT access token issued by one of the
// enabled OIDC providers for this server and returns the user it maps to.
//
// The token must be signed by the provider that its iss names, be unexpired and
// carry audience (the canonical MCP resource URI, RFC 8707) in aud; ID tokens
// minted for the web login (aud = client ID) therefore never qualify. The
// subject must already be linked to a local user through a provider of that issuer
// (ListEnabledSSOProviders/GetUserByExternalID): access tokens never provision
// users, and disabled users are refused.
func VerifyOIDCAccessToken(ctx context.Context, db VerifyOIDCAccessTokenStore, baseURL, rawToken, audience string) (*models.User, error) {
	issuer, ok := unverifiedIssuer(rawToken)
	if !ok {
		return nil, ErrAccessTokenNotAccepted
	}

	rows, err := db.ListEnabledSSOProviders(ctx)
	if err != nil {
		return nil, fmt.Errorf("list sso providers: %w", err)
	}

	// Several providers can share an issuer: Dex has one per connector.
	var candidates []*models.SSOProvider

	for _, row := range rows {
		if cfg, ok := oidcRowConfig(row); ok && cfg.Issuer == issuer {
			candidates = append(candidates, row)
		}
	}

	if len(candidates) == 0 {
		return nil, ErrAccessTokenNotAccepted
	}

	// They share the keys too, so one of them verifies the token for all.
	subject, err := verifyAccessTokenWith(ctx, candidates[0], baseURL, rawToken, audience)
	if err != nil {
		return nil, err
	}

	return linkedUser(ctx, db, candidates, subject)
}

// linkedUser returns the user subject is linked to through one of rows. A
// disabled user is refused whichever provider links it.
func linkedUser(ctx context.Context, db linkedUserStore, rows []*models.SSOProvider, subject string) (*models.User, error) {
	var found *models.User

	for _, row := range rows {
		user, err := db.GetUserByExternalID(ctx, subject, row.Slug)
		if err != nil {
			return nil, fmt.Errorf("get user by external id: %w", err)
		}

		if user != nil && user.Disabled {
			return nil, fmt.Errorf("%w: subject", ErrAccessTokenNotAccepted)
		}

		if found == nil {
			found = user
		}
	}

	if found == nil {
		return nil, fmt.Errorf("%w: subject", ErrAccessTokenNotAccepted)
	}

	return found, nil
}

// linkedUserStore is the part of the database linkedUser needs.
type linkedUserStore interface {
	GetUserByExternalID(ctx context.Context, externalID string, providerSlug string) (*models.User, error)
}

// verifyAccessTokenWith verifies the token with the keys of row's provider and
// returns its subject.
func verifyAccessTokenWith(ctx context.Context, row *models.SSOProvider, baseURL, rawToken, audience string) (string, error) {
	p, err := LoadOIDCProviderRow(ctx, row, baseURL)
	if err != nil {
		return "", fmt.Errorf("load oidc provider: %w", err)
	}

	token, err := verifyAccessToken(ctx, p, rawToken)
	if err != nil && IsUnknownKeyError(err) && allowOIDCReload(row.Slug) {
		// Possible key rotation: retry once with a freshly loaded provider.
		oidcCache.CompareAndDelete(row.Slug, p)

		if p, err = LoadOIDCProviderRow(ctx, row, baseURL); err != nil {
			return "", fmt.Errorf("reload oidc provider: %w", err)
		}

		token, err = verifyAccessToken(ctx, p, rawToken)
	}

	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrAccessTokenNotAccepted, err)
	}

	if !audienceMatches(token.Audience, audience) {
		return "", fmt.Errorf("%w: audience", ErrAccessTokenNotAccepted)
	}

	return token.Subject, nil
}

// verifyAccessToken checks signature, issuer and expiry. The client-ID
// audience check is skipped because an access token is not addressed to the
// login client; the caller enforces the resource audience instead.
func verifyAccessToken(ctx context.Context, p *OIDCProvider, raw string) (*gooidc.IDToken, error) {
	verifier := p.Provider.Verifier(&gooidc.Config{SkipClientIDCheck: true})

	return verifier.Verify(oidcContext(ctx), raw) //nolint:wrapcheck // callers wrap
}

// audienceMatches compares aud entries to the resource URI ignoring a trailing
// slash, the only normalization RFC 8707 clients commonly differ on.
func audienceMatches(aud []string, want string) bool {
	want = strings.TrimRight(want, "/")

	return slices.ContainsFunc(aud, func(a string) bool { return strings.TrimRight(a, "/") == want })
}
