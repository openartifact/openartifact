// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/pomdeps"
	"github.com/openartifact/openartifact/internal/proxy"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/urlparams"
)

const (
	// defaultDependentsLimit and maxDependentsLimit bound a page of dependents.
	defaultDependentsLimit = 50
	maxDependentsLimit     = 200

	// maxDependentsVersionLen bounds the declared-version filter.
	maxDependentsVersionLen = 256
	// maxDependentsNameLen bounds the "group:artifact" asked about.
	maxDependentsNameLen = 512
)

// dependentsQuery is what a dependents request asks for, apart from the package.
type dependentsQuery struct {
	version     string
	page, limit int
	paths       bool
}

// dependentsRequest checks the caller may read the repository of the URL, that
// it is a Maven one and that the query is valid. It writes the error response
// and returns a nil repository otherwise.
func (h *RepositoriesHandler) dependentsRequest(w http.ResponseWriter, r *http.Request) (*models.Repository, dependentsQuery) {
	repo := h.readableRepository(w, r, urlparams.Vars(r)["name"])
	if repo == nil {
		return nil, dependentsQuery{}
	}

	if repo.Format != "maven" {
		writeError(w, http.StatusBadRequest, "bad_request", "dependents are recorded for maven repositories only")
		return nil, dependentsQuery{}
	}

	q := r.URL.Query()
	query := dependentsQuery{
		version: q.Get("version"),
		page:    min(parseIntMin(q.Get("page"), 1, 1), maxListPage),
		limit:   parseIntClamp(q.Get("limit"), defaultDependentsLimit, 1, maxDependentsLimit),
		paths:   q.Get("paths") == "true",
	}

	if len(query.version) > maxDependentsVersionLen {
		writeError(w, http.StatusBadRequest, "bad_request", "version is too long")
		return nil, dependentsQuery{}
	}

	return repo, query
}

// handleDependentsByName is handlePackageDependents for a package named by its
// coordinates rather than by a listing row, as a finding names it: package is
// "group:artifact", or the path of a file in a Maven repository layout.
//
//	GET /api/v1/repositories/{name}/packages/dependents?package=&version=&page=&limit=&paths=
func (h *RepositoriesHandler) handleDependentsByName(w http.ResponseWriter, r *http.Request) {
	repo, query := h.dependentsRequest(w, r)
	if repo == nil {
		return
	}

	name := r.URL.Query().Get("package")

	if strings.Contains(name, "/") {
		coordinates, version, ok := proxy.PackageCoordinates(repo.Format, name)
		if !ok {
			writeError(w, http.StatusNotFound, "not_found", "package not found")
			return
		}

		name = coordinates
		if query.version == "" {
			query.version = version
		}

		if len(query.version) > maxDependentsVersionLen {
			writeError(w, http.StatusBadRequest, "bad_request", "version is too long")
			return
		}
	}

	if group, artifact, ok := strings.Cut(name, ":"); !ok || group == "" || artifact == "" || len(name) > maxDependentsNameLen {
		writeError(w, http.StatusBadRequest, "bad_request", "package must be group:artifact")
		return
	}

	h.writeDependents(w, r, name, query)
}

