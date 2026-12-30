// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package npmaudit answers npm's bulk advisory request (`npm audit`,
// `pnpm audit`) of an npm repository: from the local OSV mirror, or, when the
// mirror has no data and a proxy repository asks for it, from that proxy's
// upstream registry.
//
// An answer without advisories tells the client the tree is clean, so it is
// only given when the packages were looked up: without advisory data the
// request is an error.
package npmaudit

import (
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/httpx"
	"github.com/openartifact/openartifact/internal/osv"
	"github.com/openartifact/openartifact/internal/proxy"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/vuln"
	"github.com/openartifact/openartifact/pkg/logger"
)

// Limits of one request. A lockfile of a very large project names a few
// thousand packages.
const (
	maxCompressed      = 4 << 20
	maxDecompressed    = 16 << 20
	maxNames           = 10_000
	maxVersions        = 50_000
	maxVersionsPerName = 1_000
	maxNameLength      = 214
	maxVersionLength   = 256
)

const ecosystem = "npm"

// Store is the part of the database the handler needs.
type Store interface {
	ListGroupMemberRepositories(ctx context.Context, groupRepoID string) ([]*models.Repository, error)
	NPMNamesHosted(ctx context.Context, names []string) ([]string, error)
}

// Mirror is the local OSV data (*vuln.Mirror).
type Mirror interface {
	Ready(ctx context.Context, ecosystem string) (bool, error)
	Affecting(ctx context.Context, ecosystem string, versions map[string][]string) (map[string][]vuln.PackageAdvisory, error)
}

// Upstream asks a proxy repository's upstream registry (*proxy.Service).
type Upstream interface {
	AuditNPM(ctx context.Context, repo *models.Repository, packages map[string][]string) (map[string][]json.RawMessage, bool, error)
}

// Handler serves the bulk advisory request.
type Handler struct {
	log      *logger.Logger
	db       Store
	mirror   Mirror
	upstream Upstream
}

// New creates a Handler. mirror is nil when the OSV mirror is off.
func New(log *logger.Logger, db Store, mirror Mirror, upstream Upstream) *Handler {
	return &Handler{log: log, db: db, mirror: mirror, upstream: upstream}
}

// advisory is one advisory as npm and pnpm read it.
type advisory struct {
	ID       int64    `json:"id"`
	URL      string   `json:"url"`
	Title    string   `json:"title"`
	Severity string   `json:"severity"`
	Range    string   `json:"vulnerable_versions"`
	CWE      []string `json:"cwe"`
	CVSS     cvss     `json:"cvss"`
}

type cvss struct {
	Score  float64 `json:"score"`
	Vector *string `json:"vectorString"` //nolint:tagliatelle // npm's field name
}

var (
	errNoData = errors.New("no advisory data")
	errAccess = errors.New("member authorization unavailable")
)

// Serve answers the request on the npm repository repo, which the caller may
// read. readable reports whether the caller may read a member of the group
// repo; a member it may not read takes no part, exactly like one that does not
// exist. When readable cannot tell, the request is refused with 503.
func (h *Handler) Serve(w http.ResponseWriter, r *http.Request, repo *models.Repository, readable func(*models.Repository) (bool, error)) {
	if repo.Blocked {
		fail(w, http.StatusForbidden, "repository is blocked")
		return
	}

	packages, status, msg := decode(w, r)
	if status != 0 {
		fail(w, status, msg)
		return
	}

	answer, err := h.answer(r.Context(), repo, packages, readable)

	switch {
	case errors.Is(err, errAccess):
		logw := h.log.Errorw
		if r.Context().Err() != nil {
			logw = h.log.Debugw
		}

		logw("npm audit failed", "repo", repo.Name, "error", err)
		w.Header().Set("Cache-Control", "no-store")
		fail(w, http.StatusServiceUnavailable, errAccess.Error())
	case errors.Is(err, errNoData):
		fail(w, http.StatusServiceUnavailable,
			"no advisory data is available for npm packages, so the audit cannot be answered")
	case errors.Is(err, proxy.ErrNPMAuditUpstream):
		fail(w, http.StatusBadGateway, "the upstream registry did not answer the audit")
	case err != nil:
		h.log.Errorw("npm audit failed", "repo", repo.Name, "error", err)
		fail(w, http.StatusInternalServerError, "internal error")
	default:
		w.Header().Set("Cache-Control", "no-store")
		httpx.WriteJSON(w, http.StatusOK, answer)
	}
}

