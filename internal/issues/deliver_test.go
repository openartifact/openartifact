// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package issues

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
)

type fakeDeliveryStore struct {
	mu        sync.Mutex
	links     []*models.IssueLink
	connector *models.IssueConnector
	results   map[string]database.IssueLinkResult
}

func (f *fakeDeliveryStore) ClaimDueIssueLinks(_ context.Context, limit int, _ time.Duration) ([]*models.IssueLink, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	n := min(limit, len(f.links))
	out := f.links[:n]
	f.links = f.links[n:]

	return out, nil
}

func (f *fakeDeliveryStore) GetIssueConnector(context.Context, string) (*models.IssueConnector, error) {
	return f.connector, nil
}

func (f *fakeDeliveryStore) UpdateIssueLinkResult(_ context.Context, id string, res database.IssueLinkResult) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.results == nil {
		f.results = map[string]database.IssueLinkResult{}
	}

	f.results[id] = res

	return nil
}

func newDeliverer(t *testing.T, db *fakeDeliveryStore, client *http.Client) (*Deliverer, time.Time) {
	t.Helper()

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	d := NewDeliverer(db, testLogger(t), "")
	d.client = client
	d.now = func() time.Time { return now }

	return d, now
}

func openLink(id string) *models.IssueLink {
	return &models.IssueLink{
		ID: id, ConnectorID: "c1", DesiredState: models.IssueStateOpen, SyncedState: models.IssueStateNone,
		Finding: models.IssueFinding{ID: "CVE-1", Severity: "HIGH", Repository: "r", Name: "lib", Version: "1"},
	}
}

func TestDeliverCreatesTheIssueAndRecordsItsKey(t *testing.T) {
	ft := newFakeTracker(t, func(w http.ResponseWriter, _ *http.Request) { writeJSONBody(w, http.StatusCreated, `{"key":"SEC-1"}`) })
	db := &fakeDeliveryStore{
		links: []*models.IssueLink{openLink("l1")},
		connector: &models.IssueConnector{
			ID:             "c1",
			Kind:           models.IssueConnectorJira,
			BaseURL:        ft.URL,
			Project:        "SEC",
			CredentialsEnc: "t",
			MaxRetries:     3,
		},
	}
	d, _ := newDeliverer(t, db, nil)

	if n := d.RunOnce(context.Background()); n != 1 {
		t.Fatalf("handled %d links", n)
	}

	res := db.results["l1"]
	if !res.OK || res.NewState != models.IssueStateOpen || res.ExternalKey != "SEC-1" || res.ExternalURL != ft.URL+"/browse/SEC-1" {
		t.Fatalf("result = %+v", res)
	}

	body := ft.calls()[0].Body["fields"].(map[string]any)
	if !strings.Contains(body["summary"].(string), "CVE-1") {
		t.Fatalf("summary = %v", body["summary"])
	}
}

func TestDeliverClosesAResolvedFindingAtItsOwnIssue(t *testing.T) {
	ft := newFakeTracker(t, jiraWorkflow("indeterminate", jiraTransitions))
	link := openLink("l1")
	link.DesiredState, link.SyncedState, link.ExternalKey, link.ExternalURL = models.IssueStateClosed, models.IssueStateOpen, "SEC-7", "https://j/SEC-7"
	db := &fakeDeliveryStore{
		links: []*models.IssueLink{link},
		connector: &models.IssueConnector{
			ID:             "c1",
			Kind:           models.IssueConnectorJira,
			BaseURL:        ft.URL,
			Project:        "SEC",
			CredentialsEnc: "t",
			MaxRetries:     3,
		},
	}
	d, _ := newDeliverer(t, db, nil)

	d.RunOnce(context.Background())

	res := db.results["l1"]
	if !res.OK || res.NewState != models.IssueStateClosed || res.ExternalKey != "SEC-7" || res.ExternalURL != "https://j/SEC-7" {
		t.Fatalf("result = %+v", res)
	}

	if transition, _ := closeCalls(ft); transition != "31" {
		t.Fatalf("transition = %q", transition)
	}
}

func TestDeliverDoesNotTouchTheTrackerWhenItAlreadyHoldsTheWantedState(t *testing.T) {
	ft := newFakeTracker(t, func(http.ResponseWriter, *http.Request) {})
	link := openLink("l1")
	link.SyncedState, link.ExternalKey = models.IssueStateOpen, "SEC-7"
	db := &fakeDeliveryStore{
		links:     []*models.IssueLink{link},
		connector: &models.IssueConnector{ID: "c1", Kind: models.IssueConnectorJira, BaseURL: ft.URL, Project: "SEC", CredentialsEnc: "t"},
	}
	d, _ := newDeliverer(t, db, nil)

	d.RunOnce(context.Background())

	if res := db.results["l1"]; !res.OK || res.NewState != models.IssueStateOpen || res.ExternalKey != "SEC-7" || len(ft.calls()) != 0 {
		t.Fatalf("result = %+v, %d tracker calls", res, len(ft.calls()))
	}
}

