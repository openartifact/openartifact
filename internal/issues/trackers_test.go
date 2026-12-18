// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package issues

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/netutil"
)

// recordedRequest is one request a fake tracker received.
type recordedRequest struct {
	Method string
	Path   string
	Auth   string
	Body   map[string]any
}

// fakeTracker answers from handler and records what it was asked.
type fakeTracker struct {
	*httptest.Server

	mu       sync.Mutex
	requests []recordedRequest
}

func newFakeTracker(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *fakeTracker {
	t.Helper()
	t.Setenv(netutil.EnvAllowPrivate, "true")

	ft := &fakeTracker{}
	ft.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)

		var body map[string]any
		_ = json.Unmarshal(raw, &body)

		ft.mu.Lock()
		ft.requests = append(
			ft.requests,
			recordedRequest{Method: r.Method, Path: r.URL.RequestURI(), Auth: r.Header.Get("Authorization"), Body: body},
		)
		ft.mu.Unlock()

		handler(w, r)
	}))
	t.Cleanup(ft.Close)

	return ft
}

func (ft *fakeTracker) calls() []recordedRequest {
	ft.mu.Lock()
	defer ft.mu.Unlock()

	return append([]recordedRequest(nil), ft.requests...)
}

func jiraConnector(base string) *models.IssueConnector {
	return &models.IssueConnector{Kind: models.IssueConnectorJira, BaseURL: base, Project: "SEC"}
}

func writeJSONBody(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func TestJiraCreateSendsTheIssueAndReturnsItsBrowseURL(t *testing.T) {
	ft := newFakeTracker(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSONBody(w, http.StatusCreated, `{"id":"10001","key":"SEC-7"}`)
	})

	c := jiraConnector(ft.URL)
	c.Username = "bot@example.com"

	tr, err := NewTracker(c, "api-token", nil)
	if err != nil {
		t.Fatal(err)
	}

	ref, err := tr.Create(context.Background(), Issue{Title: "t", Body: "b", Labels: []string{"open artifact", "security"}})
	if err != nil {
		t.Fatal(err)
	}

	if ref.Key != "SEC-7" || ref.URL != ft.URL+"/browse/SEC-7" {
		t.Fatalf("ref = %+v", ref)
	}

	got := ft.calls()[0]
	if got.Method != http.MethodPost || got.Path != "/rest/api/2/issue" {
		t.Fatalf("request = %s %s", got.Method, got.Path)
	}

	if want := "Basic " + base64.StdEncoding.EncodeToString([]byte("bot@example.com:api-token")); got.Auth != want {
		t.Fatalf("authorization = %q", got.Auth)
	}

	fields, _ := got.Body["fields"].(map[string]any)
	if fields["summary"] != "t" || fields["description"] != "b" ||
		fields["project"].(map[string]any)["key"] != "SEC" || fields["issuetype"].(map[string]any)["name"] != "Bug" {
		t.Fatalf("fields = %v", fields)
	}

	if labels, _ := fields["labels"].([]any); len(labels) != 2 || labels[0] != "open-artifact" {
		t.Fatalf("a Jira label cannot hold spaces: %v", fields["labels"])
	}
}

func TestJiraWithoutUsernameSendsABearerToken(t *testing.T) {
	ft := newFakeTracker(t, func(w http.ResponseWriter, _ *http.Request) { writeJSONBody(w, http.StatusOK, `{}`) })

	tr, _ := NewTracker(jiraConnector(ft.URL), "pat", nil)
	if err := tr.Check(context.Background()); err != nil {
		t.Fatal(err)
	}

	if got := ft.calls()[0]; got.Auth != "Bearer pat" || got.Path != "/rest/api/2/project/SEC" {
		t.Fatalf("request = %+v", got)
	}
}

