// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/crypto"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/issues"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/pkg/logger"
)

// IssueConnectorsStore is the part of the database IssueConnectorsHandler needs.
type IssueConnectorsStore interface {
	repoAccessStore
	CountIssueLinksByStatus(ctx context.Context, connectorID string) (map[string]int64, error)
	CreateIssueConnector(ctx context.Context, c *models.IssueConnector) error
	DeleteIssueConnector(ctx context.Context, id string) (bool, error)
	GetIssueConnector(ctx context.Context, id string) (*models.IssueConnector, error)
	ListIssueConnectors(ctx context.Context) ([]*models.IssueConnector, error)
	ListIssueLinks(ctx context.Context, connectorID, status string, limit int) ([]*models.IssueLink, error)
	PatchIssueConnector(ctx context.Context, id string, patch database.IssueConnectorPatch) (*models.IssueConnector, error)
	RetryFailedIssueLinks(ctx context.Context, connectorID string) (int64, error)
}

// IssueConnectorsHandler manages the issue tracker connectors (administrators
// only): where findings are sent, with which credential, and the delivery
// status of every issue.
type IssueConnectorsHandler struct {
	repoAccess

	db IssueConnectorsStore
	// client is the HTTP client of the connection test; nil is the SSRF-safe one.
	client *http.Client
}

// NewIssueConnectorsHandler creates the handler.
func NewIssueConnectorsHandler(db IssueConnectorsStore, log *logger.Logger, evaluator *auth.Evaluator) *IssueConnectorsHandler {
	return &IssueConnectorsHandler{repoAccess: newRepoAccess(db, log, evaluator), db: db}
}

// RegisterAuthed registers the admin routes.
func (h *IssueConnectorsHandler) RegisterAuthed(r chi.Router) {
	const base = "/api/v1/admin/issue-connectors"

	r.Get(base, h.handleList)
	r.Post(base, h.handleCreate)
	r.With(requireUUIDParams("id")).Get(base+"/{id}", h.handleGet)
	r.With(requireUUIDParams("id")).Patch(base+"/{id}", h.handlePatch)
	r.With(requireUUIDParams("id")).Delete(base+"/{id}", h.handleDelete)
	r.With(requireUUIDParams("id")).Get(base+"/{id}/links", h.handleListLinks)
	r.With(requireUUIDParams("id")).Post(base+"/{id}/test", h.handleTest)
	r.With(requireUUIDParams("id")).Post(base+"/{id}/retry", h.handleRetry)
}

const (
	maxIssueConnectorTextLen    = 255
	maxIssueConnectorCredential = 4096
	defaultIssueConnectorTries  = 5
	maxIssueConnectorTries      = 20
	defaultIssueLinkLimit       = 100
	maxIssueLinkLimit           = 500
)

func issueConnectorToResponse(c *models.IssueConnector) responses.IssueConnectorResponse {
	var repoID *string
	if c.RepositoryID != "" {
		repoID = &c.RepositoryID
	}

	labels := c.Labels
	if labels == nil {
		labels = []string{}
	}

	return responses.IssueConnectorResponse{
		ID: c.ID, RepositoryID: repoID, Name: c.Name, Kind: c.Kind, Enabled: c.Enabled, BaseURL: c.BaseURL,
		Project: c.Project, IssueType: c.IssueType, CloseTransition: c.CloseTransition, Username: c.Username,
		HasCredentials: c.CredentialsEnc != "", Labels: labels, MinSeverity: c.MinSeverity, MaxRetries: c.MaxRetries,
		CreatedAt: formatTime(c.CreatedAt), UpdatedAt: formatTime(c.UpdatedAt),
	}
}

func issueLinkToResponse(l *models.IssueLink) responses.IssueLinkResponse {
	artifact := l.Finding.Name
	if l.Finding.Version != "" {
		artifact += "@" + l.Finding.Version
	}

	var next *string
	if l.Status == models.IssueLinkPending {
		next = formatTimePtr(&l.NextAttempt)
	}

	return responses.IssueLinkResponse{
		ID: l.ID, RepositoryID: l.RepositoryID, ArtifactID: l.ArtifactID, Advisory: l.Finding.ID,
		Severity: l.Finding.Severity, Artifact: artifact, DesiredState: l.DesiredState, SyncedState: l.SyncedState,
		Status: l.Status, Attempts: l.Attempts, NextAttemptAt: next, LastError: l.LastError, IssueKey: l.ExternalKey,
		IssueURL: l.ExternalURL, LastSyncedAt: formatTimePtr(l.LastSyncedAt), UpdatedAt: formatTime(l.UpdatedAt),
	}
}

