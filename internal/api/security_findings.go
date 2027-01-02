// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/base64"
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/exploit"
	"github.com/openartifact/openartifact/internal/pomdeps"
	"github.com/openartifact/openartifact/internal/sbom"
	"github.com/openartifact/openartifact/internal/vuln"
	"github.com/openartifact/openartifact/pkg/logger"
)

const (
	securityFindingsDefaultLimit = 50
	securityFindingsMaxLimit     = 200
	// securityQueryMaxLen bounds the free-text search.
	securityQueryMaxLen = 255
	// findingPriorityCursorTag marks a cursor of the priority order.
	findingPriorityCursorTag = "p"
	msgFindingsAccess        = "maintainer access or the security_read permission required"
)

// SecurityStore is the part of the database SecurityHandler needs.
type SecurityStore interface {
	storedArtifactMetadataStore
	GetRepositoryByName(ctx context.Context, name string) (*models.Repository, error)
	GetRepositoryDependencyTrack(ctx context.Context, repoID string) (*models.RepositoryDependencyTrack, error)
	GetSystemSetting(ctx context.Context, key string) (string, error)
	LatestFinishedDependencyTrackPush(ctx context.Context) (*models.DependencyTrackLastPush, error)
	// ListSecurityRepositories returns the names of the live repositories by id.
	ListSecurityRepositories(ctx context.Context) (map[string]string, error)
	ListSecurityFindings(ctx context.Context, params models.FindingListParams) (*models.FindingPage, error)
	// RepoSecuritySummary counts the results of a repository, narrowed to a
	// package and version when given; the results of the docker manifest
	// digests are counted with them.
	RepoSecuritySummary(ctx context.Context, repoID, packageName, version string, digests []string) (*models.RepoSecuritySummary, error)
	SecurityFindingsSummary(ctx context.Context, filter models.FindingFilter) (*models.FindingsSummary, error)
	ListRepositories(ctx context.Context, page, limit int, formatFilter string) ([]*models.Repository, error)
	ListMavenDependencies(
		ctx context.Context,
		readable, names, versions []string,
		hostedOnly bool,
		limit int,
	) ([]models.MavenDependency, error)
	SecurityHealthStats(ctx context.Context) (*models.SecurityHealthStats, error)
	SetSystemSetting(ctx context.Context, key string, value string) error
}

// SecurityHandler serves the cross-type security findings (vulnerabilities,
// licenses, secrets, AI analysis) of every repository, the admin security health
// and the counts-only security summary of one repository
// (docs/security/findings.md).
type SecurityHandler struct {
	db        SecurityStore
	log       *logger.Logger
	evaluator *auth.Evaluator
	scanners  *vuln.Registry
	generator *sbom.Generator
	// exploit supplies the EPSS threshold of the priority rank.
	exploit *exploit.Enricher
	// aiEnabled reports whether AI analysis is effectively on (stored settings
	// over the process environment); nil means it is not available.
	aiEnabled func(context.Context) bool
}

// NewSecurityHandler builds the handler. scanners reports the scanner readiness
// and generator builds the VEX export; aiEnabled answers whether AI analysis is
// on and is nil when it is not compiled into the binary.
func NewSecurityHandler(db SecurityStore, log *logger.Logger, evaluator *auth.Evaluator,
	scanners *vuln.Registry, generator *sbom.Generator, aiEnabled func(context.Context) bool,
) *SecurityHandler {
	return &SecurityHandler{
		db: db, log: log, evaluator: evaluator, scanners: scanners, generator: generator, aiEnabled: aiEnabled,
		exploit: exploit.NewEnricher(nil, exploit.DefaultEPSSThreshold),
	}
}

// WithExploit sets the enricher whose EPSS threshold derives the finding priority.
func (h *SecurityHandler) WithExploit(e *exploit.Enricher) *SecurityHandler {
	h.exploit = e

	return h
}

