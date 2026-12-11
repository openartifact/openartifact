// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

type issueFixture struct {
	pg        *PostgresDB
	connector *models.IssueConnector
	repoID    string
}

func newIssueFixture(t *testing.T) *issueFixture {
	t.Helper()

	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()
	org := systemOrgID

	repo := &models.Repository{Name: "npm-hosted", Format: "npm", RepoType: "hosted", ProjectID: &org}
	if err := pg.CreateRepository(ctx, repo); err != nil {
		t.Fatalf("CreateRepository: %v", err)
	}

	conn := &models.IssueConnector{
		Name: "sec", Kind: models.IssueConnectorJira, Enabled: true, BaseURL: "https://jira.example", Project: "SEC",
		CredentialsEnc: "enc", Labels: []string{"security"}, MinSeverity: "high", MaxRetries: 3,
	}
	if err := pg.CreateIssueConnector(ctx, conn); err != nil {
		t.Fatalf("CreateIssueConnector: %v", err)
	}

	return &issueFixture{pg: pg, connector: conn, repoID: repo.ID}
}

func findings(ids ...string) map[string]models.IssueFinding {
	out := map[string]models.IssueFinding{}
	for _, id := range ids {
		out[id] = models.IssueFinding{ID: id, Severity: "HIGH", Repository: "npm-hosted", Name: "lib", Version: "1"}
	}

	return out
}

func (f *issueFixture) record(t *testing.T, resolve bool, ids ...string) {
	t.Helper()

	if _, err := f.pg.RecordIssueFindings(context.Background(), f.connector.ID, f.repoID, "lib@1", findings(ids...), resolve); err != nil {
		t.Fatalf("RecordIssueFindings: %v", err)
	}
}

func (f *issueFixture) links(t *testing.T) map[string]*models.IssueLink {
	t.Helper()

	list, err := f.pg.ListIssueLinks(context.Background(), f.connector.ID, "", 100)
	if err != nil {
		t.Fatalf("ListIssueLinks: %v", err)
	}

	out := map[string]*models.IssueLink{}
	for _, l := range list {
		out[l.FindingKey] = l
	}

	return out
}

// deliver claims what is due and records every claimed link as created at an issue key.
func (f *issueFixture) deliverAll(t *testing.T, state string) []*models.IssueLink {
	t.Helper()

	ctx := context.Background()

	claimed, err := f.pg.ClaimDueIssueLinks(ctx, 50, time.Minute)
	if err != nil {
		t.Fatalf("ClaimDueIssueLinks: %v", err)
	}

	for _, l := range claimed {
		err := f.pg.UpdateIssueLinkResult(
			ctx,
			l.ID,
			IssueLinkResult{OK: true, NewState: state, ExternalKey: "SEC-" + l.FindingKey, ExternalURL: "https://x"},
		)
		if err != nil {
			t.Fatalf("UpdateIssueLinkResult: %v", err)
		}
	}

	return claimed
}

func TestIssueLinksOneIssuePerFindingAcrossRescans(t *testing.T) {
	f := newIssueFixture(t)

	f.record(t, true, "CVE-1", "CVE-2")

	if got := f.deliverAll(t, models.IssueStateOpen); len(got) != 2 {
		t.Fatalf("claimed %d links, want 2", len(got))
	}

	// A rescan with the same findings changes nothing and queues nothing.
	f.record(t, true, "CVE-1", "CVE-2")

	if got := f.deliverAll(t, models.IssueStateOpen); len(got) != 0 {
		t.Fatalf("a rescan queued %d links again", len(got))
	}

	l := f.links(t)["CVE-1"]
	if l.Status != models.IssueLinkSynced || l.SyncedState != models.IssueStateOpen || l.ExternalKey != "SEC-CVE-1" {
		t.Fatalf("link = %+v", l)
	}
}