func TestJiraCreateFailureCarriesStatusBodyAndRetryAfter(t *testing.T) {
	ft := newFakeTracker(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "120")
		writeJSONBody(w, http.StatusTooManyRequests, `{"errors":{"project":"is required"}}`+strings.Repeat(" pad", 200))
	})

	tr, _ := NewTracker(jiraConnector(ft.URL), "t", nil)

	_, err := tr.Create(context.Background(), Issue{Title: "t"})

	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests || apiErr.RetryAfter != 2*time.Minute {
		t.Fatalf("err = %v", err)
	}

	if !strings.Contains(err.Error(), "project") || len(err.Error()) > 400 {
		t.Fatalf("error body missing or not cut: %d bytes: %.80s", len(err.Error()), err.Error())
	}
}

// jiraWorkflow answers the three requests Close makes.
func jiraWorkflow(category string, transitions string) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/rest/api/2/issue/SEC-7") && strings.HasSuffix(r.URL.Path, "/transitions"):
			writeJSONBody(w, http.StatusOK, transitions)
		case r.Method == http.MethodGet:
			writeJSONBody(w, http.StatusOK, `{"fields":{"status":{"statusCategory":{"key":"`+category+`"}}}}`)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}

const jiraTransitions = `{"transitions":[
	{"id":"11","name":"Start","to":{"name":"In Progress","statusCategory":{"key":"indeterminate"}}},
	{"id":"31","name":"Done","to":{"name":"Done","statusCategory":{"key":"done"}}},
	{"id":"41","name":"Won't fix","to":{"name":"Closed","statusCategory":{"key":"done"}}}]}`

func closeCalls(ft *fakeTracker) (string, bool) {
	var (
		transition string
		commented  bool
	)

	for _, c := range ft.calls() {
		if c.Method == http.MethodPost && strings.HasSuffix(c.Path, "/transitions") {
			transition = c.Body["transition"].(map[string]any)["id"].(string)
		}

		if c.Method == http.MethodPost && strings.HasSuffix(c.Path, "/comment") {
			commented = true
		}
	}

	return transition, commented
}

func TestJiraCloseUsesTheFirstDoneTransitionOrTheConfiguredOne(t *testing.T) {
	for name, tc := range map[string]struct{ configured, want string }{
		"first transition to a done status": {"", "31"},
		"configured by name":                {"won't FIX", "41"},
		"configured by id":                  {"11", "11"},
	} {
		t.Run(name, func(t *testing.T) {
			ft := newFakeTracker(t, jiraWorkflow("indeterminate", jiraTransitions))

			c := jiraConnector(ft.URL)
			c.CloseTransition = tc.configured
			tr, _ := NewTracker(c, "t", nil)

			if err := tr.Close(context.Background(), Ref{Key: "SEC-7"}, "resolved"); err != nil {
				t.Fatal(err)
			}

			if got, commented := closeCalls(ft); got != tc.want || !commented {
				t.Fatalf("transition %q (want %q), commented %v", got, tc.want, commented)
			}
		})
	}
}

func TestJiraCloseOfAnIssueThatIsDoneChangesNothing(t *testing.T) {
	ft := newFakeTracker(t, jiraWorkflow("done", `{"transitions":[]}`))
	tr, _ := NewTracker(jiraConnector(ft.URL), "t", nil)

	if err := tr.Close(context.Background(), Ref{Key: "SEC-7"}, "resolved"); err != nil {
		t.Fatal(err)
	}

	for _, c := range ft.calls() {
		if c.Method != http.MethodGet {
			t.Fatalf("a done issue was written to: %s %s", c.Method, c.Path)
		}
	}
}

func TestJiraCloseWithoutAWayToDoneIsAnError(t *testing.T) {
	ft := newFakeTracker(
		t,
		jiraWorkflow("indeterminate", `{"transitions":[{"id":"11","name":"Start","to":{"statusCategory":{"key":"indeterminate"}}}]}`),
	)
	tr, _ := NewTracker(jiraConnector(ft.URL), "t", nil)

	err := tr.Close(context.Background(), Ref{Key: "SEC-7"}, "resolved")
	if err == nil || !strings.Contains(err.Error(), "close_transition") {
		t.Fatalf("err = %v", err)
	}
}