// RegisterRoutes registers the security routes on the authenticated router.
// Findings are for global admins, project maintainers or owners (their
// projects' repositories) and security_read holders (the matching
// repositories); health is administrative; the repository
// summary needs read access to the repository.
func (h *SecurityHandler) RegisterRoutes(authedRouter chi.Router) {
	authedRouter.Get("/api/v1/security/findings", h.handleList)
	authedRouter.Get("/api/v1/security/findings/summary", h.handleSummary)
	authedRouter.Get("/api/v1/security/findings/export", h.handleExport)
	authedRouter.Get("/api/v1/security/health", h.handleHealth)
	authedRouter.Get("/api/v1/repositories/{name}/security/summary", h.handleRepoSummary)
}

// findingScope returns the repositories the caller may see: all for a global
// admin, else those of the projects they maintain or own plus those their
// security_read targets match. Everyone else (readers, anonymous callers,
// deploy tokens) gets 403 and false.
func (h *SecurityHandler) findingScope(w http.ResponseWriter, r *http.Request) (models.FindingScope, bool) {
	ctx := r.Context()
	p := currentPrincipal(r)

	// A project token's service account is a repository credential: like deploy
	// tokens, it gets no list endpoint (ProjectRoles refuses deploy tokens itself).
	if p == nil || p.IsAnonymous || p.ServiceProjectID != "" {
		writeError(w, http.StatusForbidden, "forbidden", msgFindingsAccess)
		return models.FindingScope{}, false
	}

	isAdmin, err := principalIsAdmin(ctx, p, h.evaluator)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "auth evaluation failed")
		return models.FindingScope{}, false
	}

	if isAdmin {
		return models.FindingScope{All: true}, true
	}

	roles, err := h.evaluator.ProjectRoles(ctx, *p)
	if err != nil {
		h.log.Errorw("security findings: project roles", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "auth evaluation failed")

		return models.FindingScope{}, false
	}

	minRank := models.ProjectRoleRank(models.ProjectRoleMaintainer)
	ids := make([]string, 0, len(roles))

	for id, role := range roles {
		if models.ProjectRoleRank(role) >= minRank {
			ids = append(ids, id)
		}
	}

	repoIDs, err := h.securityReadRepositories(ctx, *p)
	if err != nil {
		h.log.Errorw("security findings: security_read repositories", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "auth evaluation failed")

		return models.FindingScope{}, false
	}

	if len(ids) == 0 && len(repoIDs) == 0 {
		writeError(w, http.StatusForbidden, "forbidden", msgFindingsAccess)
		return models.FindingScope{}, false
	}

	slices.Sort(ids)

	return models.FindingScope{ProjectIDs: ids, RepositoryIDs: repoIDs}, true
}

// securityReadRepositories returns the sorted ids of the repositories the
// caller holds security_read on. Repositories are listed only for a caller with
// such a target.
func (h *SecurityHandler) securityReadRepositories(ctx context.Context, p auth.Principal) ([]string, error) {
	allowed, err := h.evaluator.SecurityReadFilter(ctx, p)
	if err != nil || allowed == nil {
		return nil, err
	}

	repos, err := h.db.ListSecurityRepositories(ctx)
	if err != nil {
		return nil, err
	}

	var ids []string

	for id, name := range repos {
		ok, err := allowed(name)
		if err != nil {
			return nil, err
		}

		if ok {
			ids = append(ids, id)
		}
	}

	slices.Sort(ids)

	return ids, nil
}

// securityPulledIn are the ?pulled_in_by and ?pulled_in filters.
type securityPulledIn struct {
	by string
	in *bool
}

// securityPulledInParams reads ?pulled_in and ?pulled_in_by; it returns the
// message of the first invalid value, or "".
func securityPulledInParams(q url.Values) (securityPulledIn, string) {
	p := securityPulledIn{by: q.Get("pulled_in_by")}

	if group, artifact, ok := strings.Cut(p.by, ":"); p.by != "" &&
		(!ok || group == "" || artifact == "" || strings.Contains(artifact, ":") || len(p.by) > securityQueryMaxLen) {
		return p, "pulled_in_by must be group:artifact"
	}

	var ok bool
	if p.in, ok = optionalBoolParam(q, "pulled_in"); !ok {
		return p, "pulled_in must be true or false"
	}

	return p, ""
}

