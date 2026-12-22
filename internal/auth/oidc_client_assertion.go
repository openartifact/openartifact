// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1" //nolint:gosec // G505: x5t is the SHA-1 certificate thumbprint Entra requires, not a security primitive
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/oauth2"

	"github.com/openartifact/openartifact/internal/crypto"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/netutil"
)

// SettingOIDCClientKeypair is the system_settings key holding the generated
// keypair that signs private_key_jwt client assertions: one PEM bundle (private
// key then certificate), encrypted with internal/crypto when a secret key is set.
// It is shared by every provider that does not carry its own client_key.
const SettingOIDCClientKeypair = "oidc.client_assertion_keypair"

const (
	// clientAssertionType is the RFC 7523 client_assertion_type.
	clientAssertionType = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer"
	// clientAssertionTTL is how long a signed assertion is valid; it is minted
	// per token request and only needs to outlive clock skew and one round trip.
	clientAssertionTTL = 5 * time.Minute
	pemPKCS8PrivateKey = "PRIVATE KEY"
)

var (
	// ErrClientKeyNeedsSecretKey is returned for private_key_jwt when the server
	// cannot encrypt the signing key.
	ErrClientKeyNeedsSecretKey = errors.New(
		"client_auth private_key_jwt needs OPENARTIFACT_SECRET_KEY to be set: the signing key is only stored encrypted")

	errClientKeyNoKey   = errors.New("client_key must contain an RSA private key in PEM format")
	errClientKeyExpired = errors.New("client_key certificate has expired")
	errClientKeyMulti   = errors.New("client_key must contain exactly one private key and at most one certificate")
	errClientAuthConfig = errors.New("oidc client authentication misconfigured")
)

// ClientKeyInfo is the public half of a client assertion key: what an admin
// registers at the identity provider.
type ClientKeyInfo struct {
	// CertificatePEM is the X.509 certificate (Entra certificate credential,
	// Keycloak "Certificate" key import).
	CertificatePEM string
	// KeyID is the kid header of the assertions (the SHA-256 thumbprint).
	KeyID string
	// SHA1Thumbprint and SHA256Thumbprint are the hex certificate thumbprints
	// (x5t and x5t#S256 as base64url are in every assertion header).
	SHA1Thumbprint   string
	SHA256Thumbprint string
	// JWKS is the public key set (with x5c, x5t and x5t#S256) for providers that
	// take a JWK or a JWKS (Okta, Keycloak, Authentik).
	JWKS jose.JSONWebKeySet
}

type clientAssertionKey struct {
	key  *rsa.PrivateKey
	cert *x509.Certificate
}

func (k *clientAssertionKey) thumbprints() ([sha1.Size]byte, [sha256.Size]byte) {
	return sha1.Sum(k.cert.Raw), sha256.Sum256(k.cert.Raw) //nolint:gosec // G401: see the import
}

func (k *clientAssertionKey) keyID() string {
	_, s256 := k.thumbprints()

	return base64.RawURLEncoding.EncodeToString(s256[:])
}

func (k *clientAssertionKey) info() ClientKeyInfo {
	s1, s256 := k.thumbprints()
	kid := k.keyID()

	return ClientKeyInfo{
		CertificatePEM:   string(pem.EncodeToMemory(&pem.Block{Type: pemCertificate, Bytes: k.cert.Raw})),
		KeyID:            kid,
		SHA1Thumbprint:   hex.EncodeToString(s1[:]),
		SHA256Thumbprint: hex.EncodeToString(s256[:]),
		JWKS: jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
			Key:                         &k.key.PublicKey,
			KeyID:                       kid,
			Algorithm:                   string(jose.RS256),
			Use:                         "sig",
			Certificates:                []*x509.Certificate{k.cert},
			CertificateThumbprintSHA1:   s1[:],
			CertificateThumbprintSHA256: s256[:],
		}}},
	}
}

