// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/pkg/logger"
)

// SecretPattern represents a pattern for detecting secrets.
type SecretPattern struct {
	Name        string
	Description string
	Severity    string
	Regex       *regexp.Regexp
}

// Scanner scans text for secrets.
type Scanner struct {
	log      *logger.Logger
	patterns []SecretPattern
}

// NewScanner creates a new secret scanner.
func NewScanner(log *logger.Logger) *Scanner {
	return &Scanner{
		log:      log,
		patterns: defaultPatterns,
	}
}

//nolint:gochecknoglobals // immutable default secret detection patterns
var defaultPatterns = []SecretPattern{
	{
		Name:        "aws_access_key",
		Description: "AWS Access Key ID",
		Severity:    "critical",
		Regex:       regexp.MustCompile(`(?i)AKIA[0-9A-Z]{16}`),
	},
	{
		Name:        "aws_secret_key",
		Description: "AWS Secret Access Key",
		Severity:    "critical",
		Regex:       regexp.MustCompile(`(?i)aws.{0,20}secret.{0,20}['\"][0-9a-zA-Z/+]{40}['\"]`),
	},
	{
		Name:        "github_token",
		Description: "GitHub Personal Access Token",
		Severity:    "high",
		Regex:       regexp.MustCompile(`ghp_[0-9a-zA-Z]{36,}`),
	},
	{
		Name:        "github_oauth",
		Description: "GitHub OAuth Token",
		Severity:    "high",
		Regex:       regexp.MustCompile(`gho_[0-9a-zA-Z]{36,}`),
	},
	{
		Name:        "github_app_token",
		Description: "GitHub App Token",
		Severity:    "high",
		Regex:       regexp.MustCompile(`(ghu|ghs)_[0-9a-zA-Z]{36,}`),
	},
	{
		Name:        "slack_token",
		Description: "Slack API Token",
		Severity:    "high",
		Regex:       regexp.MustCompile(`xox[baprs]-[0-9a-zA-Z-]{10,}`),
	},
	{
		Name:        "stripe_key",
		Description: "Stripe API Key",
		Severity:    "critical",
		Regex:       regexp.MustCompile(`(?:r|s)k_live_[0-9a-zA-Z]{24,}`),
	},
	{
		Name:        "private_key",
		Description: "Private Key",
		Severity:    "critical",
		Regex:       regexp.MustCompile(`-----BEGIN (?:(?:RSA |EC |DSA |OPENSSH |ENCRYPTED )?PRIVATE KEY|PGP PRIVATE KEY BLOCK)-----`),
	},
	{
		Name:        "github_fine_grained_token",
		Description: "GitHub Fine-Grained Personal Access Token",
		Severity:    "high",
		Regex:       regexp.MustCompile(`github_pat_[0-9a-zA-Z_]{22,}`),
	},
	{
		Name:        "generic_api_key",
		Description: "Generic API Key",
		Severity:    "medium",
		Regex:       regexp.MustCompile(`(?i)(?:api[_-]?key|apikey|api[_-]?secret)['\"\s]*[:=]['\"\s]*([a-zA-Z0-9_\-]{20,})`),
	},
	{
		Name:        "generic_password",
		Description: "Generic Password",
		Severity:    "medium",
		Regex:       regexp.MustCompile(`(?i)(?:password|passwd|pwd)['\"\s]*[:=]['\"\s]*([^\s'\"]{8,})`),
	},
	{
		Name:        "jwt_token",
		Description: "JWT Token",
		Severity:    "medium",
		Regex:       regexp.MustCompile(`eyJ[a-zA-Z0-9_-]{10,}\.[a-zA-Z0-9_-]{10,}\.[a-zA-Z0-9_-]{10,}`),
	},
	{
		Name:        "google_api_key",
		Description: "Google API Key",
		Severity:    "high",
		Regex:       regexp.MustCompile(`AIza[0-9A-Za-z\-_]{35,}`),
	},
	{
		Name:        "npm_token",
		Description: "npm Access Token",
		Severity:    "high",
		Regex:       regexp.MustCompile(`npm_[a-zA-Z0-9]{36,}`),
	},
	{
		Name:        "docker_hub_token",
		Description: "Docker Hub Token",
		Severity:    "high",
		Regex:       regexp.MustCompile(`dckr_pat_[a-zA-Z0-9_-]{27,}`),
	},
}

// MaxFindings caps the findings one ScanText call returns. A scan of text
// full of matches would otherwise return, and the caller store, as many
// findings as the text has matches.
const MaxFindings = 1000

// redactedValue is the RedactedValue of every finding: the secret itself and
// every part of it, including its length, stay out of the stored result. The
// finding's Type says what kind of secret it is.
const redactedValue = "****"

// ScanText scans a text string for secrets. It returns at most MaxFindings
// findings, those of the first patterns in pattern order and, within a
// pattern, in text order. A finding quotes nothing of the text: its line hint
// only names the line the match starts on.
func (s *Scanner) ScanText(text string) []models.SecretFinding {
	type hit struct {
		pattern *SecretPattern
		start   int
	}

	var hits []hit

	for i := range s.patterns {
		pattern := &s.patterns[i]

		for _, match := range pattern.Regex.FindAllStringIndex(text, -1) {
			hits = append(hits, hit{pattern, match[0]})
		}
	}

	if len(hits) == 0 {
		return nil
	}

	if len(hits) > MaxFindings {
		s.log.Warnw("secret scan findings truncated", "matches", len(hits), "limit", MaxFindings)

		hits = hits[:MaxFindings]
	}

	var newlines []int

	for i := 0; ; i++ {
		n := strings.IndexByte(text[i:], '\n')
		if n < 0 {
			break
		}

		i += n
		newlines = append(newlines, i)
	}

	findings := make([]models.SecretFinding, 0, len(hits))

	for _, h := range hits {
		before, _ := slices.BinarySearch(newlines, h.start)

		findings = append(findings, models.SecretFinding{
			Type:          h.pattern.Name,
			Description:   h.pattern.Description,
			Severity:      h.pattern.Severity,
			RedactedValue: redactedValue,
			LineHint:      models.SecretLineHint(before + 1),
		})
	}

	return findings
}

// ScanMetadata scans artifact metadata map for secrets.
func (s *Scanner) ScanMetadata(metadata map[string]any) []models.SecretFinding {
	// Convert metadata to JSON string and scan
	metadataJSON, err := json.Marshal(metadata)
	if err != nil {
		s.log.Warnw("failed to marshal metadata for secret scanning", "error", err)
		return nil
	}

	return s.ScanText(string(metadataJSON))
}
