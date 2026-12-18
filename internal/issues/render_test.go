// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package issues

import (
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

func TestRenderNamesTheFindingAndTheArtifact(t *testing.T) {
	refs := make([]string, 15)
	for i := range refs {
		refs[i] = "https://example.com/ref" + string(rune('a'+i))
	}

	issue := Render(models.IssueFinding{
		ID: "CVE-2024-1", Severity: "HIGH", CVSS: 7.5, Summary: "overflow", FixedIn: "1.2.4", Package: "libx",
		References: refs, Repository: "npm-hosted", Format: "npm", Name: "@acme/lib", Version: "1.2.3", Scanner: "osv",
	}, []string{"security"}, "https://oa.example/")

	if issue.Title != "[HIGH] CVE-2024-1 in @acme/lib@1.2.3 (npm-hosted)" {
		t.Fatalf("title = %q", issue.Title)
	}

	for _, want := range []string{
		"- Severity: HIGH (CVSS 7.5)", "- Fixed in: 1.2.4", "- Affected package: libx", "overflow",
		"- In OpenArtifact: https://oa.example/repos/npm-hosted/packages/@acme/lib",
	} {
		if !strings.Contains(issue.Body, want) {
			t.Errorf("body lacks %q:\n%s", want, issue.Body)
		}
	}

	if got := strings.Count(issue.Body, "https://example.com/ref"); got != maxReferences {
		t.Fatalf("%d references listed, want %d", got, maxReferences)
	}

	if len(issue.Labels) != 1 || issue.Labels[0] != "security" {
		t.Fatalf("labels = %v", issue.Labels)
	}
}

func TestRenderWithoutAPublicURLHasNoLinkBack(t *testing.T) {
	issue := Render(models.IssueFinding{ID: "GHSA-1", Severity: "LOW", Repository: "r", Name: "n"}, nil, "")
	if strings.Contains(issue.Body, "In OpenArtifact") || strings.Contains(issue.Body, "CVSS") {
		t.Fatalf("body has an empty field:\n%s", issue.Body)
	}
}

func TestFindingKeyQualifiesImageFindingsByPackage(t *testing.T) {
	if got := FindingKey(models.Vulnerability{ID: "CVE-1"}); got != "CVE-1" {
		t.Fatalf("key = %q", got)
	}

	if got := FindingKey(models.Vulnerability{ID: "CVE-1", Package: "openssl"}); got != "CVE-1|openssl" {
		t.Fatalf("key = %q", got)
	}
}

func TestSeverityRankOrdersAndIgnoresCase(t *testing.T) {
	order := []string{"UNKNOWN", "low", "Medium", "HIGH", "critical"}
	for i := 1; i < len(order); i++ {
		if SeverityRank(order[i]) <= SeverityRank(order[i-1]) {
			t.Fatalf("%s must rank above %s", order[i], order[i-1])
		}
	}
}