func TestIssueLinkResolvedFindingIsClosedAndReappearingGetsANewIssue(t *testing.T) {
	f := newIssueFixture(t)

	f.record(t, true, "CVE-1", "CVE-2")
	f.deliverAll(t, models.IssueStateOpen)

	// CVE-2 is fixed.
	f.record(t, true, "CVE-1")

	closing := f.deliverAll(t, models.IssueStateClosed)
	if len(closing) != 1 || closing[0].FindingKey != "CVE-2" || closing[0].DesiredState != models.IssueStateClosed {
		t.Fatalf("claimed %+v, want the close of CVE-2", closing)
	}

	if l := f.links(t)["CVE-2"]; l.Status != models.IssueLinkSynced || l.SyncedState != models.IssueStateClosed {
		t.Fatalf("closed link = %+v", l)
	}

	// It comes back: a new issue, not a reopened one.
	f.record(t, true, "CVE-1", "CVE-2")

	reopened := f.deliverAll(t, models.IssueStateOpen)
	if len(reopened) != 1 || reopened[0].FindingKey != "CVE-2" || reopened[0].DesiredState != models.IssueStateOpen ||
		reopened[0].SyncedState != models.IssueStateClosed {
		t.Fatalf("claimed %+v, want a new issue for CVE-2", reopened)
	}
}

func TestIssueLinkNotResolvingKeepsLinksAndAFindingThatNeverGotAnIssueNeedsNoClose(t *testing.T) {
	f := newIssueFixture(t)

	f.record(t, true, "CVE-1", "CVE-2")
	f.deliverAll(t, models.IssueStateOpen)
	f.record(t, true, "CVE-3") // CVE-3 is new; CVE-1 and CVE-2 are queued for closing

	// An incomplete scan (resolve=false) must not queue more closings.
	f.record(t, false)

	links := f.links(t)
	if links["CVE-3"].DesiredState != models.IssueStateOpen || links["CVE-1"].DesiredState != models.IssueStateClosed {
		t.Fatalf("unexpected desired states: %+v %+v", links["CVE-3"], links["CVE-1"])
	}

	// CVE-3 resolves before an issue was ever created: nothing to close at the tracker.
	f.record(t, true)

	if l := f.links(t)["CVE-3"]; l.DesiredState != models.IssueStateClosed || l.Status != models.IssueLinkSynced ||
		l.SyncedState != models.IssueStateNone {
		t.Fatalf("link of a finding that never had an issue = %+v", l)
	}
}

func TestIssueLinkClaimLeaseAndRetryAfterFailure(t *testing.T) {
	f := newIssueFixture(t)
	ctx := context.Background()

	f.record(t, true, "CVE-1")

	claimed, err := f.pg.ClaimDueIssueLinks(ctx, 10, time.Hour)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim: %v %v", claimed, err)
	}

	// While leased, no other claimer receives the link, and a rescan does not disturb the lease.
	f.record(t, true, "CVE-1")

	if again, _ := f.pg.ClaimDueIssueLinks(ctx, 10, time.Hour); len(again) != 0 {
		t.Fatalf("a leased link was claimed twice")
	}

	// A failed attempt backs off, then the link is due again.
	failure := IssueLinkResult{
		FailureStatus: models.IssueLinkPending,
		Attempts:      1,
		NextAttempt:   time.Now().Add(-time.Second),
		Error:         "HTTP 502",
	}
	if err := f.pg.UpdateIssueLinkResult(ctx, claimed[0].ID, failure); err != nil {
		t.Fatal(err)
	}

	again, _ := f.pg.ClaimDueIssueLinks(ctx, 10, time.Hour)
	if len(again) != 1 || again[0].Attempts != 1 || again[0].LastError != "HTTP 502" {
		t.Fatalf("claimed after failure: %+v", again)
	}

	// Out of attempts: failed, never claimed again, until an administrator retries.
	failure = IssueLinkResult{FailureStatus: models.IssueLinkFailed, Attempts: 3, NextAttempt: time.Now(), Error: "HTTP 502"}
	if err := f.pg.UpdateIssueLinkResult(ctx, claimed[0].ID, failure); err != nil {
		t.Fatal(err)
	}

	f.record(t, true, "CVE-1") // a rescan must not revive a failed link

	if got, _ := f.pg.ClaimDueIssueLinks(ctx, 10, time.Hour); len(got) != 0 {
		t.Fatalf("a failed link was claimed")
	}

	counts, err := f.pg.CountIssueLinksByStatus(ctx, f.connector.ID)
	if err != nil || counts[models.IssueLinkFailed] != 1 {
		t.Fatalf("counts = %v, %v", counts, err)
	}

	if n, err := f.pg.RetryFailedIssueLinks(ctx, f.connector.ID); err != nil || n != 1 {
		t.Fatalf("retry = %d, %v", n, err)
	}

	if got, _ := f.pg.ClaimDueIssueLinks(ctx, 10, time.Hour); len(got) != 1 || got[0].Attempts != 0 {
		t.Fatalf("claimed after retry: %+v", got)
	}
}

