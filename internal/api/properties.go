// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/license"
	"github.com/openartifact/openartifact/internal/licensepolicy"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/internal/webhook"
	"github.com/openartifact/openartifact/pkg/logger"
)

type PropertiesHandler struct {
	repoAccess

	licenses  artifactLicenseSource
	publisher webhook.Publisher
	db        LicenseStore
}

// WithPublisher enables the scan.completed and quarantine.changed webhook
// events of the license policy evaluation a license property triggers.
func (h *PropertiesHandler) WithPublisher(p webhook.Publisher) *PropertiesHandler {
	h.publisher = p
	return h
}

// NewPropertiesHandler returns the artifact properties handler. blobs is the
// store read to re-evaluate license policies on the artifact's own declared
// licenses when a license property changes.
func NewPropertiesHandler(log *logger.Logger, db LicenseStore, blobs storage.BlobStore) *PropertiesHandler {
	return &PropertiesHandler{
		repoAccess: newRepoAccess(db, log, nil),
		licenses:   artifactLicenseSource{db: db, blobs: blobs, log: log, detector: license.NewDetector(log)}, db: db,
	}
}

// validatePropertyKey returns a message for an unusable property key, or "".
func validatePropertyKey(key string) string {
	switch {
	case key == "":
		return "property key must not be empty"
	case len(key) > maxPropertyKeyLen:
		return "property key is too long (max 255 bytes)"
	}

	return plainTextProblem("property key", key)
}

// decodeProperties reads a properties request body and validates it. The body
// is a flat string map, or the same map wrapped as {"properties": {...}} (the
// shape the web UI sends). On failure it answers 400 (413 for an oversize
// body) and reports false.
func decodeProperties(w http.ResponseWriter, r *http.Request) (map[string]string, bool) {
	var raw map[string]json.RawMessage
	if err := decodeJSON(r, &raw); err != nil {
		writeBadJSON(w, err)
		return nil, false
	}

	props, msg := validateProperties(raw)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "bad_request", msg)
		return nil, false
	}

	return props, true
}

// validateProperties turns a decoded properties body into a string map. It
// returns a client-facing message on failure.
func validateProperties(raw map[string]json.RawMessage) (map[string]string, string) {
	if inner, ok := raw["properties"]; ok && len(raw) == 1 {
		var wrapped map[string]json.RawMessage
		if json.Unmarshal(inner, &wrapped) == nil && wrapped != nil {
			raw = wrapped
		}
	}

	if len(raw) > maxPropertyCount {
		return nil, "too many properties (max " + strconv.Itoa(maxPropertyCount) + ")"
	}

	props := make(map[string]string, len(raw))

	for key, rawValue := range raw {
		if msg := validatePropertyKey(key); msg != "" {
			return nil, msg
		}

		var value string
		if err := json.Unmarshal(rawValue, &value); err != nil {
			return nil, "property values must be strings"
		}

		if len(value) > maxPropertyValueLen {
			return nil, "property value is too long (max 4096 bytes)"
		}

		if !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return nil, "property value must be valid UTF-8 without NUL bytes"
		}

		props[key] = value
	}

	return props, ""
}

func (h *PropertiesHandler) RegisterRoutes(r chi.Router, pathPrefix string) {
	r.Get(pathPrefix+"/artifacts/{artifact_id}/properties", h.handleGetProperties)
	r.Put(pathPrefix+"/artifacts/{artifact_id}/properties", h.handleSetProperties)
	r.Patch(pathPrefix+"/artifacts/{artifact_id}/properties", h.handlePatchProperties)
	r.Delete(pathPrefix+"/artifacts/{artifact_id}/properties/{key}", h.handleDeleteProperty)
	r.Get(pathPrefix+"/artifacts/search", h.handleSearchByProperty)
}

// artifactIDParam decodes and validates the URL-encoded {artifact_id}; it
// answers 400 and reports false when it is unusable.
func artifactIDParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	artifactID, err := url.PathUnescape(urlparams.Vars(r)["artifact_id"])
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid artifact_id")
		return "", false
	}

	if msg := validateArtifactID(artifactID); msg != "" {
		writeError(w, http.StatusBadRequest, "bad_request", msg)
		return "", false
	}

	return artifactID, true
}

func (h *PropertiesHandler) handleGetProperties(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	artifactID, ok := artifactIDParam(w, r)
	if !ok {
		return
	}

	repo, ok := h.loadRepo(w, r, "get properties")
	if !ok {
		return
	}

	props, err := h.db.ListArtifactProperties(ctx, repo.ID, artifactID)
	if err != nil {
		h.dbError(w, "get properties: db error", err)
		return
	}

	if props == nil {
		props = make(map[string]string)
	}

	writeJSON(w, http.StatusOK, props)
}

func (h *PropertiesHandler) handleSetProperties(w http.ResponseWriter, r *http.Request) {
	artifactID, ok := artifactIDParam(w, r)
	if !ok {
		return
	}

	repo, ok := h.loadRepo(w, r, "set properties")
	if !ok {
		return
	}

	body, ok := decodeProperties(w, r)
	if !ok {
		return
	}

	// Replace atomically: delete-all + insert in one transaction so a failure
	// midway can never leave the artifact with a partial property set.
	if err := h.db.SetArtifactProperties(r.Context(), repo.ID, artifactID, body, true); err != nil {
		h.dbError(w, "set properties: db error", err)
		return
	}

	if !h.applyLicensePolicy(w, r, repo, artifactID, body) {
		return
	}

	writeJSON(w, http.StatusOK, body)
}

