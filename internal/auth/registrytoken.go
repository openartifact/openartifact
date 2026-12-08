// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const (
	// TokenPrefixRegistry starts every registry token.
	TokenPrefixRegistry = "oa_reg_"
	// RegistryService is the service of the registry's Bearer challenge and the
	// audience of its tokens.
	RegistryService = "openartifact"
	// RegistryTokenTTL is how long a registry token is accepted.
	RegistryTokenTTL = 10 * time.Minute

	// registryTokenSkew tolerates a replica whose clock is a little behind the
	// one that issued the token.
	registryTokenSkew = time.Minute
	// registryTokenDomain separates the registry token key from every other use
	// of the server's HMAC key.
	registryTokenDomain = "openartifact.registrytoken.v1"
)

// Kinds of identity a registry token stands for.
const (
	// RegistryKindAnonymous is a client that sent no credentials.
	RegistryKindAnonymous = "anonymous"
	// RegistryKindToken is the holder of an access or deploy token.
	RegistryKindToken = "token"
	// RegistryKindLegacy is the holder of the deprecated API key.
	RegistryKindLegacy = "legacy"
)

// ErrInvalidRegistryToken is returned for a registry token that is malformed,
// forged, expired, or made for another service.
var ErrInvalidRegistryToken = errors.New("invalid registry token")

// RegistryClaims is what a registry token says: who the client authenticated
// as, never what it may do. Permissions are evaluated on every request from
// the identity, so a revoked token or a disabled user loses access at once.
type RegistryClaims struct {
	Audience string `json:"aud"`
	Kind     string `json:"k"`
	// TokenDigest is the lookup digest of the access or deploy token the client
	// authenticated with (RegistryKindToken only); the token's kind, scopes and
	// user are read from the database on every request.
	TokenDigest string `json:"th,omitempty"`
	IssuedAt    int64  `json:"iat"`
	ExpiresAt   int64  `json:"exp"`
}

// RegistryTokens issues and verifies the tokens of the registry's token
// service (the Docker Registry v2 token authentication flow). A token is an
// HMAC-SHA256 signed claim set; it is accepted only under /v2/.
type RegistryTokens struct {
	key []byte
}

// NewRegistryTokens derives the signing key from the server's HMAC secret.
func NewRegistryTokens(secret []byte) *RegistryTokens {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(registryTokenDomain))

	return &RegistryTokens{key: mac.Sum(nil)}
}

// Issue returns a token for the identity (kind, and for RegistryKindToken the
// digest of its token), valid for RegistryTokenTTL from now, and its expiry.
func (t *RegistryTokens) Issue(kind, tokenDigest string, now time.Time) (string, time.Time) {
	expires := now.Add(RegistryTokenTTL)

	claims := RegistryClaims{
		Audience:    RegistryService,
		Kind:        kind,
		TokenDigest: tokenDigest,
		IssuedAt:    now.Unix(),
		ExpiresAt:   expires.Unix(),
	}

	// A struct of strings and integers cannot fail to marshal.
	payload, _ := json.Marshal(claims) //nolint:errchkjson // see above

	body := base64.RawURLEncoding.EncodeToString(payload)

	return TokenPrefixRegistry + body + "." + t.sign(body), expires
}

// Verify returns the claims of a token Issue made less than RegistryTokenTTL
// ago.
func (t *RegistryTokens) Verify(token string, now time.Time) (*RegistryClaims, error) {
	rest, ok := strings.CutPrefix(token, TokenPrefixRegistry)
	if !ok {
		return nil, ErrInvalidRegistryToken
	}

	body, sig, ok := strings.Cut(rest, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(t.sign(body))) {
		return nil, ErrInvalidRegistryToken
	}

	payload, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return nil, ErrInvalidRegistryToken
	}

	var claims RegistryClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, ErrInvalidRegistryToken
	}

	if claims.Audience != RegistryService || !now.Before(time.Unix(claims.ExpiresAt, 0)) ||
		time.Unix(claims.IssuedAt, 0).After(now.Add(registryTokenSkew)) {
		return nil, ErrInvalidRegistryToken
	}

	return &claims, nil
}

func (t *RegistryTokens) sign(body string) string {
	mac := hmac.New(sha256.New, t.key)
	mac.Write([]byte(body))

	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
