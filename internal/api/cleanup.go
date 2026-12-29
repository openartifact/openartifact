// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/internal/worker"
	"github.com/openartifact/openartifact/pkg/logger"
)

// CleanupRunner starts an immediate run of a cleanup policy. It is satisfied by
// *worker.CleanupWorker.
type CleanupRunner interface {
	TriggerPolicy(ctx context.Context, policyID string) error
	// PreviewPolicy reports what a run would remove, removing nothing.
	PreviewPolicy(ctx context.Context, policyID string) (*worker.CleanupPreview, error)
	// PreviewDraftPolicy is PreviewPolicy for a policy that is not stored.
	PreviewDraftPolicy(ctx context.Context, policy *models.CleanupPolicy) (*worker.CleanupPreview, error)
}

// CleanupStore is the part of the database CleanupHandler needs.
type CleanupStore interface {
	repoAccessStore
	CreateCleanupPolicy(ctx context.Context, policy *models.CleanupPolicy) error
	DeleteCleanupPolicy(ctx context.Context, id string) error
	GetCleanupPolicy(ctx context.Context, id string) (*models.CleanupPolicy, error)
	ListCleanupPolicies(ctx context.Context, repoID string) ([]*models.CleanupPolicy, error)
	UpdateCleanupPolicy(ctx context.Context, policy *models.CleanupPolicy) error
}

type CleanupHandler struct {
	repoAccess

	runner CleanupRunner
	db     CleanupStore
}

func NewCleanupHandler(db CleanupStore, log *logger.Logger, evaluator *auth.Evaluator, runner CleanupRunner) *CleanupHandler {
	return &CleanupHandler{repoAccess: newRepoAccess(db, log, evaluator), runner: runner, db: db}
}

func (h *CleanupHandler) RegisterAuthed(r chi.Router) {
	r.Get("/api/v1/repositories/{name}/cleanup-policies", h.handleList)
	r.Post("/api/v1/repositories/{name}/cleanup-policies", h.handleCreate)
	r.Post("/api/v1/repositories/{name}/cleanup-policies/dry-run", h.handleDraftDryRun)
	r.With(requireUUIDParams("id")).Get("/api/v1/repositories/{name}/cleanup-policies/{id}", h.handleGet)
	r.With(requireUUIDParams("id")).Put("/api/v1/repositories/{name}/cleanup-policies/{id}", h.handleUpdate)
	r.With(requireUUIDParams("id")).Delete("/api/v1/repositories/{name}/cleanup-policies/{id}", h.handleDelete)
	r.With(requireUUIDParams("id")).Post("/api/v1/repositories/{name}/cleanup-policies/{id}/run", h.handleRun)
	r.With(requireUUIDParams("id")).Post("/api/v1/repositories/{name}/cleanup-policies/{id}/dry-run", h.handleDryRun)
}

// policyInRepo resolves the cleanup policy id of repo: a policy that does not
// exist, or belongs to another repository, is 404; a lookup failure is logged
// as logMsg and answered 500.
func (h *CleanupHandler) policyInRepo(
	w http.ResponseWriter, r *http.Request, repo *models.Repository, logMsg, id string,
) (*models.CleanupPolicy, bool) {
	policy, ok := fetchByID(w, h.repoAccess, logMsg, "cleanup policy", id,
		func(id string) (*models.CleanupPolicy, error) { return h.db.GetCleanupPolicy(r.Context(), id) })
	if !ok {
		return nil, false
	}

	if policy.RepositoryID != repo.ID {
		writeError(w, http.StatusNotFound, "not_found", "cleanup policy not found")
		return nil, false
	}

	return policy, true
}

func (h *CleanupHandler) handleList(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.repoAdminFirst(w, r, "list cleanup policies")
	if !ok {
		return
	}

	writeRepoList(w, r, h.repoAccess, repo, "list cleanup policies", "policies", h.db.ListCleanupPolicies, policyToMap)
}