// sign mints a client assertion for tokenURL (RFC 7523 section 3): issuer and
// subject are the client id, the audience is the token endpoint.
func (k *clientAssertionKey) sign(clientID, tokenURL string) (string, error) {
	s1, s256 := k.thumbprints()

	opts := (&jose.SignerOptions{}).WithType("JWT").
		WithHeader("x5t", base64.RawURLEncoding.EncodeToString(s1[:])).
		WithHeader("x5t#S256", base64.RawURLEncoding.EncodeToString(s256[:]))

	signer, err := jose.NewSigner(jose.SigningKey{
		Algorithm: jose.RS256,
		Key:       jose.JSONWebKey{Key: k.key, KeyID: k.keyID()},
	}, opts)
	if err != nil {
		return "", fmt.Errorf("client assertion signer: %w", err)
	}

	jti := make([]byte, 16)
	if _, err := rand.Read(jti); err != nil {
		return "", fmt.Errorf("client assertion jti: %w", err)
	}

	now := time.Now()

	tok, err := jwt.Signed(signer).Claims(jwt.Claims{
		Issuer:    clientID,
		Subject:   clientID,
		Audience:  jwt.Audience{tokenURL},
		ID:        hex.EncodeToString(jti),
		IssuedAt:  jwt.NewNumericDate(now),
		NotBefore: jwt.NewNumericDate(now.Add(-time.Minute)),
		Expiry:    jwt.NewNumericDate(now.Add(clientAssertionTTL)),
	}).Serialize()
	if err != nil {
		return "", fmt.Errorf("sign client assertion: %w", err)
	}

	return tok, nil
}

// PrepareClientKeyBundle validates a supplied client_key (an RSA private key,
// PKCS#1 or PKCS#8, optionally followed by its certificate) and returns the
// canonical bundle to store. A key without certificate gets a self-signed one,
// so the thumbprint an admin registers at the IdP stays stable.
func PrepareClientKeyBundle(keyMaterial string) (string, error) {
	keyPEM, certPEM, err := splitClientKeyMaterial(keyMaterial)
	if err != nil {
		return "", err
	}

	if certPEM == nil {
		key, err := parseClientKeyOnly(keyPEM)
		if err != nil {
			return "", err
		}

		cert, err := selfSignedCert(key, "openartifact-oidc-client")
		if err != nil {
			return "", fmt.Errorf("self-sign client certificate: %w", err)
		}

		return encodeKeypairPEM(key, cert)
	}

	key, cert, err := parseSAMLKeypair(keyPEM, certPEM)
	if err != nil {
		return "", fmt.Errorf("client_key: %w", err)
	}

	if time.Now().After(cert.NotAfter) {
		return "", errClientKeyExpired
	}

	return encodeKeypairPEM(key, cert)
}

// splitClientKeyMaterial returns the one private key block of keyMaterial and
// its certificate block (nil when there is none), both PEM encoded.
func splitClientKeyMaterial(keyMaterial string) ([]byte, []byte, error) {
	var (
		keyPEM, certPEM []byte
		keys, certs     int
	)

	rest := []byte(keyMaterial)

	for {
		var block *pem.Block

		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}

		switch block.Type {
		case pemRSAPrivateKey, pemPKCS8PrivateKey:
			keys++
			keyPEM = pem.EncodeToMemory(block)
		case pemCertificate:
			certs++
			certPEM = pem.EncodeToMemory(block)
		}
	}

	if keys == 0 {
		return nil, nil, errClientKeyNoKey
	}

	if keys > 1 || certs > 1 {
		return nil, nil, errClientKeyMulti
	}

	return keyPEM, certPEM, nil
}

// IsStoredClientKey reports whether keyMaterial is the private key of the stored
// bundle, sent without a certificate. Preparing it again would sign a new
// certificate and invalidate the one registered at the identity provider.
func IsStoredClientKey(keyMaterial, storedClientKey string) bool {
	if storedClientKey == "" {
		return false
	}

	keyPEM, certPEM, err := splitClientKeyMaterial(keyMaterial)
	if err != nil || certPEM != nil {
		return false
	}

	key, err := parseClientKeyOnly(keyPEM)
	if err != nil {
		return false
	}

	bundle, err := crypto.Decrypt(storedClientKey)
	if err != nil {
		return false
	}

	stored, _, err := splitSAMLKeypairPEM(bundle)

	return err == nil && key.Equal(stored)
}