// encryptIssueCredentials validates and encrypts a write-only tracker credential.
// A validationError is for the client; any other error is an internal one.
func encryptIssueCredentials(credentials string) (string, error) {
	if strings.TrimSpace(credentials) == "" {
		return "", validationError("credentials must not be empty")
	}

	if len(credentials) > maxIssueConnectorCredential {
		return "", validationError("credentials are too long")
	}

	if err := crypto.CheckPlaintext(credentials); err != nil {
		return "", validationError("credentials must be the plaintext token")
	}

	return crypto.Encrypt(credentials) //nolint:wrapcheck // internal, logged by the caller
}

// credentialsFailed answers a failed encryptIssueCredentials.
func (h *IssueConnectorsHandler) credentialsFailed(w http.ResponseWriter, op string, err error) {
	if ve, ok := errors.AsType[validationError](err); ok {
		writeError(w, http.StatusBadRequest, "validation_failed", ve.Error())
		return
	}

	h.log.Errorw(op+": credential encryption failed", "error", err)
	writeError(w, http.StatusInternalServerError, "internal_error", "failed to store the credentials")
}

func checkIssueConnectorText(field, value string, required bool) string {
	value = strings.TrimSpace(value)
	if required && value == "" {
		return field + " is required"
	}

	if len(value) > maxIssueConnectorTextLen {
		return field + " is too long"
	}

	return ""
}

func (h *IssueConnectorsHandler) loadConnector(w http.ResponseWriter, r *http.Request) *models.IssueConnector {
	if !h.adminGate(w, r) {
		return nil
	}

	c, err := h.db.GetIssueConnector(r.Context(), urlparams.Vars(r)["id"])
	if err != nil {
		h.dbError(w, "get issue connector: db error", err)
		return nil
	}

	if c == nil {
		writeError(w, http.StatusNotFound, "not_found", "issue connector not found")
		return nil
	}

	return c
}

func (h *IssueConnectorsHandler) handleList(w http.ResponseWriter, r *http.Request) {
	if !h.adminGate(w, r) {
		return
	}

	list, err := h.db.ListIssueConnectors(r.Context())
	if err != nil {
		h.dbError(w, "list issue connectors: db error", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"connectors": mapList(list, issueConnectorToResponse)})
}

func (h *IssueConnectorsHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	c := h.loadConnector(w, r)
	if c == nil {
		return
	}

	resp := issueConnectorToResponse(c)

	counts, err := h.db.CountIssueLinksByStatus(r.Context(), c.ID)
	if err != nil {
		h.dbError(w, "count issue links: db error", err)
		return
	}

	resp.Links = map[string]int64{
		models.IssueLinkPending: counts[models.IssueLinkPending],
		models.IssueLinkSynced:  counts[models.IssueLinkSynced],
		models.IssueLinkFailed:  counts[models.IssueLinkFailed],
	}

	writeJSON(w, http.StatusOK, resp)
}

type issueConnectorCreateRequest struct {
	Name            string   `json:"name"`
	Kind            string   `json:"kind"`
	Repository      string   `json:"repository"`
	Enabled         *bool    `json:"enabled"`
	BaseURL         string   `json:"base_url"`
	Project         string   `json:"project"`
	IssueType       string   `json:"issue_type"`
	CloseTransition string   `json:"close_transition"`
	Username        string   `json:"username"`
	Credentials     string   `json:"credentials"`
	Labels          []string `json:"labels"`
	MinSeverity     string   `json:"min_severity"`
	MaxRetries      *int     `json:"max_retries"`
}