func TestDeliverFailureBacksOffThenFailsWhenAttemptsRunOut(t *testing.T) {
	ft := newFakeTracker(t, func(w http.ResponseWriter, _ *http.Request) { writeJSONBody(w, http.StatusBadGateway, `down`) })
	conn := &models.IssueConnector{
		ID:             "c1",
		Kind:           models.IssueConnectorJira,
		BaseURL:        ft.URL,
		Project:        "SEC",
		CredentialsEnc: "t",
		MaxRetries:     3,
	}

	for _, tc := range []struct {
		attempts int
		status   string
		wait     time.Duration
	}{
		{0, models.IssueLinkPending, 30 * time.Second},
		{1, models.IssueLinkPending, time.Minute},
		{2, models.IssueLinkFailed, 0},
	} {
		link := openLink("l1")
		link.Attempts = tc.attempts
		db := &fakeDeliveryStore{links: []*models.IssueLink{link}, connector: conn}
		d, now := newDeliverer(t, db, nil)

		d.RunOnce(context.Background())

		res := db.results["l1"]
		if res.OK || res.FailureStatus != tc.status || res.Attempts != tc.attempts+1 || !res.NextAttempt.Equal(now.Add(tc.wait)) ||
			!strings.Contains(res.Error, "HTTP 502") {
			t.Fatalf("attempts %d: result = %+v", tc.attempts, res)
		}
	}
}

func TestDeliverBackoffHonoursRetryAfterAndIsCapped(t *testing.T) {
	ft := newFakeTracker(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "600")
		writeJSONBody(w, http.StatusTooManyRequests, `slow down`)
	})
	db := &fakeDeliveryStore{
		links: []*models.IssueLink{openLink("l1")},
		connector: &models.IssueConnector{
			ID:             "c1",
			Kind:           models.IssueConnectorJira,
			BaseURL:        ft.URL,
			Project:        "SEC",
			CredentialsEnc: "t",
			MaxRetries:     5,
		},
	}
	d, now := newDeliverer(t, db, nil)

	d.RunOnce(context.Background())

	if res := db.results["l1"]; !res.NextAttempt.Equal(now.Add(10 * time.Minute)) {
		t.Fatalf("next attempt %v, want Retry-After of 10m", res.NextAttempt.Sub(now))
	}

	if got := backoff(100); got != maxBackoff {
		t.Fatalf("backoff(100) = %v", got)
	}
}

func TestDeliverWithAnUnreadableCredentialFailsTheLink(t *testing.T) {
	db := &fakeDeliveryStore{
		links:     []*models.IssueLink{openLink("l1")},
		connector: &models.IssueConnector{ID: "c1", Kind: models.IssueConnectorJira, BaseURL: "https://j", Project: "SEC", MaxRetries: 3},
	}
	d, _ := newDeliverer(t, db, nil)

	d.RunOnce(context.Background())

	if res := db.results["l1"]; res.OK || res.FailureStatus != models.IssueLinkPending || !strings.Contains(res.Error, "credentials") {
		t.Fatalf("result = %+v", res)
	}
}

func TestDeliverSkipsLinksOfADeletedConnector(t *testing.T) {
	db := &fakeDeliveryStore{links: []*models.IssueLink{openLink("l1")}}
	d, _ := newDeliverer(t, db, nil)

	d.RunOnce(context.Background())

	if len(db.results) != 0 {
		t.Fatalf("results recorded for a deleted connector: %+v", db.results)
	}
}

func TestDeliverInterruptedByShutdownRecordsNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ft := newFakeTracker(t, func(w http.ResponseWriter, _ *http.Request) {
		cancel() // the server is stopping while the request is in flight
		writeJSONBody(w, http.StatusInternalServerError, `x`)
	})
	db := &fakeDeliveryStore{
		links: []*models.IssueLink{openLink("l1")},
		connector: &models.IssueConnector{
			ID:             "c1",
			Kind:           models.IssueConnectorJira,
			BaseURL:        ft.URL,
			Project:        "SEC",
			CredentialsEnc: "t",
			MaxRetries:     1,
		},
	}
	d, _ := newDeliverer(t, db, nil)

	d.RunOnce(ctx)

	if len(db.results) != 0 {
		t.Fatalf("an attempt cut short by shutdown counted as a failure: %+v", db.results)
	}
}

func TestRunOnceDrainsMoreThanOneBatch(t *testing.T) {
	ft := newFakeTracker(t, func(w http.ResponseWriter, _ *http.Request) { writeJSONBody(w, http.StatusCreated, `{"key":"SEC-1"}`) })
	db := &fakeDeliveryStore{
		connector: &models.IssueConnector{
			ID:             "c1",
			Kind:           models.IssueConnectorJira,
			BaseURL:        ft.URL,
			Project:        "SEC",
			CredentialsEnc: "t",
			MaxRetries:     3,
		},
	}

	for i := range 2*claimBatch + 1 {
		db.links = append(db.links, openLink("l"+string(rune('a'+i))))
	}

	d, _ := newDeliverer(t, db, nil)

	if n := d.RunOnce(context.Background()); n != 2*claimBatch+1 || len(db.results) != n {
		t.Fatalf("handled %d, recorded %d", n, len(db.results))
	}
}
