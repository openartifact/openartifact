// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/crypto"
	"github.com/openartifact/openartifact/internal/curation"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/dtrack"
	"github.com/openartifact/openartifact/internal/imagesbom"
	"github.com/openartifact/openartifact/internal/netutil"
	"github.com/openartifact/openartifact/internal/ocipath"
	"github.com/openartifact/openartifact/internal/ociref"
	"github.com/openartifact/openartifact/internal/sbom"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/pkg/logger"
)

const (
	maxDTrackPushes = 500
	dtrackTestTime  = 30 * time.Second
	maxDTrackURLLen = 2048
	maxDTrackKeyLen = 512
	// maxDTrackProjectLen is Dependency-Track's limit of a project name,
	// version or tag.
	maxDTrackProjectLen = 255
	maxDTrackTags       = 20
	// dtrackBOMSpec is the CycloneDX version of the BOM sent to Dependency-Track.
	dtrackBOMSpec = sbom.CycloneDX15
)

// DTrackPusher is what the handler needs from the background pusher.
type DTrackPusher interface {
	Enqueue(j dtrack.Job) bool
}

// DependencyTrackStore is the part of the database DependencyTrackHandler needs.
type DependencyTrackStore interface {
	repoAccessStore
	DeleteRepositoryDependencyTrack(ctx context.Context, repoID string) (bool, error)
	GetDependencyTrackPush(ctx context.Context, repoID string, artifactID string) (*models.DependencyTrackPush, error)
	GetRepositoryDependencyTrack(ctx context.Context, repoID string) (*models.RepositoryDependencyTrack, error)
	GetSystemSetting(ctx context.Context, key string) (string, error)
	ListDependencyTrackPushes(ctx context.Context, repoID string, limit int) ([]*models.DependencyTrackPush, error)
	SetSystemSetting(ctx context.Context, key string, value string) error
	UpsertDependencyTrackPush(ctx context.Context, s *models.DependencyTrackPush) error
	UpsertRepositoryDependencyTrack(ctx context.Context, c *models.RepositoryDependencyTrack) error
}

// DependencyTrackHandler manages the Dependency-Track integration: the global
// settings, per-repository overrides, connection tests and manual pushes.
type DependencyTrackHandler struct {
	repoAccess

	pusher DTrackPusher
	db     DependencyTrackStore
}

// NewDependencyTrackHandler creates the handler; pusher may be nil (manual pushes then answer 501).
func NewDependencyTrackHandler(
	db DependencyTrackStore,
	log *logger.Logger,
	evaluator *auth.Evaluator,
	pusher DTrackPusher,
) *DependencyTrackHandler {
	return &DependencyTrackHandler{repoAccess: newRepoAccess(db, log, evaluator), pusher: pusher, db: db}
}

// RegisterAuthed registers the admin routes.
func (h *DependencyTrackHandler) RegisterAuthed(r chi.Router) {
	r.Get("/api/v1/admin/dependency-track", h.handleGetGlobal)
	r.Put("/api/v1/admin/dependency-track", h.handlePutGlobal)
	r.Post("/api/v1/admin/dependency-track/test", h.handleTestGlobal)

	const repo = "/api/v1/repositories/{name}/dependency-track"

	r.Get(repo, h.handleGetRepo)
	r.Put(repo, h.handlePutRepo)
	r.Delete(repo, h.handleDeleteRepo)
	r.Post(repo+"/test", h.handleTestRepo)
	r.Post(repo+"/push", h.handlePush)
	r.Get(repo+"/pushes", h.handleListPushes)
}

// ---- request validation ---------------------------------------------------

type dtrackSettingsRequest struct {
	Enabled        bool    `json:"enabled"`
	BaseURL        string  `json:"base_url"`
	APIKey         *string `json:"api_key"`
	ProjectName    string  `json:"project_name"`
	ProjectVersion string  `json:"project_version"`
	AutoPush       bool    `json:"auto_push"`
	PushVEX        bool    `json:"push_vex"`
	ReleasesOnly   bool    `json:"releases_only"`
	NamePattern    string  `json:"name_pattern"`
	VersionPattern string  `json:"version_pattern"`

	BundlePush          bool     `json:"bundle_push"`
	BundleLatest        bool     `json:"bundle_latest"`
	BundleParentName    string   `json:"bundle_parent_name"`
	BundleParentVersion string   `json:"bundle_parent_version"`
	BundleTags          []string `json:"bundle_tags"`
}

