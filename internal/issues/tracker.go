// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package issues sends an issue per vulnerability finding to an issue tracker
// (Jira, GitHub Issues) and closes it when the finding is resolved. A finding
// becomes a row of issue_links when a scan stores it (Syncer); the Deliverer
// works the queue of links and retries a failed one with backoff. See
// docs/integrations/issue-trackers.md.
package issues

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/netutil"
	"github.com/openartifact/openartifact/internal/telemetry"
)

const (
	requestTimeout = 20 * time.Second
	// maxResponseBytes bounds any tracker response read into memory.
	maxResponseBytes = 1 << 20
	// maxErrorBody is how much of an error response is kept in the message of
	// an Error, so a delivery row stays small.
	maxErrorBody = 300
)

// Issue is what a tracker is asked to create.
type Issue struct {
	Title  string
	Body   string
	Labels []string
}

// Ref names a created issue. Key identifies it for Close ("PROJ-12" in Jira,
// "owner/repo#12" in GitHub); URL is where a person opens it.
type Ref struct {
	Key string
	URL string
}

// Tracker is one connector's view of an issue tracker.
type Tracker interface {
	// Create opens an issue.
	Create(ctx context.Context, issue Issue) (Ref, error)
	// Close resolves the issue, leaving comment on it; closing an issue that
	// is already resolved succeeds.
	Close(ctx context.Context, ref Ref, comment string) error
	// Check verifies that the credential can reach the configured project.
	Check(ctx context.Context) error
	// MinInterval is how long to wait between two requests that write, as the
	// tracker asks of its API clients.
	MinInterval() time.Duration
}

// Error is a failed tracker request. The body of the answer is cut and kept:
// connectors are managed by administrators, who need it to fix a project key
// or a permission, and it never carries the credential.
type Error struct {
	Op     string
	Status int
	Body   string
	// RetryAfter is how long the tracker asked to wait (Retry-After), zero when it did not.
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("%s: HTTP %d", e.Op, e.Status)
	if e.Body != "" {
		msg += ": " + e.Body
	}

	return msg
}

var (
	errUnknownKind      = errors.New("unknown issue connector kind")
	errNoIssueRef       = errors.New("response has no issue key")
	errBadGitHubKey     = errors.New("github issue key is not owner/repo#number")
	errNoSuchTransition = errors.New("the issue has no transition")
	errNoDoneTransition = errors.New("no transition leads to a done status; set close_transition")
)

// ErrNoCredentials is returned when a connector has no credential to send.
var ErrNoCredentials = errors.New("issue connector has no credentials")

// NewTracker builds the tracker of connector c with its decrypted credential.
// client is the HTTP client to use; nil is the SSRF-safe client of the
// server, which never connects to internal addresses.
func NewTracker(c *models.IssueConnector, credential string, client *http.Client) (Tracker, error) {
	if credential == "" {
		return nil, ErrNoCredentials
	}

	if client == nil {
		client = NewHTTPClient()
	}

	base := strings.TrimRight(c.BaseURL, "/")

	switch c.Kind {
	case models.IssueConnectorJira:
		return &jira{
			base: base, project: c.Project, issueType: c.IssueType, closeTransition: c.CloseTransition,
			authorization: jiraAuthorization(c.Username, credential), hc: client,
		}, nil
	case models.IssueConnectorGitHub:
		return &github{base: base, project: c.Project, token: credential, hc: client}, nil
	default:
		return nil, fmt.Errorf("%w %q", errUnknownKind, c.Kind)
	}
}

// NewHTTPClient is the SSRF-safe client connectors use: it refuses internal
// addresses at dial time and never forwards credentials to another origin.
func NewHTTPClient() *http.Client {
	return telemetry.WrapClient(netutil.SafeHTTPClient(requestTimeout))
}

// call sends a JSON request and decodes a JSON answer into out (when non-nil).
// Any status other than 2xx is an *Error.
func call(ctx context.Context, hc *http.Client, method, url, op string, header http.Header, in, out any) error {
	var body io.Reader

	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("%s: encode request: %w", op, err)
		}

		body = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}

	maps.Copy(req.Header, header)

	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "OpenArtifact-Issues/1.0")

	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}

	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("%s: read response: %w", op, err)
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &Error{Op: op, Status: resp.StatusCode, Body: errorBody(raw), RetryAfter: retryAfter(resp.Header)}
	}

	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}

	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s: decode response: %w", op, err)
	}

	return nil
}

// errorBody makes an error answer fit one line of a delivery row.
func errorBody(raw []byte) string {
	text := strings.ToValidUTF8(string(raw), "\uFFFD")
	text = strings.Join(strings.Fields(strings.ReplaceAll(text, "\x00", "")), " ")

	if len(text) > maxErrorBody {
		cut := maxErrorBody
		for cut > 0 && !isRuneStart(text[cut]) {
			cut--
		}

		text = text[:cut] + "…"
	}

	return text
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// retryAfter reads Retry-After in seconds; zero when absent or not a number.
func retryAfter(h http.Header) time.Duration {
	secs, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After")))
	if err != nil || secs <= 0 {
		return 0
	}

	return time.Duration(secs) * time.Second
}