// build validates the request and turns it into the connector to store (the
// repository and credentials are the caller's). It returns the validation
// message, or "".
func (req *issueConnectorCreateRequest) build(ctx context.Context) (*models.IssueConnector, string) {
	name := strings.TrimSpace(req.Name)

	if msg := checkIssueConnectorText("name", name, true); msg != "" {
		return nil, msg
	}

	if !issues.IsKind(req.Kind) {
		return nil, "unknown kind " + req.Kind + "; valid kinds: " + strings.Join(issues.Kinds(), ", ")
	}

	baseURL, err := issues.NormalizeBaseURL(ctx, req.Kind, req.BaseURL)
	if err != nil {
		return nil, err.Error()
	}

	project := strings.TrimSpace(req.Project)
	if err := issues.ValidateProject(req.Kind, project); err != nil {
		return nil, err.Error()
	}

	for _, f := range [][2]string{
		{"issue_type", req.IssueType}, {"close_transition", req.CloseTransition}, {"username", req.Username},
	} {
		if msg := checkIssueConnectorText(f[0], f[1], false); msg != "" {
			return nil, msg
		}
	}

	labels, err := issues.NormalizeLabels(req.Labels)
	if err != nil {
		return nil, err.Error()
	}

	severity := cmp.Or(req.MinSeverity, issues.SeverityHigh)
	if !issues.IsSeverity(severity) {
		return nil, "unknown min_severity " + severity + "; valid values: " + strings.Join(issues.Severities(), ", ")
	}

	c := &models.IssueConnector{
		Name: name, Kind: req.Kind, Enabled: req.Enabled == nil || *req.Enabled, BaseURL: baseURL, Project: project,
		IssueType: strings.TrimSpace(req.IssueType), CloseTransition: strings.TrimSpace(req.CloseTransition),
		Username: strings.TrimSpace(req.Username), Labels: labels, MinSeverity: severity, MaxRetries: defaultIssueConnectorTries,
	}

	if req.MaxRetries != nil {
		c.MaxRetries = clampInt(*req.MaxRetries, 0, maxIssueConnectorTries)
	}

	return c, ""
}

func (h *IssueConnectorsHandler) handleCreate(w http.ResponseWriter, r *http.Request) {
	if !h.adminGate(w, r) {
		return
	}

	var req issueConnectorCreateRequest

	if !decodeWebhookBody(w, r, &req) {
		return
	}

	conn, msg := req.build(r.Context())
	if msg != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", msg)
		return
	}

	enc, err := encryptIssueCredentials(req.Credentials)
	if err != nil {
		h.credentialsFailed(w, "create issue connector", err)
		return
	}

	conn.CredentialsEnc = enc

	if name := strings.TrimSpace(req.Repository); name != "" {
		repo, err := h.db.GetRepositoryByName(r.Context(), name)
		if err != nil {
			h.dbError(w, "create issue connector: db error getting repo", err)
			return
		}

		if repo == nil {
			writeError(w, http.StatusBadRequest, "validation_failed", "repository "+name+" does not exist")
			return
		}

		conn.RepositoryID = repo.ID
	}

	if err := h.db.CreateIssueConnector(r.Context(), conn); err != nil {
		if database.IsUniqueViolation(err) {
			writeError(w, http.StatusConflict, "conflict", "an issue connector with this name already exists")
			return
		}

		h.dbError(w, "create issue connector: db error", err)

		return
	}

	writeJSON(w, http.StatusCreated, issueConnectorToResponse(conn))
}

// issueConnectorPatchRequest is the PATCH body: omitted fields are left
// unchanged. The kind, project and repository of a connector never change,
// because the issues it opened belong to them.
type issueConnectorPatchRequest struct {
	Name            *string   `json:"name"`
	Enabled         *bool     `json:"enabled"`
	BaseURL         *string   `json:"base_url"`
	IssueType       *string   `json:"issue_type"`
	CloseTransition *string   `json:"close_transition"`
	Username        *string   `json:"username"`
	Credentials     *string   `json:"credentials"`
	Labels          *[]string `json:"labels"`
	MinSeverity     *string   `json:"min_severity"`
	MaxRetries      *int      `json:"max_retries"`
}

