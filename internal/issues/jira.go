// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package issues

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// defaultJiraIssueType is the issue type of a connector that names none.
const defaultJiraIssueType = "Bug"

// jira talks to the REST API v2 of Jira Cloud, Server and Data Center: v2 takes
// the plain-text description every edition renders.
type jira struct {
	base            string
	project         string
	issueType       string
	closeTransition string
	authorization   string
	hc              *http.Client
}

// jiraAuthorization is basic authentication (an account and its API token, as
// Jira Cloud wants) with a username, else a bearer personal access token (Jira
// Server and Data Center).
func jiraAuthorization(username, credential string) string {
	if username == "" {
		return "Bearer " + credential
	}

	return "Basic " + base64.StdEncoding.EncodeToString([]byte(username+":"+credential))
}

func (j *jira) header() http.Header {
	return http.Header{"Authorization": {j.authorization}}
}

func (j *jira) api(path string) string { return j.base + "/rest/api/2" + path }

func (*jira) MinInterval() time.Duration { return 0 }

func (j *jira) Check(ctx context.Context) error {
	return call(ctx, j.hc, http.MethodGet, j.api("/project/"+url.PathEscape(j.project)), "jira check project", j.header(), nil, nil)
}

func (j *jira) Create(ctx context.Context, issue Issue) (Ref, error) {
	issueType := j.issueType
	if issueType == "" {
		issueType = defaultJiraIssueType
	}

	fields := map[string]any{
		"project":     map[string]string{"key": j.project},
		"issuetype":   map[string]string{"name": issueType},
		"summary":     truncateRunes(issue.Title, 255),
		"description": issue.Body,
	}

	if labels := jiraLabels(issue.Labels); len(labels) > 0 {
		fields["labels"] = labels
	}

	var created struct {
		Key string `json:"key"`
	}

	err := call(ctx, j.hc, http.MethodPost, j.api("/issue"), "jira create issue", j.header(), map[string]any{"fields": fields}, &created)
	if err != nil {
		return Ref{}, err
	}

	if created.Key == "" {
		return Ref{}, fmt.Errorf("jira create issue: %w", errNoIssueRef)
	}

	return Ref{Key: created.Key, URL: j.base + "/browse/" + url.PathEscape(created.Key)}, nil
}

// jiraLabels makes labels Jira accepts: it has no spaces in a label.
func jiraLabels(labels []string) []string {
	out := make([]string, 0, len(labels))

	for _, l := range labels {
		if l = strings.Join(strings.Fields(l), "-"); l != "" {
			out = append(out, l)
		}
	}

	return out
}

type jiraTransition struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	To   struct {
		Name           string `json:"name"`
		StatusCategory struct {
			Key string `json:"key"`
		} `json:"statusCategory"` //nolint:tagliatelle // Jira's own field name
	} `json:"to"`
}

// pick chooses the transition that resolves the issue: the configured one by
// name or id, else the first that leads to a status of the "done" category.
func pickJiraTransition(ts []jiraTransition, configured string) (jiraTransition, error) {
	for _, t := range ts {
		if configured != "" {
			if strings.EqualFold(t.Name, configured) || t.ID == configured {
				return t, nil
			}

			continue
		}

		if t.To.StatusCategory.Key == "done" {
			return t, nil
		}
	}

	if configured != "" {
		return jiraTransition{}, fmt.Errorf("jira close issue: %w %q", errNoSuchTransition, configured)
	}

	return jiraTransition{}, fmt.Errorf("jira close issue: %w", errNoDoneTransition)
}

func (j *jira) Close(ctx context.Context, ref Ref, comment string) error {
	key := url.PathEscape(ref.Key)

	var issue struct {
		Fields struct {
			Status struct {
				StatusCategory struct {
					Key string `json:"key"`
				} `json:"statusCategory"` //nolint:tagliatelle // Jira's own field name
			} `json:"status"`
		} `json:"fields"`
	}

	if err := call(
		ctx,
		j.hc,
		http.MethodGet,
		j.api("/issue/"+key+"?fields=status"),
		"jira read issue",
		j.header(),
		nil,
		&issue,
	); err != nil {
		return err
	}

	if issue.Fields.Status.StatusCategory.Key == "done" {
		return nil
	}

	var available struct {
		Transitions []jiraTransition `json:"transitions"`
	}

	if err := call(
		ctx,
		j.hc,
		http.MethodGet,
		j.api("/issue/"+key+"/transitions"),
		"jira list transitions",
		j.header(),
		nil,
		&available,
	); err != nil {
		return err
	}

	transition, err := pickJiraTransition(available.Transitions, j.closeTransition)
	if err != nil {
		return err
	}

	// The comment is the reason for the closing; the issue is closed even when it cannot be left.
	_ = call(
		ctx,
		j.hc,
		http.MethodPost,
		j.api("/issue/"+key+"/comment"),
		"jira comment",
		j.header(),
		map[string]string{"body": comment},
		nil,
	)

	return call(ctx, j.hc, http.MethodPost, j.api("/issue/"+key+"/transitions"), "jira close issue", j.header(),
		map[string]any{"transition": map[string]string{"id": transition.ID}}, nil)
}

// truncateRunes cuts s to at most n runes.
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}

	return string(r[:n-1]) + "…"
}