func TestIssueLinkResultKeepsAChangedWishPending(t *testing.T) {
	f := newIssueFixture(t)
	ctx := context.Background()

	f.record(t, true, "CVE-1")

	claimed, _ := f.pg.ClaimDueIssueLinks(ctx, 10, time.Hour)
	if len(claimed) != 1 {
		t.Fatalf("claimed %d", len(claimed))
	}

	// The finding is resolved while the issue is being created.
	f.record(t, true)

	err := f.pg.UpdateIssueLinkResult(ctx, claimed[0].ID, IssueLinkResult{OK: true, NewState: models.IssueStateOpen, ExternalKey: "SEC-1"})
	if err != nil {
		t.Fatal(err)
	}

	l := f.links(t)["CVE-1"]
	if l.Status != models.IssueLinkPending || l.SyncedState != models.IssueStateOpen || l.DesiredState != models.IssueStateClosed {
		t.Fatalf("link = %+v: the issue just created must still be closed", l)
	}
}

func TestIssueConnectorsOnlyDisabledAndScopedOnesAreSkipped(t *testing.T) {
	f := newIssueFixture(t)
	ctx := context.Background()
	org := systemOrgID

	other := &models.Repository{Name: "other", Format: "npm", RepoType: "hosted", ProjectID: &org}
	if err := f.pg.CreateRepository(ctx, other); err != nil {
		t.Fatal(err)
	}

	scoped := &models.IssueConnector{
		Name: "scoped", Kind: models.IssueConnectorGitHub, Enabled: true, BaseURL: "https://api.github.com", Project: "a/b",
		RepositoryID: other.ID, CredentialsEnc: "enc", MinSeverity: "low", MaxRetries: 5,
	}
	if err := f.pg.CreateIssueConnector(ctx, scoped); err != nil {
		t.Fatal(err)
	}

	names := func(repoID string) []string {
		list, err := f.pg.ListEnabledIssueConnectorsForRepo(ctx, repoID)
		if err != nil {
			t.Fatal(err)
		}

		var out []string
		for _, c := range list {
			out = append(out, c.Name)
		}

		return out
	}

	if got := names(f.repoID); len(got) != 1 || got[0] != "sec" {
		t.Fatalf("connectors of the first repository = %v", got)
	}

	if got := names(other.ID); len(got) != 2 {
		t.Fatalf("connectors of the scoped repository = %v, want the global and the scoped one", got)
	}

	disabled := false
	if _, err := f.pg.PatchIssueConnector(ctx, f.connector.ID, IssueConnectorPatch{Enabled: &disabled}); err != nil {
		t.Fatal(err)
	}

	if got := names(f.repoID); len(got) != 0 {
		t.Fatalf("a disabled connector is listed: %v", got)
	}

	// A disabled connector's queue is not worked.
	f.record(t, true, "CVE-1")

	if got, _ := f.pg.ClaimDueIssueLinks(ctx, 10, time.Minute); len(got) != 0 {
		t.Fatalf("links of a disabled connector were claimed")
	}

	// Deleting the repository or the connector removes the links.
	if ok, err := f.pg.DeleteIssueConnector(ctx, f.connector.ID); err != nil || !ok {
		t.Fatalf("delete = %v, %v", ok, err)
	}

	if len(f.links(t)) != 0 {
		t.Fatal("links outlived their connector")
	}
}
