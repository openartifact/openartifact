// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/crewjam/saml/samlsp"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/config"
	"github.com/openartifact/openartifact/internal/crypto"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/lazyre"
	"github.com/openartifact/openartifact/internal/netutil"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/pkg/logger"
)

var slugRe = lazyre.New(`^[a-z0-9_-]{1,64}$`)

// AdminSSOStore is the part of the database AdminSSOHandler needs.
type AdminSSOStore interface {
	CreateSSOProvider(ctx context.Context, provider *models.SSOProvider) error
	CreateSystemSettingIfAbsent(ctx context.Context, key string, value string) (bool, error)
	DeleteSSOProvider(ctx context.Context, id string) error
	GetSSOProviderBySlug(ctx context.Context, slug string) (*models.SSOProvider, error)
	GetSystemSetting(ctx context.Context, key string) (string, error)
	ListAllSSOProviders(ctx context.Context) ([]*models.SSOProvider, error)
	ListEnabledSSOProviders(ctx context.Context) ([]*models.SSOProvider, error)
	PatchSSOProvider(ctx context.Context, id string, patch database.SSOProviderPatch) (*models.SSOProvider, error)
}

type AdminSSOHandler struct {
	db        AdminSSOStore
	log       *logger.Logger
	evaluator *auth.Evaluator
	baseURL   string
	cfg       *config.Config
}

func NewAdminSSOHandler(
	db AdminSSOStore,
	log *logger.Logger,
	evaluator *auth.Evaluator,
	baseURL string,
	cfg *config.Config,
) *AdminSSOHandler {
	return &AdminSSOHandler{db: db, log: log, evaluator: evaluator, baseURL: baseURL, cfg: cfg}
}

func (h *AdminSSOHandler) RegisterAuthed(authed chi.Router) {
	authed.Post("/api/v1/admin/sso-providers", h.handleCreate)
	authed.Get("/api/v1/admin/sso-providers", h.handleList)
	authed.Get("/api/v1/admin/sso-providers/{slug}", h.handleGet)
	authed.Patch("/api/v1/admin/sso-providers/{slug}", h.handleUpdate)
	authed.Delete("/api/v1/admin/sso-providers/{slug}", h.handleDelete)
	authed.Post("/api/v1/admin/sso-providers/{slug}/test", h.handleTest)
}

func (h *AdminSSOHandler) RegisterPublic(r chi.Router) {
	r.Get("/api/v1/auth/sso/providers", h.handlePublicList)
}

func (h *AdminSSOHandler) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	return requireAdminCode(w, r, h.evaluator, "admin_required")
}

const (
	maxSSOMappingEntries = 256
	maxSSOFieldLen       = 512
)

var errSSOIconInvalid = errors.New("icon must be empty (automatic) or one of the documented icon keys")

var errIdentityURLNotHTTPS = errors.New("URL must use https (http is only allowed for a loopback host)")

// requireHTTPSIdentityURL rejects plain-http IdP trust-root URLs: discovery
// documents, JWKS and SAML metadata carry the signing keys, so a network
// attacker able to alter them could forge identities. http is tolerated only
// for loopback hosts (local development IdPs).
func requireHTTPSIdentityURL(raw string) error {
	if _, err := url.Parse(raw); err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}

	if netutil.IsHTTPSOrLoopbackURL(raw) {
		return nil
	}

	return errIdentityURLNotHTTPS
}