func fail(w http.ResponseWriter, status int, message string) {
	httpx.WriteJSON(w, status, map[string]string{"error": message})
}

// answer returns the advisories of packages per name: a map of advisory values.
func (h *Handler) answer(
	ctx context.Context, repo *models.Repository, packages map[string][]string,
	readable func(*models.Repository) (bool, error),
) (any, error) {
	if len(packages) == 0 {
		return map[string]any{}, nil
	}

	if h.mirror != nil {
		ready, err := h.mirror.Ready(ctx, ecosystem)
		if err != nil {
			return nil, err //nolint:wrapcheck // logged by Serve
		}

		if ready {
			return h.fromMirror(ctx, packages)
		}
	}

	return h.fromUpstream(ctx, repo, packages, readable)
}

func (h *Handler) fromMirror(ctx context.Context, packages map[string][]string) (map[string][]advisory, error) {
	found, err := h.mirror.Affecting(ctx, ecosystem, packages)
	if err != nil {
		return nil, err //nolint:wrapcheck // logged by Serve
	}

	out := make(map[string][]advisory, len(found))

	for name, list := range found {
		for i := range list {
			a := render(&list[i])
			if a.Range != "" {
				out[name] = append(out[name], a)
			}
		}
	}

	return out, nil
}

// forwarders returns the proxy repositories whose upstream the audit of repo
// may be forwarded to: repo itself, or the members of the group repo the
// caller may read.
func (h *Handler) forwarders(
	ctx context.Context, repo *models.Repository, readable func(*models.Repository) (bool, error),
) ([]*models.Repository, error) {
	candidates := []*models.Repository{repo}

	if repo.RepoType == repotype.Group {
		members, err := h.db.ListGroupMemberRepositories(ctx, repo.ID)
		if err != nil {
			return nil, err //nolint:wrapcheck // logged by Serve
		}

		candidates = make([]*models.Repository, 0, len(members))

		for _, m := range members {
			if m.Format != repo.Format {
				continue
			}

			ok, err := readable(m)
			if err != nil {
				return nil, fmt.Errorf("%w: %w", errAccess, err)
			}

			if ok {
				candidates = append(candidates, m)
			}
		}
	}

	return slices.DeleteFunc(candidates, func(m *models.Repository) bool {
		return m.RepoType != repotype.Proxy || !m.NPMAuditUpstream || m.Blocked
	}), nil
}

func (h *Handler) fromUpstream(
	ctx context.Context, repo *models.Repository, packages map[string][]string,
	readable func(*models.Repository) (bool, error),
) (map[string][]json.RawMessage, error) {
	targets, err := h.forwarders(ctx, repo, readable)
	if err != nil {
		return nil, err
	}

	if len(targets) == 0 {
		return nil, errNoData
	}

	// Names of packages hosted anywhere on this server never leave it.
	hosted, err := h.db.NPMNamesHosted(ctx, slices.Sorted(maps.Keys(packages)))
	if err != nil {
		return nil, err //nolint:wrapcheck // logged by Serve
	}

	public := maps.Clone(packages)
	for _, name := range hosted {
		delete(public, name)
	}

	if len(public) == 0 {
		return nil, errNoData
	}

	out := make(map[string][]json.RawMessage)
	seen := make(map[string]bool)
	asked := false

	for _, target := range targets {
		found, sent, err := h.upstream.AuditNPM(ctx, target, public)
		if err != nil {
			return nil, err //nolint:wrapcheck // classified by Serve
		}

		asked = asked || sent

		for name, list := range found {
			for _, raw := range list {
				var id struct {
					ID json.RawMessage `json:"id"`
				}

				// The same advisory of two upstreams is listed once.
				_ = json.Unmarshal(raw, &id)
				key := name + "\x00" + cmp.Or(string(id.ID), string(raw))

				if !seen[key] {
					seen[key] = true
					out[name] = append(out[name], raw)
				}
			}
		}
	}

	if !asked {
		return nil, errNoData
	}

	return out, nil
}