func (h *CleanupHandler) handleCreate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	repo, ok := h.repoAdminFirst(w, r, "create cleanup policy")
	if !ok {
		return
	}

	if !requireCleanupFormat(w, repo) {
		return
	}

	var body cleanupPolicyBody
	if err := decodeJSON(r, &body); err != nil {
		writeBadJSON(w, err)
		return
	}

	policy := body.policy(repo.ID)

	if err := policy.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
		return
	}

	if !requireDownloadRecording(w, repo, policy) {
		return
	}

	if err := h.db.CreateCleanupPolicy(ctx, policy); err != nil {
		h.dbError(w, "create cleanup policy: db error", err)

		return
	}

	auditRepository(r, repo, audit.ActionCleanupPolicyChanged, "cleanup_policy", policy.ID,
		"cleanup policy "+policy.Name+" of "+repo.Name+" created")

	writeJSON(w, http.StatusCreated, policyToMap(policy))
}

func (h *CleanupHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	id := urlparams.Vars(r)["id"]

	repo, ok := h.repoAdminFirst(w, r, "get cleanup policy")
	if !ok {
		return
	}

	policy, ok := h.policyInRepo(w, r, repo, "get cleanup policy: db error", id)
	if !ok {
		return
	}

	writeJSON(w, http.StatusOK, policyToMap(policy))
}

// cleanupPolicyBody is the body of a new cleanup policy (create and the
// dry run of an unsaved policy).
type cleanupPolicyBody struct {
	Name                    string `json:"name"`
	Enabled                 bool   `json:"enabled"`
	KeepLastN               *int   `json:"keep_last_n"`
	KeepSinceDays           *int   `json:"keep_since_days"`
	KeepDownloadedSinceDays *int   `json:"keep_downloaded_since_days"`
	NamePattern             string `json:"name_pattern"`
	ScheduleCron            string `json:"schedule_cron"`
}

// policy builds the (unsaved, unvalidated) policy of repository repoID.
func (b *cleanupPolicyBody) policy(repoID string) *models.CleanupPolicy {
	scheduleCron := strings.TrimSpace(b.ScheduleCron)
	if scheduleCron == "" {
		scheduleCron = models.DefaultCleanupCron
	}

	return &models.CleanupPolicy{
		RepositoryID:            repoID,
		Name:                    b.Name,
		Enabled:                 b.Enabled,
		KeepLastN:               b.KeepLastN,
		KeepSinceDays:           b.KeepSinceDays,
		KeepDownloadedSinceDays: b.KeepDownloadedSinceDays,
		NamePattern:             b.NamePattern,
		ScheduleCron:            scheduleCron,
		CreatedAt:               time.Now(),
		UpdatedAt:               time.Now(),
	}
}

// optionalInt is a tri-state JSON integer: absent keeps the stored value, an
// explicit null clears it (Value nil), a number sets it.
type optionalInt struct {
	Set   bool
	Value *int
}

// UnmarshalJSON records that the key was present. encoding/json calls it for
// an explicit null too, but never for an absent key.
func (o *optionalInt) UnmarshalJSON(data []byte) error {
	o.Set = true

	if string(data) == "null" {
		o.Value = nil
		return nil
	}

	var n int
	if err := json.Unmarshal(data, &n); err != nil {
		return err
	}

	o.Value = &n

	return nil
}

// cleanupPolicyPatch is the partial-update body of a cleanup policy.
type cleanupPolicyPatch struct {
	Name                    *string     `json:"name"`
	Enabled                 *bool       `json:"enabled"`
	KeepLastN               optionalInt `json:"keep_last_n"`
	KeepSinceDays           optionalInt `json:"keep_since_days"`
	KeepDownloadedSinceDays optionalInt `json:"keep_downloaded_since_days"`
	NamePattern             *string     `json:"name_pattern"`
	ScheduleCron            *string     `json:"schedule_cron"`
}

