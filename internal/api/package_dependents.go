// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"

	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/database/models"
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
)

// handlePackageDependents lists the package versions of the repository whose
// poms declare a direct dependency on the package of the listing row {id}
// (Maven repositories only), and how many poms of the repository could not be
// read completely. Without version every declared version counts; with
// it only a pom that declares exactly that version does (a version range or a
// version managed by a parent or BOM never matches).
//
//	GET /api/v1/repositories/{name}/packages/{id}/dependents?version=&page=&limit=
func (h *RepositoriesHandler) handlePackageDependents(w http.ResponseWriter, r *http.Request) {
	vars := urlparams.Vars(r)
	ctx := r.Context()

	repo := h.readableRepository(w, r, vars["name"])
	if repo == nil {
		return
	}

	if repo.Format != "maven" {
		writeError(w, http.StatusBadRequest, "bad_request", "dependents are recorded for maven repositories only")
		return
	}

	q := r.URL.Query()

	version := q.Get("version")
	if len(version) > maxDependentsVersionLen {
		writeError(w, http.StatusBadRequest, "bad_request", "version is too long")
		return
	}

	page := min(parseIntMin(q.Get("page"), 1, 1), maxListPage)
	limit := parseIntClamp(q.Get("limit"), defaultDependentsLimit, 1, maxDependentsLimit)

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

	// One more than a page tells whether another follows without a count.
	rows, err := h.db.ListPackageDependents(ctx, models.PackageDependentsOptions{
		RepoID: repo.ID, Name: name, Version: version, Limit: limit + 1, Offset: (page - 1) * limit,
	})
	if err != nil {
		h.log.Errorw("package dependents: db error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	incomplete, err := h.db.CountIncompletePackageDependencySources(ctx, repo.ID)
	if err != nil {
		h.log.Errorw("package dependents: db error counting incomplete poms", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	hasMore := len(rows) > limit
	rows = rows[:min(len(rows), limit)]

	resp := responses.PackageDependentsResponse{
		Package: name, Version: version, Page: page, Limit: limit, HasMore: hasMore, IncompleteSources: incomplete,
		Dependents: make([]responses.PackageDependentResponse, len(rows)),
	}

	for i, d := range rows {
		resp.Dependents[i] = responses.PackageDependentResponse{
			ID: d.ID, Name: d.Name, Version: d.Version, DeclaredVersion: d.DeclaredVersion, Scope: d.Scope, Path: d.CachePath,
		}
	}

	writeJSON(w, http.StatusOK, resp)
}
