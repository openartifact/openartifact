// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package issues

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

func TestValidateProject(t *testing.T) {
	for _, tc := range []struct {
		kind, project string
		ok            bool
	}{
		{models.IssueConnectorJira, "SEC", true},
		{models.IssueConnectorJira, "SEC_2", true},
		{models.IssueConnectorJira, "sec", false},
		{models.IssueConnectorJira, "S", false},
		{models.IssueConnectorJira, "SEC-1", false},
		{models.IssueConnectorGitHub, "acme/sec-issues", true},
		{models.IssueConnectorGitHub, "acme", false},
		{models.IssueConnectorGitHub, "acme/a/b", false},
		{models.IssueConnectorGitHub, "ac me/x", false},
		{"gitlab", "a/b", false},
	} {
		if err := ValidateProject(tc.kind, tc.project); (err == nil) != tc.ok {
			t.Errorf("%s %q: err = %v, want ok=%v", tc.kind, tc.project, err, tc.ok)
		}
	}
}

func TestNormalizeBaseURL(t *testing.T) {
	ctx := context.Background()

	if got, err := NormalizeBaseURL(ctx, models.IssueConnectorGitHub, " "); err != nil || got != DefaultGitHubAPI {
		t.Fatalf("empty GitHub URL = %q, %v", got, err)
	}

	if got, err := NormalizeBaseURL(
		ctx,
		models.IssueConnectorJira,
		"https://93.184.216.34/jira//",
	); err != nil ||
		got != "https://93.184.216.34/jira" {
		t.Fatalf("got %q, %v", got, err)
	}

	for _, raw := range []string{
		"", "ftp://93.184.216.34", "93.184.216.34", "https://u:p@93.184.216.34", "https://93.184.216.34?x=1",
		"https://93.184.216.34#f", "http://127.0.0.1:8080", "http://169.254.169.254", "https://" + strings.Repeat("a", MaxURLLen),
	} {
		if got, err := NormalizeBaseURL(ctx, models.IssueConnectorJira, raw); err == nil {
			t.Errorf("%q was accepted as %q", raw, got)
		}
	}
}

func TestNormalizeLabels(t *testing.T) {
	got, err := NormalizeLabels([]string{" a ", "", "b", "a"})
	if err != nil || !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("got %v, %v", got, err)
	}

	if _, err := NormalizeLabels([]string{strings.Repeat("x", MaxLabelLen+1)}); err == nil {
		t.Fatal("an over-long label was accepted")
	}

	if _, err := NormalizeLabels(make([]string, MaxLabels+1)); err == nil {
		t.Fatal("too many labels were accepted")
	}
}

func TestIsSeverityIsLowercaseOnly(t *testing.T) {
	for _, s := range Severities() {
		if !IsSeverity(s) {
			t.Errorf("%s rejected", s)
		}
	}

	for _, s := range []string{"", "HIGH", "unknown", "urgent"} {
		if IsSeverity(s) {
			t.Errorf("%q accepted", s)
		}
	}
}