// validateDTrackBundle checks the bundle settings of a request and returns the
// trimmed tags.
func validateDTrackBundle(parentName, parentVersion string, tags []string) ([]string, string) {
	printable := func(s string) bool {
		return len(s) <= maxDTrackProjectLen && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
	}

	if !printable(parentName) || !printable(parentVersion) {
		return nil, fmt.Sprintf("bundle_parent_name and bundle_parent_version must be at most %d bytes of printable text",
			maxDTrackProjectLen)
	}

	if parentVersion != "" && parentName == "" {
		return nil, "bundle_parent_version requires bundle_parent_name"
	}

	if len(tags) > maxDTrackTags {
		return nil, fmt.Sprintf("bundle_tags must have at most %d entries", maxDTrackTags)
	}

	out := make([]string, 0, len(tags))

	for _, t := range tags {
		t = strings.TrimSpace(t)
		if t == "" || strings.Contains(t, ",") || !printable(t) {
			return nil, fmt.Sprintf("a bundle tag must be 1 to %d bytes of printable text without commas", maxDTrackProjectLen)
		}

		out = append(out, t)
	}

	return out, ""
}

type dtrackOverrideRequest struct {
	Enabled        bool    `json:"enabled"`
	BaseURL        string  `json:"base_url"`
	APIKey         *string `json:"api_key"`
	ProjectName    string  `json:"project_name"`
	ProjectVersion string  `json:"project_version"`
	AutoPush       *bool   `json:"auto_push"`
	PushVEX        *bool   `json:"push_vex"`
	ReleasesOnly   *bool   `json:"releases_only"`
	NamePattern    string  `json:"name_pattern"`
	VersionPattern string  `json:"version_pattern"`
}

// validateDTrackPatterns checks the include patterns of a request.
func validateDTrackPatterns(name, version string) string {
	if !curation.ValidPattern(name, curation.MaxPackagePattern) {
		return fmt.Sprintf("name_pattern must be at most %d bytes of printable text without spaces", curation.MaxPackagePattern)
	}

	if !curation.ValidPattern(version, curation.MaxVersionPattern) {
		return fmt.Sprintf("version_pattern must be at most %d bytes of printable text without spaces", curation.MaxVersionPattern)
	}

	return ""
}

// validateDTrackFields checks the fields shared by the global and per-repo requests.
func validateDTrackFields(ctx context.Context, baseURL string, apiKey *string, name, version string) string {
	if baseURL != "" {
		if len(baseURL) > maxDTrackURLLen {
			return "base_url is too long"
		}

		if err := netutil.ValidateOutboundURLContext(ctx, baseURL); err != nil {
			return "base_url must be an http(s) URL of a reachable, non-internal host"
		}
	}

	if apiKey != nil {
		if len(*apiKey) > maxDTrackKeyLen {
			return "api_key is too long"
		}

		if err := crypto.CheckPlaintext(*apiKey); err != nil {
			return "api_key must be the plaintext key"
		}
	}

	if err := dtrack.ValidateTemplate(name); err != nil {
		return "project_name: " + err.Error()
	}

	if err := dtrack.ValidateTemplate(version); err != nil {
		return "project_version: " + err.Error()
	}

	return ""
}

// ---- global settings -------------------------------------------------------

func settingsResponse(s dtrack.Settings) responses.DependencyTrackSettingsResponse {
	return responses.DependencyTrackSettingsResponse{
		Enabled: s.Enabled, BaseURL: s.BaseURL, APIKeySet: s.APIKey != "",
		ProjectName: s.ProjectName, ProjectVersion: s.ProjectVersion,
		AutoPush: s.AutoPush, PushVEX: s.PushVEX,
		ReleasesOnly: s.ReleasesOnly, NamePattern: s.NamePattern, VersionPattern: s.VersionPattern,
		BundlePush: s.BundlePush, BundleLatest: s.BundleLatest,
		BundleParentName: s.BundleParentName, BundleParentVersion: s.BundleParentVersion,
		BundleTags: append([]string{}, s.BundleTags...),
	}
}

func (h *DependencyTrackHandler) handleGetGlobal(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r, h.evaluator) {
		return
	}

	s, err := dtrack.LoadGlobal(r.Context(), h.db)
	if err != nil {
		h.log.Errorw("dependency-track: loading settings failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to load settings")

		return
	}

	writeJSON(w, http.StatusOK, settingsResponse(s))
}

