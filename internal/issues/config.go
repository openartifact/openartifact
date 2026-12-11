// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package issues

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/netutil"
)

// ConfigError is a connector setting that is not valid; its text is written
// for the administrator who sent it.
type ConfigError string

func (e ConfigError) Error() string { return string(e) }

// Limits of a connector's free-text settings.
const (
	MaxURLLen   = 2048
	MaxLabels   = 20
	MaxLabelLen = 50
)

var (
	jiraProjectRe   = regexp.MustCompile(`^[A-Z][A-Z0-9_]+$`)
	githubProjectRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
)

// Kinds are the connector kinds, in the order the docs list them.
func Kinds() []string { return []string{models.IssueConnectorJira, models.IssueConnectorGitHub} }

// IsKind reports whether kind is a connector kind.
func IsKind(kind string) bool {
	return kind == models.IssueConnectorJira || kind == models.IssueConnectorGitHub
}

// Severities are the values of a connector's min_severity.
func Severities() []string {
	return []string{SeverityCritical, SeverityHigh, SeverityMedium, SeverityLow}
}

// IsSeverity reports whether s is a min_severity value.
func IsSeverity(s string) bool { return SeverityRank(s) > 0 && s == strings.ToLower(s) }

// ValidateProject checks the project of a connector: a Jira project key
// ("SEC") or a GitHub repository ("owner/repo").
func ValidateProject(kind, project string) error {
	switch kind {
	case models.IssueConnectorJira:
		if !jiraProjectRe.MatchString(project) || len(project) > 255 {
			return ConfigError("project must be a Jira project key such as SEC (uppercase letters, digits and underscores)")
		}
	case models.IssueConnectorGitHub:
		if !githubProjectRe.MatchString(project) || len(project) > 255 {
			return ConfigError("project must be a GitHub repository written owner/repo")
		}
	default:
		return ConfigError(fmt.Sprintf("unknown kind %q", kind))
	}

	return nil
}

// NormalizeBaseURL checks the base URL of a connector and returns it without a
// trailing slash. An empty GitHub URL is github.com's API. The address must be
// one the server may reach (netutil's SSRF check; the dial is checked again on
// every request).
func NormalizeBaseURL(ctx context.Context, kind, raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")

	if raw == "" {
		if kind == models.IssueConnectorGitHub {
			return DefaultGitHubAPI, nil
		}

		return "", ConfigError("base_url is required")
	}

	if len(raw) > MaxURLLen {
		return "", ConfigError("base_url is too long")
	}

	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", ConfigError("base_url must be an absolute http(s) URL")
	}

	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", ConfigError("base_url must not carry credentials, a query or a fragment")
	}

	if err := netutil.ValidateOutboundURLContext(ctx, raw); err != nil {
		return "", fmt.Errorf("base_url: %w", err)
	}

	return raw, nil
}

// NormalizeLabels trims the labels, drops empty ones and duplicates, and checks the limits.
func NormalizeLabels(labels []string) ([]string, error) {
	if len(labels) > MaxLabels {
		return nil, ConfigError(fmt.Sprintf("at most %d labels", MaxLabels))
	}

	out := make([]string, 0, len(labels))
	seen := make(map[string]struct{}, len(labels))

	for _, l := range labels {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}

		if len([]rune(l)) > MaxLabelLen {
			return nil, ConfigError(fmt.Sprintf("a label is longer than %d characters", MaxLabelLen))
		}

		if _, dup := seen[l]; dup {
			continue
		}

		seen[l] = struct{}{}

		out = append(out, l)
	}

	return out, nil
}