// validateSAMLConfig applies the create-time rules to a SAML config.
func validateSAMLConfig(ctx context.Context, cfg *models.SAMLConfig) error {
	if cfg.IDPMetadataURL == "" && cfg.IDPMetadataXML == "" {
		return errors.New( //nolint:err113 // validation message surfaced to the admin
			"saml_config requires idp_metadata_url or idp_metadata_xml",
		)
	}

	if cfg.IDPMetadataURL != "" {
		if err := requireHTTPSIdentityURL(cfg.IDPMetadataURL); err != nil {
			return fmt.Errorf("saml_config.idp_metadata_url: %w", err)
		}

		if err := netutil.ValidateOutboundURLContext(ctx, cfg.IDPMetadataURL); err != nil {
			return fmt.Errorf("saml_config.idp_metadata_url: %w", err)
		}
	}

	if cfg.IDPMetadataXML != "" {
		if _, err := samlsp.ParseMetadata([]byte(cfg.IDPMetadataXML)); err != nil {
			return fmt.Errorf("saml_config.idp_metadata_xml is not valid IdP metadata: %w", err)
		}
	}

	// 0 means "use the default"; anything else must be a sane interval.
	if s := cfg.IDPMetadataRefreshSeconds; s != 0 &&
		(s < auth.MinIDPMetadataRefreshSeconds || s > auth.MaxIDPMetadataRefreshSeconds) {
		return fmt.Errorf( //nolint:err113 // validation message surfaced to the admin
			"saml_config.idp_metadata_refresh_seconds must be 0 (default) or between %d and %d",
			auth.MinIDPMetadataRefreshSeconds,
			auth.MaxIDPMetadataRefreshSeconds,
		)
	}

	for name, v := range map[string]string{
		"username_attribute": cfg.UsernameAttribute, "email_attribute": cfg.EmailAttribute,
		"name_attribute": cfg.NameAttribute, "groups_attribute": cfg.GroupsAttribute,
	} {
		if err := validateMappingName("saml_config."+name, v); err != nil {
			return err
		}
	}

	return nil
}

func validateMappingName(field, v string) error {
	if len(v) > maxSSOFieldLen || strings.ContainsAny(v, "\r\n\x00") {
		return fmt.Errorf("%s is invalid", field) //nolint:err113 // validation message surfaced to the admin
	}

	return nil
}

// validateStringMap checks a group/permission mapping: bounded size, no empty
// keys or values.
func validateStringMap(field string, m map[string]string) error {
	if len(m) > maxSSOMappingEntries {
		return fmt.Errorf("%s has too many entries", field) //nolint:err113 // validation message surfaced to the admin
	}

	for k, v := range m {
		if k == "" || v == "" || len(k) > maxSSOFieldLen || len(v) > maxSSOFieldLen {
			return fmt.Errorf( //nolint:err113 // validation message surfaced to the admin
				"%s entries must have non-empty keys and values",
				field,
			)
		}
	}

	return nil
}

// validateJSONObjectOrNull accepts only a JSON object or null (claim_mapping).
func validateJSONObjectOrNull(field string, raw json.RawMessage) error {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) {
		return nil
	}

	var m map[string]any
	if err := json.Unmarshal(t, &m); err != nil {
		return fmt.Errorf("%s must be a JSON object", field) //nolint:err113 // validation message surfaced to the admin
	}

	return nil
}

// sealOIDCConfig returns cfg marshalled with the client secret and client key
// encrypted.
func sealOIDCConfig(cfg models.OIDCConfig) (json.RawMessage, error) {
	enc, err := crypto.Encrypt(cfg.ClientSecret)
	if err != nil {
		return nil, fmt.Errorf("encrypt client_secret: %w", err)
	}

	cfg.ClientSecret = enc

	if cfg.ClientKey, err = crypto.Encrypt(cfg.ClientKey); err != nil {
		return nil, fmt.Errorf("encrypt client_key: %w", err)
	}

	b, err := json.Marshal(cfg) //nolint:gosec // G117: the secret is encrypted (or key-less passthrough) for storage
	if err != nil {
		return nil, fmt.Errorf("marshal oidc_config: %w", err)
	}

	return b, nil
}

// prepareCreateConfig validates the kind-specific config of a new provider and
// stores it in its persisted form (the OIDC client secret sealed). It writes the
// error response and returns false when the config is not acceptable.
func (h *AdminSSOHandler) prepareCreateConfig(w http.ResponseWriter, r *http.Request, p *models.SSOProvider) bool {
	switch p.Kind {
	case "oidc":
		var cfg models.OIDCConfig
		if err := json.Unmarshal(p.OIDCConfig, &cfg); err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", "oidc_config requires issuer, client_id and a client authentication")
			return false
		}

		if err := validateOIDCConfig(r.Context(), &cfg); err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
			return false
		}

		sealed, err := sealOIDCConfig(cfg)
		if err != nil {
			h.log.Errorw("admin sso create: seal oidc config", "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to protect client secret")

			return false
		}

		p.OIDCConfig = sealed
		p.SAMLConfig = nil
	case "saml":
		var cfg models.SAMLConfig
		if err := json.Unmarshal(p.SAMLConfig, &cfg); err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", "saml_config requires idp_metadata_url or idp_metadata_xml")
			return false
		}

		if err := validateSAMLConfig(r.Context(), &cfg); err != nil {
			writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
			return false
		}

		p.OIDCConfig = nil
	}

	return true
}

