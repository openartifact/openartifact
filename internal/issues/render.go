// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package issues

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
)

// maxReferences bounds the links an issue lists.
const maxReferences = 10

// Severity names, lowest to highest, as a connector's min_severity spells them.
const (
	SeverityLow      = "low"
	SeverityMedium   = "medium"
	SeverityHigh     = "high"
	SeverityCritical = "critical"
)

// SeverityRank orders severities (case-insensitive): critical 4, high 3,
// medium 2, low 1, anything else (UNKNOWN) 0.
func SeverityRank(severity string) int {
	switch strings.ToLower(severity) {
	case SeverityCritical:
		return 4
	case SeverityHigh:
		return 3
	case SeverityMedium:
		return 2
	case SeverityLow:
		return 1
	default:
		return 0
	}
}

// FindingKey identifies a finding across rescans of an artifact: the advisory
// id, qualified by the package for a finding of a container image scan, which
// covers many packages.
func FindingKey(v models.Vulnerability) string {
	if v.Package == "" {
		return v.ID
	}

	return v.ID + "|" + v.Package
}

// Render writes the issue of a finding. The text is plain lines and "- " lists,
// which Jira and GitHub both render. webURL is the public URL of the server,
// empty when none is configured.
func Render(f models.IssueFinding, labels []string, webURL string) Issue {
	subject := f.Name
	if f.Version != "" {
		subject += "@" + f.Version
	}

	title := fmt.Sprintf("[%s] %s in %s (%s)", strings.ToUpper(f.Severity), f.ID, subject, f.Repository)

	var b strings.Builder

	b.WriteString("OpenArtifact found a vulnerability in an artifact it stores.\n\n")
	fmt.Fprintf(&b, "- Advisory: %s\n", f.ID)

	if f.CVSS > 0 {
		fmt.Fprintf(&b, "- Severity: %s (CVSS %.1f)\n", strings.ToUpper(f.Severity), f.CVSS)
	} else {
		fmt.Fprintf(&b, "- Severity: %s\n", strings.ToUpper(f.Severity))
	}

	fmt.Fprintf(&b, "- Artifact: %s\n", subject)
	fmt.Fprintf(&b, "- Repository: %s (%s)\n", f.Repository, f.Format)

	if f.Package != "" {
		fmt.Fprintf(&b, "- Affected package: %s\n", f.Package)
	}

	if f.FixedIn != "" {
		fmt.Fprintf(&b, "- Fixed in: %s\n", f.FixedIn)
	}

	if f.Scanner != "" {
		fmt.Fprintf(&b, "- Found by: %s\n", f.Scanner)
	}

	if link := artifactLink(webURL, f); link != "" {
		fmt.Fprintf(&b, "- In OpenArtifact: %s\n", link)
	}

	if f.Summary != "" {
		b.WriteString("\n" + f.Summary + "\n")
	}

	if len(f.References) > 0 {
		b.WriteString("\nReferences:\n")

		for _, ref := range f.References[:min(len(f.References), maxReferences)] {
			b.WriteString("- " + ref + "\n")
		}
	}

	b.WriteString("\nOpenArtifact manages this issue and closes it once the finding is resolved.\n")

	return Issue{Title: title, Body: b.String(), Labels: labels}
}

// ResolvedComment is the comment left on an issue when it is closed.
const ResolvedComment = "OpenArtifact no longer reports this finding for the artifact (it was fixed, " +
	"withdrawn or no longer applies), so this issue is closed."

// artifactLink is the page of the package in the web UI.
func artifactLink(webURL string, f models.IssueFinding) string {
	if webURL == "" || f.Repository == "" || f.Name == "" {
		return ""
	}

	segments := strings.Split(f.Name, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}

	return strings.TrimRight(webURL, "/") + "/repos/" + url.PathEscape(f.Repository) + "/packages/" + strings.Join(segments, "/")
}
