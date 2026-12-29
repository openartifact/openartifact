// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/middleware"
)

const (
	// npmAuditTimeout bounds one forwarded audit: a client is waiting for it.
	npmAuditTimeout = time.Minute
	// maxNPMAuditAnswer is the largest advisory answer read from an upstream.
	maxNPMAuditAnswer = 32 << 20
)

// ErrNPMAuditUpstream means the upstream registry did not answer an audit: it
// could not be reached, refused it or answered something else than advisories.
// The details are logged, not returned.
var ErrNPMAuditUpstream = errors.New("upstream audit failed")

// AuditNPM asks the upstream registry of the npm proxy repository repo for the
// advisories of packages (name to installed versions), with the repository's
// upstream credentials and forward proxy. Scoped names the repository's curation
// refuses as a whole are not sent. The caller removes the names that must not
// leave the server for other reasons (hosted packages).
//
// sent is false when no name was left to ask about, so nothing was sent. Each
// advisory is the upstream's JSON object, for a name that was asked about.
func (s *Service) AuditNPM(
	ctx context.Context, repo *models.Repository, packages map[string][]string,
) (map[string][]json.RawMessage, bool, error) {
	g, err := s.gateFor(ctx, repo, time.Now())
	if err != nil {
		return nil, false, err
	}

	ask := make(map[string][]string, len(packages))

	for name, versions := range packages {
		if strings.HasPrefix(name, "@") && g.Set.NameBlocked(name) {
			continue
		}

		ask[name] = versions
	}

	if len(ask) == 0 {
		return nil, false, nil
	}

	answer, err := s.postNPMAudit(ctx, repo, ask)
	if err != nil {
		return nil, false, err
	}

	for name, list := range answer {
		if _, asked := ask[name]; !asked {
			delete(answer, name)
			continue
		}

		for _, raw := range list {
			var adv struct {
				Range *string `json:"vulnerable_versions"`
			}

			if json.Unmarshal(raw, &adv) != nil || adv.Range == nil {
				s.log.Warnw("proxy upstream audit answer holds no advisory", "repo", repo.Name, "package", name)
				return nil, false, ErrNPMAuditUpstream
			}
		}
	}

	return answer, true, nil
}

// postNPMAudit sends one bulk advisory request to repo's upstream.
func (s *Service) postNPMAudit(
	ctx context.Context, repo *models.Repository, ask map[string][]string,
) (map[string][]json.RawMessage, error) {
	body, err := json.Marshal(ask)
	if err != nil {
		return nil, fmt.Errorf("encode audit request: %w", err)
	}

	target, err := upstreamURL(repo.UpstreamURL, middleware.NPMAuditPath)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, npmAuditTimeout)
	defer cancel()

	client, err := s.outbound(ctx, repo, target)
	if err != nil {
		s.log.Warnw("proxy upstream rejected by outbound URL policy", "repo", repo.Name, "error", err)
		return nil, ErrNPMAuditUpstream
	}

	req, err := s.newUpstreamRequest(ctx, repo, target, fetchOpts{accept: "application/json"})
	if err != nil {
		return nil, err
	}

	req.Method = http.MethodPost
	req.ContentLength = int64(len(body))
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")

	release, err := s.acquireFetch(ctx, repo, middleware.NPMAuditPath, true)
	if err != nil {
		return nil, ErrNPMAuditUpstream
	}
	defer release()

	resp, err := client.Do(req)
	if err != nil {
		s.log.Warnw("proxy upstream audit failed", "repo", repo.Name, "error", err)
		return nil, ErrNPMAuditUpstream
	}
	defer func() { _ = resp.Body.Close() }()

	if s.upstreamStatusError(repo, middleware.NPMAuditPath, resp.StatusCode) != nil {
		s.log.Warnw("proxy upstream audit failed", "repo", repo.Name, "status", resp.StatusCode)
		return nil, ErrNPMAuditUpstream
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxNPMAuditAnswer+1))

	var answer map[string][]json.RawMessage

	if err != nil || len(data) > maxNPMAuditAnswer || json.Unmarshal(data, &answer) != nil || answer == nil {
		s.log.Warnw("proxy upstream audit answer is unreadable", "repo", repo.Name, "bytes", len(data), "error", err)
		return nil, ErrNPMAuditUpstream
	}

	return answer, nil
}