// applyLicensePolicy re-evaluates the license policies of an artifact whose
// license properties were just written, quarantining it when a blocking policy
// is violated (this is how a license that is only known after upload, e.g. for
// raw or imported artifacts, takes effect). It does nothing when props carry no
// license key. It returns false after answering 500 when the evaluation failed:
// the properties are stored, and repeating the request repeats the evaluation.
func (h *PropertiesHandler) applyLicensePolicy(
	w http.ResponseWriter,
	r *http.Request,
	repo *models.Repository,
	artifactID string,
	props map[string]string,
) bool {
	touched := false

	for key := range props {
		if license.IsLicenseKey(key) {
			touched = true
			break
		}
	}

	if !touched {
		return true
	}

	ctx := r.Context()

	resolved, err := h.licenses.licenses(ctx, repo.ID, artifactID)
	if writeLicenseSourceError(w, err, "properties saved, but ") {
		return false
	}

	var prior, result *models.LicenseScanResult

	if err == nil {
		prior, err = priorLicenseScan(ctx, h.db, h.publisher, repo.ID, artifactID)
	}

	if err == nil {
		result, _, err = licensepolicy.Record(ctx, h.db, h.log, repo.ID, artifactID, resolved.Licenses, resolved.Source, resolved.Added...)
	}

	if err != nil {
		h.log.Errorw("properties: license policy evaluation failed", "repository_id", repo.ID, "artifact_id", artifactID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "properties saved, but the license policy could not be evaluated")

		return false
	}

	announceLicenseScan(ctx, h.publisher, repo, prior, result, actorOf(r))

	return true
}

func (h *PropertiesHandler) handlePatchProperties(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	artifactID, ok := artifactIDParam(w, r)
	if !ok {
		return
	}

	repo, ok := h.loadRepo(w, r, "patch properties")
	if !ok {
		return
	}

	body, ok := decodeProperties(w, r)
	if !ok {
		return
	}

	// Upsert all properties in one transaction.
	if err := h.db.SetArtifactProperties(ctx, repo.ID, artifactID, body, false); err != nil {
		h.dbError(w, "patch properties: db error setting properties", err)
		return
	}

	if !h.applyLicensePolicy(w, r, repo, artifactID, body) {
		return
	}

	// Return all properties
	props, err := h.db.ListArtifactProperties(ctx, repo.ID, artifactID)
	if err != nil {
		h.dbError(w, "patch properties: db error getting properties", err)
		return
	}

	if props == nil {
		props = make(map[string]string)
	}

	writeJSON(w, http.StatusOK, props)
}

func (h *PropertiesHandler) handleDeleteProperty(w http.ResponseWriter, r *http.Request) {
	artifactID, ok := artifactIDParam(w, r)
	if !ok {
		return
	}

	repo, ok := h.loadRepo(w, r, "delete property")
	if !ok {
		return
	}

	key := urlparams.Vars(r)["key"]
	if msg := validatePropertyKey(key); msg != "" {
		writeError(w, http.StatusBadRequest, "bad_request", msg)
		return
	}

	if err := h.db.DeleteArtifactProperty(r.Context(), repo.ID, artifactID, key); err != nil {
		h.dbError(w, "delete property: db error", err)
		return
	}

	writeNoContent(w)
}

func (h *PropertiesHandler) handleSearchByProperty(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	value := r.URL.Query().Get("value")

	if key == "" || value == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "key and value query parameters are required")
		return
	}

	if len(key) > maxPropertyKeyLen || len(value) > maxPropertyValueLen {
		writeError(w, http.StatusBadRequest, "bad_request", "key or value is too long")
		return
	}

	repo, ok := h.loadRepo(w, r, "search by property")
	if !ok {
		return
	}

	matches, err := h.db.SearchByProperty(r.Context(), repo.ID, key, value)
	if err != nil {
		h.dbError(w, "search by property: db error", err)
		return
	}

	writeJSON(w, http.StatusOK, propertySearchResponse(matches))
}

// propertySearchArtifact is one entry of the artifacts list of a property search: always
// the id, plus the name, version and format of the stored file or docker tag it names, when
// it names one.
type propertySearchArtifact struct {
	ArtifactID string  `json:"artifact_id"`
	Name       *string `json:"name,omitempty"`
	Version    *string `json:"version,omitempty"`
	Format     *string `json:"format,omitempty"`
}

// propertySearchResponse keeps artifact_ids as it was and adds artifacts next to it.
func propertySearchResponse(matches []models.PropertyMatch) map[string]any {
	ids := make([]string, 0, len(matches))
	artifacts := make([]propertySearchArtifact, 0, len(matches))

	for _, m := range matches {
		ids = append(ids, m.ArtifactID)
		artifacts = append(artifacts, propertySearchArtifact{
			ArtifactID: m.ArtifactID, Name: m.Name, Version: m.Version, Format: m.Format,
		})
	}

	return map[string]any{"artifact_ids": ids, "artifacts": artifacts}
}