// pulledInFilter fills the pulled in part of the filter from the query, with the
// Maven repositories the caller may read: chains through any other are never
// followed. column also asks for Finding.PulledInBy without a filter. truncated
// reports that the walk of ?pulled_in_by hit a bound. It writes the error
// response and returns false as the second result on failure.
func (h *SecurityHandler) pulledInFilter(
	w http.ResponseWriter, r *http.Request, f *models.FindingFilter, column bool,
) (bool, bool) {
	p, msg := securityPulledInParams(r.URL.Query())
	if msg != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", msg)
		return false, false
	}

	if !column && p.in == nil && p.by == "" {
		return false, true
	}

	ctx := r.Context()
	truncated := false

	readable, err := readableMavenRepositories(ctx, h.db, h.evaluator, currentPrincipal(r))
	if err == nil {
		f.Readable, f.PulledIn = readable, p.in

		if p.by != "" {
			f.PulledInKeys, f.PulledInNames, truncated, err = pomdeps.PulledBy(ctx, h.db, readable, p.by)
		}
	}

	if err != nil {
		h.log.Errorw("security findings: pulled in filter", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return false, false
	}

	return truncated, true
}

// securityFilter reads ?repo, ?project and ?untagged; it returns the message of the first
// invalid value, or "".
func securityFilter(r *http.Request, scope models.FindingScope) (models.FindingFilter, string) {
	q := r.URL.Query()
	f := models.FindingFilter{Scope: scope, Repo: q.Get("repo"), Project: q.Get("project")}

	if len(f.Repo) > maxNameLen {
		return f, "repo is too long"
	}

	if len(f.Project) > maxNameLen {
		return f, "project is too long"
	}

	var ok bool
	if f.Untagged, ok = optionalBoolParam(q, "untagged"); !ok {
		return f, "untagged must be true or false"
	}

	return f, ""
}

// securityTypes parses ?type, a comma-separated subset of vuln, license, secret
// and ai (default all of them), in canonical order without duplicates.
func securityTypes(raw string) ([]string, bool) {
	if raw == "" {
		return models.FindingTypes(), true
	}

	want := map[string]bool{}

	for part := range strings.SplitSeq(raw, ",") {
		t := strings.TrimSpace(part)
		if !slices.Contains(models.FindingTypes(), t) {
			return nil, false
		}

		want[t] = true
	}

	out := make([]string, 0, len(want))

	for _, t := range models.FindingTypes() {
		if want[t] {
			out = append(out, t)
		}
	}

	return out, true
}

// optionalBoolParam reads a ?name=true|false filter: nil when absent, and false
// as the second result for any other value.
func optionalBoolParam(q url.Values, name string) (*bool, bool) {
	switch q.Get(name) {
	case "":
		return nil, true
	case "true":
		v := true
		return &v, true
	case "false":
		v := false
		return &v, true
	default:
		return nil, false
	}
}

// securityExploitParams reads ?sort, ?kev, ?epss_min, ?metadata_only and ?priority into params;
// it returns the message of the first invalid value, or "".
func securityExploitParams(q url.Values, params *models.FindingListParams) string {
	switch params.Sort = q.Get("sort"); params.Sort {
	case "":
		params.Sort = models.FindingSortSeverity
	case models.FindingSortSeverity, models.FindingSortPriority:
	default:
		return "sort must be one of: severity, priority"
	}

	if raw := q.Get("kev"); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil || (raw != "true" && raw != "false") {
			return "kev must be true or false"
		}

		params.KEV = &v
	}

	var ok bool
	if params.MetadataOnly, ok = optionalBoolParam(q, "metadata_only"); !ok {
		return "metadata_only must be true or false"
	}

	if raw := q.Get("epss_min"); raw != "" {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(v) || v < 0 || v > 1 {
			return "epss_min must be a number between 0 and 1"
		}

		params.EPSSMin = &v
	}

	if raw := q.Get("priority"); raw != "" {
		p, ok := exploit.ParsePriority(raw)
		if !ok || p == exploit.PriorityNone {
			return "priority must be one of: kev, epss, critical, high, medium, low"
		}

		rank := p.Rank()
		params.PriorityRank = &rank
	}

	return ""
}