// parseClientKeyOnly parses a lone RSA private key PEM (PKCS#1 or PKCS#8).
func parseClientKeyOnly(keyPEM []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return nil, errClientKeyNoKey
	}

	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}

	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse client_key: %w", err)
	}

	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errClientKeyNoKey
	}

	return key, nil
}

// resolveClientAssertionKey returns the key that signs a provider's assertions:
// its own client_key (stored encrypted) or the instance key generated once and
// kept in system_settings, so every replica publishes the same certificate.
//
// Without OPENARTIFACT_SECRET_KEY there is no key: crypto.Encrypt would store the
// private key in plaintext.
func resolveClientAssertionKey(ctx context.Context, store SettingsStore, storedClientKey string) (*clientAssertionKey, error) {
	if !crypto.Enabled() {
		return nil, ErrClientKeyNeedsSecretKey
	}

	var bundle string

	if storedClientKey != "" {
		plain, err := crypto.Decrypt(storedClientKey)
		if err != nil {
			return nil, fmt.Errorf("%w: client_key cannot be decrypted: %w", errClientAuthConfig, err)
		}

		bundle = plain
	} else {
		stored, err := loadOrCreateSetting(ctx, store, SettingOIDCClientKeypair, generateOIDCClientKeypairPEM)
		if err != nil {
			return nil, fmt.Errorf("oidc client assertion keypair: %w", err)
		}

		bundle = stored
	}

	key, cert, err := splitSAMLKeypairPEM(bundle)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errClientAuthConfig, err)
	}

	return &clientAssertionKey{key: key, cert: cert}, nil
}

func generateOIDCClientKeypairPEM() (string, error) {
	key, cert, err := generateSelfSignedCert("openartifact-oidc-client")
	if err != nil {
		return "", fmt.Errorf("generate oidc client keypair: %w", err)
	}

	return encodeKeypairPEM(key, cert)
}

// OIDCClientKeyInfo returns the public certificate and JWKS of the key a
// private_key_jwt provider signs with (generating the instance key on first
// use). storedClientKey is the provider's stored client_key, empty for the
// instance key.
func OIDCClientKeyInfo(ctx context.Context, store SettingsStore, storedClientKey string) (ClientKeyInfo, error) {
	k, err := resolveClientAssertionKey(ctx, store, storedClientKey)
	if err != nil {
		return ClientKeyInfo{}, err
	}

	return k.info(), nil
}

// clientAssertion produces the client_assertion for one token request.
func (p *OIDCProvider) clientAssertion(ctx context.Context, keys SettingsStore) (string, error) {
	tokenURL := p.Config.Endpoint.TokenURL

	switch p.Cfg.ClientAuth {
	case models.OIDCClientAuthPrivateKeyJWT:
		k, err := resolveClientAssertionKey(ctx, keys, p.Cfg.ClientKey)
		if err != nil {
			return "", err
		}

		return k.sign(p.Cfg.ClientID, tokenURL)
	case models.OIDCClientAuthFederated:
		return federatedAssertion(ctx, p.Cfg)
	}

	return "", fmt.Errorf("%w: unsupported client_auth %q", errClientAuthConfig, p.Cfg.ClientAuth)
}

// clientAuthOptions are the token request parameters that authenticate the
// client: none for client_secret (the oauth2 config sends the secret itself),
// the client assertion pair otherwise.
func (p *OIDCProvider) clientAuthOptions(ctx context.Context, keys SettingsStore) ([]oauth2.AuthCodeOption, error) {
	if p.Cfg.EffectiveClientAuth() == models.OIDCClientAuthSecret {
		return nil, nil
	}

	// The assertion is a bearer credential, and the endpoint comes from the
	// provider's discovery document: never send it in the clear.
	if !netutil.IsHTTPSOrLoopbackURL(p.Config.Endpoint.TokenURL) {
		return nil, fmt.Errorf("%w: client_auth %s needs an https token endpoint", ErrOIDCConfigInvalid, p.Cfg.ClientAuth)
	}

	assertion, err := p.clientAssertion(ctx, keys)
	if err != nil {
		return nil, fmt.Errorf("client assertion: %w", err)
	}

	return []oauth2.AuthCodeOption{
		oauth2.SetAuthURLParam("client_assertion_type", clientAssertionType),
		oauth2.SetAuthURLParam("client_assertion", assertion),
	}, nil
}
