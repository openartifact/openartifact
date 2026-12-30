// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package models

import (
	"strconv"
	"strings"
	"time"
)

const secretLineHintPrefix = "line "

// SecretLineHint is the line hint of a finding on the given 1-based line.
func SecretLineHint(line int) string { return secretLineHintPrefix + strconv.Itoa(line) }

// IsSecretLineHint reports whether s is a hint SecretLineHint made, the only
// form that is known to hold no part of the scanned text.
func IsSecretLineHint(s string) bool {
	n, ok := strings.CutPrefix(s, secretLineHintPrefix)
	if !ok {
		return false
	}

	line, err := strconv.Atoi(n)

	return err == nil && line > 0 && SecretLineHint(line) == s
}

// SecretFinding represents a single secret finding in a scan.
type SecretFinding struct {
	Type          string `json:"type"`
	Description   string `json:"description"`
	Severity      string `json:"severity"` // low, medium, high, critical
	RedactedValue string `json:"redacted_value"`
	LineHint      string `json:"line_hint"`
}

// SecretScanResult represents a secret scan result for an artifact.
type SecretScanResult struct {
	ID           string
	RepositoryID string
	ArtifactID   string
	ScanStatus   string // "pending", "completed", "failed", "clean", "flagged"
	Findings     []SecretFinding
	FindingCount int
	Quarantined  bool
	ScanError    string
	ScannedAt    *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}