// securityListParams reads and validates the findings query string. It returns
// the message of the first invalid value, or "".
func (h *SecurityHandler) securityListParams(r *http.Request, scope models.FindingScope) (models.FindingListParams, string) {
	q := r.URL.Query()

	params := models.FindingListParams{
		Severity: q.Get("severity"),
		Status:   q.Get("status"),
		Q:        strings.TrimSpace(q.Get("q")),
		Limit:    queryIntParam(r, "limit", securityFindingsDefaultLimit, 1, securityFindingsMaxLimit),

		EPSSThreshold: h.exploit.Threshold(),
	}

	var msg string

	if params.FindingFilter, msg = securityFilter(r, scope); msg != "" {
		return params, msg
	}

	var ok bool

	if params.Types, ok = securityTypes(q.Get("type")); !ok {
		return params, "type must be a comma-separated list of: vuln, license, secret, ai"
	}

	switch params.Severity {
	case "", models.FindingSeverityCritical, models.FindingSeverityHigh, models.FindingSeverityMedium, models.FindingSeverityLow:
	default:
		return params, "severity must be one of: critical, high, medium, low"
	}

	switch params.Status {
	case "", models.FindingStatusOpen, models.FindingStatusQuarantined, models.FindingStatusSuppressed:
	default:
		return params, "status must be one of: open, quarantined, suppressed"
	}

	if len(params.Q) > securityQueryMaxLen {
		return params, "q is too long"
	}

	if msg = securityExploitParams(q, &params); msg != "" {
		return params, msg
	}

	if raw := q.Get("cursor"); raw != "" {
		cursor, err := decodeFindingCursor(raw)
		if err != nil || cursor.Sort != params.Sort {
			return params, "invalid cursor"
		}

		params.After = cursor
	}

	return params, ""
}

// handleList lists findings of every type across repositories, worst first, one
// keyset page at a time.
func (h *SecurityHandler) handleList(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.findingScope(w, r)
	if !ok {
		return
	}

	params, msg := h.securityListParams(r, scope)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", msg)
		return
	}

	truncated, ok := h.pulledInFilter(w, r, &params.FindingFilter, true)
	if !ok {
		return
	}

	page, err := h.db.ListSecurityFindings(r.Context(), params)
	if err != nil {
		if errors.Is(err, database.ErrInvalidFindingFilter) {
			writeError(w, http.StatusBadRequest, "validation_failed", "invalid filter")
			return
		}

		h.log.Errorw("security findings: db error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	resp := responses.SecurityFindingsResponse{
		Findings: make([]responses.SecurityFindingResponse, 0, len(page.Findings)),
		HasMore:  page.Next != nil,

		PulledInTruncated: truncated,
	}

	for _, f := range page.Findings {
		resp.Findings = append(resp.Findings, h.findingToResponse(f))
	}

	if page.Next != nil {
		next := encodeFindingCursor(page.Next)
		resp.NextCursor = &next
	}

	writeJSON(w, http.StatusOK, resp)
}

// handleSummary counts findings per type and the scanned repositories of the
// caller's scope, optionally narrowed by ?repo, ?project and ?untagged.
func (h *SecurityHandler) handleSummary(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.findingScope(w, r)
	if !ok {
		return
	}

	filter, msg := securityFilter(r, scope)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", msg)
		return
	}

	if _, ok := h.pulledInFilter(w, r, &filter, false); !ok {
		return
	}

	s, err := h.db.SecurityFindingsSummary(r.Context(), filter)
	if err != nil {
		h.log.Errorw("security findings summary: db error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	typeSummary := func(t string) responses.SecurityTypeSummaryResponse {
		v := s.ByType[t]

		return responses.SecurityTypeSummaryResponse{
			Total: v.Total, Critical: v.Critical, High: v.High, Medium: v.Medium, Low: v.Low, Quarantined: v.Quarantined,
			Untagged: v.Untagged,
		}
	}

	writeJSON(w, http.StatusOK, responses.SecuritySummaryResponse{
		ByType: responses.SecurityByTypeResponse{
			Vuln:    typeSummary(models.FindingVuln),
			License: typeSummary(models.FindingLicense),
			Secret:  typeSummary(models.FindingSecret),
			AI:      typeSummary(models.FindingAI),
		},
		ScannedRepositories: s.ScannedRepositories,
		TotalRepositories:   s.TotalRepositories,
		LastScanAt:          formatTimePtr(s.LastScanAt),
	})
}