// apply copies the provided fields onto policy.
func (b *cleanupPolicyPatch) apply(policy *models.CleanupPolicy) {
	if b.Name != nil {
		policy.Name = *b.Name
	}

	if b.Enabled != nil {
		policy.Enabled = *b.Enabled
	}

	if b.KeepLastN.Set {
		policy.KeepLastN = b.KeepLastN.Value
	}

	if b.KeepSinceDays.Set {
		policy.KeepSinceDays = b.KeepSinceDays.Value
	}

	if b.KeepDownloadedSinceDays.Set {
		policy.KeepDownloadedSinceDays = b.KeepDownloadedSinceDays.Value
	}

	if b.NamePattern != nil {
		policy.NamePattern = *b.NamePattern
	}

	if b.ScheduleCron != nil {
		policy.ScheduleCron = strings.TrimSpace(*b.ScheduleCron)
		if policy.ScheduleCron == "" {
			policy.ScheduleCron = models.DefaultCleanupCron
		}
	}
}

// onlyDisables reports whether the patch (already applied to policy) merely
// disabled the policy.
func (b *cleanupPolicyPatch) onlyDisables(policy *models.CleanupPolicy) bool {
	return !policy.Enabled && b.Name == nil && !b.KeepLastN.Set && !b.KeepSinceDays.Set &&
		!b.KeepDownloadedSinceDays.Set && b.NamePattern == nil && b.ScheduleCron == nil
}

// requireDownloadRecording answers 400 when the policy keeps by download time
// and the repository's format does not record downloads.
func requireDownloadRecording(w http.ResponseWriter, repo *models.Repository, policy *models.CleanupPolicy) bool {
	if policy.KeepDownloadedSinceDays == nil || repotype.Downloads(repo.Format) != repotype.DownloadsNotRecorded {
		return true
	}

	writeError(w, http.StatusBadRequest, codeUnsupportedFormat,
		"keep_downloaded_since_days is not supported for "+repo.Format+" repositories: their downloads are not recorded")

	return false
}

// codeUnsupportedFormat is the error code for operations the repository's format does not support.
const codeUnsupportedFormat = "UNSUPPORTED_FORMAT"

// requireCleanupFormat answers 400 when the cleanup worker has no support for
// the repository's format; such a policy would only ever fail at run time.
func requireCleanupFormat(w http.ResponseWriter, repo *models.Repository) bool {
	if worker.CleanupFormatSupported(repo.Format) {
		return true
	}

	writeError(w, http.StatusBadRequest, codeUnsupportedFormat,
		"cleanup policies are not supported for "+repo.Format+" repositories")

	return false
}

func (h *CleanupHandler) handleUpdate(w http.ResponseWriter, r *http.Request) {
	id := urlparams.Vars(r)["id"]
	ctx := r.Context()

	repo, ok := h.repoAdminFirst(w, r, "update cleanup policy")
	if !ok {
		return
	}

	if !requireCleanupFormat(w, repo) {
		return
	}

	policy, ok := h.policyInRepo(w, r, repo, "update cleanup policy: db error getting policy", id)
	if !ok {
		return
	}

	var body cleanupPolicyPatch
	if err := decodeJSON(r, &body); err != nil {
		writeBadJSON(w, err)
		return
	}

	body.apply(policy)

	// Disabling a policy must always be possible, even one stored before
	// validation existed; any other change has to leave a valid policy.
	if !body.onlyDisables(policy) {
		if err := policy.Validate(); err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
			return
		}

		if !requireDownloadRecording(w, repo, policy) {
			return
		}
	}

	if err := h.db.UpdateCleanupPolicy(ctx, policy); err != nil {
		h.dbError(w, "update cleanup policy: db error", err)

		return
	}

	auditRepository(r, repo, audit.ActionCleanupPolicyChanged, "cleanup_policy", policy.ID,
		"cleanup policy "+policy.Name+" of "+repo.Name+" updated")

	writeJSON(w, http.StatusOK, policyToMap(policy))
}

