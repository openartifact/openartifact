// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"database/sql"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/bgtask"
	"github.com/openartifact/openartifact/internal/crypto"
	"github.com/openartifact/openartifact/internal/curation"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/federation"
	"github.com/openartifact/openartifact/internal/iocopy"
	"github.com/openartifact/openartifact/internal/lazyre"
	"github.com/openartifact/openartifact/internal/netutil"
	"github.com/openartifact/openartifact/internal/ocipath"
	"github.com/openartifact/openartifact/internal/pathseg"
	"github.com/openartifact/openartifact/internal/quarantine"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/internal/trash"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/internal/webhook"
	"github.com/openartifact/openartifact/pkg/logger"
)

// Dots are allowed after the first character so a repository can be named after
// the registry it proxies, for example "ghcr.io" or "registry.cn-hangzhou.aliyuncs.com".
// The first character stays alphanumeric, which keeps "." and ".." out.
var repoNameRe = lazyre.New(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$`)

const (
	// maxListPage bounds the page number so (page-1)*limit cannot overflow.
	maxListPage = 1_000_000
	// repoListBatch is the batch size used while scanning repositories to
	// filter them by the caller's permissions.
	repoListBatch = 500
	// maxGroupMembers bounds the size of a group repository.
	maxGroupMembers = 200

	defaultCacheTTLSeconds         = 3600
	defaultNegativeCacheTTLSeconds = 60
	defaultMaxStaleSeconds         = 7 * 24 * 3600
	maxCacheTTLSeconds             = 30 * 24 * 3600
	maxNegativeCacheTTLSeconds     = 24 * 3600
	maxMinAgeHours                 = 10 * 365 * 24
	maxMaxStaleSeconds             = 365 * 24 * 3600
)

// validFormatList lists the registered formats, sorted, for error messages.
func validFormatList() string {
	return strings.Join(repotype.SortedNames(), ", ")
}

// RepositoriesStore is the part of the database RepositoriesHandler needs.
type RepositoriesStore interface {
	quarantine.Checker
	collectOrphansAsyncStore
	reclaimMetadataBlobsStore
	CountFileDownload(fileID string)
	VersionDownloadStats(ctx context.Context, repoID, versionID string) (models.VersionDownloads, error)
	ArtifactSecurity(ctx context.Context, repoID string, artifactIDs []string) (map[string]models.ArtifactSecurity, error)
	CreateProjectRepository(ctx context.Context, repo *models.Repository, memberIDs []string, maxRepositories int) error
	CreateRepositoryWithMembers(ctx context.Context, repo *models.Repository, memberIDs []string) error
	DeleteRepository(ctx context.Context, id string) error
	GetProject(ctx context.Context, id string) (*models.Project, error)
	GetProjectByName(ctx context.Context, name string) (*models.Project, error)
	GetProxyCacheProvenance(ctx context.Context, repoID string, id string) (*models.ProxyCacheProvenance, error)
	GetRepoComponentBlob(ctx context.Context, repoID string, id string) (*models.ComponentBlob, error)
	GetRepoComponentDetail(ctx context.Context, repoID string, id string) (*models.ComponentDetail, error)
	GetRepoMetadataByRepo(ctx context.Context, repositoryID string) ([]models.RepoMetadata, error)
	GetRepositoriesByIDs(ctx context.Context, ids []string) (map[string]*models.Repository, error)
	GetRepositoryByID(ctx context.Context, id string) (*models.Repository, error)
	GetRepositoryByName(ctx context.Context, name string) (*models.Repository, error)
	ListComponentsByRepo(ctx context.Context, repoID string, formatFilter string, page int, limit int) ([]*models.Component, int, error)
	ListGroupMemberNames(ctx context.Context, groupRepoIDs []string) (map[string][]string, error)
	ListGroupMembers(ctx context.Context, groupRepoID string) ([]*models.RepositoryGroupMember, error)
	ListMetadataGroupsOfMember(ctx context.Context, memberRepoID string) ([]string, error)
	ListPackageDependents(ctx context.Context, opts models.PackageDependentsOptions) ([]models.PackageDependent, error)
	CountIncompletePackageDependencySources(ctx context.Context, readable []string) (int, error)
	ListMavenDependentEdges(ctx context.Context, readable, names, versions []string, limit int) ([]models.MavenDependentEdge, error)
	ListMavenDependencies(
		ctx context.Context,
		readable, names, versions []string,
		hostedOnly bool,
		limit int,
	) ([]models.MavenDependency, error)
	ListRecentPackages(ctx context.Context, repoIDs []string, limit int) ([]models.RecentPackage, error)
	ListRepoPackageRollup(ctx context.Context, opts models.PackageRollupOptions) ([]models.PackageRollup, int, error)
	ListRepositories(ctx context.Context, page int, limit int, formatFilter string) ([]*models.Repository, error)
	MoveRepositoryToProject(ctx context.Context, repoID string, toProjectID string, maxRepositories int) error
	ReplaceGroupMembers(ctx context.Context, groupRepoID string, memberIDs []string) error
	RepoCatalogStats(ctx context.Context, repoIDs []string) (map[string]models.RepoStats, error)
	UpdateRepositorySettings(ctx context.Context, repo *models.Repository, change database.RepositorySettingsChange) error
}

type RepositoriesHandler struct {
	// trashDefaultDays is the server default trash retention; nil when unknown.
	trashDefaultDays *int

	db        RepositoriesStore
	log       *logger.Logger
	evaluator *auth.Evaluator
	blobStore storage.BlobStore
	publisher webhook.Publisher
	groupMeta GroupMetadataNotifier
	// fed enables creating federated repositories (nil: federation is not
	// available on this server).
	fed *federation.Store

	// tasks runs the detached orphan-blob collections started by repository
	// deletes; they are cancelled at server shutdown.
	tasks *bgtask.Runner

	// orphanCursor is where those collections resume in the blobs table.
	orphanCursor storage.OrphanCursor

	// upstreamEnvProxy: proxy upstreams are fetched through a forward proxy
	// (workers.proxyUpstreamEnvProxy), which resolves their host names.
	upstreamEnvProxy bool
	// upstreamProxyHosts limits upstreamEnvProxy to the hosts it matches
	// (workers.proxyUpstreamProxyHosts; nil: all).
	upstreamProxyHosts *netutil.ProxyHosts
	// customProxies is the allowlist of the forward proxies a repository may
	// name (workers.proxyUpstreamCustomProxies).
	customProxies *netutil.ProxyAllowlist

	// proxy applies the protocol's rules to downloads from proxy repositories.
	proxy ProxyServer
}

func NewRepositoriesHandler(db RepositoriesStore, log *logger.Logger, evaluator *auth.Evaluator) *RepositoriesHandler {
	return &RepositoriesHandler{db: db, log: log, evaluator: evaluator, tasks: bgtask.New(context.Background())}
}

// WithTasks runs the background orphan-blob collections under the server
// lifecycle: they are cancelled and awaited when the runner shuts down.
func (h *RepositoriesHandler) WithTasks(tasks *bgtask.Runner) *RepositoriesHandler {
	h.tasks = tasks

	return h
}

// WithUpstreamEnvProxy tells the handler that proxy upstreams are fetched
// through a forward proxy, so a proxy repository's upstream host name is not
// resolved when the repository is saved.
func (h *RepositoriesHandler) WithUpstreamEnvProxy(on bool) *RepositoriesHandler {
	h.upstreamEnvProxy = on

	return h
}

// WithUpstreamProxyHosts limits WithUpstreamEnvProxy to the upstream hosts
// matching patterns (workers.proxyUpstreamProxyHosts): the host name of any
// other upstream is not fetched through the proxy, so it is resolved when the
// repository is saved.
func (h *RepositoriesHandler) WithUpstreamProxyHosts(patterns []string) *RepositoriesHandler {
	h.upstreamProxyHosts = netutil.NewProxyHosts(patterns)

	return h
}

// WithBlobStore enables the package download endpoint.
func (h *RepositoriesHandler) WithBlobStore(store storage.BlobStore) *RepositoriesHandler {
	h.blobStore = store

	return h
}

// WithFederation lets repositories be created federated (federation.enabled).
func (h *RepositoriesHandler) WithFederation(store *federation.Store) *RepositoriesHandler {
	h.fed = store

	return h
}

// WithTrashDefaultDays sets the server's default trash retention
// (trash.retentionDays), reported for repositories without their own.
func (h *RepositoriesHandler) WithTrashDefaultDays(days int) *RepositoriesHandler {
	days = int(database.ClampTrashRetentionDays(days))
	h.trashDefaultDays = &days

	return h
}

// WithPublisher enables repository.created / repository.deleted webhook events.
func (h *RepositoriesHandler) WithPublisher(p webhook.Publisher) *RepositoriesHandler {
	h.publisher = p

	return h
}

// GroupMetadataNotifier invalidates the generated metadata of apk, deb and rpm
// group repositories (worker.GroupMetadataWorker).
type GroupMetadataNotifier interface {
	// NotifyStale marks a group's metadata stale and schedules its regeneration.
	NotifyStale(groupID string)
	// NotifyMemberChanged does so for every apk/deb/rpm group listing the repository.
	NotifyMemberChanged(repoID string)
}

// WithGroupMetadata makes changes to deb and rpm repositories regenerate the
// metadata of the groups they belong to.
func (h *RepositoriesHandler) WithGroupMetadata(n GroupMetadataNotifier) *RepositoriesHandler {
	h.groupMeta = n

	return h
}

// metadataChanged invalidates the merged metadata a change to repo affects: a
// apk/deb/rpm group's own, or its member's groups'.
func (h *RepositoriesHandler) metadataChanged(repo *models.Repository) {
	notifyGroupMetadata(h.groupMeta, repo)
}

func notifyGroupMetadata(n GroupMetadataNotifier, repo *models.Repository) {
	if n == nil || !repotype.GeneratedGroupMetadata(repo.Format) {
		return
	}

	if repo.RepoType == repotype.Group {
		n.NotifyStale(repo.ID)
		return
	}

	n.NotifyMemberChanged(repo.ID)
}

func (h *RepositoriesHandler) RegisterAuthed(r chi.Router) {
	r.Get("/api/v1/repositories", h.handleList)
	r.Post("/api/v1/repositories", h.handleCreate)
	r.Get("/api/v1/repository/{name}", h.handleGet)
	r.Patch("/api/v1/repository/{name}", h.handleUpdate)
	r.Delete("/api/v1/repository/{name}", h.handleDelete)
	r.Post("/api/v1/projects/{project}/repositories", h.handleCreateInProject)
	r.Post("/api/v1/projects/{project}/repositories/{name}/transfer", h.handleTransfer)
	r.Get("/api/v1/repositories/{name}/packages", h.handlePackages)
	r.Get("/api/v1/repositories/{name}/packages/dependents", h.handleDependentsByName)
	r.Get("/api/v1/repositories/{name}/packages/{id}", h.handlePackageDetail)
	r.Get("/api/v1/repositories/{name}/packages/{id}/dependents", h.handlePackageDependents)
	r.Get("/api/v1/packages/recent", h.handleRecentPackages)
	r.Get("/api/v1/repositories/{name}/packages/{id}/download", h.handleDownloadPackage)
	r.Get("/api/v1/repositories/{name}/members", h.handleGetMembers)
	r.Put("/api/v1/repositories/{name}/members", h.handleUpdateMembers)
}

func (h *RepositoriesHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	name := urlparams.Vars(r)["name"]
	ctx := r.Context()

	repo, err := h.db.GetRepositoryByName(ctx, name)
	if err != nil {
		h.log.Errorw("get repository: db error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if repo == nil {
		writeError(w, http.StatusNotFound, "not_found", "repository not found")
		return
	}

	p := currentPrincipal(r)
	if p != nil && !p.IsAnonymous {
		ok, err := h.evaluator.Evaluate(ctx, *p, repo.Name, "", "read")
		if err != nil || !ok {
			writeError(w, http.StatusForbidden, "forbidden", "access denied")
			return
		}
	}

	items := []responses.RepositoryResponse{h.repositoryResponse(ctx, repo, map[string]string{})}

	h.fillMemberRepos(ctx, p, items)

	resp := items[0]

	if p != nil {
		perms, err := h.repositoryPermissions(ctx, *p, repo.Name)
		if err != nil {
			h.log.Errorw("get repository: permission evaluation failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "auth evaluation failed")

			return
		}

		resp.Permissions = perms
	}

	writeJSON(w, http.StatusOK, resp)
}

// repositoryPermissions evaluates the write, delete, manage and admin actions of p on repoName.
func (h *RepositoriesHandler) repositoryPermissions(
	ctx context.Context,
	p auth.Principal,
	repoName string,
) (*responses.RepositoryPermissions, error) {
	var perms responses.RepositoryPermissions

	for action, dst := range map[string]*bool{"write": &perms.Write, "delete": &perms.Delete, "manage": &perms.Manage} {
		ok, err := h.evaluator.Evaluate(ctx, p, repoName, "", action)
		if err != nil {
			return nil, err
		}

		*dst = ok
	}

	admin, err := h.evaluator.EvaluateRepoAdmin(ctx, p, repoName)
	if err != nil {
		return nil, err
	}

	perms.Admin = admin

	return &perms, nil
}

// projectName resolves a project ID to its name. memo caches lookups across
// the repositories of one response. An unresolvable project yields "".
func (h *RepositoriesHandler) projectName(ctx context.Context, projectID *string, memo map[string]string) string {
	if projectID == nil {
		return ""
	}

	if name, ok := memo[*projectID]; ok {
		return name
	}

	project, err := h.db.GetProject(ctx, *projectID)
	if err != nil || project == nil {
		if err != nil {
			h.log.Errorw("resolve repository project: db error", "project_id", *projectID, "error", err)
		}

		return ""
	}

	memo[*projectID] = project.Name

	return project.Name
}

// repositoryResponse is RepositoryToResponse plus the owning project's name.
func (h *RepositoriesHandler) repositoryResponse(
	ctx context.Context,
	repo *models.Repository,
	projectNames map[string]string,
) responses.RepositoryResponse {
	resp := RepositoryToResponse(repo)
	resp.Project = h.projectName(ctx, repo.ProjectID, projectNames)
	resp.TrashRetentionEffectiveDays = cmp.Or(repo.TrashRetentionDays, h.trashDefaultDays)

	return resp
}

// fillMemberRepos sets MemberRepos of the group repositories among items that
// p may administer (the caller the dedicated GET /repositories/{name}/members
// route admits: a global admin or the repository's delegated admin), from one
// batched query. For those callers an empty group answers an empty list.
// Everyone else, and every caller when the lookup fails, gets the field
// omitted: absent means unknown, not empty. A failure is logged and never
// fails the response.
func (h *RepositoriesHandler) fillMemberRepos(ctx context.Context, p *auth.Principal, items []responses.RepositoryResponse) {
	if p == nil || p.IsAnonymous {
		return
	}

	var groupIDs []string

	for i := range items {
		if items[i].RepoType != repotype.Group {
			continue
		}

		admin, err := h.evaluator.EvaluateRepoAdmin(ctx, *p, items[i].Name)
		if err != nil {
			h.log.Errorw("member repos: admin check failed", "repository", items[i].Name, "error", err)
			continue
		}

		if admin {
			groupIDs = append(groupIDs, items[i].ID)
		}
	}

	if len(groupIDs) == 0 {
		return
	}

	names, err := h.db.ListGroupMemberNames(ctx, groupIDs)
	if err != nil {
		h.log.Errorw("member repos: member lookup failed", "error", err)
		return
	}

	for i := range items {
		if !slices.Contains(groupIDs, items[i].ID) {
			continue
		}

		items[i].MemberRepos = names[items[i].ID]
		if items[i].MemberRepos == nil {
			items[i].MemberRepos = []string{}
		}
	}
}

// writeRepositoryResponse writes the response of a repository write that has
// already been applied. A failed member lookup leaves the members out rather
// than failing a write that took effect, which a client would retry into a
// conflict.
func (h *RepositoriesHandler) writeRepositoryResponse(
	ctx context.Context,
	w http.ResponseWriter,
	p *auth.Principal,
	status int,
	repo *models.Repository,
) {
	items := []responses.RepositoryResponse{h.repositoryResponse(ctx, repo, map[string]string{})}
	h.fillMemberRepos(ctx, p, items)

	writeJSON(w, status, items[0])
}

// resolveProject looks a project up by name for a create/move request. It
// writes the error response (404 for an unknown name) and returns nil on failure.
func (h *RepositoriesHandler) resolveProject(ctx context.Context, w http.ResponseWriter, name string) *models.Project {
	project, err := h.db.GetProjectByName(ctx, name)
	if err != nil {
		h.log.Errorw("resolve project: db error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return nil
	}

	if project == nil {
		writeError(w, http.StatusNotFound, "not_found", "project not found")
		return nil
	}

	return project
}

// validateUpstreamURL rejects non-http(s) schemes and private/metadata hosts,
// checked as the repository's upstream proxy mode will route it. Behind a
// forward proxy the host name is not resolved here: the proxy resolves it, and
// this server may not resolve public names. That is the case for the proxy and
// custom modes, and for inherit with proxyUpstreamEnvProxy (for the hosts in
// proxyUpstreamProxyHosts when set); the direct mode always resolves it.
func (h *RepositoriesHandler) validateUpstreamURL(ctx context.Context, raw, proxyMode string) error {
	if err := h.checkUpstreamOutbound(ctx, raw, proxyMode); err != nil {
		return fmt.Errorf("upstream_url is not allowed: %w", err)
	}

	// The proxy appends request paths to the URL, so it must be a plain base;
	// credentials belong in upstream_username/upstream_password where they are
	// encrypted and never returned.
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errUpstreamURLShape
	}

	return nil
}

// checkUpstreamOutbound applies the outbound URL policy to raw as proxyMode
// routes it (see validateUpstreamURL).
func (h *RepositoriesHandler) checkUpstreamOutbound(ctx context.Context, raw, proxyMode string) error {
	check := netutil.ValidateOutboundURLContext

	switch proxyMode {
	case models.UpstreamProxyDirect:
	case models.UpstreamProxyEnv, models.UpstreamProxyCustom:
		check = literalOutboundCheck
	default:
		if h.upstreamEnvProxy && h.upstreamViaProxy(raw) {
			check = literalOutboundCheck
		}
	}

	return check(ctx, raw)
}

func literalOutboundCheck(_ context.Context, raw string) error {
	return netutil.ValidateOutboundURLLiteral(raw)
}

// upstreamViaProxy reports whether a fetch of raw goes through the forward
// proxy. A URL that does not parse is treated as proxied: the check that
// follows rejects it either way.
func (h *RepositoriesHandler) upstreamViaProxy(raw string) bool {
	if h.upstreamProxyHosts == nil {
		return true
	}

	u, err := url.Parse(raw)

	return err != nil || h.upstreamProxyHosts.Match(u.Hostname())
}

// errUpstreamCredsPlainHTTP refuses upstream credentials (or a token) for a
// plain-http upstream: anyone on the path would read them.
const errUpstreamCredsPlainHTTP = "upstream credentials need an https upstream_url; " +
	"use https, or clear upstream_username and upstream_password"

// upstreamCredsOverPlainHTTP reports whether repo would send its upstream
// credentials unencrypted. Loopback http stays allowed, as for other local
// development endpoints.
func upstreamCredsOverPlainHTTP(repo *models.Repository) bool {
	return (repo.UpstreamUsername != "" || repo.UpstreamPasswordEnc != "") && !netutil.IsHTTPSOrLoopbackURL(repo.UpstreamURL)
}

// normalizeUpstreamURL completes an upstream URL the proxy would otherwise
// misuse. A PyPI proxy's upstream is the simple index, so the public index
// given as a bare origin (https://pypi.org) becomes https://pypi.org/simple;
// without it every project would 404. Any other URL is the operator's choice
// (a private mirror serves its index at a path of its own) and stays as given.
func normalizeUpstreamURL(format, raw string) string {
	if format != "pypi" {
		return raw
	}

	u, err := url.Parse(raw)
	if err != nil || (!strings.EqualFold(u.Hostname(), "pypi.org") && !strings.EqualFold(u.Hostname(), "www.pypi.org")) {
		return raw
	}

	if strings.Trim(u.Path, "/") != "" {
		return raw
	}

	u.Path = "/simple"

	return u.String()
}

// sameUpstreamOrigin reports whether two upstream URLs share scheme, host and
// port, i.e. whether credentials valid for one are sent to the same server by
// the other. Unparsable input counts as a different origin.
func sameUpstreamOrigin(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)

	if errA != nil || errB != nil {
		return false
	}

	return strings.EqualFold(ua.Scheme, ub.Scheme) &&
		strings.EqualFold(ua.Hostname(), ub.Hostname()) &&
		upstreamPort(ua) == upstreamPort(ub)
}

func upstreamPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}

	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}

	return "80"
}

// rejectNonHosted answers 405 and returns true when repo is a proxy or group:
// those are read-only views and take no uploads or package deletions.
func rejectNonHosted(w http.ResponseWriter, repo *models.Repository) bool {
	if repo.RepoType == "" || repo.RepoType == repotype.Hosted {
		return false
	}

	w.Header().Set("Allow", "GET, HEAD")
	writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "proxy and group repositories are read-only")

	return true
}

// unsupportedRepoTypeMessage explains why a proxy/group repository of format
// cannot be created, or returns "" when it can be served.
func unsupportedRepoTypeMessage(repoType, format string) string {
	switch {
	case repoType == repotype.Hosted && repotype.Valid(format) && !repotype.HostedSupported(format):
		return fmt.Sprintf("hosted repositories are not supported for format %q (supported: %s)", format, repotype.HostedFormats())
	case repoType == repotype.Proxy && !repotype.ProxySupported(format):
		return fmt.Sprintf("proxy repositories are not supported for format %q (supported: %s)", format, repotype.ProxyFormats())
	case repoType == repotype.Group && !repotype.GroupSupported(format):
		return fmt.Sprintf("group repositories are not supported for format %q (supported: %s)", format, repotype.GroupFormats())
	}

	return ""
}

// errMergeProxyVersionsAdmin explains why a project maintainer may not touch
// merge_proxy_versions: it switches the dependency-confusion protection of a
// group off.
const errHonourQuayExpiryDocker = "honour_quay_expiry is only valid for hosted docker repositories"

const errHonourQuayExpiryImmutable = "honour_quay_expiry cannot be combined with immutable_releases"

const errRetainCachedFilesRaw = "retain_cached_files is only valid for raw proxy repositories"

const errSkipMetadataOnlyProxy = "skip_metadata_only_findings is only valid for proxy repositories"

const errNPMAuditUpstreamProxy = "npm_audit_upstream is only valid for npm proxy repositories"

const errAllowFullUnpublishNPM = "allow_full_unpublish is only valid for hosted npm repositories"

const errSignPackagesRPMOnly = "sign_packages is only valid for hosted rpm repositories"

const errMergeProxyVersionsAdmin = "only an administrator can change merge_proxy_versions"

const errLoginChallengeGroup = "login_challenge is only valid for group repositories"

var errUpstreamURLShape = errors.New("upstream_url must be a plain base URL without credentials, query or fragment")

// normalizeTTL validates a cache TTL: negative values are rejected, values
// above max are clamped.
func normalizeTTL(field string, v, def, maxV int) (int, error) {
	if v < 0 {
		return 0, validationError(field + " must not be negative")
	}

	if v == 0 {
		return def, nil
	}

	return min(v, maxV), nil
}

// normalizeMaxStale validates max_stale_seconds. Unlike the TTLs, 0 is a real
// value (never serve a stale copy); only an absent field takes the default.
func normalizeMaxStale(v *int) (int, error) {
	switch {
	case v == nil:
		return defaultMaxStaleSeconds, nil
	case *v < 0:
		return 0, validationError("max_stale_seconds must not be negative")
	}

	return min(*v, maxMaxStaleSeconds), nil
}

// normalizeMinAge validates min_age_hours; absent means the gate is off.
func normalizeMinAge(v *int) (int, error) {
	switch {
	case v == nil:
		return 0, nil
	case *v < 0 || *v > maxMinAgeHours:
		return 0, validationError("min_age_hours must be between 0 and 87600")
	}

	return *v, nil
}

// normalizeCurationMode validates curation_mode; absent means off.
// A format whose proxy the curation gate does not cover accepts only off.
func normalizeCurationMode(format string, v *string) (string, error) {
	switch {
	case v == nil:
		return curation.ModeOff, nil
	case !curation.ValidMode(*v):
		return "", validationError("curation_mode must be one of off, denylist, allowlist")
	}

	if spec, ok := repotype.Lookup(format); ok && spec.NoCuration && *v != curation.ModeOff {
		return "", validationError("curation_mode must be off: package curation is not enforced for " + format + " proxies")
	}

	return *v, nil
}

// resolveGroupMembers validates a member list for a group repository and
// returns the member repository IDs in priority order.
// A non-nil reader must be able to read every member (403 otherwise): a group
// serves its members' content to whoever reads the group.
func (h *RepositoriesHandler) resolveGroupMembers(
	ctx context.Context,
	reader *auth.Principal,
	groupName, groupFormat string,
	names []string,
) ([]string, int, string, string) {
	if len(names) > maxGroupMembers {
		return nil, http.StatusBadRequest, "validation_failed", fmt.Sprintf("a group may have at most %d members", maxGroupMembers)
	}

	seen := make(map[string]bool, len(names))
	ids := make([]string, 0, len(names))

	for _, memberName := range names {
		if memberName == groupName {
			return nil, http.StatusBadRequest, "validation_failed", "a group cannot contain itself"
		}

		if seen[memberName] {
			return nil, http.StatusBadRequest, "validation_failed", "duplicate member repository: " + memberName
		}

		seen[memberName] = true

		member, err := h.db.GetRepositoryByName(ctx, memberName)
		if err != nil {
			h.log.Errorw("failed to get member repo", "name", memberName, "error", err)
			return nil, http.StatusInternalServerError, "internal_error", "database error"
		}

		if member == nil {
			return nil, http.StatusBadRequest, "validation_failed", "member repository not found: " + memberName
		}

		if member.RepoType == repotype.Group {
			return nil, http.StatusBadRequest, "validation_failed",
				fmt.Sprintf("member repository %q is a group; groups cannot be nested", memberName)
		}

		if member.Format != groupFormat {
			return nil, http.StatusBadRequest, "validation_failed",
				fmt.Sprintf("member repository %q has format %q, group format is %q", memberName, member.Format, groupFormat)
		}

		if reader != nil {
			ok, err := h.evaluator.Evaluate(ctx, *reader, memberName, "", "read")
			if err != nil {
				h.log.Errorw("group members: read check failed", "name", memberName, "error", err)
				return nil, http.StatusInternalServerError, "internal_error", "auth evaluation failed"
			}

			if !ok {
				return nil, http.StatusForbidden, "forbidden", "no read access to member repository: " + memberName
			}
		}

		ids = append(ids, member.ID)
	}

	return ids, 0, "", ""
}

// encryptUpstreamPassword encrypts a proxy upstream password for storage.
// resolveDeployTarget validates the deploy target of a group of groupFormat
// whose final members are memberIDs and returns its repository id: the target
// must be a hosted member of the group (so of its format), and the format must
// publish through a group.
func (h *RepositoriesHandler) resolveDeployTarget(
	ctx context.Context,
	groupFormat, targetName string,
	memberIDs []string,
) (string, int, string, string) {
	if !repotype.GroupDeploySupported(groupFormat) {
		return "", http.StatusBadRequest, "validation_failed",
			"deploy_target is not supported for " + groupFormat + " groups; it is for: " + repotype.GroupDeployFormats()
	}

	target, err := h.db.GetRepositoryByName(ctx, targetName)
	if err != nil {
		h.log.Errorw("deploy target lookup failed", "name", targetName, "error", err)
		return "", http.StatusInternalServerError, "internal_error", "database error"
	}

	if target == nil || !slices.Contains(memberIDs, target.ID) {
		return "", http.StatusBadRequest, "validation_failed", "deploy_target must be a member of the group: " + targetName
	}

	if target.RepoType != repotype.Hosted {
		return "", http.StatusBadRequest, "validation_failed", "deploy_target must be a hosted member; " + targetName + " is a " + target.RepoType
	}

	return target.ID, 0, "", ""
}

// applyDeployTarget sets the deploy target of repo, a group about to be
// updated, from the request (nil leaves it) and the member list the update
// writes. A target that the new member list drops is cleared, as the database
// does in the same transaction.
func (h *RepositoriesHandler) applyDeployTarget(
	ctx context.Context,
	repo *models.Repository,
	requested *string,
	change *database.RepositorySettingsChange,
) (int, string, string) {
	if repo.RepoType != repotype.Group {
		if requested != nil && *requested != "" {
			return http.StatusBadRequest, "validation_failed", "deploy_target is only valid for group repositories"
		}

		return 0, "", ""
	}

	if requested == nil && change.ReplaceMembers && repo.DeployTargetID != nil && !slices.Contains(change.MemberIDs, *repo.DeployTargetID) {
		repo.DeployTargetID, repo.DeployTarget = nil, ""
	}

	if requested == nil {
		return 0, "", ""
	}

	change.SetDeployTarget = true

	if *requested == "" {
		repo.DeployTargetID, repo.DeployTarget = nil, ""
		return 0, "", ""
	}

	memberIDs := change.MemberIDs

	if !change.ReplaceMembers {
		members, err := h.db.ListGroupMembers(ctx, repo.ID)
		if err != nil {
			h.log.Errorw("update repository: list members for deploy target", "error", err)
			return http.StatusInternalServerError, "internal_error", "database error"
		}

		memberIDs = make([]string, len(members))
		for i, m := range members {
			memberIDs[i] = m.MemberRepoID
		}
	}

	targetID, status, code, msg := h.resolveDeployTarget(ctx, repo.Format, *requested, memberIDs)
	if status != 0 {
		return status, code, msg
	}

	change.DeployTargetID = &targetID
	repo.DeployTargetID, repo.DeployTarget = &targetID, *requested

	return 0, "", ""
}

func encryptUpstreamPassword(plain string) (string, error) {
	if err := crypto.CheckPlaintext(plain); err != nil {
		return "", validationError("upstream_password must be the plaintext password")
	}

	enc, err := crypto.Encrypt(plain)
	if err != nil {
		return "", fmt.Errorf("encrypt upstream password: %w", err)
	}

	return enc, nil
}

// protectUpstreamPassword encrypts plain for storage. On failure it writes the
// 400 (not a plaintext password) or 500 (logged under op) answer and returns
// false.
func (h *RepositoriesHandler) protectUpstreamPassword(w http.ResponseWriter, op, plain string) (string, bool) {
	enc, err := encryptUpstreamPassword(plain)
	if err == nil {
		return enc, true
	}

	if ve, ok := errors.AsType[validationError](err); ok {
		writeError(w, http.StatusBadRequest, "validation_failed", ve.Error())
		return "", false
	}

	h.log.Errorw(op+": encrypt upstream password", "error", err)
	writeError(w, http.StatusInternalServerError, "internal_error", "failed to protect upstream credentials")

	return "", false
}

// createRepositoryBody is the body of POST /api/v1/repositories and of
// POST /api/v1/projects/{project}/repositories.
type createRepositoryBody struct {
	Name        string `json:"name"`
	Format      string `json:"format"`
	Description string `json:"description"`
	Public      bool   `json:"public"`
	RepoType    string `json:"repo_type"`
	UpstreamURL string `json:"upstream_url"`
	// UpstreamURLs (raw proxy only) replaces UpstreamURL with several upstream
	// origins; the first path segment of a request is the host of one of them.
	UpstreamURLs            []string `json:"upstream_urls"`
	UpstreamUsername        string   `json:"upstream_username"`
	UpstreamPassword        string   `json:"upstream_password"`
	CacheTTLSeconds         int      `json:"cache_ttl_seconds"`
	NegativeCacheTTLSeconds int      `json:"negative_cache_ttl_seconds"`
	MaxStaleSeconds         *int     `json:"max_stale_seconds"`
	MinAgeHours             *int     `json:"min_age_hours"`
	CurationMode            *string  `json:"curation_mode"`
	MemberRepos             []string `json:"member_repos"`
	// DeployTarget (groups only) names the hosted member a write sent to the
	// group is served by; it must be one of MemberRepos.
	DeployTarget string `json:"deploy_target"`
	// PresignDownloads overrides storage.presignDownloads (null/absent inherits).
	PresignDownloads *bool `json:"presign_downloads"`
	// Project is the owning project's name; empty means the built-in system
	// project. The project route takes it from the URL and ignores the field.
	Project string `json:"project"`
	// TrashRetentionDays: null/absent = server default, 0 = no trash.
	TrashRetentionDays *int `json:"trash_retention_days"`
	ImmutableReleases  bool `json:"immutable_releases"`
	// MergeProxyVersions (groups only, administrators only) turns the
	// hosted-members-win rule off: versions of every member are merged.
	MergeProxyVersions bool `json:"merge_proxy_versions"`
	// LoginChallenge (groups only) answers an anonymous 404 with 401 when a
	// member is not readable anonymously.
	LoginChallenge bool `json:"login_challenge"`
	// SignPackages (hosted rpm only) signs uploads with the active GPG key.
	SignPackages bool `json:"sign_packages"`
	// HonourQuayExpiry (hosted docker only) deletes images carrying quay.expires-after.
	HonourQuayExpiry bool `json:"honour_quay_expiry"`
	// AllowFullUnpublish (hosted npm only) lifts the 72-hour unpublish limit.
	AllowFullUnpublish bool `json:"allow_full_unpublish"`
	// RetainCachedFiles (raw proxy only) keeps every cached file for good.
	RetainCachedFiles bool `json:"retain_cached_files"`
	// CacheMaxAgeDays and CacheMaxIdleDays (proxy only) delete cached files;
	// null or absent is off.
	CacheMaxAgeDays  *int `json:"cache_max_age_days"`
	CacheMaxIdleDays *int `json:"cache_max_idle_days"`
	// SkipMetadataOnlyFindings (proxy only) records no vulnerability finding for a
	// package version whose cache holds only metadata files.
	SkipMetadataOnlyFindings bool `json:"skip_metadata_only_findings"`
	// NPMAuditUpstream (npm proxy only) forwards "npm audit" to the upstream
	// registry while the OSV mirror has no npm data.
	NPMAuditUpstream bool `json:"npm_audit_upstream"`
	// UpstreamKeyURLs (deb proxy only) is where the upstream publishes its
	// OpenPGP signing keys; the proxy serves them together as public.key.
	UpstreamKeyURLs []string `json:"upstream_key_urls"`
	// UpstreamProxyMode (proxy only, administrators only) is how upstream
	// requests reach the network: inherit (default), direct, proxy or custom.
	// The URL, username and password name the custom forward proxy.
	UpstreamProxyMode     string `json:"upstream_proxy_mode"`
	UpstreamProxyURL      string `json:"upstream_proxy_url"`
	UpstreamProxyUsername string `json:"upstream_proxy_username"`
	UpstreamProxyPassword string `json:"upstream_proxy_password"`
	// Federated (hosted repositories of a federation-capable format) starts the
	// repository's change log so it can replicate with peer instances.
	Federated bool `json:"federated"`
}

// handleCreate is the admin-only POST /api/v1/repositories.
func (h *RepositoriesHandler) handleCreate(w http.ResponseWriter, r *http.Request) {
	p := currentPrincipal(r)

	isAdmin, err := principalIsAdmin(r.Context(), p, h.evaluator)
	if err != nil || !isAdmin {
		writeError(w, http.StatusForbidden, "forbidden", "admin access required")
		return
	}

	var body createRepositoryBody
	if err := decodeJSON(r, &body); err != nil {
		writeBadJSON(w, err)
		return
	}

	var project *models.Project

	if body.Project != "" {
		if project = h.resolveProject(r.Context(), w, body.Project); project == nil {
			return
		}
	}

	h.createRepository(w, r, &body, project, nil)
}

// createRepository validates body and creates the repository in project (nil =
// the built-in system project). It is shared by the admin route and the project
// route. A non-nil actor applies the project's self-service policy (formats,
// types, name prefix, public, repository cap, readable group members) as that
// non-admin caller; the admin route passes nil.
//
// checkFederated validates the federated flag of a create request: only an
// administrator (not a delegated project member) may start a federated
// repository, it must be hosted and of a capable format, and federation must be
// on for the server. It returns the message and status of the refusal.
func (h *RepositoriesHandler) checkFederated(body *createRepositoryBody, repoType string, actor *auth.Principal) (string, int) {
	switch {
	case !body.Federated:
		return "", 0
	case actor != nil:
		return "only an administrator can create a federated repository", http.StatusForbidden
	case repoType != repotype.Hosted || !repotype.FederationSupported(body.Format):
		return "federated is only valid for hosted repositories of a format with federation support: " +
			repotype.FederationFormats(), http.StatusBadRequest
	case h.fed == nil:
		return "federation is turned off on this server (federation.enabled / OPENARTIFACT_FEDERATION_ENABLED)", http.StatusBadRequest
	}

	return "", 0
}

//nolint:gocyclo,cyclop // validation-heavy request handler
func (h *RepositoriesHandler) createRepository(
	w http.ResponseWriter,
	r *http.Request,
	bodyPtr *createRepositoryBody,
	project *models.Project,
	actor *auth.Principal,
) {
	body := *bodyPtr

	if err := validateTrashRetention(body.TrashRetentionDays); err != nil {
		writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
		return
	}

	if !repoNameRe().MatchString(body.Name) {
		writeError(
			w, http.StatusBadRequest, "validation_failed",
			"name must be 1-100 characters: letters, digits, dot, hyphen or underscore, starting with a letter or digit",
		)
		return
	}

	if repotype.ReservedName(body.Name) {
		writeError(w, http.StatusBadRequest, "validation_failed", "name is reserved; choose a different repository name")
		return
	}

	if !repotype.Valid(body.Format) {
		writeError(w, http.StatusBadRequest, "validation_failed", "format must be one of: "+validFormatList())
		return
	}

	repoType := body.RepoType
	if repoType == "" {
		repoType = "hosted"
	}

	if repoType != "hosted" && repoType != "proxy" && repoType != "group" {
		writeError(w, http.StatusBadRequest, "validation_failed", "repo_type must be one of: hosted, proxy, group")
		return
	}

	if msg := unsupportedRepoTypeMessage(repoType, body.Format); msg != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", msg)
		return
	}

	if body.MergeProxyVersions && repoType != "group" {
		writeError(w, http.StatusBadRequest, "validation_failed", "merge_proxy_versions is only valid for group repositories")
		return
	}

	if body.LoginChallenge && repoType != repotype.Group {
		writeError(w, http.StatusBadRequest, "validation_failed", errLoginChallengeGroup)
		return
	}

	if body.SignPackages && (repoType != "hosted" || !repotype.PackageSigning(body.Format)) {
		writeError(w, http.StatusBadRequest, "validation_failed", errSignPackagesRPMOnly)
		return
	}

	if body.AllowFullUnpublish && !allowsFullUnpublish(repoType, body.Format) {
		writeError(w, http.StatusBadRequest, "validation_failed", errAllowFullUnpublishNPM)
		return
	}

	if msg := honourQuayExpiryError(body.HonourQuayExpiry, repoType, body.Format, body.ImmutableReleases); msg != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", msg)
		return
	}

	if body.RetainCachedFiles && !retainsCachedFiles(repoType, body.Format) {
		writeError(w, http.StatusBadRequest, "validation_failed", errRetainCachedFilesRaw)
		return
	}

	if msg := cacheRetentionError(repoType, body.RetainCachedFiles, body.CacheMaxAgeDays, body.CacheMaxIdleDays); msg != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", msg)
		return
	}

	if body.SkipMetadataOnlyFindings && repoType != repotype.Proxy {
		writeError(w, http.StatusBadRequest, "validation_failed", errSkipMetadataOnlyProxy)
		return
	}

	if body.NPMAuditUpstream && !forwardsNPMAudit(repoType, body.Format) {
		writeError(w, http.StatusBadRequest, "validation_failed", errNPMAuditUpstreamProxy)
		return
	}

	if len(body.UpstreamKeyURLs) > 0 && !servesUpstreamKey(repoType, body.Format) {
		writeError(w, http.StatusBadRequest, "validation_failed", errUpstreamKeyURLsDeb)
		return
	}

	proxyIn := upstreamProxyInput{
		mode: nonEmptyString(body.UpstreamProxyMode), url: nonEmptyString(body.UpstreamProxyURL),
		username: nonEmptyString(body.UpstreamProxyUsername), password: nonEmptyString(body.UpstreamProxyPassword),
	}

	if proxyIn.any() && repoType != repotype.Proxy {
		writeError(w, http.StatusBadRequest, "validation_failed", errUpstreamProxyType)
		return
	}

	if msg, status := h.checkFederated(&body, repoType, actor); status != 0 {
		writeError(w, status, "validation_failed", msg)
		return
	}

	if actor != nil {
		if body.MergeProxyVersions {
			writeError(w, http.StatusForbidden, "forbidden", errMergeProxyVersionsAdmin)
			return
		}

		if proxyIn.any() {
			writeError(w, http.StatusForbidden, "forbidden", errUpstreamProxyAdmin)
			return
		}

		if status, code, msg := checkProjectRepoPolicy(project, body.Name, body.Format, repoType, body.Public); status != 0 {
			writeError(w, status, code, msg)
			return
		}
	}

	repo := &models.Repository{
		Name:        body.Name,
		Format:      body.Format,
		Description: body.Description,
		Public:      body.Public,
		RepoType:    repoType,

		TrashRetentionDays:       body.TrashRetentionDays,
		ImmutableReleases:        body.ImmutableReleases,
		MergeProxyVersions:       body.MergeProxyVersions,
		LoginChallenge:           body.LoginChallenge,
		SignPackages:             body.SignPackages,
		HonourQuayExpiry:         body.HonourQuayExpiry,
		AllowFullUnpublish:       body.AllowFullUnpublish,
		RetainCachedFiles:        body.RetainCachedFiles,
		CacheMaxAgeDays:          body.CacheMaxAgeDays,
		CacheMaxIdleDays:         body.CacheMaxIdleDays,
		SkipMetadataOnlyFindings: body.SkipMetadataOnlyFindings,
		NPMAuditUpstream:         body.NPMAuditUpstream,
	}

	hasURLs := len(body.UpstreamURLs) > 0
	hasUpstream := body.UpstreamURL != "" || hasURLs || body.UpstreamUsername != "" || body.UpstreamPassword != ""

	switch repoType {
	case "proxy":
		if msg := upstreamURLsError(repoType, body.Format, body.UpstreamURLs); msg != "" {
			writeError(w, http.StatusBadRequest, "validation_failed", msg)
			return
		}

		if hasURLs && body.UpstreamURL != "" {
			writeError(w, http.StatusBadRequest, "validation_failed", errUpstreamURLsBoth)
			return
		}

		if hasURLs && (body.UpstreamUsername != "" || body.UpstreamPassword != "") {
			writeError(w, http.StatusBadRequest, "validation_failed", errUpstreamURLsCreds)
			return
		}

		if body.UpstreamURL == "" {
			body.UpstreamURL = repotype.DefaultUpstreamURL(body.Format)
		}

		if body.UpstreamURL == "" && !hasURLs {
			writeError(w, http.StatusBadRequest, "validation_failed", "upstream_url is required for proxy repositories")
			return
		}

		if !h.applyUpstreamProxy(w, repo, proxyIn, "create repository") {
			return
		}

		if !hasURLs {
			if err := h.validateUpstreamURL(r.Context(), body.UpstreamURL, repo.UpstreamProxyMode); err != nil {
				writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
				return
			}
		}

		if err := h.validateUpstreamKeyURLs(r.Context(), body.UpstreamKeyURLs, repo.UpstreamProxyMode); err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
			return
		}

		repo.UpstreamKeyURLs = body.UpstreamKeyURLs

		ttl, err := normalizeTTL("cache_ttl_seconds", body.CacheTTLSeconds, defaultCacheTTLSeconds, maxCacheTTLSeconds)
		if err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
			return
		}

		negTTL, err := normalizeTTL(
			"negative_cache_ttl_seconds",
			body.NegativeCacheTTLSeconds,
			defaultNegativeCacheTTLSeconds,
			maxNegativeCacheTTLSeconds,
		)
		if err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
			return
		}

		maxStale, err := normalizeMaxStale(body.MaxStaleSeconds)
		if err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
			return
		}

		minAge, err := normalizeMinAge(body.MinAgeHours)
		if err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
			return
		}

		curationMode, err := normalizeCurationMode(body.Format, body.CurationMode)
		if err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
			return
		}

		encPassword, ok := h.protectUpstreamPassword(w, "create repository", body.UpstreamPassword)
		if !ok {
			return
		}

		repo.UpstreamURL = normalizeUpstreamURL(body.Format, body.UpstreamURL)
		repo.UpstreamURLs = sortedUpstreamURLs(body.UpstreamURLs)
		repo.UpstreamUsername = body.UpstreamUsername
		repo.UpstreamPasswordEnc = encPassword

		if upstreamCredsOverPlainHTTP(repo) {
			writeError(w, http.StatusBadRequest, "validation_failed", errUpstreamCredsPlainHTTP)
			return
		}

		repo.CacheTTLSeconds = ttl
		repo.NegativeCacheTTLSeconds = negTTL
		repo.MaxStaleSeconds = maxStale
		repo.MinAgeHours = minAge
		repo.CurationMode = curationMode
	default:
		if hasUpstream || body.MinAgeHours != nil || body.CurationMode != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", "upstream_* fields are only valid for proxy repositories")
			return
		}

		repo.CacheTTLSeconds = defaultCacheTTLSeconds
		repo.NegativeCacheTTLSeconds = defaultNegativeCacheTTLSeconds
		repo.MaxStaleSeconds = defaultMaxStaleSeconds
	}

	var memberIDs []string

	switch {
	case repoType == "group":
		ids, status, code, msg := h.resolveGroupMembers(r.Context(), actor, body.Name, body.Format, body.MemberRepos)
		if status != 0 {
			writeError(w, status, code, msg)
			return
		}

		memberIDs = ids

		if body.DeployTarget != "" {
			targetID, status, code, msg := h.resolveDeployTarget(r.Context(), body.Format, body.DeployTarget, memberIDs)
			if status != 0 {
				writeError(w, status, code, msg)
				return
			}

			repo.DeployTargetID, repo.DeployTarget = &targetID, body.DeployTarget
		}
	case len(body.MemberRepos) > 0:
		writeError(w, http.StatusBadRequest, "validation_failed", "member_repos is only valid for group repositories")
		return
	case body.DeployTarget != "":
		writeError(w, http.StatusBadRequest, "validation_failed", "deploy_target is only valid for group repositories")
		return
	}

	projectID := models.SystemProjectID
	if project != nil {
		projectID = project.ID
	}

	now := time.Now()
	repo.ProjectID = &projectID
	repo.PresignDownloads = body.PresignDownloads
	repo.CreatedAt = now
	repo.UpdatedAt = now

	var err error
	if actor != nil && project != nil && project.MaxRepositories > 0 {
		err = h.db.CreateProjectRepository(r.Context(), repo, memberIDs, project.MaxRepositories)
	} else {
		err = h.db.CreateRepositoryWithMembers(r.Context(), repo, memberIDs)
	}

	if err != nil {
		if errors.Is(err, database.ErrProjectRepoLimit) {
			writeError(w, http.StatusConflict, "project_repository_limit", "the project has reached its repository limit")
			return
		}

		if database.IsUniqueViolation(err) {
			h.writeNameConflict(r.Context(), w, repo.Name)
			return
		}

		h.log.Errorw("create repository: db error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if body.Federated {
		if err := h.fed.Enable(r.Context(), repo.ID, repo.Format); err != nil {
			h.log.Errorw("create repository: enable federation", "repository", repo.Name, "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error",
				"the repository was created but federation could not be enabled; enable it from the repository's federation settings")

			return
		}

		repo.Federated = true
	}

	h.metadataChanged(repo)

	webhook.Emit(r.Context(), h.publisher, repo.ID, webhook.EventRepoCreated,
		webhook.RepositoryPayload(webhook.EventRepoCreated, repo.Name, repo.Format, repo.RepoType))

	auditRepository(r, repo, audit.ActionRepositoryCreated, "repository", repo.ID, "created "+repo.RepoType+" "+repo.Format+" repository")

	if project != nil {
		h.emitProjectRepoEvent(
			r,
			audit.ActionProjectRepositoryCreated,
			project.ID,
			&repo.ID,
			"repository "+repo.Name+" created in project "+project.Name,
		)
	}

	h.writeRepositoryResponse(r.Context(), w, currentPrincipal(r), http.StatusCreated, repo)
}

// updateRepositoryBody is the body of PATCH /api/v1/repository/{name}. A
// pointer field left absent leaves the setting unchanged; MemberRepos is a
// pointer so that an explicit empty list ([]) clears the group while an
// absent/null field leaves it unchanged.
type updateRepositoryBody struct {
	Description *string `json:"description"`
	Public      *bool   `json:"public"`
	UpstreamURL *string `json:"upstream_url"`
	// UpstreamURLs replaces UpstreamURL, and the other way round.
	UpstreamURLs            *[]string `json:"upstream_urls"`
	UpstreamUsername        *string   `json:"upstream_username"`
	UpstreamPassword        *string   `json:"upstream_password"`
	CacheTTLSeconds         *int      `json:"cache_ttl_seconds"`
	NegativeCacheTTLSeconds *int      `json:"negative_cache_ttl_seconds"`
	MaxStaleSeconds         *int      `json:"max_stale_seconds"`
	MinAgeHours             *int      `json:"min_age_hours"`
	CurationMode            *string   `json:"curation_mode"`
	Blocked                 *bool     `json:"blocked"`
	MemberRepos             *[]string `json:"member_repos"`
	// DeployTarget (groups only): absent leaves the deploy target unchanged,
	// "" clears it, a name sets it (a hosted member of the group).
	DeployTarget *string `json:"deploy_target"`
	// PresignDownloads is tri-state: absent leaves the override unchanged,
	// null clears it (inherit storage.presignDownloads), true/false set it.
	PresignDownloads json.RawMessage `json:"presign_downloads"`
	// Project moves the repository to the named project.
	Project *string `json:"project"`
	// TrashRetentionDays: absent leaves it unchanged, null resets it to
	// the server default, a number sets it (0 = no trash).
	TrashRetentionDays nullableInt `json:"trash_retention_days"`
	ImmutableReleases  *bool       `json:"immutable_releases"`
	// MergeProxyVersions: groups only, administrators only.
	MergeProxyVersions *bool `json:"merge_proxy_versions"`
	// LoginChallenge: groups only.
	LoginChallenge   *bool `json:"login_challenge"`
	SignPackages     *bool `json:"sign_packages"`
	HonourQuayExpiry *bool `json:"honour_quay_expiry"`
	// AllowFullUnpublish: hosted npm only.
	AllowFullUnpublish *bool `json:"allow_full_unpublish"`
	// RetainCachedFiles (raw proxy only): cached files are never refetched,
	// dropped or evicted.
	RetainCachedFiles *bool `json:"retain_cached_files"`
	// CacheMaxAgeDays and CacheMaxIdleDays (proxy only): absent leaves the
	// setting unchanged, null switches it off.
	CacheMaxAgeDays  nullableInt `json:"cache_max_age_days"`
	CacheMaxIdleDays nullableInt `json:"cache_max_idle_days"`
	// SkipMetadataOnlyFindings (proxy only): no finding for a version cached as
	// metadata only.
	SkipMetadataOnlyFindings *bool `json:"skip_metadata_only_findings"`
	// NPMAuditUpstream: npm proxy only.
	NPMAuditUpstream *bool `json:"npm_audit_upstream"`
	// UpstreamKeyURLs: deb proxy only; an empty list clears it.
	UpstreamKeyURLs *[]string `json:"upstream_key_urls"`
	// UpstreamProxyMode, UpstreamProxyURL, UpstreamProxyUsername and
	// UpstreamProxyPassword (proxy only, administrators only): see
	// createRepositoryBody.
	UpstreamProxyMode     *string `json:"upstream_proxy_mode"`
	UpstreamProxyURL      *string `json:"upstream_proxy_url"`
	UpstreamProxyUsername *string `json:"upstream_proxy_username"`
	UpstreamProxyPassword *string `json:"upstream_proxy_password"`
}

func (b *updateRepositoryBody) upstreamProxy() upstreamProxyInput {
	return upstreamProxyInput{
		mode:     b.UpstreamProxyMode,
		url:      b.UpstreamProxyURL,
		username: b.UpstreamProxyUsername,
		password: b.UpstreamProxyPassword,
	}
}

// changedFields names the settings the request sets, in a fixed order, for the
// repository's audit event. It never carries a value (the upstream password is
// one of the fields).
func (b *updateRepositoryBody) changedFields() []string {
	var out []string

	for _, f := range []struct {
		name string
		set  bool
	}{
		{"description", b.Description != nil},
		{"public", b.Public != nil},
		{"blocked", b.Blocked != nil},
		{"project", b.Project != nil},
		{"upstream URL", b.UpstreamURL != nil},
		{"upstream URLs", b.UpstreamURLs != nil},
		{"upstream username", b.UpstreamUsername != nil},
		{"upstream password", b.UpstreamPassword != nil},
		{"upstream proxy mode", b.UpstreamProxyMode != nil},
		{"upstream proxy URL", b.UpstreamProxyURL != nil},
		{"upstream proxy username", b.UpstreamProxyUsername != nil},
		{"upstream proxy password", b.UpstreamProxyPassword != nil},
		{"cache TTL", b.CacheTTLSeconds != nil},
		{"negative cache TTL", b.NegativeCacheTTLSeconds != nil},
		{"max stale", b.MaxStaleSeconds != nil},
		{"minimum age", b.MinAgeHours != nil},
		{"group members", b.MemberRepos != nil},
		{"deploy target", b.DeployTarget != nil},
		{"presigned downloads", b.PresignDownloads != nil},
		{"trash retention", b.TrashRetentionDays.Set},
		{"immutable releases", b.ImmutableReleases != nil},
		{"merged proxy versions", b.MergeProxyVersions != nil},
		{"login challenge", b.LoginChallenge != nil},
		{"package signing", b.SignPackages != nil},
		{"quay expiry", b.HonourQuayExpiry != nil},
		{"full unpublish", b.AllowFullUnpublish != nil},
		{"retain cached files", b.RetainCachedFiles != nil},
		{"cache max age", b.CacheMaxAgeDays.Set},
		{"cache max idle", b.CacheMaxIdleDays.Set},
		{"skip metadata-only findings", b.SkipMetadataOnlyFindings != nil},
		{"npm audit forwarding", b.NPMAuditUpstream != nil},
		{"upstream key URLs", b.UpstreamKeyURLs != nil},
	} {
		if f.set {
			out = append(out, f.name)
		}
	}

	return out
}

//nolint:gocyclo,cyclop // validation-heavy request handler
func (h *RepositoriesHandler) handleUpdate(w http.ResponseWriter, r *http.Request) {
	name := urlparams.Vars(r)["name"]
	ctx := r.Context()

	if !requireRepoAdmin(w, r, h.evaluator, name) {
		return
	}

	repo, err := h.db.GetRepositoryByName(ctx, name)
	if err != nil {
		h.log.Errorw("update repository: db error getting repo", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if repo == nil {
		writeError(w, http.StatusNotFound, "not_found", "repository not found")
		return
	}

	// A project maintainer is a delegated, not a global, administrator.
	actor, err := h.delegatedActor(ctx, currentPrincipal(r))
	if err != nil {
		h.log.Errorw("update repository: auth evaluation failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "auth evaluation failed")

		return
	}

	var body updateRepositoryBody

	if err := decodeJSON(r, &body); err != nil {
		writeBadJSON(w, err)
		return
	}

	// rematchFindings: the change decides which package versions have findings.
	rematchFindings := false

	if body.SignPackages != nil {
		if *body.SignPackages && (repo.RepoType != "hosted" || !repotype.PackageSigning(repo.Format)) {
			writeError(w, http.StatusBadRequest, "validation_failed", errSignPackagesRPMOnly)
			return
		}

		repo.SignPackages = *body.SignPackages
	}

	if actor != nil && body.MergeProxyVersions != nil {
		writeError(w, http.StatusForbidden, "forbidden", errMergeProxyVersionsAdmin)
		return
	}

	if actor != nil && body.upstreamProxy().any() {
		writeError(w, http.StatusForbidden, "forbidden", errUpstreamProxyAdmin)
		return
	}

	if body.MergeProxyVersions != nil {
		if repo.RepoType != "group" {
			writeError(w, http.StatusBadRequest, "validation_failed", "merge_proxy_versions is only valid for group repositories")
			return
		}

		repo.MergeProxyVersions = *body.MergeProxyVersions
	}

	if body.LoginChallenge != nil {
		if repo.RepoType != repotype.Group {
			writeError(w, http.StatusBadRequest, "validation_failed", errLoginChallengeGroup)
			return
		}

		repo.LoginChallenge = *body.LoginChallenge
	}

	if actor != nil {
		if msg := h.delegatedUpdateViolation(
			ctx,
			repo,
			body.Blocked != nil,
			body.PresignDownloads != nil,
			body.Project != nil,
			body.Public,
		); msg != "" {
			writeError(w, http.StatusForbidden, "forbidden", msg)
			return
		}
	}

	if body.TrashRetentionDays.Set {
		if err := validateTrashRetention(body.TrashRetentionDays.Value); err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
			return
		}

		repo.TrashRetentionDays = body.TrashRetentionDays.Value
	}

	if body.ImmutableReleases != nil {
		repo.ImmutableReleases = *body.ImmutableReleases
	}

	if body.AllowFullUnpublish != nil {
		if *body.AllowFullUnpublish && !allowsFullUnpublish(repo.RepoType, repo.Format) {
			writeError(w, http.StatusBadRequest, "validation_failed", errAllowFullUnpublishNPM)
			return
		}

		repo.AllowFullUnpublish = *body.AllowFullUnpublish
	}

	if body.HonourQuayExpiry != nil {
		repo.HonourQuayExpiry = *body.HonourQuayExpiry
	}

	if body.HonourQuayExpiry != nil || body.ImmutableReleases != nil {
		if msg := honourQuayExpiryError(repo.HonourQuayExpiry, repo.RepoType, repo.Format, repo.ImmutableReleases); msg != "" {
			writeError(w, http.StatusBadRequest, "validation_failed", msg)
			return
		}
	}

	if body.RetainCachedFiles != nil {
		if *body.RetainCachedFiles && !retainsCachedFiles(repo.RepoType, repo.Format) {
			writeError(w, http.StatusBadRequest, "validation_failed", errRetainCachedFilesRaw)
			return
		}

		repo.RetainCachedFiles = *body.RetainCachedFiles
	}

	if body.CacheMaxAgeDays.Set {
		repo.CacheMaxAgeDays = body.CacheMaxAgeDays.Value
	}

	if body.CacheMaxIdleDays.Set {
		repo.CacheMaxIdleDays = body.CacheMaxIdleDays.Value
	}

	// Checked on the resulting settings, so neither side of the conflict with
	// retain_cached_files can be switched on over the other.
	if msg := cacheRetentionError(repo.RepoType, repo.RetainCachedFiles, repo.CacheMaxAgeDays, repo.CacheMaxIdleDays); msg != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", msg)
		return
	}

	if body.SkipMetadataOnlyFindings != nil {
		if *body.SkipMetadataOnlyFindings && repo.RepoType != repotype.Proxy {
			writeError(w, http.StatusBadRequest, "validation_failed", errSkipMetadataOnlyProxy)
			return
		}

		rematchFindings = *body.SkipMetadataOnlyFindings != repo.SkipMetadataOnlyFindings
		repo.SkipMetadataOnlyFindings = *body.SkipMetadataOnlyFindings
	}

	if body.NPMAuditUpstream != nil {
		if *body.NPMAuditUpstream && !forwardsNPMAudit(repo.RepoType, repo.Format) {
			writeError(w, http.StatusBadRequest, "validation_failed", errNPMAuditUpstreamProxy)
			return
		}

		repo.NPMAuditUpstream = *body.NPMAuditUpstream
	}

	touchesUpstream := body.UpstreamURL != nil || body.UpstreamURLs != nil ||
		body.UpstreamUsername != nil || body.UpstreamPassword != nil ||
		body.CacheTTLSeconds != nil || body.NegativeCacheTTLSeconds != nil || body.MaxStaleSeconds != nil ||
		body.MinAgeHours != nil || body.CurationMode != nil
	if body.upstreamProxy().any() && repo.RepoType != repotype.Proxy {
		writeError(w, http.StatusBadRequest, "validation_failed", errUpstreamProxyType)
		return
	}

	if touchesUpstream && repo.RepoType != "proxy" {
		writeError(w, http.StatusBadRequest, "validation_failed", "upstream and cache fields are only valid for proxy repositories")
		return
	}

	if body.MemberRepos != nil && repo.RepoType != "group" {
		writeError(w, http.StatusBadRequest, "validation_failed", "member_repos is only valid for group repositories")
		return
	}

	if body.Description != nil {
		repo.Description = *body.Description
	}

	if body.Public != nil {
		repo.Public = *body.Public
	}

	if msg := applyUpstreamURLs(repo, &body); msg != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", msg)
		return
	}

	proxyModeBefore := repo.UpstreamProxyMode

	if in := body.upstreamProxy(); in.any() && !h.applyUpstreamProxy(w, repo, in, "update repository") {
		return
	}

	if body.UpstreamKeyURLs != nil && !h.applyUpstreamKeyURLs(ctx, w, repo, *body.UpstreamKeyURLs) {
		return
	}

	// The stored upstream URL is re-checked as the new mode routes it.
	if body.UpstreamURL == nil && repo.UpstreamURL != "" && repo.UpstreamProxyMode != proxyModeBefore {
		if err := h.validateUpstreamURL(ctx, repo.UpstreamURL, repo.UpstreamProxyMode); err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
			return
		}
	}

	credsRetarget := len(repo.UpstreamURLs) > 0

	if body.UpstreamURL != nil {
		if *body.UpstreamURL == "" {
			writeError(w, http.StatusBadRequest, "validation_failed", "upstream_url cannot be empty for a proxy repository")
			return
		}

		if err := h.validateUpstreamURL(r.Context(), *body.UpstreamURL, repo.UpstreamProxyMode); err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
			return
		}

		if !sameUpstreamOrigin(repo.UpstreamURL, *body.UpstreamURL) {
			credsRetarget = true
		}

		repo.UpstreamURL = normalizeUpstreamURL(repo.Format, *body.UpstreamURL)
	}

	if body.UpstreamUsername != nil {
		if repo.UpstreamUsername != *body.UpstreamUsername {
			credsRetarget = true
		}

		repo.UpstreamUsername = *body.UpstreamUsername
	}

	// The stored password was set for the previous origin/username; sending it
	// to a new origin (or as another user) would hand it to whoever may edit
	// the upstream settings. It is dropped unless the request re-enters it.
	if credsRetarget && body.UpstreamPassword == nil {
		repo.UpstreamPasswordEnc = ""
	}

	if body.UpstreamPassword != nil {
		enc, ok := h.protectUpstreamPassword(w, "update repository", *body.UpstreamPassword)
		if !ok {
			return
		}

		repo.UpstreamPasswordEnc = enc
	}

	if upstreamURLsWithCreds(repo) {
		writeError(w, http.StatusBadRequest, "validation_failed", errUpstreamURLsCreds)
		return
	}

	// Checked only when the request sends an upstream field, so a proxy saved
	// before this rule can still be edited otherwise (the proxy refuses to send
	// its credentials over plain http meanwhile).
	upstreamChanged := body.UpstreamURL != nil || body.UpstreamUsername != nil || body.UpstreamPassword != nil
	if upstreamChanged && upstreamCredsOverPlainHTTP(repo) {
		writeError(w, http.StatusBadRequest, "validation_failed", errUpstreamCredsPlainHTTP)
		return
	}

	if body.CacheTTLSeconds != nil {
		ttl, err := normalizeTTL("cache_ttl_seconds", *body.CacheTTLSeconds, defaultCacheTTLSeconds, maxCacheTTLSeconds)
		if err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
			return
		}

		repo.CacheTTLSeconds = ttl
	}

	if body.NegativeCacheTTLSeconds != nil {
		ttl, err := normalizeTTL(
			"negative_cache_ttl_seconds",
			*body.NegativeCacheTTLSeconds,
			defaultNegativeCacheTTLSeconds,
			maxNegativeCacheTTLSeconds,
		)
		if err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
			return
		}

		repo.NegativeCacheTTLSeconds = ttl
	}

	if body.MaxStaleSeconds != nil {
		maxStale, err := normalizeMaxStale(body.MaxStaleSeconds)
		if err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
			return
		}

		repo.MaxStaleSeconds = maxStale
	}

	if body.MinAgeHours != nil {
		minAge, err := normalizeMinAge(body.MinAgeHours)
		if err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
			return
		}

		repo.MinAgeHours = minAge
	}

	oldCurationMode := curationModeOf(repo)

	if body.CurationMode != nil {
		mode, err := normalizeCurationMode(repo.Format, body.CurationMode)
		if err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
			return
		}

		repo.CurationMode = mode
	}

	if body.Blocked != nil {
		repo.Blocked = *body.Blocked
	}

	if body.PresignDownloads != nil {
		var override *bool
		if err := json.Unmarshal(body.PresignDownloads, &override); err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", "presign_downloads must be true, false or null")
			return
		}

		repo.PresignDownloads = override
	}

	// Everything is validated before the first write; the project move, the
	// settings and the member list are then written in one transaction.
	change := database.RepositorySettingsChange{
		RematchFindings:         rematchFindings,
		WriteUpstreamProxy:      body.upstreamProxy().any(),
		WriteAllowFullUnpublish: body.AllowFullUnpublish != nil,
		WriteLoginChallenge:     body.LoginChallenge != nil,
	}

	if body.Project != nil {
		project := h.resolveProject(ctx, w, *body.Project)
		if project == nil {
			return
		}

		if repo.ProjectID == nil || *repo.ProjectID != project.ID {
			change.MoveToProjectID = project.ID
		}
	}

	if body.MemberRepos != nil {
		ids, status, code, msg := h.resolveGroupMembers(ctx, actor, repo.Name, repo.Format, *body.MemberRepos)
		if status != 0 {
			writeError(w, status, code, msg)
			return
		}

		change.ReplaceMembers, change.MemberIDs = true, ids
	}

	if status, code, msg := h.applyDeployTarget(ctx, repo, body.DeployTarget, &change); status != 0 {
		writeError(w, status, code, msg)
		return
	}

	err = h.db.UpdateRepositorySettings(ctx, repo, change)
	if err != nil {
		switch {
		case database.IsUniqueViolation(err):
			writeError(w, http.StatusConflict, "conflict", "a repository with this name already exists")
			return
		case errors.Is(err, database.ErrProjectQuotaExceeded):
			writeError(w, http.StatusConflict, "project_quota_exceeded",
				"the target project's storage quota cannot take this repository's usage")

			return
		case errors.Is(err, database.ErrRepositoryNotFound):
			writeError(w, http.StatusNotFound, "not_found", "repository not found")
			return
		}

		h.log.Errorw("update repository: db error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if change.MoveToProjectID != "" {
		repo.ProjectID = &change.MoveToProjectID
	}

	h.metadataChanged(repo)

	if newMode := curationModeOf(repo); newMode != oldCurationMode {
		auditRepository(r, repo, audit.ActionRepositoryUpdated, "repository", repo.ID,
			"curation mode of "+repo.Name+" changed from "+oldCurationMode+" to "+newMode)
	}

	if fields := body.changedFields(); len(fields) > 0 {
		auditRepository(r, repo, audit.ActionRepositoryUpdated, "repository", repo.ID, "settings changed: "+strings.Join(fields, ", "))
	}

	h.writeRepositoryResponse(ctx, w, currentPrincipal(r), http.StatusOK, repo)
}

// curationModeOf is the curation mode of repo, "off" for a repository that
// never set one.
func curationModeOf(repo *models.Repository) string {
	if repo.CurationMode == "" {
		return curation.ModeOff
	}

	return repo.CurationMode
}

func (h *RepositoriesHandler) handleDelete(w http.ResponseWriter, r *http.Request) {
	name := urlparams.Vars(r)["name"]
	ctx := r.Context()

	if !requireRepoAdmin(w, r, h.evaluator, name) {
		return
	}

	// Deleting a repository is the one irreversible-looking click: the caller
	// must type the name back (query parameter or JSON body).
	if deleteConfirmation(r) != name {
		writeError(w, http.StatusBadRequest, "confirmation_required",
			"repository deletion must be confirmed: pass confirm="+name+" (query parameter or JSON body)")

		return
	}

	repo, err := h.db.GetRepositoryByName(ctx, name)
	if err != nil {
		h.log.Errorw("delete repository: db error getting repo", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if repo == nil {
		writeError(w, http.StatusNotFound, "not_found", "repository not found")
		return
	}

	// A hard delete cascades the membership rows away: note the groups first.
	groups := h.metadataGroupsOf(ctx, repo)

	soft, err := h.softDeleteRepository(ctx, repo)
	if err != nil {
		if errors.Is(err, database.ErrTrashNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "repository not found")
			return
		}

		h.log.Errorw("delete repository: move to trash", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if !soft && !h.hardDeleteRepository(ctx, w, repo) {
		return
	}

	for _, id := range groups {
		h.groupMeta.NotifyStale(id)
	}

	webhook.Emit(ctx, h.publisher, repo.ID, webhook.EventRepoDeleted,
		webhook.RepositoryPayload(webhook.EventRepoDeleted, repo.Name, repo.Format, repo.RepoType))

	auditRepositoryDeleted(r, repo, soft)

	if repo.ProjectID != nil && *repo.ProjectID != models.SystemProjectID {
		h.emitProjectRepoEvent(r, audit.ActionProjectRepositoryDeleted, *repo.ProjectID, nil, "repository "+repo.Name+" deleted")
	}

	if !soft {
		// The delete cascaded the repository's package rows away; reclaim the
		// blobs only it referenced. A trashed repository keeps its contents
		// (and blobs) until it is purged.
		h.collectOrphansAsync()
	}

	writeNoContent(w)
}

// auditRepositoryDeleted records the delete with the repository's name, which
// the entry keeps after the repository is purged. A permanently deleted
// repository is named only: its row is gone, so the entry cannot refer to it.
func auditRepositoryDeleted(r *http.Request, repo *models.Repository, soft bool) {
	e := adminAuditEvent{
		action: audit.ActionRepositoryDeleted, resourceType: "repository", resourceID: repo.ID,
		details: "repository " + repo.Name + " deleted permanently", subject: repo.Name,
	}

	if soft {
		e.repositoryID = repo.ID
		e.details = "repository " + repo.Name + " moved to trash"
	}

	logAdminAudit(r, e)
}

// deleteConfirmation returns the confirmation of a repository delete: the
// `confirm` query parameter, else the `confirm` field of a JSON body.
func deleteConfirmation(r *http.Request) string {
	if c := r.URL.Query().Get("confirm"); c != "" {
		return c
	}

	if r.Body == nil || r.Body == http.NoBody {
		return ""
	}

	var body struct {
		Confirm string `json:"confirm"`
	}

	if err := decodeJSON(r, &body); err != nil {
		return ""
	}

	return body.Confirm
}

// metadataGroupsOf returns the apk/deb/rpm groups whose merged metadata lists repo.
func (h *RepositoriesHandler) metadataGroupsOf(ctx context.Context, repo *models.Repository) []string {
	if h.groupMeta == nil || repo.RepoType == repotype.Group || !repotype.GeneratedGroupMetadata(repo.Format) {
		return nil
	}

	ids, err := h.db.ListMetadataGroupsOfMember(ctx, repo.ID)
	if err != nil {
		h.log.Warnw("delete repository: listing groups of member failed", "repository", repo.Name, "error", err)
		return nil
	}

	return ids
}

// softDeleteRepository moves the repository to the trash when its retention
// allows it. false means the caller must hard-delete: retention 0, or a
// database without trash support.
func (h *RepositoriesHandler) softDeleteRepository(ctx context.Context, repo *models.Repository) (bool, error) {
	store, ok := h.db.(database.TrashOps)
	if !ok {
		return false, nil
	}

	soft, err := store.TrashRepository(ctx, repo.ID, trash.Actor(ctx))
	if err != nil {
		return false, fmt.Errorf("trash repository: %w", err)
	}

	return soft, nil
}

// hardDeleteRepository permanently deletes the repository (cascading its
// contents). It writes the error response and returns false on failure.
func (h *RepositoriesHandler) hardDeleteRepository(ctx context.Context, w http.ResponseWriter, repo *models.Repository) bool {
	// The generated-metadata blobs are only reachable through the rows the
	// cascade is about to remove, so note them first.
	var metadataBlobs []models.MetadataBlobRef

	if metas, err := h.db.GetRepoMetadataByRepo(ctx, repo.ID); err != nil {
		h.log.Warnw("delete repository: listing metadata blobs failed; they will leak", "repository", repo.Name, "error", err)
	} else {
		for _, m := range metas {
			metadataBlobs = append(metadataBlobs, models.MetadataBlobRef{SHA256: m.BlobSHA256, Size: m.BlobSize})
		}
	}

	if err := h.db.DeleteRepository(ctx, repo.ID); err != nil {
		if database.IsForeignKeyViolation(err) {
			writeError(w, http.StatusConflict, "conflict", "repository is still referenced (for example by a release bundle or promotion)")
			return false
		}

		h.log.Errorw("delete repository: db error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return false
	}

	reclaimMetadataBlobs(context.WithoutCancel(ctx), h.db, h.blobStore, h.log, repo.Name, metadataBlobs)

	return true
}

// reclaimMetadataBlobsStore is the part of the database reclaimMetadataBlobs needs.
type reclaimMetadataBlobsStore interface {
	BlobReferenceCount(ctx context.Context, sha256 string) (int, error)
	GetDB() *sql.DB
}

// reclaimMetadataBlobs frees generated-metadata blobs (no blobs row, so the
// orphan collector cannot find them) of a repository that was just deleted.
// Best effort: a failure only leaves unreferenced space behind.
func reclaimMetadataBlobs(
	ctx context.Context,
	db reclaimMetadataBlobsStore,
	store storage.BlobStore,
	log *logger.Logger,
	repo string,
	blobs []models.MetadataBlobRef,
) {
	if store == nil {
		return
	}

	sorted := slices.SortedFunc(slices.Values(blobs), func(a, b models.MetadataBlobRef) int { return strings.Compare(a.SHA256, b.SHA256) })

	for _, ref := range slices.CompactFunc(sorted, func(a, b models.MetadataBlobRef) bool { return a.SHA256 == b.SHA256 }) {
		if err := storage.ReclaimMetadataBlob(ctx, db, store, ref.SHA256, ref.Size); err != nil {
			log.Warnw("delete repository: reclaiming metadata blob failed", "repository", repo, "sha256", ref.SHA256, "error", err)
		}
	}
}

// trashedNameLookup is implemented by *database.PostgresDB; fakes need not.
type trashedNameLookup interface {
	TrashedRepositoryByName(ctx context.Context, name string) (*models.TrashItem, error)
}

// writeNameConflict answers a unique violation on a repository name: 409, with
// a clearer message when the name is held by a repository in the trash.
func (h *RepositoriesHandler) writeNameConflict(ctx context.Context, w http.ResponseWriter, name string) {
	if lookup, ok := h.db.(trashedNameLookup); ok {
		item, err := lookup.TrashedRepositoryByName(ctx, name)

		switch {
		case err == nil && item != nil:
			writeError(w, http.StatusConflict, "name_reserved",
				"the name is reserved by a repository in the trash until it is purged or restored")

			return
		case err != nil && !errors.Is(err, database.ErrTrashNotFound):
			h.log.Warnw("create repository: look up trashed repository", "error", err)
		}
	}

	writeError(w, http.StatusConflict, "conflict", "a repository with this name already exists")
}

// maxOrphanPasses bounds how many batches one repository delete reclaims; the
// cleanup worker's periodic pass picks up whatever is left.
const maxOrphanPasses = 100

// collectOrphansAsync reclaims blobs left unreferenced by a repository delete.
// It runs detached from the request (the client must not wait for storage
// deletes) and is best-effort: failures are logged and retried by the cleanup
// worker's periodic pass.
func (h *RepositoriesHandler) collectOrphansAsync() {
	collectOrphansAsync(h.tasks, h.db, h.blobStore, &h.orphanCursor, h.log)
}

// collectOrphansAsyncStore is the part of the database collectOrphansAsync needs.
type collectOrphansAsyncStore interface {
	BlobReferenceCount(ctx context.Context, sha256 string) (int, error)
}

// collectOrphansAsync starts the detached orphan-blob sweep on tasks (shared by
// repository delete and the trash purge). cur is the calling handler's own
// position in the blobs table: its sweeps continue where its previous one
// stopped and never move another caller's. A nil store is a no-op.
func collectOrphansAsync(
	tasks *bgtask.Runner,
	db collectOrphansAsyncStore,
	store storage.BlobStore,
	cur *storage.OrphanCursor,
	log *logger.Logger,
) {
	if store == nil {
		return
	}

	tasks.Go(func(ctx context.Context) {
		for range maxOrphanPasses {
			removed, err := storage.CollectOrphanBlobs(ctx, db, store, cur, storage.OrphanMinAge, storage.OrphanBatch)
			if err != nil {
				log.Warnw("orphan blob collection after repository delete failed", "removed", removed, "error", err)
				return
			}

			if removed < storage.OrphanBatch {
				return
			}
		}
	})
}

var errListFilterUnsupported = errors.New("package_name, q, sort and cursor are not supported by this store")

// listComponents lists a repository's packages with the filters and ordering
// of opts. The plain newest-first listing needs only the base store; any
// filter, other order or cursor needs a database.ComponentSearcher.
func (h *RepositoriesHandler) listComponents(
	ctx context.Context,
	repoID string,
	opts database.ComponentListOptions,
) ([]*models.Component, int, error) {
	plain := opts.Name == "" && opts.Query == "" && !opts.SortByName && opts.After == nil

	searcher, ok := h.db.(database.ComponentSearcher)
	if plain && (!ok || opts.TotalCap == 0) {
		return h.db.ListComponentsByRepo(ctx, repoID, opts.Format, opts.Page, opts.Limit)
	}

	if !ok {
		return nil, 0, errListFilterUnsupported
	}

	return searcher.SearchComponents(ctx, repoID, opts)
}

// handleDownloadPackage streams the blob of a package (by component ID) that
// belongs to the repository named in the URL.
//
//	GET /api/v1/repositories/{name}/packages/{id}/download
func (h *RepositoriesHandler) handleDownloadPackage(w http.ResponseWriter, r *http.Request) {
	vars := urlparams.Vars(r)
	ctx := r.Context()

	if h.blobStore == nil {
		writeError(w, http.StatusNotImplemented, "not_implemented", "package download is not available")
		return
	}

	repo, err := h.db.GetRepositoryByName(ctx, vars["name"])
	if err != nil {
		h.log.Errorw("download package: db error getting repo", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if repo == nil {
		writeError(w, http.StatusNotFound, "not_found", "repository not found")
		return
	}

	blob, err := h.db.GetRepoComponentBlob(ctx, repo.ID, vars["id"])
	if err != nil {
		h.log.Errorw("download package: db error getting component", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if blob == nil {
		writeError(w, http.StatusNotFound, "not_found", "package not found")
		return
	}

	if blob.SHA256 == "" {
		writeError(w, http.StatusNotFound, "not_found", "package has no downloadable file")
		return
	}

	p := currentPrincipal(r)
	if p == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}

	authPath := blob.Filename
	if repo.Format == "docker" && blob.Version != "" {
		// A tag: its name is repo[/image] and its filename the digest, while
		// permissions are evaluated on the path the registry uses. A cached
		// manifest of a proxy has no version, its filename already is that path.
		authPath = ocipath.Resource(blob.Name+"/manifests/"+blob.Version, blob.Name)
	}

	ok, err := h.evaluator.Evaluate(ctx, *p, repo.Name, authPath, "read")
	if err != nil || !ok {
		writeError(w, http.StatusForbidden, "forbidden", "access denied")
		return
	}

	if h.downloadRefused(w, r, repo, blob) {
		return
	}

	h.servePackageDownload(w, r, repo, blob)
}

func (h *RepositoriesHandler) servePackageDownload(
	w http.ResponseWriter,
	r *http.Request,
	repo *models.Repository,
	blob *models.ComponentBlob,
) {
	preflight := r.URL.Query().Get("preflight") == "true"

	reader, err := h.blobStore.Get(r.Context(), blob.SHA256)
	if err != nil {
		h.log.Errorw("download package: blob read failed", "package_id", blob.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to read package")

		return
	}

	defer func() { _ = reader.Close() }()

	// Count once the blob is opened, as native downloads do, excluding the UI's filename lookup.
	if !preflight && r.Method == http.MethodGet && tracksFileDownloads(repo, blob.Format) {
		h.db.CountFileDownload(blob.ID)
	}

	w.Header().Set("Content-Type", downloadContentType(blob.MediaType))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": downloadFilename(blob)}))

	// The browser checks access and gets the filename before starting the real
	// download. Even a small file can finish streaming before a client aborts.
	if preflight {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if blob.Size > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(blob.Size, 10))
	}

	if _, err := iocopy.Copy(w, reader); err != nil && !errors.Is(err, context.Canceled) {
		h.log.Errorw("download package: write failed", "package_id", blob.ID, "error", err)
	}
}

// Only expose totals where the native and generic download paths both count files.
func tracksFileDownloads(repo *models.Repository, format string) bool {
	return repo.RepoType == repotype.Hosted && repotype.Downloads(format) == repotype.DownloadsPerFile
}

// downloadContentType returns the blob's stored media type, or
// application/octet-stream when it is empty or not a valid media type.
func downloadContentType(mediaType string) string {
	if _, _, err := mime.ParseMediaType(mediaType); err != nil {
		return "application/octet-stream"
	}

	return mediaType
}

// downloadFilename derives the attachment name of a listed package: the
// listing's filename reduced to a safe basename. Docker tags download their
// manifest, named after its digest; conan references (name/version@user#rev)
// keep every part with the separators flattened.
func downloadFilename(blob *models.ComponentBlob) string {
	name := blob.Filename

	switch blob.Format {
	case "docker":
		name = strings.ReplaceAll(name, ":", "_") + ".json"
	case "conan":
		name = strings.NewReplacer("/", "_", "\\", "_").Replace(name)
	default:
		name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	}

	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}

		return r
	}, name)

	if !pathseg.Name(name) {
		return blob.ID
	}

	return name
}

// writeMemberList writes a group's members in resolution order with the
// member repository's name, format and type.
func (h *RepositoriesHandler) writeMemberList(w http.ResponseWriter, r *http.Request, members []*models.RepositoryGroupMember) {
	memberList := make([]map[string]any, 0, len(members))

	ids := make([]string, len(members))
	for i, member := range members {
		ids[i] = member.MemberRepoID
	}

	repos, err := h.db.GetRepositoriesByIDs(r.Context(), ids)
	if err != nil {
		h.log.Errorw("list members: db error getting member repos", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	for _, member := range members {
		repo := repos[member.MemberRepoID]
		if repo == nil {
			continue
		}

		memberList = append(memberList, map[string]any{
			"id":        member.MemberRepoID,
			"name":      repo.Name,
			"format":    repo.Format,
			"repo_type": repo.RepoType,
			"priority":  member.Priority,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{"members": memberList})
}

func (h *RepositoriesHandler) handleGetMembers(w http.ResponseWriter, r *http.Request) {
	name := urlparams.Vars(r)["name"]
	ctx := r.Context()

	repo, err := h.db.GetRepositoryByName(ctx, name)
	if err != nil {
		h.log.Errorw("get members: db error getting repo", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if repo == nil {
		writeError(w, http.StatusNotFound, "not_found", "repository not found")
		return
	}

	if repo.RepoType != "group" {
		writeError(w, http.StatusBadRequest, "bad_request", "repository is not a group")
		return
	}

	members, err := h.db.ListGroupMembers(ctx, repo.ID)
	if err != nil {
		h.log.Errorw("get members: db error listing members", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	h.writeMemberList(w, r, members)
}

func (h *RepositoriesHandler) handleUpdateMembers(w http.ResponseWriter, r *http.Request) {
	p := currentPrincipal(r)

	isAdmin, err := principalIsAdmin(r.Context(), p, h.evaluator)
	if err != nil || !isAdmin {
		writeError(w, http.StatusForbidden, "forbidden", "admin access required")
		return
	}

	name := urlparams.Vars(r)["name"]
	ctx := r.Context()

	repo, err := h.db.GetRepositoryByName(ctx, name)
	if err != nil {
		h.log.Errorw("update members: db error getting repo", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if repo == nil {
		writeError(w, http.StatusNotFound, "not_found", "repository not found")
		return
	}

	if repo.RepoType != "group" {
		writeError(w, http.StatusBadRequest, "bad_request", "repository is not a group")
		return
	}

	var body struct {
		MemberRepos []string `json:"member_repos"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeBadJSON(w, err)
		return
	}

	memberIDs, status, code, msg := h.resolveGroupMembers(ctx, nil, repo.Name, repo.Format, body.MemberRepos)
	if status != 0 {
		writeError(w, status, code, msg)
		return
	}

	if err := h.db.ReplaceGroupMembers(ctx, repo.ID, memberIDs); err != nil {
		h.log.Errorw("update members: replace group members", "group_id", repo.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	h.metadataChanged(repo)

	members, err := h.db.ListGroupMembers(ctx, repo.ID)
	if err != nil {
		h.log.Errorw("update members: db error listing members", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	h.writeMemberList(w, r, members)
}

// RepositoryToResponse converts a repository to its public API shape. It never
// includes upstream credentials; the MCP server reuses it.
func RepositoryToResponse(r *models.Repository) responses.RepositoryResponse {
	desc := r.Description // copy to allow taking address

	resp := responses.RepositoryResponse{
		ID:          r.ID,
		Name:        r.Name,
		Format:      r.Format,
		Description: &desc,
		Public:      r.Public,
		RepoType:    r.RepoType,
		CreatedAt:   formatTime(r.CreatedAt),
		UpdatedAt:   formatTime(r.UpdatedAt),

		PresignDownloads:         r.PresignDownloads,
		TrashRetentionDays:       r.TrashRetentionDays,
		ImmutableReleases:        r.ImmutableReleases,
		MergeProxyVersions:       r.MergeProxyVersions,
		LoginChallenge:           r.LoginChallenge,
		SignPackages:             r.SignPackages,
		HonourQuayExpiry:         r.HonourQuayExpiry,
		AllowFullUnpublish:       r.AllowFullUnpublish,
		RetainCachedFiles:        r.RetainCachedFiles,
		CacheMaxAgeDays:          r.CacheMaxAgeDays,
		CacheMaxIdleDays:         r.CacheMaxIdleDays,
		SkipMetadataOnlyFindings: r.SkipMetadataOnlyFindings,
		NPMAuditUpstream:         r.NPMAuditUpstream,
		Federated:                r.Federated,
		DeployTarget:             r.DeployTarget,
	}

	if r.RepoType == repotype.Proxy {
		ttl, negTTL, maxStale := r.CacheTTLSeconds, r.NegativeCacheTTLSeconds, r.MaxStaleSeconds
		resp.UpstreamURL = r.UpstreamURL
		resp.UpstreamURLs = r.UpstreamURLs
		resp.UpstreamUsername = r.UpstreamUsername
		resp.UpstreamKeyURLs = r.UpstreamKeyURLs
		resp.UpstreamPasswordSet = r.UpstreamPasswordEnc != ""
		resp.UpstreamProxyMode = r.UpstreamProxyMode
		resp.UpstreamProxyURL = r.UpstreamProxyURL
		resp.UpstreamProxyUsername = r.UpstreamProxyUsername
		resp.UpstreamProxyPasswordSet = r.UpstreamProxyPasswordEnc != ""
		resp.CacheTTLSeconds = &ttl
		resp.NegativeCacheTTLSeconds = &negTTL
		resp.MaxStaleSeconds = &maxStale
		minAge := r.MinAgeHours
		resp.MinAgeHours = &minAge
		mode := curationModeOf(r)
		resp.CurationMode = &mode
	}

	return resp
}

var errTrashRetentionRange = errors.New("trash_retention_days must be between 0 and 36500 (or null for the server default)")

// maxTrashRetentionDays bounds trash_retention_days (100 years).
const maxTrashRetentionDays = 36500

// validateTrashRetention accepts nil (server default) or 0..maxTrashRetentionDays.
func validateTrashRetention(days *int) error {
	if days != nil && (*days < 0 || *days > maxTrashRetentionDays) {
		return errTrashRetentionRange
	}

	return nil
}

// nullableInt tells an absent JSON field (Set false) from an explicit null
// (Set true, Value nil) and a number.
type nullableInt struct {
	Set   bool
	Value *int
}

// UnmarshalJSON implements json.Unmarshaler. encoding/json calls it for an
// explicit null too, which is what makes the tri-state work.
func (n *nullableInt) UnmarshalJSON(b []byte) error {
	n.Set = true

	if string(bytes.TrimSpace(b)) == "null" {
		n.Value = nil
		return nil
	}

	var v int
	if err := json.Unmarshal(b, &v); err != nil {
		return fmt.Errorf("decode integer: %w", err)
	}

	n.Value = &v

	return nil
}

func parseIntMin(s string, defaultVal, minVal int) int { //nolint:unparam // every list endpoint defaults to page 1, kept general
	v, err := strconv.Atoi(s)
	if err != nil || v < minVal {
		if s == "" {
			return defaultVal
		}

		return minVal
	}

	return v
}

func parseIntClamp(s string, defaultVal, minVal, maxVal int) int { //nolint:unparam // minVal kept for API clarity and future flexibility
	v, err := strconv.Atoi(s)
	if err != nil {
		return defaultVal
	}

	if v < minVal {
		return minVal
	}

	if v > maxVal {
		return maxVal
	}

	return v
}

// retainsCachedFiles reports whether a repository of repoType and format may
// retain its cached files: only raw proxy repositories can.
func retainsCachedFiles(repoType, format string) bool {
	return repoType == repotype.Proxy && format == "raw"
}

// forwardsNPMAudit reports whether a repository can take npm_audit_upstream.
func forwardsNPMAudit(repoType, format string) bool {
	return repoType == repotype.Proxy && format == "npm"
}

// allowsFullUnpublish reports whether a repository of repoType and format may
// lift the npm unpublish limit: only hosted npm repositories can.
func allowsFullUnpublish(repoType, format string) bool {
	return repoType == repotype.Hosted && format == "npm"
}

// honourQuayExpiryError returns the validation message for an invalid
// honour_quay_expiry state, or "" when the combination is allowed.
func honourQuayExpiryError(honour bool, repoType, format string, immutable bool) string {
	switch {
	case !honour:
		return ""
	case repoType != "hosted" || format != "docker":
		return errHonourQuayExpiryDocker
	case immutable:
		return errHonourQuayExpiryImmutable
	}

	return ""
}
