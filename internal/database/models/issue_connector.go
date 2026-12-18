// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package models

import "time"

// Issue connector kinds (issue_connectors.kind).
const (
	IssueConnectorJira   = "jira"
	IssueConnectorGitHub = "github"
)

// Issue link states: what the tracker should hold (desired) and does hold
// (synced), and where the link is in its delivery (status).
const (
	IssueStateOpen   = "open"
	IssueStateClosed = "closed"
	// IssueStateNone is the synced state of a link whose issue was never created.
	IssueStateNone = "none"

	IssueLinkPending = "pending"
	IssueLinkSynced  = "synced"
	IssueLinkFailed  = "failed"
)

// IssueConnector sends an issue per vulnerability finding to an issue tracker.
type IssueConnector struct {
	ID           string `json:"id"`
	RepositoryID string `json:"repository_id"` // empty = every repository
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	Enabled      bool   `json:"enabled"`
	// BaseURL is the Jira site URL, or the GitHub REST API base.
	BaseURL string `json:"base_url"`
	// Project is the Jira project key, or the GitHub "owner/repo".
	Project string `json:"project"`
	// IssueType is the Jira issue type name; empty means Bug.
	IssueType string `json:"issue_type"`
	// CloseTransition names the Jira transition that resolves an issue; empty
	// picks one that leads to a status of the "done" category.
	CloseTransition string `json:"close_transition"`
	// Username is the Jira account for basic authentication; empty sends the
	// credential as a bearer token.
	Username string `json:"username"`
	// CredentialsEnc is the API token, encrypted (internal/crypto); never serialised.
	CredentialsEnc string `json:"-"`
	// Labels are added to every issue.
	Labels []string `json:"labels"`
	// MinSeverity is the lowest finding severity that gets an issue.
	MinSeverity string    `json:"min_severity"`
	MaxRetries  int       `json:"max_retries"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// IssueFinding is the snapshot of a vulnerability finding an issue is written
// from, taken when the finding is recorded so a delivery needs no scan lookup.
type IssueFinding struct {
	ID         string   `json:"id"`
	Severity   string   `json:"severity"`
	CVSS       float64  `json:"cvss,omitempty"`
	Summary    string   `json:"summary,omitempty"`
	FixedIn    string   `json:"fixed_in,omitempty"`
	Package    string   `json:"package,omitempty"`
	References []string `json:"references,omitempty"`
	Repository string   `json:"repository"`
	Format     string   `json:"format"`
	Name       string   `json:"name"`
	Version    string   `json:"version"`
	// Scanner is the scanner label of the scan that found it.
	Scanner string `json:"scanner,omitempty"`
}

// IssueLink is the issue of one finding of one artifact at one connector.
type IssueLink struct {
	ID           string
	ConnectorID  string
	RepositoryID string
	ArtifactID   string
	FindingKey   string
	Finding      IssueFinding
	DesiredState string
	SyncedState  string
	Status       string
	Attempts     int
	NextAttempt  time.Time
	LastError    string
	ExternalKey  string
	ExternalURL  string
	LastSyncedAt *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}
