// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !nomcp

package mcp

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"

	"github.com/openartifact/openartifact/internal/ai/manifest"
	"github.com/openartifact/openartifact/internal/api"
	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/middleware"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/search"
)

// ── Tool Handlers ─────────────────────────────────────────────────────────────

func (s *Server) listRepositories(ctx context.Context, in listRepositoriesIn) (repositoryListResult, error) {
	page := clampInt(in.Page, 1, 1, maxPage)
	limit := clampInt(in.Limit, defaultPageSize, 1, maxPageSize)

	repos, err := s.readableRepos(ctx, in.Format)
	if err != nil {
		return repositoryListResult{}, s.internalError("list repositories", err, "format", in.Format)
	}

	total := len(repos)
	start := min((page-1)*limit, total)
	end := min(start+limit, total)

	items := make([]responses.RepositoryResponse, 0, end-start)
	for _, r := range repos[start:end] {
		items = append(items, toRepositoryDTO(r))
	}

	return repositoryListResult{provenance: newProvenance(), Total: total, Page: page, Limit: limit, Repositories: items}, nil
}

func (s *Server) searchArtifacts(ctx context.Context, in searchArtifactsIn) (searchResult, error) {
	if strings.TrimSpace(in.Query) == "" {
		return searchResult{}, errEmptyQuery
	}

	queryLower := strings.ToLower(in.Query)

	var hits []searchHit

	if in.Repository != "" {
		repo, err := s.resolveRepo(ctx, in.Repository)
		if err != nil {
			return searchResult{}, err
		}

		components, _, err := s.db.ListComponentsByRepo(ctx, repo.ID, in.Format, 1, 50)
		if err != nil {
			return searchResult{}, s.internalError("search components", err, "repository", repo.Name)
		}

		hits = appendMatches(hits, repo.Name, components, queryLower)
	} else {
		var searchErr error

		hits, searchErr = s.searchAllRepos(ctx, in.Query, in.Format)
		if searchErr != nil {
			if broad, ok := errors.AsType[*tooBroadError](searchErr); ok {
				return searchResult{}, broad
			}

			if bad, ok := errors.AsType[*invalidFilterError](searchErr); ok {
				return searchResult{}, bad
			}

			return searchResult{}, s.internalError("search artifacts", searchErr)
		}
	}

	if hits == nil {
		hits = []searchHit{}
	}

	return searchResult{provenance: newProvenance(), Query: in.Query, Results: hits, Count: len(hits)}, nil
}

func (s *Server) getArtifactAnalysis(ctx context.Context, in artifactAnalysisIn) (analysisResult, error) {
	if err := s.authorizeByID(ctx, in.RepositoryID, "read"); err != nil {
		return analysisResult{}, err
	}

	analysis, err := s.db.GetAIAnalysis(ctx, in.RepositoryID, in.ArtifactID)
	if err != nil {
		return analysisResult{}, s.internalError("get ai analysis", err, "repository_id", in.RepositoryID, "artifact_id", in.ArtifactID)
	}

	if analysis == nil {
		return analysisResult{}, errNoAnalysis
	}

	return analysisResult{provenance: newProvenance(), analysisDTO: toAnalysisDTO(analysis)}, nil
}

func (s *Server) listAIAnalyses(ctx context.Context, in listAnalysesIn) (analysisListResult, error) {
	if err := s.authorizeByID(ctx, in.RepositoryID, "read"); err != nil {
		return analysisListResult{}, err
	}

	if !validAnalysisStatus(in.Status) {
		return analysisListResult{}, errInvalidStatus
	}

	licenseConcern := strings.EqualFold(strings.TrimSpace(in.LicenseConcern), "true")
	limit := clampInt(in.Limit, defaultPageSize, 1, maxPageSize)
	offset := clampInt(in.Offset, 0, 0, maxPage*maxPageSize)

	analyses, total, err := s.db.ListAIAnalyses(ctx, in.RepositoryID, in.Status, licenseConcern, limit, offset)
	if err != nil {
		return analysisListResult{}, s.internalError("list ai analyses", err, "repository_id", in.RepositoryID)
	}

	items := make([]analysisDTO, 0, len(analyses))
	for _, a := range analyses {
		items = append(items, toAnalysisDTO(a))
	}

	return analysisListResult{provenance: newProvenance(), Analyses: items, Total: total, Limit: limit, Offset: offset}, nil
}

func validAnalysisStatus(status string) bool {
	switch status {
	case "", "pending", "processing", "completed", "failed":
		return true
	}

	return false
}

