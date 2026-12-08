// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
)

// The Harbor source reads a Harbor instance through two APIs: the registry
// API (Docker Registry v2, under /v2) for manifests and blobs, and the Harbor
// management API (/api/v2.0) to list the projects and the images of each
// project, including the manifests no tag leads to.
//
// Harbor names a repository by its full name, "<project>/<image>", and serves
// the same name in its registry API: /v2/<project>/<image>/manifests/<tag>.
// That is the namespace shape OpenArtifact uses for a docker repository, so
// one Harbor project maps to one destination repository and everything below
// the project name is the image. The source therefore reports an asset path
// "v2/<image>/manifests/<ref>", exactly the shape dockerParsePath expects.
//
// Harbor's registry API authenticates with the Docker token flow, like every
// other registry client of the source: harborSource implements ociSource and
// the shared ociRegistry answers the Bearer challenge itself.

const (
	// harborPageSize is the largest page the Harbor management API accepts.
	harborPageSize = 100
	// harborAPIPrefix is the path of the Harbor management API.
	harborAPIPrefix = "/api/v2.0"
)

var (
	// errHarborProjectNotFound is a project the source does not have.
	errHarborProjectNotFound = errors.New("source Harbor project not found")
)

// harborProject is one row of GET /api/v2.0/projects.
type harborProject struct {
	Name string `json:"name"`
	// RepoCount is the number of repositories Harbor reports in the project.
	RepoCount int `json:"repo_count"`
}

// harborRepository is one row of
// GET /api/v2.0/projects/{project}/repositories. Name is the full repository
// name, "<project>/<image>".
type harborRepository struct {
	Name          string `json:"name"`
	ArtifactCount int    `json:"artifact_count"`
}

// harborArtifact is one row of
// GET /api/v2.0/projects/{project}/repositories/{name}/artifacts. Tags is
// populated by with_tag=true; a manifest that no tag leads to has an empty
// Tags and is named by its Digest.
type harborArtifact struct {
	Digest string `json:"digest"`
	Type   string `json:"type"`
	Tags   []struct {
		Name string `json:"name"`
	} `json:"tags"`
}

// harborSource lists and streams the artifacts of a Harbor instance.
type harborSource struct {
	http *sourceHTTP
	// projects caches the project listing, which names every project and its
	// repository count, so a run does not re-read it per call.
	projects []harborProject
}

// registry serves the registry API of the project. Harbor's registry
// namespace is flat — /v2/<project>/<image>/... — so the project belongs in
// the base, and the image an asset names is relative to it. That is the shape
// of OpenArtifact's own registry, so the destination keeps the image names
// the source used.
func (h *harborSource) registry(project string) ociRegistry {
	return ociRegistry{http: h.http, base: h.http.resolve("/v2/" + url.PathEscape(project))}
}

// apiPath returns the URL of a Harbor management API path (already escaped).
func (h *harborSource) apiPath(elem ...string) string {
	var b strings.Builder

	b.WriteString(harborAPIPrefix)

	for _, e := range elem {
		b.WriteString("/" + e)
	}

	return h.http.resolve(b.String())
}

// allProjects reads GET /api/v2.0/projects, paged, and caches it.
func (h *harborSource) allProjects(ctx context.Context) ([]harborProject, error) {
	if h.projects != nil {
		return h.projects, nil
	}

	var out []harborProject

	for page := 1; ; page++ {
		var items []harborProject

		u := h.apiPath("projects") + "?page=" + strconv.Itoa(page) + "&page_size=" + strconv.Itoa(harborPageSize)
		if err := h.http.getJSON(ctx, u, &items); err != nil {
			return nil, fmt.Errorf("listing Harbor projects: %w", err)
		}

		out = append(out, items...)

		if len(items) < harborPageSize {
			break
		}
	}

	h.projects = out

	return out, nil
}

// findProject returns the project of that name. Harbor project names are
// lower case and a name that is not one is refused before any request.
func (h *harborSource) findProject(ctx context.Context, name string) (harborProject, error) {
	projects, err := h.allProjects(ctx)
	if err != nil {
		return harborProject{}, err
	}

	for _, p := range projects {
		if p.Name == name {
			return p, nil
		}
	}

	return harborProject{}, fmt.Errorf("%w: %q", errHarborProjectNotFound, name)
}

// hostedRepositories names the projects of the source as the repositories a
// Harbor run copies, restricted to formats when it is not empty (a Harbor
// source only ever has docker, so --formats docker is the only name that
// selects anything). Every other name is returned as skipped.
func (h *harborSource) hostedRepositories(ctx context.Context, formats []string) ([]harborProject, []harborProject, error) {
	all, err := h.allProjects(ctx)
	if err != nil {
		return nil, nil, err
	}

	if len(formats) > 0 && !containsFold(formats, string(formatDocker)) {
		return nil, all, nil
	}

	return all, nil, nil
}

