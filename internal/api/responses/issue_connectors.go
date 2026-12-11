// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package responses

// IssueConnectorResponse is an issue tracker connector. The credential is
// write-only: it is never returned, only whether one is stored.
type IssueConnectorResponse struct {
	ID              string   `json:"id"`
	RepositoryID    *string  `json:"repository_id"`
	Name            string   `json:"name"`
	Kind            string   `json:"kind"`
	Enabled         bool     `json:"enabled"`
	BaseURL         string   `json:"base_url"`
	Project         string   `json:"project"`
	IssueType       string   `json:"issue_type"`
	CloseTransition string   `json:"close_transition"`
	Username        string   `json:"username"`
	HasCredentials  bool     `json:"has_credentials"`
	Labels          []string `json:"labels"`
	MinSeverity     string   `json:"min_severity"`
	MaxRetries      int      `json:"max_retries"`
	// Links counts the connector's links by status (pending, synced, failed);
	// only the single-connector endpoint fills it.
	Links     map[string]int64 `json:"links,omitempty"`
	CreatedAt string           `json:"created_at"`
	UpdatedAt string           `json:"updated_at"`
}

// IssueLinkResponse is the issue of one finding of one artifact.
type IssueLinkResponse struct {
	ID            string  `json:"id"`
	RepositoryID  string  `json:"repository_id"`
	ArtifactID    string  `json:"artifact_id"`
	Advisory      string  `json:"advisory"`
	Severity      string  `json:"severity"`
	Artifact      string  `json:"artifact"`
	DesiredState  string  `json:"desired_state"`
	SyncedState   string  `json:"synced_state"`
	Status        string  `json:"status"`
	Attempts      int     `json:"attempts"`
	NextAttemptAt *string `json:"next_attempt_at"`
	LastError     string  `json:"last_error"`
	IssueKey      string  `json:"issue_key"`
	IssueURL      string  `json:"issue_url"`
	LastSyncedAt  *string `json:"last_synced_at"`
	UpdatedAt     string  `json:"updated_at"`
}