func (h *RepositoriesHandler) writeDependents(w http.ResponseWriter, r *http.Request, name string, query dependentsQuery) {
	resp, err := h.packageDependents(r.Context(), currentPrincipal(r), name, query)
	if err != nil {
		h.log.Errorw("package dependents: db error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	writeJSON(w, http.StatusOK, resp)
}

// handlePackageDependents lists the package versions whose poms declare a direct
// dependency on the package of the listing row {id} (Maven repositories only),
// in every Maven repository the caller may read, and how many poms of those could
// not be read completely. Without version every declared version counts; with it
// a pom that declares exactly that version does, and one whose version is
// unresolved (a range, or a parent or BOM that is not stored). With paths=true it
// also lists the chains from hosted packages down to the package. Nothing of a
// repository the caller may not read is shown or counted.
//
//	GET /api/v1/repositories/{name}/packages/{id}/dependents?version=&page=&limit=&paths=
func (h *RepositoriesHandler) handlePackageDependents(w http.ResponseWriter, r *http.Request) {
	vars := urlparams.Vars(r)
	ctx := r.Context()

	repo, query := h.dependentsRequest(w, r)
	if repo == nil {
		return
	}

	detail, err := h.db.GetRepoComponentDetail(ctx, repo.ID, vars["id"])
	if err != nil {
		h.log.Errorw("package dependents: db error getting package", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if detail == nil {
		writeError(w, http.StatusNotFound, "not_found", "package not found")
		return
	}

	name := detail.Name

	if repo.RepoType == repotype.Proxy {
		// A proxy row is a cached file named by its path in the upstream.
		var ok bool
		if name, _, ok = proxy.PackageCoordinates(repo.Format, detail.Name); !ok {
			writeError(w, http.StatusNotFound, "not_found", "package not found")
			return
		}
	}

	h.writeDependents(w, r, name, query)
}

func (h *RepositoriesHandler) packageDependents(
	ctx context.Context, p *auth.Principal, name string, query dependentsQuery,
) (*responses.PackageDependentsResponse, error) {
	version, page, limit := query.version, query.page, query.limit

	readable, err := readableMavenRepositories(ctx, h.db, h.evaluator, p)
	if err != nil {
		return nil, err
	}

	// One more than a page tells whether another follows without a count.
	rows, err := h.db.ListPackageDependents(ctx, models.PackageDependentsOptions{
		Readable: readable, Name: name, Version: version, Limit: limit + 1, Offset: (page - 1) * limit,
	})
	if err != nil {
		return nil, fmt.Errorf("list dependents: %w", err)
	}

	incomplete, err := h.db.CountIncompletePackageDependencySources(ctx, readable)
	if err != nil {
		return nil, fmt.Errorf("count incomplete poms: %w", err)
	}

	hasMore := len(rows) > limit
	rows = rows[:min(len(rows), limit)]

	resp := &responses.PackageDependentsResponse{
		Package: name, Version: version, Page: page, Limit: limit, HasMore: hasMore, IncompleteSources: incomplete,
		Dependents: dependentResponses(rows),
	}

	if !query.paths {
		return resp, nil
	}

	chains, truncated, err := pomdeps.Paths(ctx, h.db, readable, name, version)
	if err != nil {
		return nil, err //nolint:wrapcheck // already says it walks dependents
	}

	resp.PathsTruncated = truncated
	resp.Paths = make([][]responses.PackageDependentResponse, len(chains))

	for i, chain := range chains {
		resp.Paths[i] = dependentResponses(chain)
	}

	return resp, nil
}

func dependentResponses(rows []models.PackageDependent) []responses.PackageDependentResponse {
	out := make([]responses.PackageDependentResponse, len(rows))
	for i, d := range rows {
		out[i] = responses.PackageDependentResponse{
			ID: d.ID, Repository: d.Repository, RepositoryType: d.RepositoryType, Name: d.Name, Version: d.Version,
			DeclaredVersion: d.DeclaredVersion, Resolved: d.ResolvedVersion != "", Scope: d.Scope, Optional: d.Optional,
			Path: d.CachePath,
		}
	}

	return out
}

// repositoryLister is the part of the database readableMavenRepositories needs.
type repositoryLister interface {
	ListRepositories(ctx context.Context, page, limit int, formatFilter string) ([]*models.Repository, error)
}

// readableMavenRepositories returns the ids of the Maven repositories the
// principal may read. An anonymous principal is filtered too: dependents reach
// across repositories, past the one the route was authorized for. Only a request
// without authentication at all (nil) is not filtered.
func readableMavenRepositories(
	ctx context.Context, db repositoryLister, evaluator *auth.Evaluator, p *auth.Principal,
) ([]string, error) {
	canRead := func(*models.Repository) (bool, error) { return true, nil }

	if p != nil {
		filter, err := evaluator.WholeRepoReadFilter(ctx, *p)
		if err != nil {
			return nil, fmt.Errorf("load read grants: %w", err)
		}

		canRead = filter
	}

	ids := []string{}

	for dbPage := 1; ; dbPage++ {
		batch, err := db.ListRepositories(ctx, dbPage, repoListBatch, "maven")
		if err != nil {
			return nil, fmt.Errorf("list maven repositories: %w", err)
		}

		for _, repo := range batch {
			if ok, err := canRead(repo); err == nil && ok {
				ids = append(ids, repo.ID)
			}
		}

		if len(batch) < repoListBatch {
			return ids, nil
		}
	}
}