func (h *DependencyTrackHandler) handlePutGlobal(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r, h.evaluator) {
		return
	}

	var body dtrackSettingsRequest
	if err := decodeJSON(r, &body); err != nil {
		writeBadJSON(w, err)
		return
	}

	ctx := r.Context()

	msg := cmp.Or(
		validateDTrackFields(ctx, body.BaseURL, body.APIKey, body.ProjectName, body.ProjectVersion),
		validateDTrackPatterns(body.NamePattern, body.VersionPattern),
	)
	tags, bundleMsg := validateDTrackBundle(body.BundleParentName, body.BundleParentVersion, body.BundleTags)

	if msg = cmp.Or(msg, bundleMsg); msg != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", msg)
		return
	}

	cur, err := dtrack.LoadGlobal(ctx, h.db)
	if err != nil {
		h.log.Errorw("dependency-track: loading settings failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to load settings")

		return
	}

	next := dtrack.Settings{
		Enabled: body.Enabled, BaseURL: body.BaseURL, APIKey: cur.APIKey,
		ProjectName: body.ProjectName, ProjectVersion: body.ProjectVersion,
		AutoPush: body.AutoPush, PushVEX: body.PushVEX,
		ReleasesOnly: body.ReleasesOnly, NamePattern: body.NamePattern, VersionPattern: body.VersionPattern,
		BundlePush: body.BundlePush, BundleLatest: body.BundleLatest,
		BundleParentName: body.BundleParentName, BundleParentVersion: body.BundleParentVersion, BundleTags: tags,
	}

	// The API key is write-only: absent keeps the stored one, "" clears it.
	if body.APIKey != nil {
		next.APIKey = *body.APIKey
	}

	if next.Enabled && (next.BaseURL == "" || next.APIKey == "") {
		writeError(w, http.StatusBadRequest, "validation_failed", "base_url and api_key are required to enable the integration")
		return
	}

	if err := dtrack.SaveGlobal(ctx, h.db, next); err != nil {
		h.log.Errorw("dependency-track: saving settings failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to save settings")

		return
	}

	auditAdmin(r, audit.ActionDependencyTrackConfigChanged, "dependency_track", "",
		dtrackChangeDetails("global Dependency-Track settings", body.Enabled, body.APIKey))

	writeJSON(w, http.StatusOK, settingsResponse(next))
}

// dtrackChangeDetails describes a settings write for the audit log. It names
// whether the integration is on, and only reports that the API key was
// replaced, cleared or left alone: the key is a secret, and the base URL may
// carry credentials, so neither is written.
func dtrackChangeDetails(what string, enabled bool, apiKey *string) string {
	key := "api key unchanged"

	switch {
	case apiKey == nil:
	case *apiKey == "":
		key = "api key cleared"
	default:
		key = "api key replaced"
	}

	return fmt.Sprintf("%s updated: enabled=%t, %s", what, enabled, key)
}

func (h *DependencyTrackHandler) handleTestGlobal(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r, h.evaluator) {
		return
	}

	s, err := dtrack.LoadGlobal(r.Context(), h.db)
	if err != nil {
		h.log.Errorw("dependency-track: loading settings failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to load settings")

		return
	}

	h.testConnection(w, r, s.BaseURL, s.APIKey, s.PushVEX)
}

// testConnection runs a connection test; failures are answered 400 with a
// generic reason (the upstream's answer is logged, not echoed).
func (h *DependencyTrackHandler) testConnection(w http.ResponseWriter, r *http.Request, baseURL, apiKey string, needVEX bool) {
	if baseURL == "" || apiKey == "" {
		writeError(w, http.StatusBadRequest, "validation_failed", "base_url and api_key must be configured first")
		return
	}

	cl, err := dtrack.NewClient(baseURL, apiKey)
	if err != nil {
		writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), dtrackTestTime)
	defer cancel()

	info, err := cl.Check(ctx, needVEX)
	if err != nil {
		h.log.Warnw("dependency-track: connection test failed", "error", err)
		writeError(w, http.StatusBadRequest, "validation_failed",
			"could not reach Dependency-Track or the API key was rejected; check the URL and key (see the server log)")

		return
	}

	writeJSON(w, http.StatusOK, responses.DependencyTrackTestResponse{
		Version: info.Version, Permissions: info.Permissions, MissingPermissions: info.MissingPermissions,
	})
}

