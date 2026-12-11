// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package issues

import (
	"context"
	"fmt"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/pkg/logger"
)

// SyncStore is the part of the database the Syncer needs.
type SyncStore interface {
	GetRepositoryByID(ctx context.Context, id string) (*models.Repository, error)
	GetVulnScanResult(ctx context.Context, repoID, artifactID string) (*models.VulnScanResult, error)
	ListEnabledIssueConnectorsForRepo(ctx context.Context, repoID string) ([]*models.IssueConnector, error)
	RecordIssueFindings(
		ctx context.Context, connectorID, repoID, artifactID string, findings map[string]models.IssueFinding, resolve bool,
	) (int64, error)
}

// Syncer brings the issue links of an artifact in line with its stored
// vulnerability findings. It only writes the links; the Deliverer talks to the
// trackers, so a scan never waits for one.
type Syncer struct {
	db  SyncStore
	log *logger.Logger
}

// NewSyncer creates a Syncer.
func NewSyncer(db SyncStore, log *logger.Logger) *Syncer { return &Syncer{db: db, log: log} }

// Sync reads the stored scan of the artifact and, for every enabled connector
// of its repository, records the findings at or above the connector's minimum
// severity and queues the closing of the issues of findings that are gone.
// Without a finished scan nothing changes. A partial scan (a scanner failed)
// can only add findings: what it does not list may be missing, not resolved.
func (s *Syncer) Sync(ctx context.Context, repoID, artifactID string) error {
	connectors, err := s.db.ListEnabledIssueConnectorsForRepo(ctx, repoID)
	if err != nil {
		return fmt.Errorf("list issue connectors: %w", err)
	}

	if len(connectors) == 0 {
		return nil
	}

	scan, err := s.db.GetVulnScanResult(ctx, repoID, artifactID)
	if err != nil {
		return fmt.Errorf("read scan result: %w", err)
	}

	if scan == nil || (scan.ScanStatus != "completed" && scan.ScanStatus != "partial") {
		return nil
	}

	repo, err := s.db.GetRepositoryByID(ctx, repoID)
	if err != nil {
		return fmt.Errorf("read repository: %w", err)
	}

	if repo == nil {
		return nil
	}

	resolve := scan.ScanStatus == "completed"

	for _, c := range connectors {
		findings := findingsFor(c, repo, scan)

		if _, err := s.db.RecordIssueFindings(ctx, c.ID, repoID, artifactID, findings, resolve); err != nil {
			// One connector failing must not hold back the others.
			s.log.Errorw("issue connector: recording findings failed", "connector_id", c.ID, "repository_id", repoID,
				"artifact_id", artifactID, "error", err)
		}
	}

	return nil
}

// findingsFor is the findings of scan that connector c wants an issue for, by key.
func findingsFor(c *models.IssueConnector, repo *models.Repository, scan *models.VulnScanResult) map[string]models.IssueFinding {
	floor := SeverityRank(c.MinSeverity)
	out := make(map[string]models.IssueFinding)

	name := scan.PackageName
	if name == "" {
		name = scan.ArtifactID
	}

	for _, v := range scan.Vulnerabilities {
		if v.ID == "" || SeverityRank(v.Severity) < floor {
			continue
		}

		out[FindingKey(v)] = models.IssueFinding{
			ID: v.ID, Severity: v.Severity, CVSS: v.CVSS, Summary: v.Summary, FixedIn: v.FixedIn, Package: v.Package,
			References: v.References, Repository: repo.Name, Format: repo.Format, Name: name,
			Version: scan.PackageVersion, Scanner: scan.Scanner,
		}
	}

	return out
}
