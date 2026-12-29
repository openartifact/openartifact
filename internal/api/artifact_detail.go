// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/middleware"
	"github.com/openartifact/openartifact/internal/proxy"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/urlparams"
)

const (
	// maxDetailDependencies bounds the dependencies listed for one package version.
	maxDetailDependencies = 500
)

// handlePackageDetail returns one package version (by listing row id) with the
// metadata and dependencies its format stores and the files of the version.
//
//	GET /api/v1/repositories/{name}/packages/{id}
func (h *RepositoriesHandler) handlePackageDetail(w http.ResponseWriter, r *http.Request) {
	vars := urlparams.Vars(r)
	ctx := r.Context()

	repo := h.readableRepository(w, r, vars["name"])
	if repo == nil {
		return
	}

	detail, err := h.db.GetRepoComponentDetail(ctx, repo.ID, vars["id"])
	if err != nil {
		h.log.Errorw("package detail: db error getting package", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if detail == nil {
		writeError(w, http.StatusNotFound, "not_found", "package not found")
		return
	}

	resp, err := h.packageDetailResponse(ctx, repo, detail)
	if err != nil {
		h.log.Errorw("package detail: db error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	writeJSON(w, http.StatusOK, resp)
}

func (h *RepositoriesHandler) packageDetailResponse(
	ctx context.Context,
	repo *models.Repository,
	d *models.ComponentDetail,
) (*responses.PackageDetailResponse, error) {
	files := make([]responses.PackageFileResponse, len(d.Files))
	for i, f := range d.Files {
		files[i] = responses.PackageFileResponse{ID: f.ID, Filename: f.Filename, Arch: f.Arch, Size: f.Size, SHA256: f.SHA256}
		if tracksFileDownloads(repo, d.Format) {
			files[i].DownloadCount = &d.Files[i].DownloadCount
		}
	}

	rollup, _, err := h.db.ListRepoPackageRollup(ctx, models.PackageRollupOptions{
		RepoID: repo.ID, RepoFormat: repo.Format, Format: d.Format, Name: d.Name, Page: 1, Limit: 1,
	})
	if err != nil {
		return nil, err
	}

	resp := &responses.PackageDetailResponse{
		ID: d.ID, Name: d.Name, Version: d.Version, Format: d.Format, Arch: d.Arch,
		Filename: d.Filename, Size: d.SizeBytes, SHA256: d.SHA256, MD5: d.MD5, SHA1: d.SHA1,
		CreatedAt: formatTime(d.CreatedAt), UpdatedAt: formatTime(d.UpdatedAt),
		Summary: d.Summary, Description: d.Description, License: d.License, Homepage: d.Homepage,
		Metadata:     metadataEntries(d.Info),
		Dependencies: decodeDependencies(d.DepsDecoder, d.Deps),
		Files:        files,
	}

	if tracksFileDownloads(repo, d.Format) && d.VersionID != "" {
		stats, err := h.db.VersionDownloadStats(ctx, repo.ID, d.VersionID)
		if err != nil {
			return nil, err //nolint:wrapcheck // logged by the caller
		}

		resp.DownloadCount, resp.LastDownloadedAt = &stats.Total, formatTimePtr(stats.LastDownloadedAt)
	}

	if len(rollup) > 0 {
		resp.VersionCount = rollup[0].VersionCount
		resp.LatestVersion = rollup[0].LatestVersion
	}

	if err := h.addCacheOrigin(ctx, repo, d.ID, d.Name, resp); err != nil {
		return nil, err
	}

	return resp, nil
}

// addCacheOrigin adds who populated the cache to the detail of a cached proxy
// file, when the caller administers the repository: the origin names users and
// client addresses, which other readers of the repository must not see.
func (h *RepositoriesHandler) addCacheOrigin(
	ctx context.Context, repo *models.Repository, id, cacheKey string, resp *responses.PackageDetailResponse,
) error {
	if repo.RepoType != repotype.Proxy {
		return nil
	}

	p := middleware.PrincipalFromContext(ctx)
	if p == nil || p.IsAnonymous {
		return nil
	}

	admin, err := h.evaluator.EvaluateRepoAdmin(ctx, *p, repo.Name)
	if err != nil || !admin {
		return err //nolint:wrapcheck // logged by the caller
	}

	prov, err := h.db.GetProxyCacheProvenance(ctx, repo.ID, id)
	if err != nil {
		return err //nolint:wrapcheck // logged by the caller
	}

	resp.CacheOrigin = cacheOriginResponse(prov)

	if pkg, version, ok := proxy.CachedFileVersion(repo.Format, cacheKey); ok {
		resp.CacheVersion = &responses.CacheVersionResponse{Package: pkg, Version: version}
	}

	return nil
}

func metadataEntries(info map[string]string) []responses.PackageMetadataEntry {
	entries := make([]responses.PackageMetadataEntry, 0, len(info))

	for _, k := range slices.Sorted(maps.Keys(info)) {
		entries = append(entries, responses.PackageMetadataEntry{Key: k, Value: info[k]})
	}

	return entries
}

// dependencyDecoders turn the raw dependency source of a package version into
// dependencies, by the decoder name a format's storage.Detail descriptor gives
// (Detail.Decoder). The names describe the stored shape, not a format. An
// unknown name, like an empty one, yields no dependencies; a source that does not
// decode yields none.
//
//nolint:gochecknoglobals // immutable lookup table
var dependencyDecoders = map[string]func([]byte) []responses.PackageDependencyResponse{
	"npm-manifest":     decodeNpmDeps,
	"cargo-metadata":   decodeCargoDeps,
	"composer-require": decodeComposerDeps,
	"nuget-groups":     decodeNugetDeps,
	"gem-dependencies": decodeGemDeps,
	"conda-specs":      decodeCondaDeps,
	"deb-control":      decodeDebDeps,
	"rpm-extra":        decodeRpmDeps,
	"go-mod":           decodeGoDeps,
	"pacman-depends":   decodePacmanDeps,
	"ansible-map":      decodeAnsibleDeps,
	"pubspec":          decodePubDeps,
}

// decodeDependencies returns the declared dependencies of a package version
// from the raw JSON the format keeps them in, decoded by the named decoder and
// capped at maxDetailDependencies.
func decodeDependencies(decoder string, raw []byte) []responses.PackageDependencyResponse {
	deps := []responses.PackageDependencyResponse{}

	decode, ok := dependencyDecoders[decoder]
	if !ok || len(raw) == 0 {
		return deps
	}

	found := decode(raw)

	return append(deps, found[:min(len(found), maxDetailDependencies)]...)
}

func decodeNpmDeps(raw []byte) []responses.PackageDependencyResponse {
	var manifest map[string]json.RawMessage
	if json.Unmarshal(raw, &manifest) != nil {
		return nil
	}

	var out []responses.PackageDependencyResponse

	for _, section := range []struct{ key, kind string }{
		{"dependencies", "runtime"},
		{"devDependencies", "dev"},
		{"peerDependencies", "peer"},
		{"optionalDependencies", "optional"},
	} {
		var deps map[string]string
		if json.Unmarshal(manifest[section.key], &deps) != nil {
			continue
		}

		for _, name := range slices.Sorted(maps.Keys(deps)) {
			out = append(out, responses.PackageDependencyResponse{Name: name, Version: deps[name], Kind: section.kind})
		}
	}

	return out
}

func decodeCargoDeps(raw []byte) []responses.PackageDependencyResponse {
	var meta struct {
		Deps []struct {
			Name       string `json:"name"`
			VersionReq string `json:"version_req"`
			Kind       string `json:"kind"`
		} `json:"deps"`
	}
	if json.Unmarshal(raw, &meta) != nil {
		return nil
	}

	out := make([]responses.PackageDependencyResponse, 0, len(meta.Deps))
	for _, d := range meta.Deps {
		out = append(out, responses.PackageDependencyResponse{Name: d.Name, Version: d.VersionReq, Kind: d.Kind})
	}

	return out
}

// decodeComposerDeps reads the require object of a composer.json: package name
// to version constraint. Platform requirements (php, ext-*, lib-*) are not
// packages and are left out.
func decodeComposerDeps(raw []byte) []responses.PackageDependencyResponse {
	var deps map[string]string
	if json.Unmarshal(raw, &deps) != nil {
		return nil
	}

	out := make([]responses.PackageDependencyResponse, 0, len(deps))

	for _, name := range slices.Sorted(maps.Keys(deps)) {
		if !strings.Contains(name, "/") {
			continue
		}

		out = append(out, responses.PackageDependencyResponse{Name: name, Version: deps[name]})
	}

	return out
}

func decodeNugetDeps(raw []byte) []responses.PackageDependencyResponse {
	var groups []struct {
		TargetFramework string `json:"targetFramework"` //nolint:tagliatelle // the stored nuget dependency groups are camelCase
		Dependencies    []struct {
			ID    string `json:"id"`
			Range string `json:"range"`
		} `json:"dependencies"`
	}
	if json.Unmarshal(raw, &groups) != nil {
		return nil
	}

	var out []responses.PackageDependencyResponse

	for _, g := range groups {
		for _, d := range g.Dependencies {
			out = append(out, responses.PackageDependencyResponse{Name: d.ID, Version: d.Range, Kind: g.TargetFramework})
		}
	}

	return out
}

func decodeGemDeps(raw []byte) []responses.PackageDependencyResponse {
	var deps []struct {
		Name        string `json:"name"`
		Requirement string `json:"requirement"`
		Type        string `json:"type"`
	}
	if json.Unmarshal(raw, &deps) != nil {
		return nil
	}

	out := make([]responses.PackageDependencyResponse, 0, len(deps))
	for _, d := range deps {
		out = append(out, responses.PackageDependencyResponse{Name: d.Name, Version: d.Requirement, Kind: d.Type})
	}

	return out
}

// decodeCondaDeps reads the "name version build" match specs of a conda package.
func decodeCondaDeps(raw []byte) []responses.PackageDependencyResponse {
	var specs []string
	if json.Unmarshal(raw, &specs) != nil {
		return nil
	}

	out := make([]responses.PackageDependencyResponse, 0, len(specs))

	for _, spec := range specs {
		name, version, _ := strings.Cut(strings.TrimSpace(spec), " ")
		out = append(out, responses.PackageDependencyResponse{Name: name, Version: strings.TrimSpace(version)})
	}

	return out
}

// decodePacmanDeps reads the depends array of a pacman package: entries such
// as "glibc>=2.38" or "sh", split at the first comparison operator.
func decodePacmanDeps(raw []byte) []responses.PackageDependencyResponse {
	var specs []string
	if json.Unmarshal(raw, &specs) != nil {
		return nil
	}

	out := make([]responses.PackageDependencyResponse, 0, len(specs))

	for _, spec := range specs {
		spec = strings.TrimSpace(spec)
		if i := strings.IndexAny(spec, "<>="); i >= 0 {
			out = append(out, responses.PackageDependencyResponse{Name: spec[:i], Version: spec[i:]})
			continue
		}

		out = append(out, responses.PackageDependencyResponse{Name: spec})
	}

	return out
}

// decodeAnsibleDeps reads the dependencies object of an Ansible collection:
// collection FQCN to version requirement.
func decodeAnsibleDeps(raw []byte) []responses.PackageDependencyResponse {
	var deps map[string]string
	if json.Unmarshal(raw, &deps) != nil {
		return nil
	}

	out := make([]responses.PackageDependencyResponse, 0, len(deps))

	for _, name := range slices.Sorted(maps.Keys(deps)) {
		out = append(out, responses.PackageDependencyResponse{Name: name, Version: deps[name]})
	}

	return out
}

// decodePubDeps reads the dependencies and dev_dependencies of a pubspec. A
// dependency is a version constraint, or a mapping (hosted, git, path, sdk) whose
// constraint, when it has one, is its "version".
func decodePubDeps(raw []byte) []responses.PackageDependencyResponse {
	var spec map[string]json.RawMessage
	if json.Unmarshal(raw, &spec) != nil {
		return nil
	}

	var out []responses.PackageDependencyResponse

	for _, section := range []struct{ key, kind string }{{"dependencies", "runtime"}, {"dev_dependencies", "dev"}} {
		var deps map[string]json.RawMessage
		if json.Unmarshal(spec[section.key], &deps) != nil {
			continue
		}

		for _, name := range slices.Sorted(maps.Keys(deps)) {
			var constraint string

			var detail struct {
				Version string `json:"version"`
			}

			if json.Unmarshal(deps[name], &constraint) != nil && json.Unmarshal(deps[name], &detail) == nil {
				constraint = detail.Version
			}

			out = append(out, responses.PackageDependencyResponse{Name: name, Version: constraint, Kind: section.kind})
		}
	}

	return out
}

// decodeDebDeps reads the Depends and Pre-Depends control fields of a deb:
// comma-separated entries, each "name (constraint)" or alternatives "a | b".
func decodeDebDeps(raw []byte) []responses.PackageDependencyResponse {
	var fields map[string]string
	if json.Unmarshal(raw, &fields) != nil {
		return nil
	}

	var out []responses.PackageDependencyResponse

	for _, field := range []struct{ key, kind string }{{"Pre-Depends", "pre-depends"}, {"Depends", "depends"}} {
		for entry := range strings.SplitSeq(fields[field.key], ",") {
			entry = strings.TrimSpace(entry)
			if entry == "" {
				continue
			}

			name, constraint, _ := strings.Cut(entry, "(")
			out = append(out, responses.PackageDependencyResponse{
				Name:    strings.TrimSpace(name),
				Version: strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(constraint), ")")),
				Kind:    field.kind,
			})
		}
	}

	return out
}

// decodeRpmDeps reads the requires of an rpm. The stored dependencies carry no
// json tags, so their keys are the Go field names.
func decodeRpmDeps(raw []byte) []responses.PackageDependencyResponse {
	var extra struct {
		Requires []struct {
			Name    string
			Version string
		} `json:"requires"`
	}
	if json.Unmarshal(raw, &extra) != nil {
		return nil
	}

	out := make([]responses.PackageDependencyResponse, 0, len(extra.Requires))
	for _, d := range extra.Requires {
		out = append(out, responses.PackageDependencyResponse{Name: d.Name, Version: d.Version, Kind: "requires"})
	}

	return out
}

// decodeGoDeps reads the require directives of a go.mod (the column holds the
// file as a JSON string).
func decodeGoDeps(raw []byte) []responses.PackageDependencyResponse {
	var mod string
	if json.Unmarshal(raw, &mod) != nil {
		return nil
	}

	var out []responses.PackageDependencyResponse

	inBlock := false

	for line := range strings.SplitSeq(mod, "\n") {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)

		switch {
		case inBlock && len(fields) == 1 && fields[0] == ")":
			inBlock = false
		case inBlock && len(fields) >= 2:
			out = append(out, responses.PackageDependencyResponse{Name: fields[0], Version: fields[1], Kind: "require"})
		case len(fields) == 2 && fields[0] == "require" && fields[1] == "(":
			inBlock = true
		case len(fields) >= 3 && fields[0] == "require":
			out = append(out, responses.PackageDependencyResponse{Name: fields[1], Version: fields[2], Kind: "require"})
		}
	}

	return out
}