// containsFold reports whether the list holds s, ignoring case.
func containsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}

	return false
}

// Repository resolves a Harbor project as the docker repository to import. A
// --repo name is a project, not an individual image: Harbor exposes no
// per-image repository object to import.
func (h *harborSource) Repository(ctx context.Context, name string) (sourceRepo, error) {
	if _, err := h.findProject(ctx, name); err != nil {
		return sourceRepo{}, err
	}

	return sourceRepo{Name: name, Format: formatDocker}, nil
}

// repositories lists GET /api/v2.0/projects/{project}/repositories, paged.
// The listing is a filter: it names the images a project holds, so an image
// whose artifacts cannot be read is not guessed at.
func (h *harborSource) repositories(ctx context.Context, project string) ([]harborRepository, error) {
	var out []harborRepository

	for page := 1; ; page++ {
		var items []harborRepository

		u := h.apiPath("projects", url.PathEscape(project), "repositories") +
			"?page=" + strconv.Itoa(page) + "&page_size=" + strconv.Itoa(harborPageSize)
		if err := h.http.getJSON(ctx, u, &items); err != nil {
			return nil, fmt.Errorf("listing repositories of project %q: %w", project, err)
		}

		out = append(out, items...)

		if len(items) < harborPageSize {
			return out, nil
		}
	}
}

// artifacts lists the artifacts of one repository with their tags. It answers
// the manifests a tag leads to and the ones stored by digest that no tag
// leads to (a moved tag leaves one behind), which the registry API alone
// cannot enumerate.
//
// The Harbor management API addresses a repository by its name below the
// project ("library/busybox" in project "docker.io"), not by the full name
// the listing reports; the full name answers an empty list.
func (h *harborSource) artifacts(ctx context.Context, project, repository string) ([]harborArtifact, error) {
	name := harborImageOf(project, repository)

	// Harbor resolves a repository name percent-encoded once by the mux and
	// once for the slash it carries; a double escape is what it expects.
	escaped := url.PathEscape(url.PathEscape(name))

	var out []harborArtifact

	for page := 1; ; page++ {
		var items []harborArtifact

		u := h.apiPath("projects", url.PathEscape(project), "repositories", escaped, "artifacts") +
			"?page=" + strconv.Itoa(page) + "&page_size=" + strconv.Itoa(harborPageSize) + "&with_tag=true"
		if err := h.http.getJSON(ctx, u, &items); err != nil {
			return nil, fmt.Errorf("listing artifacts of %q: %w", repository, err)
		}

		out = append(out, items...)

		if len(items) < harborPageSize {
			return out, nil
		}
	}
}

// harborAssetPath is the importer-facing path of an artifact of repository:
// the registry address of its manifest, under the project.
//
// The project is stripped from the repository name because the destination
// repository stands for the project: Harbor "docker.io/library/busybox" in
// project "docker.io" becomes image "library/busybox", addressed as
// /v2/library/busybox/manifests/<ref> in the destination. An artifact with no
// tag is addressed by its digest, the shape dockerParseDigestPath recognises.
func harborAssetPath(project, repository, ref string) string {
	image := harborImageOf(project, repository)

	if image == "" {
		return dockerRootManifests + ref
	}

	return "v2/" + image + "/manifests/" + ref
}

// harborImageOf is the image of a repository name below its project: "library"
// for "docker.io/library" in project "docker.io", "" for the project itself.
func harborImageOf(project, repository string) string {
	return strings.TrimPrefix(strings.TrimPrefix(repository, project), "/")
}

// harborValidName reports whether a Harbor-supplied name may reach a URL path
// or a destination repository: Harbor names come from the source server and
// must not smuggle a separator or a traversal segment.
func harborValidName(s string) bool {
	return s != "" && s == strings.TrimSpace(s) && !strings.ContainsAny(s, "\\?#") &&
		s != "." && s != ".." && !strings.HasPrefix(s, "/") && !strings.HasSuffix(s, "/")
}