func (h *CleanupHandler) handleDelete(w http.ResponseWriter, r *http.Request) {
	id := urlparams.Vars(r)["id"]
	ctx := r.Context()

	repo, ok := h.repoAdminFirst(w, r, "delete cleanup policy")
	if !ok {
		return
	}

	policy, ok := h.policyInRepo(w, r, repo, "delete cleanup policy: db error getting policy", id)
	if !ok {
		return
	}

	if err := h.db.DeleteCleanupPolicy(ctx, id); err != nil {
		h.dbError(w, "delete cleanup policy: db error", err)

		return
	}

	auditRepository(r, repo, audit.ActionCleanupPolicyChanged, "cleanup_policy", id,
		"cleanup policy "+policy.Name+" of "+repo.Name+" deleted")

	writeNoContent(w)
}

func (h *CleanupHandler) handleRun(w http.ResponseWriter, r *http.Request) {
	id := urlparams.Vars(r)["id"]
	ctx := r.Context()

	repo, ok := h.repoAdminFirst(w, r, "run cleanup policy")
	if !ok {
		return
	}

	policy, ok := h.policyInRepo(w, r, repo, "run cleanup policy: db error getting policy", id)
	if !ok {
		return
	}

	if h.runner == nil {
		writeError(w, http.StatusNotImplemented, "not_implemented", "cleanup worker is not available")
		return
	}

	// Refuse to run a policy that is invalid (e.g. created before validation existed).
	if err := policy.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
		return
	}

	if err := h.runner.TriggerPolicy(ctx, id); err != nil {
		h.writeTriggerError(w, err)
		return
	}

	auditRepository(r, repo, audit.ActionCleanupRunStarted, "cleanup_policy", id,
		"run of cleanup policy "+policy.Name+" of "+repo.Name+" started")

	// The run executes asynchronously; its outcome is recorded in last_run_*.
	writeJSON(w, http.StatusAccepted, map[string]any{
		"message":   "cleanup policy run started",
		"policy_id": id,
	})
}

// writeTriggerError answers a failed TriggerPolicy: the errors the caller may
// see by their status, anything else as an internal error.
func (h *CleanupHandler) writeTriggerError(w http.ResponseWriter, err error) {
	known := []struct {
		err          error
		status       int
		code, detail string
	}{
		{worker.ErrPolicyNotFound, http.StatusNotFound, "not_found", "cleanup policy not found"},
		{worker.ErrPolicyBusy, http.StatusConflict, "conflict", "cleanup policy is already running"},
		{worker.ErrCleanupStopping, http.StatusServiceUnavailable, "unavailable", "server is shutting down"},
	}

	for _, m := range known {
		if errors.Is(err, m.err) {
			writeError(w, m.status, m.code, m.detail)
			return
		}
	}

	h.log.Errorw("run cleanup policy: trigger failed", "error", err)
	writeError(w, http.StatusInternalServerError, "internal_error", "failed to start cleanup policy")
}

// cleanupPreviewResponse is what a dry run of a cleanup policy reports.
type cleanupPreviewResponse struct {
	Repository string                       `json:"repository"`
	Format     string                       `json:"format"`
	DryRun     bool                         `json:"dry_run"`
	Rows       int                          `json:"rows"`
	Bytes      int64                        `json:"bytes"`
	Items      []cleanupPreviewItemResponse `json:"items"`
	Truncated  bool                         `json:"truncated"`
	// SkippedReason is set, in a project dry run, for a repository a run leaves alone.
	SkippedReason string `json:"skipped_reason,omitempty"`
}

type cleanupPreviewItemResponse struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version"`
}

// handleDryRun reports, synchronously, what a run of the policy would remove
// right now: the rows outside the keep rules, minus the ones a protection
// keeps (immutable releases, release bundles, quarantine, dist-tagged npm
// versions, the newest build of a maven snapshot). Nothing is changed.
func (h *CleanupHandler) handleDryRun(w http.ResponseWriter, r *http.Request) {
	id := urlparams.Vars(r)["id"]
	ctx := r.Context()

	repo, ok := h.repoAdminFirst(w, r, "dry-run cleanup policy")
	if !ok {
		return
	}

	_, ok = h.policyInRepo(w, r, repo, "dry-run cleanup policy: db error getting policy", id)
	if !ok {
		return
	}

	if h.runner == nil {
		writeError(w, http.StatusNotImplemented, "not_implemented", "cleanup worker is not available")
		return
	}

	prev, err := h.runner.PreviewPolicy(ctx, id)
	if err != nil {
		h.writePreviewError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, newCleanupPreviewResponse(prev))
}

