// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"reflect"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/netutil"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/pkg/logger"
)

// AdminOIDCPoliciesStore is the part of the database AdminOIDCPoliciesHandler needs.
type AdminOIDCPoliciesStore interface {
	CreateOIDCPolicy(ctx context.Context, p *models.OIDCTrustPolicy) (*models.OIDCTrustPolicy, error)
	GetOIDCPolicy(ctx context.Context, id string) (*models.OIDCTrustPolicy, error)
	ListOIDCPolicies(ctx context.Context) ([]*models.OIDCTrustPolicy, error)
	UpdateOIDCPolicy(ctx context.Context, p *models.OIDCTrustPolicy) (*models.OIDCTrustPolicy, error)
	DeleteOIDCPolicy(ctx context.Context, id string) (bool, error)
	GetServiceAccount(ctx context.Context, id string) (*models.User, error)
}

// AdminOIDCPoliciesHandler manages the CI OIDC trust policies that
// POST /api/v1/auth/oidc/exchange evaluates.
type AdminOIDCPoliciesHandler struct {
	db        AdminOIDCPoliciesStore
	log       *logger.Logger
	evaluator *auth.Evaluator
}

func NewAdminOIDCPoliciesHandler(db AdminOIDCPoliciesStore, log *logger.Logger, evaluator *auth.Evaluator) *AdminOIDCPoliciesHandler {
	return &AdminOIDCPoliciesHandler{db: db, log: log, evaluator: evaluator}
}

func (h *AdminOIDCPoliciesHandler) Register(r chi.Router) {
	registerAdminCollection(r, "/api/v1/oidc-trust-policies", h.handleCreate, h.handleList, h.handleGet, h.handlePatch, h.handleDelete)
}

type oidcPolicyResponse struct {
	ID               string                 `json:"id"`
	Name             string                 `json:"name"`
	Issuer           string                 `json:"issuer"`
	Audience         string                 `json:"audience"`
	Conditions       []models.OIDCCondition `json:"conditions"`
	ServiceAccountID string                 `json:"service_account_id"`
	ServiceAccount   string                 `json:"service_account"`
	TokenTTLSeconds  int                    `json:"token_ttl_seconds"`
	Enabled          bool                   `json:"enabled"`
	CreatedBy        string                 `json:"created_by"`
	CreatedAt        string                 `json:"created_at"`
	UpdatedAt        string                 `json:"updated_at"`
	// Discovery is how the issuer's keys are found; its JWKS is public.
	Discovery          models.OIDCDiscovery `json:"discovery"`
	AllowPrivateIssuer bool                 `json:"allow_private_issuer"`
	// TokenKind is the kind of token an exchange through the policy issues:
	// deploy (repository credentials) or access (every right of the account).
	TokenKind string `json:"token_kind"`
}

func oidcPolicyToResponse(p *models.OIDCTrustPolicy) oidcPolicyResponse {
	return oidcPolicyResponse{
		ID: p.ID, Name: p.Name, Issuer: p.Issuer, Audience: p.Audience, Conditions: p.Conditions,
		ServiceAccountID: p.ServiceAccountID, ServiceAccount: p.ServiceAccountName,
		TokenTTLSeconds: p.TokenTTLSeconds, Enabled: p.Enabled, CreatedBy: p.CreatedBy,
		CreatedAt: formatTime(p.CreatedAt), UpdatedAt: formatTime(p.UpdatedAt),
		Discovery:          models.OIDCDiscovery{Mode: p.Discovery.EffectiveMode(), JWKS: p.Discovery.JWKS},
		AllowPrivateIssuer: p.AllowPrivateIssuer,
		TokenKind:          p.EffectiveTokenKind(),
	}
}

// oidcPolicyBody is a create (every field but enabled and token_ttl_seconds
// required) or a patch (any field).
type oidcPolicyBody struct {
	Name             *string                 `json:"name"`
	Issuer           *string                 `json:"issuer"`
	Audience         *string                 `json:"audience"`
	Conditions       *[]models.OIDCCondition `json:"conditions"`
	ServiceAccountID *string                 `json:"service_account_id"`
	TokenTTLSeconds  *int                    `json:"token_ttl_seconds"`
	Enabled          *bool                   `json:"enabled"`
	// Discovery replaces the whole discovery setting (mode and key set).
	Discovery          *models.OIDCDiscovery `json:"discovery"`
	AllowPrivateIssuer *bool                 `json:"allow_private_issuer"`
	TokenKind          *string               `json:"token_kind"`
}

