// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"slices"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/pkg/logger"
)

func newTestScanner(tb testing.TB) *Scanner {
	tb.Helper()

	log, err := logger.New("error", "json", "stderr")
	if err != nil {
		tb.Fatalf("failed to create logger: %v", err)
	}

	return NewScanner(log)
}

func TestScanText_AWSAccessKey(t *testing.T) {
	scanner := newTestScanner(t)

	text := "AWS_ACCESS_KEY_ID=AKIAIOSFODNN7EXAMPLE"
	findings := scanner.ScanText(text)

	if len(findings) == 0 {
		t.Error("expected to find AWS access key")
	}

	found := false

	for _, f := range findings {
		if f.Type == "aws_access_key" {
			found = true

			if f.Severity != "critical" {
				t.Errorf("expected severity=critical, got %s", f.Severity)
			}

			break
		}
	}

	if !found {
		t.Error("expected to find aws_access_key type")
	}
}

func TestScanText_AWSSecretKey(t *testing.T) {
	scanner := newTestScanner(t)

	text := `aws_secret_access_key = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"`
	findings := scanner.ScanText(text)

	if len(findings) == 0 {
		t.Error("expected to find AWS secret key")
	}

	found := false

	for _, f := range findings {
		if f.Type == "aws_secret_key" {
			found = true

			if f.Severity != "critical" {
				t.Errorf("expected severity=critical, got %s", f.Severity)
			}

			break
		}
	}

	if !found {
		t.Error("expected to find aws_secret_key type")
	}
}

func TestScanText_GitHubToken(t *testing.T) {
	scanner := newTestScanner(t)

	// GitHub token pattern: ghp_[0-9a-zA-Z]{36}
	text := "token: ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdef1234"
	findings := scanner.ScanText(text)

	if len(findings) == 0 {
		t.Error("expected to find GitHub token")
	}

	found := false

	for _, f := range findings {
		if f.Type == "github_token" {
			found = true

			if f.Severity != "high" {
				t.Errorf("expected severity=high, got %s", f.Severity)
			}

			break
		}
	}

	if !found {
		t.Error("expected to find github_token type")
	}
}

func TestScanText_SlackToken(t *testing.T) {
	scanner := newTestScanner(t)

	text := "slack_token=xoxb-123456789-123456789-abcdefghijklmnop"
	findings := scanner.ScanText(text)

	if len(findings) == 0 {
		t.Error("expected to find Slack token")
	}

	found := false

	for _, f := range findings {
		if f.Type == "slack_token" {
			found = true

			if f.Severity != "high" {
				t.Errorf("expected severity=high, got %s", f.Severity)
			}

			break
		}
	}

	if !found {
		t.Error("expected to find slack_token type")
	}
}

func TestScanText_PrivateKey(t *testing.T) {
	scanner := newTestScanner(t)

	text := `-----BEGIN RSA PRIVATE KEY-----`
	text += `
MIIEpAIBAAKCAQEA1234567890...
-----END RSA PRIVATE KEY-----`

	findings := scanner.ScanText(text)

	if len(findings) == 0 {
		t.Error("expected to find private key")
	}

	found := false

	for _, f := range findings {
		if f.Type == "private_key" {
			found = true

			if f.Severity != "critical" {
				t.Errorf("expected severity=critical, got %s", f.Severity)
			}

			break
		}
	}

	if !found {
		t.Error("expected to find private_key type")
	}
}

func TestScanText_GenericPassword(t *testing.T) {
	scanner := newTestScanner(t)

	text := `password = "mysecretpass123"`
	findings := scanner.ScanText(text)

	if len(findings) == 0 {
		t.Error("expected to find generic password")
	}

	found := false

	for _, f := range findings {
		if f.Type == "generic_password" {
			found = true

			if f.Severity != "medium" {
				t.Errorf("expected severity=medium, got %s", f.Severity)
			}

			break
		}
	}

	if !found {
		t.Error("expected to find generic_password type")
	}
}

func TestScanText_JWTToken(t *testing.T) {
	scanner := newTestScanner(t)

	text := "jwt=eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U"
	findings := scanner.ScanText(text)

	if len(findings) == 0 {
		t.Error("expected to find JWT token")
	}

	found := false

	for _, f := range findings {
		if f.Type == "jwt_token" {
			found = true

			if f.Severity != "medium" {
				t.Errorf("expected severity=medium, got %s", f.Severity)
			}

			break
		}
	}

	if !found {
		t.Error("expected to find jwt_token type")
	}
}

func TestScanText_NoSecrets(t *testing.T) {
	scanner := newTestScanner(t)

	text := "This is just a clean text with no secrets. It contains normal information."
	findings := scanner.ScanText(text)

	if len(findings) > 0 {
		t.Errorf("expected no findings, got %d", len(findings))
	}
}