// handleDraftDryRun is handleDryRun for a policy that is not stored: the body
// is a new policy as create takes it (the name may be left out), validated the
// same way, and evaluated by the same code. Nothing is saved or changed.
func (h *CleanupHandler) handleDraftDryRun(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.repoAdminFirst(w, r, "dry-run draft cleanup policy")
	if !ok {
		return
	}

	if !requireCleanupFormat(w, repo) {
		return
	}

	var body cleanupPolicyBody
	if err := decodeJSON(r, &body); err != nil {
		writeBadJSON(w, err)
		return
	}

	if strings.TrimSpace(body.Name) == "" {
		body.Name = "preview"
	}

	policy := body.policy(repo.ID)
	if err := policy.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
		return
	}

	if !requireDownloadRecording(w, repo, policy) {
		return
	}

	if h.runner == nil {
		writeError(w, http.StatusNotImplemented, "not_implemented", "cleanup worker is not available")
		return
	}

	prev, err := h.runner.PreviewDraftPolicy(r.Context(), policy)
	if err != nil {
		h.writePreviewError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, newCleanupPreviewResponse(prev))
}

func newCleanupPreviewResponse(prev *worker.CleanupPreview) cleanupPreviewResponse {
	items := make([]cleanupPreviewItemResponse, len(prev.Items))
	for i, it := range prev.Items {
		items[i] = cleanupPreviewItemResponse{ID: it.ID, Name: it.Name, Version: it.Version}
	}

	return cleanupPreviewResponse{
		Repository:    prev.Repository,
		Format:        prev.Format,
		DryRun:        true,
		Rows:          prev.Rows,
		Bytes:         prev.Bytes,
		Items:         items,
		Truncated:     prev.Truncated,
		SkippedReason: prev.Skipped,
	}
}

func (h *CleanupHandler) writePreviewError(w http.ResponseWriter, err error) {
	writePolicyPreviewError(w, h.log, err)
}

// writePolicyPreviewError maps a dry-run failure to its HTTP answer.
func writePolicyPreviewError(w http.ResponseWriter, log *logger.Logger, err error) {
	switch {
	case errors.Is(err, worker.ErrPolicyNotFound), errors.Is(err, worker.ErrRepositoryNotFound):
		writeError(w, http.StatusNotFound, "not_found", "cleanup policy not found")
	case errors.Is(err, worker.ErrDownloadsNotRecorded):
		writeError(w, http.StatusBadRequest, codeUnsupportedFormat, err.Error())
	case errors.Is(err, models.ErrInvalidCleanupPolicy):
		writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
	default:
		log.Errorw("dry-run cleanup policy failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "failed to evaluate cleanup policy")
	}
}

func policyToMap(p *models.CleanupPolicy) responses.CleanupPolicyResponse {
	var lastRunError *string
	if p.LastRunError != "" {
		lastRunError = &p.LastRunError
	}

	namePattern := p.NamePattern
	scheduleCron := p.ScheduleCron

	return responses.CleanupPolicyResponse{
		ID:                      p.ID,
		RepositoryID:            p.RepositoryID,
		ProjectID:               p.ProjectID,
		Name:                    p.Name,
		Enabled:                 p.Enabled,
		KeepLastN:               p.KeepLastN,
		KeepSinceDays:           p.KeepSinceDays,
		KeepDownloadedSinceDays: p.KeepDownloadedSinceDays,
		NamePattern:             &namePattern,
		ScheduleCron:            &scheduleCron,
		CreatedAt:               formatTime(p.CreatedAt),
		UpdatedAt:               formatTime(p.UpdatedAt),
		LastRunAt:               formatTimePtr(p.LastRunAt),
		LastRunDeleted:          p.LastRunDeleted,
		LastRunError:            lastRunError,
	}
}