func (s *Server) triggerAIAnalysis(ctx context.Context, in triggerAnalysisIn) (queuedResult, error) {
	if err := s.authorizeByID(ctx, in.RepositoryID, "write"); err != nil {
		return queuedResult{}, err
	}

	if len(in.ManifestText) > maxManifestTextBytes {
		return queuedResult{}, errManifestTooLarge
	}

	if msg := api.ValidateAIArtifactIdentity(in.ArtifactFormat, in.ArtifactName, in.ArtifactVersion); msg != "" {
		return queuedResult{}, errors.New(msg) //nolint:err113 // validation message meant for the model
	}

	if s.analyzer == nil || !s.analyzer.Enabled() {
		return queuedResult{}, errAIDisabled
	}

	// The artifact must exist in this repository whether or not the caller
	// supplies the manifest: write access to one repository never lets a caller
	// queue work (and LLM spend) for an artifact id of another.
	blob, err := s.db.GetRepoComponentBlob(ctx, in.RepositoryID, in.ArtifactID)
	if err != nil {
		return queuedResult{}, s.internalError("get artifact", err, "artifact_id", in.ArtifactID)
	}

	if blob == nil {
		return queuedResult{}, errArtifactNotFound
	}

	if in.ManifestText == "" && !manifest.Supported(blob.Format, blob.Filename) {
		return queuedResult{}, errManifestUnsupported
	}

	if p := middleware.PrincipalFromContext(ctx); p != nil && !s.triggerLimiter.allow(principalKey(p)) {
		return queuedResult{}, errRateLimited
	}

	// Identity comes from the stored component, never from the caller.
	in.ArtifactFormat, in.ArtifactName, in.ArtifactVersion = blob.Format, blob.Name, blob.Version
	// AIAnalysisRequest has the fields of the tool input; the conversion stops compiling if they diverge.
	s.analyzer.Queue(AIAnalysisRequest(in))

	return queuedResult{
		Status:     "queued",
		ArtifactID: in.ArtifactID,
		Message:    "AI analysis has been queued and will complete asynchronously",
	}, nil
}

func (s *Server) getRepository(ctx context.Context, in repositoryNameIn) (repositoryResult, error) {
	repo, err := s.resolveRepo(ctx, in.Name)
	if err != nil {
		return repositoryResult{}, err
	}

	out := repositoryResult{provenance: newProvenance(), RepositoryResponse: toRepositoryDTO(repo)}
	if repo.RepoType == repotype.Group {
		members, err := s.groupMembers(ctx, repo)
		if err != nil {
			return repositoryResult{}, err
		}

		out.Members = &members
	}

	return out, nil
}

// groupMembers lists the members of a group that serving consults, in priority
// order: like the group handler (group.Handler.members) it leaves out nested
// groups, members of another format and blocked members, and it leaves out the
// members the caller cannot read (a repository the caller cannot read stays
// invisible, also as a member). A client checks a version against these members
// (check_availability has no answer for a group itself).
func (s *Server) groupMembers(ctx context.Context, group *models.Repository) ([]groupMember, error) {
	rows, err := s.db.ListGroupMembers(ctx, group.ID)
	if err != nil {
		return nil, s.internalError("list group members", err, "repository", group.Name)
	}

	ids := make([]string, len(rows))
	for i, m := range rows {
		ids[i] = m.MemberRepoID
	}

	repos, err := s.db.GetRepositoriesByIDs(ctx, ids)
	if err != nil {
		return nil, s.internalError("get group member repositories", err, "repository", group.Name)
	}

	out := make([]groupMember, 0, len(rows))

	for _, m := range rows {
		r := repos[m.MemberRepoID]
		if r == nil || r.RepoType == repotype.Group || r.Format != group.Format || r.Blocked || !s.allowed(ctx, r.Name, "read") {
			continue
		}

		out = append(out, groupMember{Name: r.Name, Format: r.Format, RepoType: r.RepoType, Priority: m.Priority})
	}

	return out, nil
}

// ── Helpers ───────────────────────────────────────────────────────────────────

