// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"
)

func TestRegistryTokenRoundTrip(t *testing.T) {
	tokens := NewRegistryTokens([]byte("secret"))
	now := time.Now()

	token, expires := tokens.Issue(RegistryKindToken, "digest-1", now)
	if !expires.Equal(now.Add(RegistryTokenTTL)) {
		t.Fatalf("expires = %v, want %v", expires, now.Add(RegistryTokenTTL))
	}

	claims, err := tokens.Verify(token, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}

	if claims.Kind != RegistryKindToken || claims.TokenDigest != "digest-1" || claims.Audience != RegistryService {
		t.Fatalf("claims = %+v", claims)
	}
}

func TestRegistryTokenRejections(t *testing.T) {
	tokens := NewRegistryTokens([]byte("secret"))
	now := time.Now()

	signed := func(c RegistryClaims) string {
		payload, _ := json.Marshal(c)
		body := base64.RawURLEncoding.EncodeToString(payload)

		return TokenPrefixRegistry + body + "." + tokens.sign(body)
	}

	valid := RegistryClaims{
		Audience:  RegistryService,
		Kind:      RegistryKindAnonymous,
		IssuedAt:  now.Unix(),
		ExpiresAt: now.Add(time.Minute).Unix(),
	}

	if _, err := tokens.Verify(signed(valid), now); err != nil {
		t.Fatalf("the control token is refused: %v", err)
	}

	wrongAudience := valid
	wrongAudience.Audience = "another-service"

	notYet := valid
	notYet.IssuedAt = now.Add(time.Hour).Unix()

	for name, token := range map[string]string{
		"expired":        signed(RegistryClaims{Audience: RegistryService, IssuedAt: now.Add(-time.Hour).Unix(), ExpiresAt: now.Add(-time.Second).Unix()}),
		"wrong audience": signed(wrongAudience),
		"issued ahead":   signed(notYet),
		"other key":      mustIssue(NewRegistryTokens([]byte("other")), now),
		"no prefix":      "x" + signed(valid),
		"unsigned":       TokenPrefixRegistry + base64.RawURLEncoding.EncodeToString([]byte(`{"aud":"openartifact","k":"token","exp":99999999999}`)),
		"empty":          "",
	} {
		if _, err := tokens.Verify(token, now); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The signing key is derived: a valid claim set MAC'd with the server secret
// itself (the key of the SSO relay state and the other uses of it) is no
// registry token.
func TestRegistryTokenKeyIsDomainSeparated(t *testing.T) {
	now := time.Now()
	payload, _ := json.Marshal(
		RegistryClaims{
			Audience:    RegistryService,
			Kind:        RegistryKindToken,
			TokenDigest: "d",
			IssuedAt:    now.Unix(),
			ExpiresAt:   now.Add(time.Minute).Unix(),
		},
	)
	body := base64.RawURLEncoding.EncodeToString(payload)

	mac := hmac.New(sha256.New, []byte("secret"))
	mac.Write([]byte(body))

	forged := TokenPrefixRegistry + body + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))

	if _, err := NewRegistryTokens([]byte("secret")).Verify(forged, now); err == nil {
		t.Fatal("a claim set signed with the raw secret verified")
	}
}

func mustIssue(tokens *RegistryTokens, now time.Time) string {
	token, _ := tokens.Issue(RegistryKindAnonymous, "", now)

	return token
}
