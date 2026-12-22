// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/telemetry"
)

const (
	// federatedTokenMaxBytes bounds a token file; workload identity JWTs are a
	// few KiB.
	federatedTokenMaxBytes = 64 << 10
	awsSTSTimeout          = 30 * time.Second
	// awsSigningAlgorithm is the algorithm requested for AWS-issued tokens;
	// every OIDC relying party must support RS256.
	awsSigningAlgorithm = "RS256"
)

// federatedAssertion returns the workload identity token to present as client
// assertion. It is fetched on every call: projected service account tokens
// rotate, and AWS tokens are short-lived.
func federatedAssertion(ctx context.Context, cfg models.OIDCConfig) (string, error) {
	switch cfg.FederatedSource {
	case models.OIDCFederatedFile:
		return readFederatedTokenFile(cfg.FederatedTokenFile)
	case models.OIDCFederatedAWS:
		return awsWebIdentityToken(ctx, cfg.FederatedAudience)
	}

	return "", fmt.Errorf("%w: unsupported federated_source %q", errClientAuthConfig, cfg.FederatedSource)
}

// readFederatedTokenFile reads the token fresh from disk. The path is admin
// configuration (absolute, validated on write); only its failure class is
// reported, never the content. The content leaves the server, so anything that
// is not a JWT (a key, a password file) is refused.
func readFederatedTokenFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open federated token file: %w", err)
	}

	defer func() { _ = f.Close() }()

	raw, err := io.ReadAll(io.LimitReader(f, federatedTokenMaxBytes+1))
	if err != nil {
		return "", fmt.Errorf("read federated token file: %w", err)
	}

	token := strings.TrimSpace(string(raw))
	if token == "" || len(raw) > federatedTokenMaxBytes {
		return "", fmt.Errorf("%w: federated token file is empty or too large", errClientAuthConfig)
	}

	if !isSignedJWT(token) {
		return "", fmt.Errorf("%w: federated token file does not contain a signed JWT", errClientAuthConfig)
	}

	return token, nil
}

// isSignedJWT reports whether token has the shape of a compact JWS with a JSON
// header naming a signature algorithm and a JSON payload. The signature is the identity
// provider's to verify.
func isSignedJWT(token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[2] == "" {
		return false
	}

	var header struct {
		Alg string `json:"alg"`
	}

	var claims map[string]json.RawMessage

	for i, dst := range []any{&header, &claims} {
		raw, err := base64.RawURLEncoding.DecodeString(parts[i])
		if err != nil || json.Unmarshal(raw, dst) != nil {
			return false
		}
	}

	if _, err := base64.RawURLEncoding.DecodeString(parts[2]); err != nil {
		return false
	}

	return header.Alg != "" && !strings.EqualFold(header.Alg, "none") && claims != nil
}

// awsWebIdentityToken asks AWS STS for an outbound identity federation token
// (sts:GetWebIdentityToken) for audience, using the ambient AWS credentials
// (instance role, IRSA, environment). The AWS endpoints are not
// admin-controlled URLs and the credential chain needs the link-local metadata
// service, so this client is deliberately not the SSRF-guarded one.
func awsWebIdentityToken(ctx context.Context, audience string) (string, error) {
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx,
		awsconfig.WithHTTPClient(telemetry.WrapClient(&http.Client{Timeout: awsSTSTimeout})))
	if err != nil {
		return "", fmt.Errorf("load aws config: %w", err)
	}

	out, err := sts.NewFromConfig(awsCfg).GetWebIdentityToken(ctx, &sts.GetWebIdentityTokenInput{
		Audience:         []string{audience},
		SigningAlgorithm: aws.String(awsSigningAlgorithm),
	})
	if err != nil {
		return "", fmt.Errorf("sts get web identity token: %w", err)
	}

	token := aws.ToString(out.WebIdentityToken)
	if token == "" {
		return "", fmt.Errorf("%w: sts returned no web identity token", errClientAuthConfig)
	}

	return token, nil
}