// apply copies the fields the body sets onto p.
func (b *oidcPolicyBody) apply(p *models.OIDCTrustPolicy) {
	if b.Name != nil {
		p.Name = *b.Name
	}

	if b.Issuer != nil {
		p.Issuer = *b.Issuer
	}

	if b.Audience != nil {
		p.Audience = *b.Audience
	}

	if b.Conditions != nil {
		p.Conditions = *b.Conditions
	}

	if b.ServiceAccountID != nil {
		p.ServiceAccountID = *b.ServiceAccountID
	}

	if b.TokenTTLSeconds != nil {
		p.TokenTTLSeconds = *b.TokenTTLSeconds
	}

	if b.Enabled != nil {
		p.Enabled = *b.Enabled
	}

	if b.Discovery != nil {
		p.Discovery = *b.Discovery
	}

	if b.AllowPrivateIssuer != nil {
		p.AllowPrivateIssuer = *b.AllowPrivateIssuer
	}

	if b.TokenKind != nil {
		p.TokenKind = *b.TokenKind
	}
}

// oidcNetworkSetting is what decides whether the server contacts the issuer
// and how: when it changes, the address check of the issuer runs again.
type oidcNetworkSetting struct {
	issuer  string
	mode    string
	private bool
}

func networkSettingOf(p *models.OIDCTrustPolicy) oidcNetworkSetting {
	return oidcNetworkSetting{issuer: p.Issuer, mode: p.Discovery.EffectiveMode(), private: p.AllowPrivateIssuer}
}

// validatePolicy applies the content rules and the checks that need the
// database or the network: when the policy contacts its issuer (any mode but
// static) the issuer must pass the SSRF guard, which allow_private_issuer
// relaxes for private addresses only (checked when the issuer, the mode or that
// flag is new or changed, so an old policy stays editable while its issuer is
// down), and the target must be a service account. A non-empty message is a
// validation failure for the administrator; an error is the database's.
func (h *AdminOIDCPoliciesHandler) validatePolicy(
	ctx context.Context, p *models.OIDCTrustPolicy, networkChanged, trustChanged bool,
) (string, error) {
	// The owner rule is for whom a policy trusts: an update that leaves the
	// issuer and conditions alone (disabling it, say) is not held to it. It is
	// the last check of ValidateOIDCPolicy, so nothing is skipped with it.
	if err := auth.ValidateOIDCPolicy(p); err != nil && (trustChanged || !auth.IsUnpinnedOwner(err)) {
		return err.Error(), nil
	}

	if networkChanged && p.Discovery.Mode != models.OIDCDiscoveryStatic {
		if err := requireHTTPSIdentityURL(p.Issuer); err != nil {
			return "issuer: " + err.Error(), nil //nolint:nilerr // see above
		}

		if err := netutil.ValidateOutboundURLContextWith(ctx, p.Issuer, p.AllowPrivateIssuer); err != nil {
			return "issuer: " + err.Error(), nil //nolint:nilerr // see above
		}
	}

	account, err := h.db.GetServiceAccount(ctx, p.ServiceAccountID)
	if err != nil {
		return "", err //nolint:wrapcheck // logged by the caller
	}

	if account == nil {
		return "service_account_id does not name a service account", nil
	}

	return "", nil
}

func (h *AdminOIDCPoliciesHandler) handleCreate(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r, h.evaluator) {
		return
	}

	var body oidcPolicyBody
	if err := decodeJSON(r, &body); err != nil {
		writeBadJSON(w, err)
		return
	}

	if body.Name == nil || body.Issuer == nil || body.Audience == nil || body.Conditions == nil || body.ServiceAccountID == nil {
		writeError(w, http.StatusBadRequest, "validation_failed",
			"name, issuer, audience, conditions and service_account_id are required")

		return
	}

	policy := &models.OIDCTrustPolicy{Enabled: true}
	body.apply(policy)

	if !isUUIDString(policy.ServiceAccountID) {
		writeError(w, http.StatusBadRequest, "validation_failed", "service_account_id must be a UUID")
		return
	}

	if !h.checkPolicy(w, r, policy, true, true) {
		return
	}

	if p := currentPrincipal(r); p != nil {
		policy.CreatedBy = p.Username
	}

	saved, err := h.db.CreateOIDCPolicy(r.Context(), policy)
	if err != nil {
		h.writeStoreError(w, err, "create")
		return
	}

	auditAdmin(r, audit.ActionOIDCPolicyCreated, "oidc_policy", saved.ID,
		"oidc policy "+saved.Name+" created for service account "+saved.ServiceAccountName+tokenKindNote(saved, ""))

	writeJSON(w, http.StatusCreated, oidcPolicyToResponse(saved))
}

// tokenKindNote is the audit remark about the token kind of a policy: a policy
// issuing access tokens (every right of its service account) is called out when
// it is created or when its kind changes, in either direction. before is the
// kind prior to the change, empty for a new policy.
func tokenKindNote(p *models.OIDCTrustPolicy, before string) string {
	kind := p.EffectiveTokenKind()

	switch {
	case before == "" && kind == models.OIDCTokenKindAccess:
		return "; it issues access tokens (every right of the service account)"
	case before != "" && before != kind:
		return "; token kind changed from " + before + " to " + kind
	}

	return ""
}

