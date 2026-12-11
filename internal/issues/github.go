// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package issues

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// DefaultGitHubAPI is the REST API of github.com; GitHub Enterprise Server
// serves it at https://HOST/api/v3.
const DefaultGitHubAPI = "https://api.github.com"

// githubWriteInterval is the pause GitHub asks for between requests that
// create content, to stay clear of its secondary rate limit.
const githubWriteInterval = time.Second

type github struct {
	base    string
	project string // owner/repo
	token   string
	hc      *http.Client
}

func (g *github) header() http.Header {
	return http.Header{
		"Authorization":        {"Bearer " + g.token},
		"Accept":               {"application/vnd.github+json"},
		"X-GitHub-Api-Version": {"2022-11-28"},
	}
}

func (*github) MinInterval() time.Duration { return githubWriteInterval }

func (g *github) Check(ctx context.Context) error {
	return call(ctx, g.hc, http.MethodGet, g.base+"/repos/"+g.project, "github check repository", g.header(), nil, nil)
}

func (g *github) Create(ctx context.Context, issue Issue) (Ref, error) {
	body := map[string]any{"title": truncateRunes(issue.Title, 256), "body": issue.Body}
	if len(issue.Labels) > 0 {
		body["labels"] = issue.Labels
	}

	var created struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
	}

	err := call(ctx, g.hc, http.MethodPost, g.base+"/repos/"+g.project+"/issues", "github create issue", g.header(), body, &created)
	if err != nil {
		return Ref{}, err
	}

	if created.Number == 0 {
		return Ref{}, fmt.Errorf("github create issue: %w", errNoIssueRef)
	}

	return Ref{Key: g.project + "#" + strconv.Itoa(created.Number), URL: created.HTMLURL}, nil
}

// splitGitHubKey reads "owner/repo#12". The repository is the one the issue
// was created in, whatever the connector points at now.
func splitGitHubKey(key string) (string, int, error) {
	repo, num, ok := strings.Cut(key, "#")
	if !ok || repo == "" {
		return "", 0, fmt.Errorf("%w: %q", errBadGitHubKey, key)
	}

	number, err := strconv.Atoi(num)
	if err != nil || number <= 0 {
		return "", 0, fmt.Errorf("%w: %q", errBadGitHubKey, key)
	}

	return repo, number, nil
}

func (g *github) Close(ctx context.Context, ref Ref, comment string) error {
	repo, number, err := splitGitHubKey(ref.Key)
	if err != nil {
		return err
	}

	issue := g.base + "/repos/" + repo + "/issues/" + strconv.Itoa(number)

	var current struct {
		State string `json:"state"`
	}

	if err := call(ctx, g.hc, http.MethodGet, issue, "github read issue", g.header(), nil, &current); err != nil {
		return err
	}

	if current.State == "closed" {
		return nil
	}

	// The comment is the reason for the closing; the issue is closed even when it cannot be left.
	_ = call(ctx, g.hc, http.MethodPost, issue+"/comments", "github comment", g.header(), map[string]string{"body": comment}, nil)

	return call(ctx, g.hc, http.MethodPatch, issue, "github close issue", g.header(),
		map[string]string{"state": "closed", "state_reason": "completed"}, nil)
}