// Assets lists every manifest of the project: each tag of each of its images,
// and each manifest stored by digest that no tag leads to, and the manifests
// attached to them through the OCI 1.1 subject field (signatures, SBOMs,
// attestations), which have neither a tag nor a digest listing of their own.
//
// The listing is the Harbor management API, because the registry API cannot
// enumerate untagged manifests. Each listed artifact is given the source
// path dockerParsePath and dockerParseDigestPath recognise, so the shared
// docker importer transfers it unchanged.
func (h *harborSource) Assets(ctx context.Context, repo sourceRepo) ([]sourceAsset, error) {
	repos, err := h.repositories(ctx, repo.Name)
	if err != nil {
		return nil, err
	}

	seen := map[string]bool{}

	var out []sourceAsset

	for _, r := range repos {
		if !harborValidName(r.Name) {
			continue
		}

		artifacts, err := h.artifacts(ctx, repo.Name, r.Name)
		if err != nil {
			return nil, err
		}

		for _, a := range artifacts {
			if !ociValidDigest(a.Digest) {
				continue
			}

			// The digest is the manifest's, which is what a tag resolves to
			// and what the referrers endpoint is asked about; the importer
			// also uses it to skip a tag the destination already holds.
			sum := strings.TrimPrefix(a.Digest, ociDigestPrefix)

			if len(a.Tags) == 0 {
				h.appendAsset(&out, seen, repo.Name, r.Name, a.Digest, sum)

				continue
			}

			for _, t := range a.Tags {
				if !harborValidName(t.Name) || strings.ContainsAny(t.Name, "/:") {
					continue
				}

				h.appendAsset(&out, seen, repo.Name, r.Name, t.Name, sum)
			}
		}
	}

	return h.referrers(ctx, repo, out)
}

// appendAsset adds one manifest of repository r as an asset, addressed by tag
// or by digest, carrying the manifest digest as the asset's SHA-256. A path
// already added is skipped: Harbor lists a tag and its digest in one row, and
// the same digest can be reached through several tags and through referrers.
func (h *harborSource) appendAsset(
	out *[]sourceAsset,
	seen map[string]bool,
	project, repository, ref, sha256sum string,
) {
	p := harborAssetPath(project, repository, ref)
	if seen[p] {
		return
	}

	seen[p] = true

	*out = append(*out, sourceAsset{Repo: project, Path: p, SHA256: sha256sum, Extra: map[string]string{}})
}

// referrers adds the manifests attached to the listed manifests through the
// OCI 1.1 subject field: the registry API serves them under /referrers/, and
// Harbor forwards it to its own registry. The referrers of a referrer are
// followed, so a signature of an attestation is reached too.
func (h *harborSource) referrers(ctx context.Context, repo sourceRepo, listed []sourceAsset) ([]sourceAsset, error) {
	reg := h.registry(repo.Name)
	seen := map[string]bool{}

	type item struct{ image, digest string }

	var queue []item

	for _, a := range listed {
		image, _, ok := harborManifestRef(a.Path)
		// An asset with no digest is a tag the artifact listing did not
		// resolve; the referrers of a manifest are asked about by digest.
		if !ok || a.SHA256 == "" {
			continue
		}

		d := ociDigestPrefix + a.SHA256
		if !ociValidDigest(d) {
			continue
		}

		seen[image+"@"+d] = true

		queue = append(queue, item{image, d})
	}

	out := listed

	for len(queue) > 0 {
		it := queue[0]
		queue = queue[1:]

		var idx struct {
			Manifests []ociDescriptor `json:"manifests"`
		}

		switch err := h.http.getJSON(ctx, reg.url(it.image, "referrers", it.digest), &idx); {
		case errors.Is(err, errNotFound):
			continue
		case err != nil:
			// A registry without the referrers endpoint (an older Harbor, or a
			// proxy project it cannot forward for) must not fail the run: what
			// the artifact listing gave is still importable.
			continue
		}

		for _, m := range idx.Manifests {
			if !ociValidDigest(m.Digest) {
				continue
			}

			key := it.image + "@" + m.Digest
			if seen[key] {
				continue
			}

			seen[key] = true

			out = append(out, sourceAsset{
				Repo: repo.Name, Path: harborAssetPath(repo.Name, it.image, m.Digest),
				Size: m.Size, SHA256: strings.TrimPrefix(m.Digest, ociDigestPrefix),
				Extra: map[string]string{},
			})

			queue = append(queue, item{it.image, m.Digest})
		}
	}

	return out, nil
}

// harborManifestRef reads the image and the ref (a tag or a digest) of an
// asset path of the "v2/<image>/manifests/<ref>" shape; the image is the
// project-qualified name the registry API uses.
func harborManifestRef(p string) (string, string, bool) {
	rest, ok := strings.CutPrefix(p, "v2/")
	if !ok {
		return "", "", false
	}

	i := strings.LastIndex(rest, "/manifests/")
	if i <= 0 {
		return "", "", false
	}

	return rest[:i], rest[i+len("/manifests/"):], true
}

// Details reads what the listing did not carry. Harbor's artifact listing
// already gave every field the importer needs, so there is nothing to fetch.
func (h *harborSource) Details(context.Context, *sourceAsset) error { return nil }

// Open streams an asset. A Harbor docker import never calls it (manifests and
// blobs are read through the registry API by the docker importer), but the
// source contract requires it and the registry blob endpoint is what it
// serves.
func (h *harborSource) Open(ctx context.Context, a sourceAsset) (io.ReadCloser, error) {
	return h.http.open(ctx, a.URL)
}