func TestScanText_MultipleSecrets(t *testing.T) {
	scanner := newTestScanner(t)

	text := ` //nolint:gosec // test fixture for secret scanner
AWS_KEY=AKIAIOSFODNN7EXAMPLE
password = "mysecretpass123"
github_token=ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdef12
`

	findings := scanner.ScanText(text)

	if len(findings) < 2 {
		t.Errorf("expected at least 2 findings, got %d", len(findings))
	}
}

func TestScanText_RedactedValue(t *testing.T) {
	scanner := newTestScanner(t)

	text := "AKIAIOSFODNN7EXAMPLE"
	findings := scanner.ScanText(text)

	if len(findings) == 0 {
		t.Fatal("expected to find secret")
	}

	// Nothing of the secret is kept: not a prefix, not its length.
	if redacted := findings[0].RedactedValue; redacted != "****" {
		t.Errorf("RedactedValue = %q, want %q", redacted, "****")
	}
}

func TestScanText_RedactedValue_ShortSecret(t *testing.T) {
	scanner := newTestScanner(t)

	// Create a short secret that matches a pattern (password needs at least 8 chars)
	text := "password = \"abcdefgh\""
	findings := scanner.ScanText(text)

	if len(findings) == 0 {
		t.Fatal("expected to find secret")
	}

	if redacted := findings[0].RedactedValue; redacted != "****" {
		t.Errorf("RedactedValue = %q, want %q", redacted, "****")
	}
}

func TestScanMetadata_WithSecrets(t *testing.T) {
	scanner := newTestScanner(t)

	metadata := map[string]any{
		"api_key": "sk_live_1234567890abcdefghij",
		"name":    "my-artifact",
	}

	findings := scanner.ScanMetadata(metadata)

	if len(findings) == 0 {
		t.Error("expected to find secrets in metadata")
	}
}

func TestScanMetadata_Clean(t *testing.T) {
	scanner := newTestScanner(t)

	metadata := map[string]any{
		"name":    "my-artifact",
		"version": "1.0.0",
		"author":  "john@example.com",
	}

	findings := scanner.ScanMetadata(metadata)

	if len(findings) > 0 {
		t.Errorf("expected no findings in clean metadata, got %d", len(findings))
	}
}

func TestScanText_StripeKey(t *testing.T) {
	scanner := newTestScanner(t)

	text := "stripe_key=sk_live_1234567890abcdefghij1234"
	findings := scanner.ScanText(text)

	if len(findings) == 0 {
		t.Error("expected to find Stripe key")
	}

	found := false

	for _, f := range findings {
		if f.Type == "stripe_key" {
			found = true

			if f.Severity != "critical" {
				t.Errorf("expected severity=critical, got %s", f.Severity)
			}

			break
		}
	}

	if !found {
		t.Error("expected to find stripe_key type")
	}
}

func TestScanText_GoogleAPIKey(t *testing.T) {
	scanner := newTestScanner(t)

	// Google API key pattern: AIza[0-9A-Za-z\-_]{35} (4 + 35 = 39 chars total)
	text := "google_api_key=AIzaSyDummyKeyWith35CharactersLongXYZAB"
	findings := scanner.ScanText(text)

	if len(findings) == 0 {
		t.Error("expected to find Google API key")
	}

	found := false

	for _, f := range findings {
		if f.Type == "google_api_key" {
			found = true

			if f.Severity != "high" {
				t.Errorf("expected severity=high, got %s", f.Severity)
			}

			break
		}
	}

	if !found {
		t.Error("expected to find google_api_key type")
	}
}

func TestScanText_NPMToken(t *testing.T) {
	scanner := newTestScanner(t)

	// npm token pattern: npm_[a-zA-Z0-9]{36}
	text := "npm_token=npm_abcdefghijklmnopqrstuvwxyz123456789012"
	findings := scanner.ScanText(text)

	if len(findings) == 0 {
		t.Error("expected to find npm token")
	}

	found := false

	for _, f := range findings {
		if f.Type == "npm_token" {
			found = true

			if f.Severity != "high" {
				t.Errorf("expected severity=high, got %s", f.Severity)
			}

			break
		}
	}

	if !found {
		t.Error("expected to find npm_token type")
	}
}

func TestScanText_DockerHubToken(t *testing.T) {
	scanner := newTestScanner(t)

	// docker_hub_token pattern: dckr_pat_[a-zA-Z0-9_-]{27}
	text := "docker_token=dckr_pat_abcdefghijklmnopqrstuvwxyz123"
	findings := scanner.ScanText(text)

	if len(findings) == 0 {
		t.Error("expected to find Docker Hub token")
	}

	found := false

	for _, f := range findings {
		if f.Type == "docker_hub_token" {
			found = true

			if f.Severity != "high" {
				t.Errorf("expected severity=high, got %s", f.Severity)
			}

			break
		}
	}

	if !found {
		t.Error("expected to find docker_hub_token type")
	}
}