// findingToResponse renders a finding with its exploit priority, derived from
// the row aggregates and the finding's severity rank.
func (h *SecurityHandler) findingToResponse(f *models.Finding) responses.SecurityFindingResponse {
	return responses.SecurityFindingResponse{
		ID:             f.ID,
		Type:           f.Type,
		Repository:     f.Repository,
		Format:         f.Format,
		PackageName:    f.PackageName,
		PackageVersion: f.PackageVersion,
		ArtifactID:     f.ArtifactID,
		Path:           f.Path,
		Severity:       f.Severity(),
		Counts:         responses.SecurityFindingCounts{Critical: f.Critical, High: f.High, Medium: f.Medium, Low: f.Low},
		Title:          f.Title,
		Scanner:        f.Scanner,
		Status:         f.Status,
		Quarantined:    f.Quarantined,
		VEXStatus:      f.VEXStatus,
		KEVCount:       f.KEVCount,
		MaxEPSS:        f.MaxEPSS,
		MetadataOnly:   f.MetadataOnly,
		Untagged:       f.Untagged,
		Priority:       string(exploit.RowPriority(f.KEVCount, f.MaxEPSS, f.SeverityRank, h.exploit.Threshold())),
		ScannedAt:      formatTime(f.ScannedAt),
		PulledInBy:     pulledInResponse(f.PulledInBy),
	}
}

func pulledInResponse(p *models.PulledIn) *responses.SecurityPulledInResponse {
	if p == nil {
		return nil
	}

	return &responses.SecurityPulledInResponse{
		Repository: p.Repository, Name: p.Name, Version: p.Version, Scope: p.Scope,
		Optional: p.Optional, Resolved: p.Resolved,
	}
}

// findingMaxRank is the highest rank of any order (the priority order's kev).
const findingMaxRank = 6

var errInvalidFindingCursor = errors.New("invalid security finding cursor")

// encodeFindingCursor renders a keyset position as an opaque URL-safe token:
// base64url("<rank>:<scanned at unix microseconds>:<finding id>") for the
// severity order (the format before sort existed) and
// base64url("p:<rank>:<scanned at unix microseconds>:<finding id>") for the
// priority order, so a cursor only decodes under the order that minted it.
// Postgres stores timestamptz at microsecond precision, so the round trip is exact.
func encodeFindingCursor(c *models.FindingCursor) string {
	prefix := ""
	if c.Sort == models.FindingSortPriority {
		prefix = findingPriorityCursorTag + ":"
	}

	raw := prefix + strconv.Itoa(c.Rank) + ":" + strconv.FormatInt(c.ScannedAt.UnixMicro(), 10) + ":" + c.ID

	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// decodeFindingCursor parses a token produced by encodeFindingCursor. A forged
// value is an error here, never a failing query.
func decodeFindingCursor(s string) (*models.FindingCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, errInvalidFindingCursor
	}

	parts := strings.Split(string(raw), ":")
	sort, maxRank := models.FindingSortSeverity, 4

	if len(parts) == 4 && parts[0] == findingPriorityCursorTag {
		sort, maxRank, parts = models.FindingSortPriority, 6, parts[1:]
	}

	if len(parts) != 3 {
		return nil, errInvalidFindingCursor
	}

	rank, err := strconv.Atoi(parts[0])
	if err != nil || rank < 0 || rank > findingMaxRank || rank > maxRank {
		return nil, errInvalidFindingCursor
	}

	// time.UnixMicro wraps outside Postgres's timestamptz range.
	us, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || us < minAuditCursorMicros || us > maxAuditCursorMicros {
		return nil, errInvalidFindingCursor
	}

	id, err := uuid.Parse(parts[2])
	if err != nil {
		return nil, errInvalidFindingCursor
	}

	return &models.FindingCursor{Sort: sort, Rank: rank, ScannedAt: time.UnixMicro(us).UTC(), ID: id.String()}, nil
}