// render writes one mirror advisory in npm's terms.
func render(a *vuln.PackageAdvisory) advisory {
	id := a.Finding.ID
	sum := sha256.Sum256([]byte(id))

	out := advisory{
		// npm ids are numbers; one derived from the OSV id is stable, and
		// below 2^53 so JavaScript holds it exactly.
		ID:       int64(binary.BigEndian.Uint64(sum[:8]) >> 11),
		URL:      advisoryURL(id, a.Finding.Aliases),
		Title:    cmp.Or(a.Finding.Summary, id),
		Severity: severity(id, a.Finding.Severity),
		Range:    osv.NPMRange(a.Affected),
		CWE:      a.Finding.CWEs,
		CVSS:     cvss{Score: a.CVSSScore},
	}

	if out.CWE == nil {
		out.CWE = []string{}
	}

	if a.CVSSVector != "" {
		out.CVSS.Vector = &a.CVSSVector
	}

	return out
}

// advisoryURL links the GitHub advisory when there is one (pnpm reads the GHSA
// id its ignore list names from the URL), else the OSV record.
func advisoryURL(id string, aliases []string) string {
	for _, candidate := range append([]string{id}, aliases...) {
		if strings.HasPrefix(candidate, "GHSA-") {
			return "https://github.com/advisories/" + url.PathEscape(candidate)
		}
	}

	return "https://osv.dev/vulnerability/" + url.PathEscape(id)
}

// severity maps a finding's severity to npm's levels. A malicious package
// report carries none; it must not pass an audit, which "info" would.
func severity(id, s string) string {
	switch s {
	case "CRITICAL":
		return "critical"
	case "HIGH":
		return "high"
	case "MEDIUM":
		return "moderate"
	case "LOW":
		return "low"
	}

	if strings.HasPrefix(id, "MAL-") {
		return "critical"
	}

	return "info"
}

// decode reads the request: a JSON object from package name to installed
// versions, optionally gzip-encoded, within the limits. A non-zero status
// refuses the request with message.
func decode(w http.ResponseWriter, r *http.Request) (map[string][]string, int, string) {
	var body io.Reader = http.MaxBytesReader(w, r.Body, maxCompressed)

	switch strings.ToLower(r.Header.Get("Content-Encoding")) {
	case "", "identity":
	case "gzip":
		zr, err := gzip.NewReader(body)
		if err != nil {
			status, message := readFailure(err)
			return nil, status, message
		}

		body = zr
	default:
		return nil, http.StatusUnsupportedMediaType, "unsupported content encoding"
	}

	data, err := io.ReadAll(io.LimitReader(body, maxDecompressed+1))
	if err != nil {
		status, message := readFailure(err)
		return nil, status, message
	}

	var packages map[string][]string

	if len(data) > maxDecompressed {
		return nil, http.StatusRequestEntityTooLarge, "request is too large"
	}

	if err := json.Unmarshal(data, &packages); err != nil || packages == nil {
		return nil, http.StatusBadRequest, "request must be a JSON object of package names and versions"
	}

	if len(packages) > maxNames {
		return nil, http.StatusRequestEntityTooLarge, "too many packages"
	}

	total := 0

	for name, versions := range packages {
		total += len(versions)

		if len(versions) > maxVersionsPerName || total > maxVersions {
			return nil, http.StatusRequestEntityTooLarge, "too many versions"
		}

		if !validText(name, maxNameLength) ||
			slices.ContainsFunc(versions, func(v string) bool { return !validText(v, maxVersionLength) }) {
			return nil, http.StatusBadRequest, "invalid package name or version"
		}
	}

	return packages, 0, ""
}

func readFailure(err error) (int, string) {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return http.StatusRequestEntityTooLarge, "request is too large"
	}

	return http.StatusBadRequest, "request body cannot be read"
}

// validText reports whether s is a non-empty string of at most limit bytes
// without control characters. npm has published names its current rules
// refuse, so nothing more is asked of them.
func validText(s string, limit int) bool {
	return s != "" && len(s) <= limit && !strings.ContainsFunc(s, unicode.IsControl)
}