func TestGitHubCreateAndClose(t *testing.T) {
	ft := newFakeTracker(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/sec/issues":
			writeJSONBody(w, http.StatusCreated, `{"number":12,"html_url":"https://github.com/acme/sec/issues/12"}`)
		case r.Method == http.MethodGet:
			writeJSONBody(w, http.StatusOK, `{"state":"open"}`)
		default:
			writeJSONBody(w, http.StatusOK, `{}`)
		}
	})

	c := &models.IssueConnector{Kind: models.IssueConnectorGitHub, BaseURL: ft.URL, Project: "acme/sec"}
	tr, _ := NewTracker(c, "ghp_x", nil)

	ref, err := tr.Create(context.Background(), Issue{Title: "t", Body: "b", Labels: []string{"security"}})
	if err != nil {
		t.Fatal(err)
	}

	if ref.Key != "acme/sec#12" || ref.URL != "https://github.com/acme/sec/issues/12" {
		t.Fatalf("ref = %+v", ref)
	}

	if got := ft.calls()[0]; got.Auth != "Bearer ghp_x" || got.Body["title"] != "t" {
		t.Fatalf("create request = %+v", got)
	}

	// The connector moved to another repository: the issue is still closed where it lives.
	c.Project = "acme/other"
	tr, _ = NewTracker(c, "ghp_x", nil)

	if err := tr.Close(context.Background(), ref, "resolved"); err != nil {
		t.Fatal(err)
	}

	var patched bool

	for _, call := range ft.calls()[1:] {
		if !strings.HasPrefix(call.Path, "/repos/acme/sec/issues/12") {
			t.Fatalf("closed in the wrong repository: %s", call.Path)
		}

		if call.Method == http.MethodPatch && call.Body["state"] == "closed" {
			patched = true
		}
	}

	if !patched {
		t.Fatal("the issue was not closed")
	}
}

func TestGitHubCloseOfAClosedIssueChangesNothing(t *testing.T) {
	ft := newFakeTracker(t, func(w http.ResponseWriter, _ *http.Request) { writeJSONBody(w, http.StatusOK, `{"state":"closed"}`) })

	tr, _ := NewTracker(&models.IssueConnector{Kind: models.IssueConnectorGitHub, BaseURL: ft.URL, Project: "a/b"}, "t", nil)

	if err := tr.Close(context.Background(), Ref{Key: "a/b#1"}, "resolved"); err != nil {
		t.Fatal(err)
	}

	if n := len(ft.calls()); n != 1 {
		t.Fatalf("%d requests, want only the read", n)
	}
}

func TestGitHubCloseRejectsAMalformedKey(t *testing.T) {
	tr, _ := NewTracker(&models.IssueConnector{Kind: models.IssueConnectorGitHub, BaseURL: "https://x", Project: "a/b"}, "t", nil)

	for _, key := range []string{"", "12", "a/b#", "a/b#x", "#4", "a/b#-1"} {
		if err := tr.Close(context.Background(), Ref{Key: key}, "c"); err == nil {
			t.Errorf("key %q was accepted", key)
		}
	}
}

func TestTrackerRefusesInternalAddresses(t *testing.T) {
	// No EnvAllowPrivate: the dial of the SSRF-safe client is refused.
	ft := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("an internal address was reached") }))
	t.Cleanup(ft.Close)

	tr, _ := NewTracker(jiraConnector(ft.URL), "t", nil)

	if err := tr.Check(context.Background()); err == nil {
		t.Fatal("check of an internal address succeeded")
	}
}

func TestNewTrackerNeedsACredential(t *testing.T) {
	if _, err := NewTracker(jiraConnector("https://x"), "", nil); !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("err = %v", err)
	}
}
