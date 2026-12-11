// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/openartifact/openartifact/internal/database/dbsqlc"
	"github.com/openartifact/openartifact/internal/database/models"
)

// IssueConnectorStore owns the issue tracker connectors and their links.
type IssueConnectorStore struct{ *core }

// IssueConnectorPatch names the columns an edit writes; nil fields leave the
// stored value alone. Credentials is only written when SetCredentials is true,
// an empty value clearing it.
type IssueConnectorPatch struct {
	Name            *string
	Enabled         *bool
	BaseURL         *string
	IssueType       *string
	CloseTransition *string
	Username        *string
	SetCredentials  bool
	CredentialsEnc  string
	Labels          []string
	MinSeverity     *string
	MaxRetries      *int
}

// IssueLinkResult is the outcome of one delivery attempt (UpdateIssueLinkResult).
type IssueLinkResult struct {
	// OK: the tracker now holds NewState, at ExternalKey / ExternalURL.
	OK          bool
	NewState    string
	ExternalKey string
	ExternalURL string
	// On failure: the status the link takes (pending, or failed when the
	// attempts ran out), its attempt count, when it is due again and why it failed.
	FailureStatus string
	Attempts      int
	NextAttempt   time.Time
	Error         string
}

func issueConnectorFromRow(r dbsqlc.GetIssueConnectorRow) *models.IssueConnector {
	repoID, _ := r.RepositoryID.(string)

	return &models.IssueConnector{
		ID: r.ID, RepositoryID: repoID, Name: r.Name, Kind: r.Kind, Enabled: r.Enabled, BaseURL: r.BaseUrl,
		Project: r.Project, IssueType: r.IssueType, CloseTransition: r.CloseTransition, Username: r.Username,
		CredentialsEnc: r.CredentialsEnc, Labels: r.Labels, MinSeverity: r.MinSeverity, MaxRetries: int(r.MaxRetries),
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

// CreateIssueConnector stores a new connector. A taken name is IsUniqueViolation.
func (p *IssueConnectorStore) CreateIssueConnector(ctx context.Context, c *models.IssueConnector) error {
	row, err := p.q.CreateIssueConnector(ctx, dbsqlc.CreateIssueConnectorParams{
		RepositoryID: strPtr(c.RepositoryID), Name: c.Name, Kind: c.Kind, Enabled: c.Enabled, BaseUrl: c.BaseURL,
		Project: c.Project, IssueType: c.IssueType, CloseTransition: c.CloseTransition, Username: c.Username,
		CredentialsEnc: c.CredentialsEnc, Labels: nonNilStrings(c.Labels), MinSeverity: c.MinSeverity,
		MaxRetries: toInt32(c.MaxRetries),
	})
	if err != nil {
		return fmt.Errorf("create issue connector: %w", err)
	}

	return finishCreate(insertedRow(row), nil, "create issue connector", &c.ID, &c.CreatedAt, &c.UpdatedAt)
}

// GetIssueConnector returns a connector by id, nil when it does not exist.
func (p *IssueConnectorStore) GetIssueConnector(ctx context.Context, id string) (*models.IssueConnector, error) {
	row, err := p.q.GetIssueConnector(ctx, id)

	return mapRow(row, err, "get issue connector", issueConnectorFromRow)
}

// ListIssueConnectors lists every connector, newest first.
func (p *IssueConnectorStore) ListIssueConnectors(ctx context.Context) ([]*models.IssueConnector, error) {
	rows, err := p.q.ListIssueConnectors(ctx)

	return mapRows(rows, err, "list issue connectors", func(r dbsqlc.ListIssueConnectorsRow) *models.IssueConnector {
		return issueConnectorFromRow(dbsqlc.GetIssueConnectorRow(r))
	})
}

// ListEnabledIssueConnectorsForRepo lists the enabled connectors that apply to
// a repository: its own and the ones for every repository.
func (p *IssueConnectorStore) ListEnabledIssueConnectorsForRepo(ctx context.Context, repoID string) ([]*models.IssueConnector, error) {
	rows, err := p.q.ListEnabledIssueConnectorsForRepo(ctx, &repoID)

	return mapRows(
		rows,
		err,
		"list issue connectors for repository",
		func(r dbsqlc.ListEnabledIssueConnectorsForRepoRow) *models.IssueConnector {
			return issueConnectorFromRow(dbsqlc.GetIssueConnectorRow(r))
		},
	)
}

// PatchIssueConnector writes only the columns in patch. It returns the updated
// row, nil when the connector does not exist.
func (p *IssueConnectorStore) PatchIssueConnector(
	ctx context.Context,
	id string,
	patch IssueConnectorPatch,
) (*models.IssueConnector, error) {
	row, err := p.q.PatchIssueConnector(ctx, dbsqlc.PatchIssueConnectorParams{
		ID: id, Name: patch.Name, Enabled: patch.Enabled, BaseUrl: patch.BaseURL,
		IssueType: patch.IssueType, CloseTransition: patch.CloseTransition, Username: patch.Username,
		SetCredentials: patch.SetCredentials, CredentialsEnc: patch.CredentialsEnc, Labels: patch.Labels,
		MinSeverity: patch.MinSeverity, MaxRetries: int32Ptr(patch.MaxRetries),
	})

	return mapRow(row, err, "update issue connector", func(r dbsqlc.PatchIssueConnectorRow) *models.IssueConnector {
		return issueConnectorFromRow(dbsqlc.GetIssueConnectorRow(r))
	})
}

// DeleteIssueConnector deletes a connector with its links (the issues stay in
// the tracker) and reports whether it existed.
func (p *IssueConnectorStore) DeleteIssueConnector(ctx context.Context, id string) (bool, error) {
	n, err := p.q.DeleteIssueConnector(ctx, id)
	if err != nil {
		return false, fmt.Errorf("delete issue connector: %w", err)
	}

	return n > 0, nil
}

// RecordIssueFindings makes the links of one artifact at one connector match
// its current findings: every finding gets or keeps an open link (keyed by
// key, with its snapshot), and an open link of a finding that is gone is queued
// for closing unless resolve is false (the findings may be incomplete). It
// returns how many links were queued for closing.
func (p *IssueConnectorStore) RecordIssueFindings(
	ctx context.Context, connectorID, repoID, artifactID string, findings map[string]models.IssueFinding, resolve bool,
) (int64, error) {
	keys := make([]string, 0, len(findings))

	for key, f := range findings {
		raw, err := json.Marshal(f)
		if err != nil {
			return 0, fmt.Errorf("encode finding: %w", err)
		}

		if err := p.q.UpsertOpenIssueLink(ctx, dbsqlc.UpsertOpenIssueLinkParams{
			ConnectorID: connectorID, RepositoryID: repoID, ArtifactID: artifactID, FindingKey: key, Finding: raw,
		}); err != nil {
			return 0, fmt.Errorf("record issue finding: %w", err)
		}

		keys = append(keys, key)
	}

	if !resolve {
		return 0, nil
	}

	closed, err := p.q.CloseResolvedIssueLinks(ctx, dbsqlc.CloseResolvedIssueLinksParams{
		ConnectorID: connectorID, RepositoryID: repoID, ArtifactID: artifactID, PresentKeys: keys,
	})
	if err != nil {
		return 0, fmt.Errorf("close resolved issue links: %w", err)
	}

	return closed, nil
}

func issueLinkFromRow(r dbsqlc.IssueLink) (*models.IssueLink, error) {
	var f models.IssueFinding
	if err := json.Unmarshal(r.Finding, &f); err != nil {
		return nil, fmt.Errorf("decode issue link finding: %w", err)
	}

	return &models.IssueLink{
		ID: r.ID, ConnectorID: r.ConnectorID, RepositoryID: r.RepositoryID, ArtifactID: r.ArtifactID,
		FindingKey: r.FindingKey, Finding: f, DesiredState: r.DesiredState, SyncedState: r.SyncedState,
		Status: r.Status, Attempts: int(r.Attempts), NextAttempt: r.NextAttemptAt, LastError: r.LastError,
		ExternalKey: r.ExternalKey, ExternalURL: r.ExternalUrl, LastSyncedAt: r.LastSyncedAt,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}, nil
}

func issueLinksFromRows(rows []dbsqlc.IssueLink, err error, action string) ([]*models.IssueLink, error) {
	if err != nil {
		return nil, fmt.Errorf("failed to %s: %w", action, err)
	}

	return mapRowsAll(rows, issueLinkFromRow)
}

// ClaimDueIssueLinks claims up to limit pending links of enabled connectors
// that are due, for lease: it pushes their next attempt to the end of the lease
// under FOR UPDATE SKIP LOCKED, so concurrent pollers on any number of server
// instances never receive the same link.
func (p *IssueConnectorStore) ClaimDueIssueLinks(ctx context.Context, limit int, lease time.Duration) ([]*models.IssueLink, error) {
	rows, err := p.q.ClaimDueIssueLinks(ctx, dbsqlc.ClaimDueIssueLinksParams{LeaseSeconds: lease.Seconds(), BatchSize: toInt32(limit)})

	return issueLinksFromRows(rows, err, "claim issue links")
}

// UpdateIssueLinkResult records the outcome of a delivery attempt.
func (p *IssueConnectorStore) UpdateIssueLinkResult(ctx context.Context, id string, res IssueLinkResult) error {
	err := p.q.UpdateIssueLinkResult(ctx, dbsqlc.UpdateIssueLinkResultParams{
		ID: id, Ok: res.OK, NewState: res.NewState, FailureStatus: res.FailureStatus, Attempts: toInt32(res.Attempts),
		NextAttemptAt: res.NextAttempt, LastError: res.Error, ExternalKey: res.ExternalKey, ExternalUrl: res.ExternalURL,
	})
	if err != nil {
		return fmt.Errorf("update issue link: %w", err)
	}

	return nil
}

// ListIssueLinks lists the links of a connector, most recently changed first;
// a non-empty status keeps only the links in it.
func (p *IssueConnectorStore) ListIssueLinks(ctx context.Context, connectorID, status string, limit int) ([]*models.IssueLink, error) {
	rows, err := p.q.ListIssueLinks(ctx, dbsqlc.ListIssueLinksParams{ConnectorID: connectorID, Status: status, RowLimit: toInt32(limit)})

	return issueLinksFromRows(rows, err, "list issue links")
}

// CountIssueLinksByStatus counts the links of a connector per status.
func (p *IssueConnectorStore) CountIssueLinksByStatus(ctx context.Context, connectorID string) (map[string]int64, error) {
	rows, err := p.q.CountIssueLinksByStatus(ctx, connectorID)
	if err != nil {
		return nil, fmt.Errorf("count issue links: %w", err)
	}

	out := make(map[string]int64, len(rows))
	for _, r := range rows {
		out[r.Status] = r.N
	}

	return out, nil
}

// RetryFailedIssueLinks makes the failed links of a connector due again and
// returns how many there were.
func (p *IssueConnectorStore) RetryFailedIssueLinks(ctx context.Context, connectorID string) (int64, error) {
	n, err := p.q.RetryFailedIssueLinks(ctx, connectorID)
	if err != nil {
		return 0, fmt.Errorf("retry failed issue links: %w", err)
	}

	return n, nil
}