// ---- per-repository --------------------------------------------------------

// adminRepo is adminFirstRepo logging failures under the "dependency-track" prefix.
func (h *DependencyTrackHandler) adminRepo(w http.ResponseWriter, r *http.Request, op string) (*models.Repository, bool) {
	return h.adminFirstRepo(w, r, "dependency-track "+op)
}

func overrideResponse(o *models.RepositoryDependencyTrack) *responses.DependencyTrackOverrideResponse {
	if o == nil {
		return nil
	}

	return &responses.DependencyTrackOverrideResponse{
		Enabled: o.Enabled, BaseURL: o.BaseURL, APIKeySet: o.APIKey != "",
		ProjectName: o.ProjectName, ProjectVersion: o.ProjectVersion, AutoPush: o.AutoPush, PushVEX: o.PushVEX,
		ReleasesOnly: o.ReleasesOnly, NamePattern: o.NamePattern, VersionPattern: o.VersionPattern,
	}
}

func effectiveResponse(e dtrack.Effective) responses.DependencyTrackEffectiveResponse {
	name, version := e.ProjectName, e.ProjectVersion
	if name == "" {
		name = dtrack.DefaultProjectName
	}

	if version == "" {
		version = dtrack.DefaultProjectVersion
	}

	return responses.DependencyTrackEffectiveResponse{
		Enabled: e.Enabled, Ready: e.Ready(), Source: e.Source, BaseURL: e.BaseURL, APIKeySet: e.APIKey != "",
		ProjectName: name, ProjectVersion: version, AutoPush: e.AutoPush, PushVEX: e.PushVEX,
		ReleasesOnly: e.ReleasesOnly, NamePattern: e.NamePattern, VersionPattern: e.VersionPattern,
	}
}

func (h *DependencyTrackHandler) repoResponse(ctx context.Context, repoID string) (*responses.DependencyTrackRepositoryResponse, error) {
	row, err := h.db.GetRepositoryDependencyTrack(ctx, repoID)
	if err != nil {
		return nil, err //nolint:wrapcheck // caller logs and maps to 500
	}

	global, err := dtrack.LoadGlobal(ctx, h.db)
	if err != nil {
		return nil, err //nolint:wrapcheck // caller logs and maps to 500
	}

	eff, err := dtrack.Resolve(global, row)
	if err != nil {
		return nil, err //nolint:wrapcheck // caller logs and maps to 500
	}

	return &responses.DependencyTrackRepositoryResponse{Override: overrideResponse(row), Effective: effectiveResponse(eff)}, nil
}

func (h *DependencyTrackHandler) handleGetRepo(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.adminRepo(w, r, "get")
	if !ok {
		return
	}

	resp, err := h.repoResponse(r.Context(), repo.ID)
	if err != nil {
		h.log.Errorw("dependency-track: loading repository settings failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to load settings")

		return
	}

	writeJSON(w, http.StatusOK, resp)
}

func (h *DependencyTrackHandler) handlePutRepo(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.adminRepo(w, r, "put")
	if !ok {
		return
	}

	var body dtrackOverrideRequest
	if err := decodeJSON(r, &body); err != nil {
		writeBadJSON(w, err)
		return
	}

	ctx := r.Context()

	msg := cmp.Or(
		validateDTrackFields(ctx, body.BaseURL, body.APIKey, body.ProjectName, body.ProjectVersion),
		validateDTrackPatterns(body.NamePattern, body.VersionPattern),
	)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", msg)
		return
	}

	row, err := h.db.GetRepositoryDependencyTrack(ctx, repo.ID)
	if err != nil {
		h.log.Errorw("dependency-track: loading repository settings failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to load settings")

		return
	}

	next := &models.RepositoryDependencyTrack{
		RepositoryID: repo.ID, Enabled: body.Enabled, BaseURL: body.BaseURL,
		ProjectName: body.ProjectName, ProjectVersion: body.ProjectVersion,
		AutoPush: body.AutoPush, PushVEX: body.PushVEX,
		ReleasesOnly: body.ReleasesOnly, NamePattern: body.NamePattern, VersionPattern: body.VersionPattern,
	}
	if row != nil {
		next.APIKey = row.APIKey
	}

	if body.APIKey != nil {
		enc, encErr := crypto.Encrypt(*body.APIKey)
		if encErr != nil {
			h.log.Errorw("dependency-track: encrypting API key failed", "error", encErr)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to save settings")

			return
		}

		next.APIKey = enc
		if *body.APIKey == "" {
			next.APIKey = ""
		}
	}

	if err := h.db.UpsertRepositoryDependencyTrack(ctx, next); err != nil {
		h.log.Errorw("dependency-track: saving repository settings failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to save settings")

		return
	}

	auditRepository(r, repo, audit.ActionDependencyTrackConfigChanged, "dependency_track", repo.ID,
		dtrackChangeDetails("Dependency-Track override of "+repo.Name, body.Enabled, body.APIKey))

	resp, err := h.repoResponse(ctx, repo.ID)
	if err != nil {
		h.log.Errorw("dependency-track: loading repository settings failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to load settings")

		return
	}

	writeJSON(w, http.StatusOK, resp)
}