// build validates the set fields against the stored connector and returns the
// columns to write, or the validation message.
func (req *issueConnectorPatchRequest) build(ctx context.Context, kind string) (database.IssueConnectorPatch, string) {
	patch := database.IssueConnectorPatch{Enabled: req.Enabled}

	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if msg := checkIssueConnectorText("name", name, true); msg != "" {
			return patch, msg
		}

		patch.Name = &name
	}

	if req.BaseURL != nil {
		baseURL, err := issues.NormalizeBaseURL(ctx, kind, *req.BaseURL)
		if err != nil {
			return patch, err.Error()
		}

		patch.BaseURL = &baseURL
	}

	for _, f := range []struct {
		field string
		in    *string
		out   **string
	}{
		{"issue_type", req.IssueType, &patch.IssueType},
		{"close_transition", req.CloseTransition, &patch.CloseTransition},
		{"username", req.Username, &patch.Username},
	} {
		if f.in == nil {
			continue
		}

		value := strings.TrimSpace(*f.in)
		if msg := checkIssueConnectorText(f.field, value, false); msg != "" {
			return patch, msg
		}

		*f.out = &value
	}

	if req.Labels != nil {
		labels, err := issues.NormalizeLabels(*req.Labels)
		if err != nil {
			return patch, err.Error()
		}

		patch.Labels = labels
	}

	if req.MinSeverity != nil {
		if !issues.IsSeverity(*req.MinSeverity) {
			return patch, "unknown min_severity " + *req.MinSeverity + "; valid values: " + strings.Join(issues.Severities(), ", ")
		}

		patch.MinSeverity = req.MinSeverity
	}

	if req.MaxRetries != nil {
		n := clampInt(*req.MaxRetries, 0, maxIssueConnectorTries)
		patch.MaxRetries = &n
	}

	return patch, ""
}

func (h *IssueConnectorsHandler) handlePatch(w http.ResponseWriter, r *http.Request) {
	c := h.loadConnector(w, r)
	if c == nil {
		return
	}

	var req issueConnectorPatchRequest

	if !decodeWebhookBody(w, r, &req) {
		return
	}

	patch, msg := req.build(r.Context(), c.Kind)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", msg)
		return
	}

	if req.Credentials != nil {
		enc, err := encryptIssueCredentials(*req.Credentials)
		if err != nil {
			h.credentialsFailed(w, "update issue connector", err)
			return
		}

		patch.SetCredentials, patch.CredentialsEnc = true, enc
	}

	updated, err := h.db.PatchIssueConnector(r.Context(), c.ID, patch)
	if err != nil {
		if database.IsUniqueViolation(err) {
			writeError(w, http.StatusConflict, "conflict", "an issue connector with this name already exists")
			return
		}

		h.dbError(w, "update issue connector: db error", err)

		return
	}

	if updated == nil {
		writeError(w, http.StatusNotFound, "not_found", "issue connector not found")
		return
	}

	writeJSON(w, http.StatusOK, issueConnectorToResponse(updated))
}

func (h *IssueConnectorsHandler) handleDelete(w http.ResponseWriter, r *http.Request) {
	c := h.loadConnector(w, r)
	if c == nil {
		return
	}

	if _, err := h.db.DeleteIssueConnector(r.Context(), c.ID); err != nil {
		h.dbError(w, "delete issue connector: db error", err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *IssueConnectorsHandler) handleListLinks(w http.ResponseWriter, r *http.Request) {
	c := h.loadConnector(w, r)
	if c == nil {
		return
	}

	status := r.URL.Query().Get("status")
	switch status {
	case "", models.IssueLinkPending, models.IssueLinkSynced, models.IssueLinkFailed:
	default:
		writeError(w, http.StatusBadRequest, "validation_failed", "status must be pending, synced or failed")
		return
	}

	limit := parseIntClamp(r.URL.Query().Get("limit"), defaultIssueLinkLimit, 1, maxIssueLinkLimit)

	links, err := h.db.ListIssueLinks(r.Context(), c.ID, status, limit)
	if err != nil {
		h.dbError(w, "list issue links: db error", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"links": mapList(links, issueLinkToResponse)})
}

// handleTest checks that the stored credential reaches the connector's project.
// A failure is a 200 with ok=false and the tracker's own message: the
// administrator is the one who has to fix the setting.
func (h *IssueConnectorsHandler) handleTest(w http.ResponseWriter, r *http.Request) {
	c := h.loadConnector(w, r)
	if c == nil {
		return
	}

	credential, err := crypto.Decrypt(c.CredentialsEnc)
	if err != nil {
		h.log.Errorw("test issue connector: decrypt credentials failed", "connector_id", c.ID, "error", err)
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": "the stored credentials cannot be decrypted"})

		return
	}

	tracker, err := issues.NewTracker(c, credential, h.client)
	if err == nil {
		err = tracker.Check(r.Context())
	}

	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleRetry makes the failed links of a connector due again.
func (h *IssueConnectorsHandler) handleRetry(w http.ResponseWriter, r *http.Request) {
	c := h.loadConnector(w, r)
	if c == nil {
		return
	}

	n, err := h.db.RetryFailedIssueLinks(r.Context(), c.ID)
	if err != nil {
		h.dbError(w, "retry issue links: db error", err)
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]any{"retried": n})
}