// searchAllRepos runs one SQL search over every repository the caller may
// read. The readable set is resolved with a single batched permission lookup.
func (s *Server) searchAllRepos(ctx context.Context, query, format string) ([]searchHit, error) {
	if s.searcher == nil {
		return nil, nil
	}

	repos, err := s.readableRepos(ctx, format)
	if err != nil {
		return nil, err
	}

	readable := make(map[uuid.UUID]struct{}, len(repos))

	for _, r := range repos {
		if id, perr := uuid.Parse(r.ID); perr == nil {
			readable[id] = struct{}{}
		}
	}

	filter := search.ParseQuery(query)
	if format != "" {
		filter.Formats = append(filter.Formats, format)
	}

	// project: and project_role: follow the rules of GET /api/v1/search and narrow the
	// readable set the same way.
	if err := search.CheckProjectFilters(filter); err != nil {
		return nil, &invalidFilterError{msg: err.Error()}
	}

	if err := search.CheckPropFilters(filter); err != nil {
		return nil, &invalidFilterError{msg: err.Error()}
	}

	var usesProjects, usesProjectsKnown bool

	if filter.ProjectScoped() {
		if readable, usesProjects, err = s.narrowToProjects(ctx, readable, filter); err != nil {
			return nil, err
		}

		usesProjectsKnown = true
	}

	results, total, err := s.searcher.SearchPage(ctx, filter, search.PageOptions{}, maxSearchHits, 0, readable)
	if err != nil {
		return nil, err //nolint:wrapcheck // logged by the caller with context
	}

	if total > search.MaxSearchResults {
		if !usesProjectsKnown {
			usesProjects = s.usesProjects(ctx)
		}

		return nil, &tooBroadError{msg: search.TooBroadMessage(filter, usesProjects)}
	}

	hits := make([]searchHit, 0, len(results))
	for _, r := range results {
		hits = append(hits, searchHit{Repository: r.Repository, Package: packageDTO{
			Name:      r.Name,
			Version:   r.Version,
			Format:    r.Format,
			Size:      r.Size,
			SHA256:    r.SHA256,
			Filename:  r.Path,
			CreatedAt: formatTime(r.CreatedAt),
		}})
	}

	return hits, nil
}

// narrowToProjects applies the project filters and reports whether the caller holds a
// project role; without a ProjectScope they keep nothing.
func (s *Server) narrowToProjects(
	ctx context.Context,
	readable map[uuid.UUID]struct{},
	filter search.SearchFilter,
) (map[uuid.UUID]struct{}, bool, error) {
	if s.projects == nil {
		return map[uuid.UUID]struct{}{}, false, nil
	}

	return s.projects.NarrowToProjects(ctx, readable, filter) //nolint:wrapcheck // logged by the caller with context
}

// usesProjects reports whether project:<project> is worth suggesting to the caller.
func (s *Server) usesProjects(ctx context.Context) bool {
	if s.projects == nil {
		return false
	}

	ok, err := s.projects.UsesProjects(ctx)

	return err == nil && ok
}

// readableRepos returns every repository (optionally of one format) the caller
// may read, in listing order. Permission filtering happens before pagination
// so totals and pages only count visible repositories.
func (s *Server) readableRepos(ctx context.Context, format string) ([]*models.Repository, error) {
	var out []*models.Repository

	if s.readFilter == nil {
		return out, nil
	}

	canRead, err := s.readFilter(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // logged by the caller with context
	}

	for dbPage := 1; dbPage <= maxRepoScanBatches; dbPage++ {
		batch, err := s.db.ListRepositories(ctx, dbPage, repoScanBatch, format)
		if err != nil {
			return nil, err //nolint:wrapcheck // logged by the caller with context
		}

		for _, r := range batch {
			if r == nil {
				continue
			}

			if ok, rerr := canRead(r); rerr == nil && ok {
				out = append(out, r)
			}
		}

		if len(batch) < repoScanBatch {
			break
		}
	}

	return out, nil
}

func appendMatches(hits []searchHit, repoName string, components []*models.Component, queryLower string) []searchHit {
	for _, c := range components {
		if matchesQuery(c, queryLower) {
			hits = append(hits, searchHit{Repository: repoName, Package: toPackageDTO(c)})
		}
	}

	return hits
}

func matchesQuery(c *models.Component, queryLower string) bool {
	for _, field := range []string{c.Name, c.Version, c.Arch, c.Filename} {
		if strings.Contains(strings.ToLower(field), queryLower) {
			return true
		}
	}

	return false
}

var (
	errEmptyQuery          = errors.New("query is required")
	errNoAnalysis          = errors.New("no analysis found for this artifact")
	errInvalidStatus       = errors.New("status must be one of: pending, processing, completed, failed")
	errManifestTooLarge    = errors.New("manifest_text is too large")
	errAIDisabled          = errors.New("AI analysis is not enabled on this server")
	errArtifactNotFound    = errors.New("artifact not found in this repository")
	errManifestUnsupported = errors.New("manifest extraction is not supported for this artifact; supply manifest_text")
	errPackageNotFound     = errors.New("package not found")
	errNotMaven            = errors.New("dependents are recorded for maven repositories only")
)

// tooBroadError reports a search that matches more than search.MaxSearchResults
// packages; its message is safe to show the client.
type tooBroadError struct{ msg string }

func (e *tooBroadError) Error() string { return e.msg }

// invalidFilterError reports a project: or project_role: qualifier search refuses (an
// unknown role, or too many values); like tooBroadError it is a tool error the model
// can read and correct.
type invalidFilterError struct{ msg string }

func (e *invalidFilterError) Error() string { return e.msg }