func (h *DependencyTrackHandler) handleDeleteRepo(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.adminRepo(w, r, "delete")
	if !ok {
		return
	}

	existed, err := h.db.DeleteRepositoryDependencyTrack(r.Context(), repo.ID)
	if err != nil {
		h.log.Errorw("dependency-track: deleting repository settings failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to delete settings")

		return
	}

	if !existed {
		writeError(w, http.StatusNotFound, "not_found", "repository has no Dependency-Track override")
		return
	}

	auditRepository(r, repo, audit.ActionDependencyTrackConfigChanged, "dependency_track", repo.ID,
		"Dependency-Track override of "+repo.Name+" deleted")

	writeNoContent(w)
}

func (h *DependencyTrackHandler) handleTestRepo(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.adminRepo(w, r, "test")
	if !ok {
		return
	}

	eff, err := dtrack.EffectiveFor(r.Context(), h.db, repo.ID)
	if err != nil {
		h.log.Errorw("dependency-track: loading settings failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to load settings")

		return
	}

	h.testConnection(w, r, eff.BaseURL, eff.APIKey, eff.PushVEX)
}

func (h *DependencyTrackHandler) handlePush(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.adminRepo(w, r, "push")
	if !ok {
		return
	}

	var body struct {
		ArtifactID string `json:"artifact_id"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeBadJSON(w, err)
		return
	}

	if msg := validateArtifactID(body.ArtifactID); msg != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", msg)
		return
	}

	if h.pusher == nil {
		writeError(w, http.StatusNotImplemented, "not_implemented", "Dependency-Track pushes are not enabled")
		return
	}

	ctx := r.Context()

	eff, err := dtrack.EffectiveFor(ctx, h.db, repo.ID)
	if err != nil {
		h.log.Errorw("dependency-track: loading settings failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to load settings")

		return
	}

	if !eff.Ready() {
		writeError(w, http.StatusConflict, "conflict", "Dependency-Track is not enabled or not fully configured for this repository")
		return
	}

	rec := &models.DependencyTrackPush{RepositoryID: repo.ID, ArtifactID: body.ArtifactID, State: models.DTrackPushQueued}

	if prev, err := h.db.GetDependencyTrackPush(ctx, repo.ID, body.ArtifactID); err == nil && prev != nil {
		*rec = *prev
		rec.State, rec.Detail = models.DTrackPushQueued, ""
	}

	if err := h.db.UpsertDependencyTrackPush(ctx, rec); err != nil {
		h.log.Errorw("dependency-track: recording queued push failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if !h.pusher.Enqueue(dtrack.Job{RepoID: repo.ID, ArtifactID: body.ArtifactID, Trigger: dtrack.TriggerManual}) {
		// No job exists, so the push must not stay listed as queued.
		rec.State, rec.Detail = models.DTrackPushFailed, "the push queue was full; push the artifact again"

		if err := h.db.UpsertDependencyTrackPush(ctx, rec); err != nil {
			h.log.Errorw("dependency-track: recording refused push failed", "error", err)
		}

		writeError(w, http.StatusConflict, "conflict", "the push queue is full; try again shortly")
		return
	}

	writeJSON(w, http.StatusAccepted, pushResponse(rec))
}

func pushResponse(p *models.DependencyTrackPush) responses.DependencyTrackPushResponse {
	opt := func(t *time.Time) *string {
		if t == nil {
			return nil
		}

		s := formatTime(*t)

		return &s
	}

	return responses.DependencyTrackPushResponse{
		ArtifactID: p.ArtifactID, State: p.State, Detail: p.Detail, ProjectUUID: p.ProjectUUID,
		ProjectName: p.ProjectName, ProjectVersion: p.ProjectVersion, Components: p.Components,
		VEXStatements: p.VEXStatements, VEXApplied: p.VEXApplied,
		BOMPushedAt: opt(p.BOMPushedAt), VEXPushedAt: opt(p.VEXPushedAt), UpdatedAt: formatTime(p.UpdatedAt),
	}
}

func (h *DependencyTrackHandler) handleListPushes(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.adminRepo(w, r, "pushes")
	if !ok {
		return
	}

	rows, err := h.db.ListDependencyTrackPushes(r.Context(), repo.ID, maxDTrackPushes)
	if err != nil {
		h.log.Errorw("dependency-track: listing pushes failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	out := make([]responses.DependencyTrackPushResponse, 0, len(rows))
	for _, p := range rows {
		out = append(out, pushResponse(p))
	}

	writeJSON(w, http.StatusOK, map[string]any{"pushes": out})
}

// ---- document sources --------------------------------------------------------

// DTrackSourcesStore is the part of the database DTrackSources needs.
type DTrackSourcesStore interface {
	storedArtifactMetadataStore
	GetDockerTag(ctx context.Context, repoID, image, name string) (*models.DockerTag, error)
	ListDockerTagsByDigest(ctx context.Context, repoID, digest string) ([]*models.DockerTag, error)
}

// DTrackSources builds the documents pushed to Dependency-Track from stored state.
type DTrackSources struct {
	db     DTrackSourcesStore
	gen    *sbom.Generator
	images ImageSBOMs

	// bundles and blobs serve BundleBOM; nil when bundles are not pushed.
	bundles DTrackBundleStore
	blobs   storage.BlobStore
}

// NewDTrackSources creates the sources over db, the SBOM generator and the
// SBOMs ingested for container images.
func NewDTrackSources(db DTrackSourcesStore, gen *sbom.Generator, images ImageSBOMs) *DTrackSources {
	return &DTrackSources{db: db, gen: gen, images: images}
}

// Coordinates implements dtrack.Sources.
func (s *DTrackSources) Coordinates(ctx context.Context, repo *models.Repository, artifactID string) (string, error) {
	return s.gen.Coordinates(ctx, repo.ID, artifactID) //nolint:wrapcheck // wrapped by the pusher
}

// ImageTags implements dtrack.Sources. The helper tags of cosign are left out.
func (s *DTrackSources) ImageTags(ctx context.Context, repo *models.Repository, artifactID string) ([]string, error) {
	name, digest := splitDockerArtifact(artifactID)
	if imageDigestRe.MatchString(artifactID) {
		name, digest = "", artifactID
	}

	if repo.Format != "docker" || !imageDigestRe.MatchString(digest) {
		return nil, nil
	}

	tags, err := s.db.ListDockerTagsByDigest(ctx, repo.ID, digest)
	if err != nil {
		return nil, err //nolint:wrapcheck // wrapped by the pusher
	}

	var ids []string

	for _, tag := range tags {
		tagged := repo.Name
		if tag.Image != "" {
			tagged += "/" + tag.Image
		}

		if _, _, helper := ociref.ParseCosignTag(tag.Name); helper || (name != "" && name != tagged) {
			continue
		}

		ids = append(ids, tagged+"@"+tag.Name)
	}

	return ids, nil
}

// ImageDigest implements dtrack.Sources: it returns the manifest digest of the docker image artifactID names,
// by digest or by tag; "" when it names none.
func (s *DTrackSources) ImageDigest(ctx context.Context, repo *models.Repository, artifactID string) (string, error) {
	if repo.Format != "docker" {
		return "", nil
	}

	if imageDigestRe.MatchString(artifactID) {
		return artifactID, nil
	}

	name, version := splitDockerArtifact(artifactID)
	if imageDigestRe.MatchString(version) {
		return version, nil
	}

	repoName, image := ocipath.SplitName(name)
	if version == "" || repoName != repo.Name {
		return "", nil
	}

	tag, err := s.db.GetDockerTag(ctx, repo.ID, image, version)
	if err != nil || tag == nil {
		return "", err //nolint:wrapcheck // wrapped by the pusher
	}

	return tag.ManifestDigest, nil
}

// imageBOM builds the SBOM of a docker image from the packages of its own.
func (s *DTrackSources) imageBOM(
	ctx context.Context, repo *models.Repository, artifactID string, metadata map[string]any, comps []sbom.Component,
) (*sbom.SBOMResult, error) {
	res, err := s.gen.GenerateImageCycloneDX(ctx, repo.ID, artifactID, repo.Format, metadata, comps, dtrackBOMSpec)
	if err != nil {
		return nil, err //nolint:wrapcheck // wrapped by the pusher
	}

	if res.Components == 0 {
		return nil, dtrack.SkipError("the SBOM of the image lists no packages")
	}

	return res, nil
}

// generateBOM builds the SBOM of an artifact. The components of a docker image
// come from the SBOM ingested for it, else from its "dependencies" property; an
// image with neither is skipped, as an empty project looks like a clean image.
func (s *DTrackSources) generateBOM(
	ctx context.Context, repo *models.Repository, artifactID, digest string, metadata map[string]any,
) (*sbom.SBOMResult, error) {
	if digest != "" {
		comps, err := s.images.Components(ctx, repo.ID, digest)
		if err == nil {
			return s.imageBOM(ctx, repo, artifactID, metadata, comps)
		}

		if !errors.Is(err, imagesbom.ErrNoSBOM) {
			return nil, fmt.Errorf("image SBOM: %w", err)
		}
	}

	res, err := s.gen.GenerateCycloneDX(ctx, repo.ID, artifactID, repo.Format, metadata, dtrackBOMSpec)
	if err == nil && repo.Format == "docker" && res.Components == 0 {
		return nil, dtrack.SkipError("the image has no SBOM")
	}

	return res, err //nolint:wrapcheck // wrapped by the pusher
}

// BOM implements dtrack.Sources: the CycloneDX SBOM without its vulnerabilities
// (Dependency-Track runs its own analysis and receives the decisions as VEX).
func (s *DTrackSources) BOM(ctx context.Context, repo *models.Repository, artifactID, digest string) ([]byte, int, error) {
	metadata, err := storedArtifactMetadata(ctx, s.db, repo.ID, artifactID)
	if err != nil {
		return nil, 0, err
	}

	res, err := s.generateBOM(ctx, repo, artifactID, digest, metadata)
	if err != nil {
		return nil, 0, err
	}

	var doc map[string]json.RawMessage
	if err := json.Unmarshal(res.Body, &doc); err != nil {
		return nil, 0, err //nolint:wrapcheck // wrapped by the pusher
	}

	delete(doc, "vulnerabilities")

	out, err := json.Marshal(doc)
	if err != nil {
		return nil, 0, err //nolint:wrapcheck // wrapped by the pusher
	}

	return out, res.Components, nil
}

// vexInput reads the scan and the VEX decisions of an artifact. Those of a
// docker image are kept under its manifest digest; those of the tag itself (an
// imported scan) are used when the digest has neither.
func (s *DTrackSources) vexInput(ctx context.Context, repo *models.Repository, artifactID, digest string) (*sbom.Input, error) {
	if digest != "" && digest != artifactID {
		in, err := s.gen.VEXInput(ctx, repo.ID, repo.Format, digest, nil)
		if err != nil || in.Scan != nil || len(in.Decisions) > 0 {
			return in, err //nolint:wrapcheck // wrapped by the pusher
		}
	}

	metadata, err := storedArtifactMetadata(ctx, s.db, repo.ID, artifactID)
	if err != nil {
		return nil, err
	}

	return s.gen.VEXInput(ctx, repo.ID, repo.Format, artifactID, metadata) //nolint:wrapcheck // wrapped by the pusher
}

// VEX implements dtrack.Sources.
func (s *DTrackSources) VEX(
	ctx context.Context, repo *models.Repository, artifactID, digest string, opts sbom.VEXOptions,
) ([]byte, int, error) {
	in, err := s.vexInput(ctx, repo, artifactID, digest)
	if err != nil {
		return nil, 0, err
	}

	res, err := s.gen.GenerateCycloneDXVEXWith([]*sbom.Input{in}, dtrackBOMSpec, opts)
	if err != nil {
		return nil, 0, err //nolint:wrapcheck // wrapped by the pusher
	}

	return res.Body, res.Components, nil
}