// checkPolicy runs validatePolicy and writes the refusal.
func (h *AdminOIDCPoliciesHandler) checkPolicy(
	w http.ResponseWriter, r *http.Request, p *models.OIDCTrustPolicy, networkChanged, trustChanged bool,
) bool {
	msg, err := h.validatePolicy(r.Context(), p, networkChanged, trustChanged)
	if err != nil {
		h.log.Errorw("oidc policy validation lookup failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return false
	}

	if msg != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", msg)
		return false
	}

	return true
}

func (h *AdminOIDCPoliciesHandler) writeStoreError(w http.ResponseWriter, err error, op string) {
	switch {
	case database.IsUniqueViolation(err):
		writeError(w, http.StatusConflict, "conflict", "a trust policy with this name already exists")
	case database.IsForeignKeyViolation(err):
		writeError(w, http.StatusBadRequest, "validation_failed", "service_account_id does not name a service account")
	default:
		h.log.Errorw("oidc policy "+op+" failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")
	}
}

func (h *AdminOIDCPoliciesHandler) handleList(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r, h.evaluator) {
		return
	}

	policies, err := h.db.ListOIDCPolicies(r.Context())
	if err != nil {
		h.log.Errorw("list oidc policies failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	data := make([]oidcPolicyResponse, 0, len(policies))
	for _, p := range policies {
		data = append(data, oidcPolicyToResponse(p))
	}

	writeJSON(w, http.StatusOK, map[string]any{"data": data})
}

func (h *AdminOIDCPoliciesHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r, h.evaluator) {
		return
	}

	policy, ok := h.load(w, r)
	if !ok {
		return
	}

	writeJSON(w, http.StatusOK, oidcPolicyToResponse(policy))
}

// load fetches the policy of the request's {id}, writing 404/500 when it cannot.
func (h *AdminOIDCPoliciesHandler) load(w http.ResponseWriter, r *http.Request) (*models.OIDCTrustPolicy, bool) {
	policy, err := h.db.GetOIDCPolicy(r.Context(), urlparams.Vars(r)["id"])
	if err != nil {
		h.log.Errorw("get oidc policy failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return nil, false
	}

	if policy == nil {
		writeError(w, http.StatusNotFound, "not_found", "trust policy not found")
		return nil, false
	}

	return policy, true
}

func (h *AdminOIDCPoliciesHandler) handlePatch(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r, h.evaluator) {
		return
	}

	var body oidcPolicyBody
	if err := decodeJSON(r, &body); err != nil {
		writeBadJSON(w, err)
		return
	}

	policy, ok := h.load(w, r)
	if !ok {
		return
	}

	before := networkSettingOf(policy)
	kindBefore := policy.EffectiveTokenKind()
	issuerBefore, conditionsBefore := policy.Issuer, policy.Conditions

	body.apply(policy)

	if !isUUIDString(policy.ServiceAccountID) {
		writeError(w, http.StatusBadRequest, "validation_failed", "service_account_id must be a UUID")
		return
	}

	trustChanged := policy.Issuer != issuerBefore || !reflect.DeepEqual(policy.Conditions, conditionsBefore)

	if !h.checkPolicy(w, r, policy, networkSettingOf(policy) != before, trustChanged) {
		return
	}

	saved, err := h.db.UpdateOIDCPolicy(r.Context(), policy)
	if err != nil {
		h.writeStoreError(w, err, "update")
		return
	}

	if saved == nil {
		writeError(w, http.StatusNotFound, "not_found", "trust policy not found")
		return
	}

	auditAdmin(
		r,
		audit.ActionOIDCPolicyUpdated,
		"oidc_policy",
		saved.ID,
		"oidc policy "+saved.Name+" updated"+tokenKindNote(saved, kindBefore),
	)

	writeJSON(w, http.StatusOK, oidcPolicyToResponse(saved))
}

func (h *AdminOIDCPoliciesHandler) handleDelete(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r, h.evaluator) {
		return
	}

	policy, ok := h.load(w, r)
	if !ok {
		return
	}

	deleted, err := h.db.DeleteOIDCPolicy(r.Context(), policy.ID)
	if err != nil {
		h.log.Errorw("delete oidc policy failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if !deleted {
		writeError(w, http.StatusNotFound, "not_found", "trust policy not found")
		return
	}

	auditAdmin(r, audit.ActionOIDCPolicyDeleted, "oidc_policy", policy.ID, "oidc policy "+policy.Name+" deleted")

	writeNoContent(w)
}