func (h *AdminSSOHandler) handleCreate(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}

	// enabled is optional and defaults to true; an explicit false creates the
	// provider disabled, so it stays off the login page until it is enabled.
	var in struct {
		models.SSOProvider

		Enabled *bool `json:"enabled"`
	}

	if err := decodeJSON(r, &in); err != nil {
		writeBadJSON(w, err)
		return
	}

	body := in.SSOProvider

	if !slugRe().MatchString(body.Slug) {
		writeError(w, http.StatusBadRequest, "validation_failed", "slug must match ^[a-z0-9_-]{1,64}$")
		return
	}

	if body.Kind != "oidc" && body.Kind != "saml" {
		writeError(w, http.StatusBadRequest, "validation_failed", "kind must be 'oidc' or 'saml'")
		return
	}

	if body.DisplayName == "" {
		writeError(w, http.StatusBadRequest, "validation_failed", "display_name is required")
		return
	}

	if !auth.ValidSSOIcon(body.Icon) {
		writeError(w, http.StatusBadRequest, "validation_failed", errSSOIconInvalid.Error())
		return
	}

	if err := validateStringMap("group_mapping", body.GroupMapping); err != nil {
		writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
		return
	}

	if err := validateStringMap("permission_mapping", body.PermissionMapping); err != nil {
		writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
		return
	}

	if err := validateJSONObjectOrNull("claim_mapping", body.ClaimMapping); err != nil {
		writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
		return
	}

	if !h.prepareCreateConfig(w, r, &body) {
		return
	}

	now := time.Now()
	body.ID = uuid.New().String()
	body.CreatedAt = now
	body.UpdatedAt = now
	body.Enabled = in.Enabled == nil || *in.Enabled

	if err := h.db.CreateSSOProvider(r.Context(), &body); err != nil {
		if database.IsUniqueViolation(err) {
			writeError(w, http.StatusConflict, "conflict", "an SSO provider with this slug already exists")
			return
		}

		h.log.Errorw("admin sso create: db error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	auditAdmin(r, audit.ActionSSOProviderCreated, "sso_provider", body.ID, "sso provider "+body.Slug+" created")

	writeJSON(w, http.StatusCreated, h.providerResponse(r.Context(), &body))
}

func (h *AdminSSOHandler) handleList(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}

	providers, err := h.db.ListAllSSOProviders(r.Context())
	if err != nil {
		h.log.Errorw("admin sso list: db error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	resp := make([]any, 0, len(providers))
	for _, p := range providers {
		resp = append(resp, h.providerResponse(r.Context(), p))
	}

	writeJSON(w, http.StatusOK, map[string]any{"providers": resp})
}

func (h *AdminSSOHandler) handlePublicList(w http.ResponseWriter, r *http.Request) {
	providers, err := h.db.ListEnabledSSOProviders(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")
		return
	}

	resp := make([]map[string]any, 0, len(providers))
	for _, p := range providers {
		resp = append(resp, map[string]any{
			"slug":         p.Slug,
			"kind":         p.Kind,
			"display_name": p.DisplayName,
			"icon":         auth.ResolveSSOIcon(p),
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{"providers": resp})
}

func (h *AdminSSOHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}

	slug := urlparams.Vars(r)["slug"]

	provider, err := h.db.GetSSOProviderBySlug(r.Context(), slug)
	if err != nil {
		h.log.Errorw("admin sso get: db error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if provider == nil {
		writeError(w, http.StatusNotFound, "not_found", "SSO provider not found")
		return
	}

	writeJSON(w, http.StatusOK, h.providerResponse(r.Context(), provider))
}

// patchString decodes a JSON string patch field; ok is false on a type error.
func patchString(raw json.RawMessage) (string, bool) {
	var s string
	return s, json.Unmarshal(raw, &s) == nil
}

// patchIcon decodes the icon patch field; valid is false for a non-string or
// an unknown key. The empty string (automatic) is valid.
func patchIcon(raw json.RawMessage) (string, bool) {
	s, ok := patchString(raw)
	return s, ok && auth.ValidSSOIcon(s)
}

func patchBool(raw json.RawMessage) (bool, bool) {
	var b bool
	return b, json.Unmarshal(raw, &b) == nil
}

// isJSONObject reports whether raw is a JSON object (not null/array/scalar).
func isJSONObject(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) > 0 && t[0] == '{'
}

// mergeOIDCPatch overlays the patch onto the stored config: fields absent from
// the patch keep their stored values, and an absent or empty client_secret or
// client_key keeps the stored (encrypted) value, as does sending the stored
// private key again without its certificate. A newly supplied one is encrypted.
// Changing client_auth drops the credentials of the old method, and changing
// federated_source the setting of the old source.
func mergeOIDCPatch(ctx context.Context, stored json.RawMessage, patch json.RawMessage) (json.RawMessage, error) {
	if !isJSONObject(patch) {
		return nil, errors.New("oidc_config must be a JSON object") //nolint:err113 // validation message surfaced to the admin
	}

	var merged models.OIDCConfig
	if len(stored) > 0 {
		if err := json.Unmarshal(stored, &merged); err != nil {
			return nil, fmt.Errorf("stored oidc_config is unreadable: %w", err)
		}
	}

	dropCredentialsOnAuthSwitch(&merged, patch)

	storedSecret, storedKey := merged.ClientSecret, merged.ClientKey

	// Unmarshalling into the populated struct only touches fields present in the patch.
	if err := json.Unmarshal(patch, &merged); err != nil {
		return nil, errors.New("oidc_config has invalid field types") //nolint:err113 // validation message surfaced to the admin
	}

	if merged.ClientSecret == "" {
		merged.ClientSecret = storedSecret
	}

	if merged.ClientKey == "" || auth.IsStoredClientKey(merged.ClientKey, storedKey) {
		merged.ClientKey = storedKey
	}

	// Untouched encrypted credential: keep the ciphertext verbatim (it cannot be
	// validated as plaintext, so validate everything else without it).
	secretKept := merged.ClientSecret != "" && merged.ClientSecret == storedSecret && crypto.IsEncrypted(storedSecret)
	keyKept := merged.ClientKey != "" && merged.ClientKey == storedKey && crypto.IsEncrypted(storedKey)

	if secretKept || keyKept {
		probe := merged
		if secretKept {
			probe.ClientSecret = "placeholder"
		}

		if keyKept {
			probe.ClientKey = ""
		}

		if err := validateOIDCConfig(ctx, &probe); err != nil {
			return nil, err
		}

		b, err := json.Marshal(merged) //nolint:gosec // G117: stored credentials are carried through unchanged (encrypted at rest)
		if err != nil {
			return nil, fmt.Errorf("marshal oidc_config: %w", err)
		}

		return b, nil
	}

	// New credential, or a legacy plaintext one that is sealed on this write.
	if err := validateOIDCConfig(ctx, &merged); err != nil {
		return nil, err
	}

	return sealOIDCConfig(merged)
}

// dropCredentialsOnAuthSwitch clears the credentials of the old client
// authentication method when the patch changes client_auth, and the setting of
// the old source when it changes federated_source: a client that sends only what
// changed (oa apply) cannot know that the old one must go.
func dropCredentialsOnAuthSwitch(merged *models.OIDCConfig, patch json.RawMessage) {
	var peek struct {
		ClientAuth      *string `json:"client_auth"`
		FederatedSource *string `json:"federated_source"`
	}

	if err := json.Unmarshal(patch, &peek); err != nil {
		return
	}

	if peek.ClientAuth != nil {
		if next := (&models.OIDCConfig{ClientAuth: *peek.ClientAuth}).EffectiveClientAuth(); next != merged.EffectiveClientAuth() {
			merged.ClientSecret, merged.ClientKey = "", ""
			merged.FederatedSource, merged.FederatedTokenFile, merged.FederatedAudience = "", "", ""
		}
	}

	if peek.FederatedSource != nil && *peek.FederatedSource != merged.FederatedSource {
		merged.FederatedTokenFile, merged.FederatedAudience = "", ""
	}
}

func mergeSAMLPatch(ctx context.Context, stored json.RawMessage, patch json.RawMessage) (json.RawMessage, error) {
	if !isJSONObject(patch) {
		return nil, errors.New("saml_config must be a JSON object") //nolint:err113 // validation message surfaced to the admin
	}

	var merged models.SAMLConfig
	if len(stored) > 0 {
		if err := json.Unmarshal(stored, &merged); err != nil {
			return nil, fmt.Errorf("stored saml_config is unreadable: %w", err)
		}
	}

	if err := json.Unmarshal(patch, &merged); err != nil {
		return nil, errors.New("saml_config has invalid field types") //nolint:err113 // validation message surfaced to the admin
	}

	if err := validateSAMLConfig(ctx, &merged); err != nil {
		return nil, err
	}

	b, err := json.Marshal(merged)
	if err != nil {
		return nil, fmt.Errorf("marshal saml_config: %w", err)
	}

	return b, nil
}

func (h *AdminSSOHandler) handleUpdate(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}

	slug := urlparams.Vars(r)["slug"]
	ctx := r.Context()

	existing, err := h.db.GetSSOProviderBySlug(ctx, slug)
	if err != nil {
		h.log.Errorw("admin sso update: db get", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if existing == nil {
		writeError(w, http.StatusNotFound, "not_found", "SSO provider not found")
		return
	}

	var patch map[string]json.RawMessage
	if err := decodeJSON(r, &patch); err != nil {
		writeBadJSON(w, err)
		return
	}

	dbPatch, err := buildSSOPatch(ctx, existing, patch)
	if err != nil {
		writeError(w, http.StatusBadRequest, "validation_failed", err.Error())
		return
	}

	existing, err = h.db.PatchSSOProvider(ctx, existing.ID, dbPatch)
	if errors.Is(err, database.ErrSSOProviderChanged) {
		writeError(w, http.StatusConflict, "conflict", "the SSO provider was changed at the same time; reload it and try again")
		return
	}

	if err != nil {
		h.log.Errorw("admin sso update: db update", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if existing == nil {
		writeError(w, http.StatusNotFound, "not_found", "SSO provider not found")
		return
	}

	auditAdmin(r, audit.ActionSSOProviderUpdated, "sso_provider", existing.ID, "sso provider "+existing.Slug+" updated")

	writeJSON(w, http.StatusOK, h.providerResponse(r.Context(), existing))
}

// buildSSOPatch validates patch against the stored provider, exactly as create
// validates, and returns the columns to write. The error's text is the
// validation message for the client.
func buildSSOPatch(
	ctx context.Context, existing *models.SSOProvider, patch map[string]json.RawMessage,
) (database.SSOProviderPatch, error) {
	var out database.SSOProviderPatch

	invalid := func(msg string) (database.SSOProviderPatch, error) {
		return database.SSOProviderPatch{}, errors.New(msg) //nolint:err113 // client validation message
	}

	if v, ok := patch["display_name"]; ok {
		s, ok := patchString(v)
		if !ok || s == "" {
			return invalid("display_name must be a non-empty string")
		}

		out.DisplayName = &s
	}

	if v, ok := patch["icon"]; ok {
		icon, valid := patchIcon(v)
		if !valid {
			return invalid(errSSOIconInvalid.Error())
		}

		out.Icon = &icon
	}

	for field, dst := range map[string]**bool{
		"enabled":              &out.Enabled,
		"auto_provision_users": &out.AutoProvisionUsers,
		"link_by_email":        &out.LinkByEmail,
	} {
		if v, ok := patch[field]; ok {
			b, ok := patchBool(v)
			if !ok {
				return invalid(field + " must be a boolean")
			}

			*dst = &b
		}
	}

	if v, ok := patch["oidc_config"]; ok {
		if existing.Kind != "oidc" {
			return invalid("oidc_config is only valid for oidc providers")
		}

		merged, err := mergeOIDCPatch(ctx, existing.OIDCConfig, v)
		if err != nil {
			return invalid(err.Error())
		}

		out.OIDCConfig = merged
		out.OIDCConfigBase = existing.OIDCConfig
	}

	if v, ok := patch["saml_config"]; ok {
		if existing.Kind != "saml" {
			return invalid("saml_config is only valid for saml providers")
		}

		merged, err := mergeSAMLPatch(ctx, existing.SAMLConfig, v)
		if err != nil {
			return invalid(err.Error())
		}

		out.SAMLConfig = merged
	}

	if v, ok := patch["claim_mapping"]; ok {
		if err := validateJSONObjectOrNull("claim_mapping", v); err != nil {
			return invalid(err.Error())
		}

		out.ClaimMapping = v
	}

	if err := patchMappings(patch, &out); err != nil {
		return invalid(err.Error())
	}

	return out, nil
}

// patchMappings validates the group and permission mapping fields present in
// patch and stores them in out.
func patchMappings(patch map[string]json.RawMessage, out *database.SSOProviderPatch) error {
	for field, dst := range map[string]**map[string]string{
		"group_mapping":      &out.GroupMapping,
		"permission_mapping": &out.PermissionMapping,
	} {
		if v, ok := patch[field]; ok {
			var m map[string]string
			if err := json.Unmarshal(v, &m); err != nil {
				return fmt.Errorf("%s must be an object of strings", field) //nolint:err113 // client validation message
			}

			if err := validateStringMap(field, m); err != nil {
				return err
			}

			*dst = &m
		}
	}

	return nil
}

func (h *AdminSSOHandler) handleDelete(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}

	slug := urlparams.Vars(r)["slug"]
	ctx := r.Context()

	existing, err := h.db.GetSSOProviderBySlug(ctx, slug)
	if err != nil {
		h.log.Errorw("admin sso delete: db get", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if existing == nil {
		writeError(w, http.StatusNotFound, "not_found", "SSO provider not found")
		return
	}

	h.log.Warnw("admin sso: hard deleting SSO provider", "slug", slug, "id", existing.ID)

	if err := h.db.DeleteSSOProvider(ctx, existing.ID); err != nil {
		h.log.Errorw("admin sso delete: db delete", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	auditAdmin(r, audit.ActionSSOProviderDeleted, "sso_provider", existing.ID, "sso provider "+existing.Slug+" deleted")

	writeNoContent(w)
}

func (h *AdminSSOHandler) handleTest(w http.ResponseWriter, r *http.Request) {
	if !h.requireAdmin(w, r) {
		return
	}

	slug := urlparams.Vars(r)["slug"]
	ctx := r.Context()

	existing, err := h.db.GetSSOProviderBySlug(ctx, slug)
	if err != nil {
		h.log.Errorw("admin sso test: db get", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if existing == nil {
		writeError(w, http.StatusNotFound, "not_found", "SSO provider not found")
		return
	}

	switch existing.Kind {
	case "oidc":
		_, err := auth.LoadOIDCProviderRow(ctx, existing, h.baseURL)
		h.writeTestResult(w, existing, err, auth.ErrOIDCDiscoveryFailed, "oidc_discovery_failed")

	case "saml":
		_, err := auth.LoadSAMLProviderRow(ctx, h.db, existing, h.baseURL, h.cfg, h.log)
		h.writeTestResult(w, existing, err, auth.ErrIDPMetadataUnavailable, "idp_metadata_unavailable")

	default:
		writeError(w, http.StatusBadRequest, "unknown_kind", "unknown provider kind")
	}
}

// writeTestResult writes the 200 body of a /test call for a loaded provider.
// A load error matching unreachableErr is reported as unreachableCode, any
// other as load_failed.
func (h *AdminSSOHandler) writeTestResult(
	w http.ResponseWriter, p *models.SSOProvider, loadErr, unreachableErr error, unreachableCode string,
) {
	if loadErr == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "kind": p.Kind})
		return
	}

	h.log.Warnw("admin sso test: "+p.Kind+" load failed", "slug", p.Slug, "error", loadErr)

	if errors.Is(loadErr, unreachableErr) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      false,
			"error":   unreachableCode,
			"message": ssoTestMessage(true),
		})

		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      false,
		"error":   "load_failed",
		"message": ssoTestMessage(false),
	})
}

// providerResponse is the admin view of p, with the icon the login page shows
// and the URL to register with the identity provider.
func (h *AdminSSOHandler) providerResponse(ctx context.Context, p *models.SSOProvider) responses.SSOProviderResponse {
	resp := ssoProviderToResponse(p)
	h.addClientKeyInfo(ctx, p, resp.OIDCConfig)
	resp.ResolvedIcon = auth.ResolveSSOIcon(p)

	if p.Kind == "saml" {
		resp.CallbackURL = auth.SAMLACSURL(h.baseURL, p.Slug)
	} else {
		resp.CallbackURL = auth.OIDCCallbackURL(h.baseURL, p.Slug)
	}

	return resp
}

// addClientKeyInfo publishes the public half of the assertion key of a
// private_key_jwt provider in its oidc_config view: the certificate, the key id,
// the thumbprints and the JWKS an admin registers at the identity provider.
func (h *AdminSSOHandler) addClientKeyInfo(ctx context.Context, p *models.SSOProvider, view map[string]any) {
	if view == nil || view["client_auth"] != models.OIDCClientAuthPrivateKeyJWT {
		return
	}

	var cfg models.OIDCConfig
	if err := json.Unmarshal(p.OIDCConfig, &cfg); err != nil {
		return
	}

	info, err := auth.OIDCClientKeyInfo(ctx, h.db, cfg.ClientKey)
	if err != nil {
		h.log.Warnw("admin sso: client assertion key", "slug", p.Slug, "error", err)
		return
	}

	view["client_certificate"] = info.CertificatePEM
	view["client_key_id"] = info.KeyID
	view["client_cert_sha1_thumbprint"] = info.SHA1Thumbprint
	view["client_cert_sha256_thumbprint"] = info.SHA256Thumbprint
	view["client_jwks"] = info.JWKS
}

func ssoProviderToResponse(p *models.SSOProvider) responses.SSOProviderResponse {
	var oidcCfg map[string]any

	if len(p.OIDCConfig) > 0 {
		var cfg models.OIDCConfig
		if err := json.Unmarshal(p.OIDCConfig, &cfg); err == nil {
			hasSecret := cfg.ClientSecret != ""
			hasKey := cfg.ClientKey != ""
			cfg.ClientSecret, cfg.ClientKey = "", ""
			cfg.ClientAuth = cfg.EffectiveClientAuth()

			if b, err := json.Marshal( //nolint:gosec // G117: ClientSecret is cleared above; the value is never serialized
				cfg,
			); err == nil {
				_ = json.Unmarshal(b, &oidcCfg)
			}

			// Secrets are write-only: report presence, never the value.
			delete(oidcCfg, "client_secret")
			delete(oidcCfg, "client_key")

			if oidcCfg != nil {
				oidcCfg["has_secret"] = hasSecret
				oidcCfg["has_client_key"] = hasKey
			}
		}
	}

	var samlCfg map[string]any
	if len(p.SAMLConfig) > 0 {
		_ = json.Unmarshal(p.SAMLConfig, &samlCfg)
	}

	var claimMapping map[string]any
	if len(p.ClaimMapping) > 0 {
		_ = json.Unmarshal(p.ClaimMapping, &claimMapping)
	}

	return responses.SSOProviderResponse{
		ID:                 p.ID,
		Slug:               p.Slug,
		Kind:               p.Kind,
		DisplayName:        p.DisplayName,
		Icon:               p.Icon,
		Enabled:            p.Enabled,
		OIDCConfig:         oidcCfg,
		SAMLConfig:         samlCfg,
		ClaimMapping:       claimMapping,
		GroupMapping:       p.GroupMapping,
		PermissionMapping:  p.PermissionMapping,
		AutoProvisionUsers: p.AutoProvisionUsers,
		LinkByEmail:        p.LinkByEmail,
		CreatedAt:          formatTime(p.CreatedAt),
		UpdatedAt:          formatTime(p.UpdatedAt),
	}
}

// ssoTestMessage is the fixed /test failure text. The underlying error is
// never echoed: it would turn the endpoint into an SSRF response oracle
// (connection refused vs. TLS vs. blocked address vs. HTTP status).
func ssoTestMessage(unreachable bool) string {
	if unreachable {
		return "the identity provider could not be reached or returned an invalid response; see server logs"
	}

	return "the provider configuration could not be loaded; see server logs"
}