func TestScanText_GenericAPIKey(t *testing.T) {
	scanner := newTestScanner(t)

	text := "api_key = 'abcdefghijklmnopqrst1234567890'"
	findings := scanner.ScanText(text)

	if len(findings) == 0 {
		t.Error("expected to find generic API key")
	}

	found := false

	for _, f := range findings {
		if f.Type == "generic_api_key" {
			found = true

			if f.Severity != "medium" {
				t.Errorf("expected severity=medium, got %s", f.Severity)
			}

			break
		}
	}

	if !found {
		t.Error("expected to find generic_api_key type")
	}
}

func TestScanText_GitHubOAuthToken(t *testing.T) {
	scanner := newTestScanner(t)

	// github_oauth pattern: gho_[0-9a-zA-Z]{36}
	text := "oauth_token=gho_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdef1234"
	findings := scanner.ScanText(text)

	if len(findings) == 0 {
		t.Error("expected to find GitHub OAuth token")
	}

	found := false

	for _, f := range findings {
		if f.Type == "github_oauth" {
			found = true

			if f.Severity != "high" {
				t.Errorf("expected severity=high, got %s", f.Severity)
			}

			break
		}
	}

	if !found {
		t.Error("expected to find github_oauth type")
	}
}

func TestScanText_GitHubAppToken(t *testing.T) {
	scanner := newTestScanner(t)

	// github_app_token pattern: (ghu|ghs)_[0-9a-zA-Z]{36}
	text := "app_token=ghu_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdef1234"
	findings := scanner.ScanText(text)

	if len(findings) == 0 {
		t.Error("expected to find GitHub App token")
	}

	found := false

	for _, f := range findings {
		if f.Type == "github_app_token" {
			found = true

			if f.Severity != "high" {
				t.Errorf("expected severity=high, got %s", f.Severity)
			}

			break
		}
	}

	if !found {
		t.Error("expected to find github_app_token type")
	}
}

func TestScanText_ECPrivateKey(t *testing.T) {
	scanner := newTestScanner(t)

	text := `-----BEGIN EC PRIVATE KEY-----`
	text += `
MHcCAQEEIIGlVmKjVmKjVmKjVmKjVmKjVmKjVmKjVmKjVmKjoAoGCCqGSM49
-----END EC PRIVATE KEY-----`

	findings := scanner.ScanText(text)

	if len(findings) == 0 {
		t.Error("expected to find EC private key")
	}

	found := false

	for _, f := range findings {
		if f.Type == "private_key" {
			found = true
			break
		}
	}

	if !found {
		t.Error("expected to find private_key type")
	}
}

func TestScanText_OpenSSHPrivateKey(t *testing.T) {
	scanner := newTestScanner(t)

	text := `-----BEGIN OPENSSH PRIVATE KEY-----
b3BlbnNzaC1rZXktdjEAAAAABG5vbmUtbm9uZS1ub25lAAAAAAAAAEcAAAAH
-----END OPENSSH PRIVATE KEY-----`

	findings := scanner.ScanText(text)

	if len(findings) == 0 {
		t.Error("expected to find OpenSSH private key")
	}

	found := false

	for _, f := range findings {
		if f.Type == "private_key" {
			found = true
			break
		}
	}

	if !found {
		t.Error("expected to find private_key type")
	}
}

// A hint names the line of its finding and quotes nothing, whatever the rule
// and however the secret is laid out.
func TestScanText_LineHintQuotesNothing(t *testing.T) {
	scanner := newTestScanner(t)

	key := "-----BEGIN EC " + "PRIVATE KEY-----\nTAILTAILTAIL\n-----END EC " + "PRIVATE KEY-----"
	lines := scanner.ScanText("a\nb\n" + key + "\npassword=hunter000000'TAIL\n")
	embedded := scanner.ScanMetadata(map[string]any{"k": key, "t": "npm_" + strings.Repeat("a", 36) + "TAIL"})

	for _, tt := range []struct {
		name     string
		findings []models.SecretFinding
		want     []string
	}{
		{"text", lines, []string{"line 3", "line 6"}},
		{"metadata", embedded, []string{"line 1", "line 1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, f := range tt.findings {
				got = append(got, f.LineHint)
			}

			if !slices.Equal(got, tt.want) {
				t.Errorf("hints = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestScanText_PrivateKeyHeaders(t *testing.T) {
	scanner := newTestScanner(t)

	for _, kind := range []string{"ENCRYPTED PRIVATE KEY", "PGP PRIVATE KEY BLOCK", "RSA PRIVATE KEY"} {
		findings := scanner.ScanText("-----BEGIN " + kind + "-----\nabc\n")

		if len(findings) != 1 || findings[0].Type != "private_key" {
			t.Errorf("%s: findings = %+v, want one private_key", kind, findings)
		}
	}
}
