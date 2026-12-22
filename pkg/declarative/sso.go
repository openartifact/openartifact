// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package declarative

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

const ssoPath = "/api/v1/admin/sso-providers"

// ssoSlugRe mirrors the slug rule of the server.
var ssoSlugRe = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// ssoOIDCSecret is the dotted path of the OIDC client secret.
const ssoOIDCSecret = "oidc_config.client_secret" //nolint:gosec // field path, not a credential

// ssoOIDCKey is the dotted path of the optional private_key_jwt private key.
const ssoOIDCKey = "oidc_config.client_key"

// ssoCreateKeys are the spec fields POST /admin/sso-providers accepts besides
// the slug.
func ssoCreateKeys() []string {
	return []string{
		"kind", "display_name", "icon", "enabled", "oidc_config", "saml_config", "claim_mapping",
		"group_mapping", "permission_mapping", "auto_provision_users", "link_by_email",
	}
}

var errSSOInvalid = errors.New("invalid SSOProvider")

// ssoKind implements the SSOProvider manifest kind.
type ssoKind struct{}

// NewSSOProviderKind returns the SSOProvider kind. Its natural key is the
// provider slug (metadata.name); the slug and the provider kind are immutable.
func NewSSOProviderKind() Kind { return ssoKind{} }

func (ssoKind) Name() string { return KindSSOProvider }

func (ssoKind) Rank() int { return 60 }

func (ssoKind) MetaKeys() []string { return nil }

func (ssoKind) Key(o *Object) string { return o.Name }

func (ssoKind) Order(*Object) int { return 0 }

func (ssoKind) Refs(*Object) []Ref { return nil }

func ssoStr() *Field { return &Field{Type: TString} }

func ssoStrSet(nullable bool) *Field {
	return &Field{Type: TSet, Nullable: nullable, Elem: &Field{Type: TString}}
}

func ssoBool() *Field { return &Field{Type: TBool} }

func ssoStringMap() *Field { return &Field{Type: TMap, Elem: &Field{Type: TString}} }

// ssoOIDCFields is the schema of every field of the server's OIDCConfig.
func ssoOIDCFields() map[string]*Field {
	return map[string]*Field{
		"type":                   {Type: TString, Enum: []string{"", "github", "oauth2"}},
		"dex_connector_id":       ssoStr(),
		"issuer":                 ssoStr(),
		"client_id":              ssoStr(),
		"client_secret":          {Type: TString, Secret: true},
		"client_auth":            {Type: TString, Enum: []string{"client_secret", "private_key_jwt", "federated"}},
		"client_key":             {Type: TString, Secret: true},
		"federated_source":       {Type: TString, Enum: []string{"", "file", "aws_sts"}},
		"federated_token_file":   ssoStr(),
		"federated_audience":     ssoStr(),
		"scopes":                 ssoStrSet(true),
		"username_claim":         ssoStr(),
		"email_claim":            ssoStr(),
		"name_claim":             ssoStr(),
		"groups_claim":           ssoStr(),
		"allowed_tenants":        ssoStrSet(false),
		"hosted_domain":          ssoStr(),
		"require_email_verified": ssoBool(),
		"graph_groups":           ssoBool(),
		"graph_endpoint":         ssoStr(),
		"authorization_url":      ssoStr(),
		"token_url":              ssoStr(),
		"userinfo_url":           ssoStr(),
		"auth_base_url":          ssoStr(),
		"api_base_url":           ssoStr(),
		"allowed_orgs":           ssoStrSet(false),
	}
}

// ssoSAMLFields is the schema of every field of the server's SAMLConfig.
func ssoSAMLFields() map[string]*Field {
	return map[string]*Field{
		"idp_metadata_url":             ssoStr(),
		"idp_metadata_xml":             ssoStr(),
		"idp_metadata_refresh_seconds": {Type: TInt, HasMin: true},
		"username_attribute":           ssoStr(),
		"email_attribute":              ssoStr(),
		"name_attribute":               ssoStr(),
		"groups_attribute":             ssoStr(),
		"allow_idp_initiated":          ssoBool(),
	}
}

// Schema describes the spec of an SSOProvider.
func (ssoKind) Schema() *Field {
	return &Field{Type: TObject, Fields: map[string]*Field{
		"kind":                 {Type: TString, Required: true, Immutable: true, Enum: []string{"oidc", "saml"}},
		"display_name":         {Type: TString, Required: true},
		"icon":                 {Type: TString},
		"enabled":              ssoBool(),
		"oidc_config":          {Type: TObject, Fields: ssoOIDCFields()},
		"saml_config":          {Type: TObject, Fields: ssoSAMLFields()},
		"claim_mapping":        {Type: TAny},
		"group_mapping":        ssoStringMap(),
		"permission_mapping":   ssoStringMap(),
		"auto_provision_users": ssoBool(),
		"link_by_email":        ssoBool(),
	}}
}

// Validate checks the rules the schema cannot express: the config block must
// match the provider kind and carry what the server requires on create.
func (ssoKind) Validate(o *Object) []error {
	var errs []error

	if !ssoSlugRe.MatchString(o.Name) {
		errs = append(errs, fmt.Errorf("%w: metadata.name %q must match ^[a-z0-9_-]{1,64}$", errSSOInvalid, o.Name))
	}

	oidc, hasOIDC := o.Spec["oidc_config"].(map[string]any)
	saml, hasSAML := o.Spec["saml_config"].(map[string]any)

	switch Str(o.Spec, "kind") {
	case "oidc":
		errs = append(errs, ssoValidateOIDC(oidc, hasOIDC)...)
		if hasSAML {
			errs = append(errs, fmt.Errorf("%w: saml_config is not allowed for kind oidc", errSSOInvalid))
		}
	case "saml":
		errs = append(errs, ssoValidateSAML(saml, hasSAML)...)
		if hasOIDC {
			errs = append(errs, fmt.Errorf("%w: oidc_config is not allowed for kind saml", errSSOInvalid))
		}
	}

	return errs
}

func ssoValidateOIDC(cfg map[string]any, present bool) []error {
	if !present {
		return []error{fmt.Errorf("%w: kind oidc requires oidc_config", errSSOInvalid)}
	}

	var errs []error

	need := func(field string) {
		if Str(cfg, field) == "" {
			errs = append(errs, fmt.Errorf("%w: oidc_config.%s is required", errSSOInvalid, field))
		}
	}

	need("client_id")

	switch Str(cfg, "type") {
	case "":
		need("issuer")
	case "github":
		if len(StrList(cfg, "allowed_orgs")) == 0 {
			errs = append(errs, fmt.Errorf("%w: oidc_config.allowed_orgs is required for type github", errSSOInvalid))
		}
	case "oauth2":
		need("authorization_url")
		need("token_url")
		need("userinfo_url")
	}

	return append(errs, ssoValidateClientAuth(cfg)...)
}

// ssoValidateClientAuth mirrors the server's token endpoint authentication
// rules: github only takes the secret, each method only its own fields, and
// client_secret and federated need theirs.
func ssoValidateClientAuth(cfg map[string]any) []error {
	method := Str(cfg, "client_auth")
	if method == "" {
		method = "client_secret"
	}

	if Str(cfg, "type") == "github" && method != "client_secret" {
		return []error{fmt.Errorf("%w: oidc_config.client_auth must be client_secret for type github", errSSOInvalid)}
	}

	var errs []error

	source := Str(cfg, "federated_source")

	for _, f := range []struct {
		field     string
		set       bool
		by, value string
		allowed   bool
	}{
		{"client_secret", ssoHasSecret(cfg["client_secret"]), "client_auth", "client_secret", method == "client_secret"},
		{"client_key", ssoHasSecret(cfg["client_key"]), "client_auth", "private_key_jwt", method == "private_key_jwt"},
		{"federated_source", source != "", "client_auth", "federated", method == "federated"},
		{"federated_token_file", Str(cfg, "federated_token_file") != "", "federated_source", "file", method == "federated" && source == "file"},
		{"federated_audience", Str(cfg, "federated_audience") != "", "federated_source", "aws_sts", method == "federated" && source == "aws_sts"},
	} {
		if f.set && !f.allowed {
			errs = append(errs, fmt.Errorf("%w: oidc_config.%s is only valid with %s %s", errSSOInvalid, f.field, f.by, f.value))
		}
	}

	switch {
	case method == "client_secret" && !ssoHasSecret(cfg["client_secret"]):
		errs = append(errs, fmt.Errorf("%w: oidc_config.client_secret is required (use secretRef)", errSSOInvalid))
	case method == "federated":
		errs = append(errs, ssoValidateFederatedSource(cfg, source)...)
	}

	return errs
}

func ssoValidateFederatedSource(cfg map[string]any, source string) []error {
	switch source {
	case "file":
		if !strings.HasPrefix(Str(cfg, "federated_token_file"), "/") {
			return []error{fmt.Errorf("%w: oidc_config.federated_token_file must be an absolute path", errSSOInvalid)}
		}
	case "aws_sts":
		if Str(cfg, "federated_audience") == "" {
			return []error{fmt.Errorf("%w: oidc_config.federated_audience is required for aws_sts", errSSOInvalid)}
		}
	default:
		return []error{fmt.Errorf("%w: oidc_config.federated_source must be file or aws_sts", errSSOInvalid)}
	}

	return nil
}

func ssoHasSecret(v any) bool {
	switch t := v.(type) {
	case SecretRef:
		return t != SecretRef{}
	case string:
		return t != ""
	}

	return false
}

func ssoValidateSAML(cfg map[string]any, present bool) []error {
	if !present {
		return []error{fmt.Errorf("%w: kind saml requires saml_config", errSSOInvalid)}
	}

	if Str(cfg, "idp_metadata_url") == "" && Str(cfg, "idp_metadata_xml") == "" {
		return []error{fmt.Errorf("%w: saml_config requires idp_metadata_url or idp_metadata_xml", errSSOInvalid)}
	}

	return nil
}

// ssoZero is the value a config field has on the server when it was never set.
func ssoZero(f *Field) any {
	switch f.Type {
	case TString:
		return ""
	case TBool:
		return false
	case TInt, TNumber:
		return float64(0)
	case TList, TSet:
		if f.Nullable {
			return nil
		}

		return []any{}
	case TMap, TObject:
		return map[string]any{}
	}

	return nil
}

// ssoNormalizeConfig turns a config object of the API into manifest shape:
// only schema fields, secrets dropped, fields the server omits when empty
// filled with their zero value so that explicit zero values in manifests
// compare equal.
func ssoNormalizeConfig(raw any, fields map[string]*Field) map[string]any {
	src, _ := raw.(map[string]any)
	out := make(map[string]any, len(fields))

	for name, f := range fields {
		if f.Secret {
			continue
		}

		if v, ok := src[name]; ok && (v != nil || f.Nullable) {
			out[name] = Canon(v)

			continue
		}

		out[name] = ssoZero(f)
	}

	return out
}

func ssoMapOrEmpty(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}

	return map[string]any{}
}

// ssoLive maps one API provider to its manifest-shape Live.
func ssoLive(m map[string]any) *Live {
	spec := map[string]any{
		"kind":                 Str(m, "kind"),
		"display_name":         Str(m, "display_name"),
		"icon":                 Str(m, "icon"),
		"enabled":              Bool(m, "enabled"),
		"auto_provision_users": Bool(m, "auto_provision_users"),
		"link_by_email":        Bool(m, "link_by_email"),
		"claim_mapping":        ssoMapOrEmpty(m["claim_mapping"]),
		"group_mapping":        ssoMapOrEmpty(m["group_mapping"]),
		"permission_mapping":   ssoMapOrEmpty(m["permission_mapping"]),
	}

	live := &Live{Kind: KindSSOProvider, Key: Str(m, "slug"), ID: Str(m, "id"), Spec: spec, Secrets: map[string]bool{}}

	if oidc, ok := m["oidc_config"].(map[string]any); ok {
		cfg := ssoNormalizeConfig(oidc, ssoOIDCFields())
		// A server that predates the field reports none.
		if Str(cfg, "client_auth") == "" {
			cfg["client_auth"] = "client_secret"
		}

		spec["oidc_config"] = cfg
		live.Secrets[ssoOIDCSecret] = Bool(oidc, "has_secret")
		live.Secrets[ssoOIDCKey] = Bool(oidc, "has_client_key")
	}

	if saml, ok := m["saml_config"].(map[string]any); ok {
		spec["saml_config"] = ssoNormalizeConfig(saml, ssoSAMLFields())
	}

	return live
}

func (ssoKind) List(ctx context.Context, env *Env) ([]*Live, error) {
	var resp struct {
		Providers []map[string]any `json:"providers"`
	}

	if err := GetJSON(ctx, env.Client, ssoPath, &resp); err != nil {
		return nil, fmt.Errorf("list SSO providers: %w", err)
	}

	out := make([]*Live, 0, len(resp.Providers))
	for _, p := range resp.Providers {
		m, _ := Canon(p).(map[string]any)
		out = append(out, ssoLive(m))
	}

	return out, nil
}

// Create posts the provider. enabled goes into the same request, so a provider
// the manifest disables never serves a sign-in.
func (ssoKind) Create(ctx context.Context, env *Env, o *Object) (string, error) {
	body := Pick(o.Spec, ssoCreateKeys()...)
	body["slug"] = o.Name

	return create(ctx, env.Client, ssoPath, body, "SSO provider", o.Name)
}

// Update PATCHes only the changed fields; the server merges the config blocks
// field by field and replaces the mappings whole.
func (ssoKind) Update(ctx context.Context, env *Env, live *Live, _ *Object, changes []Change) (string, error) {
	return updateChanges(ctx, env.Client, http.MethodPatch, ssoPath+"/"+PathEscape(live.Key), live, changes, "SSO provider")
}

func (ssoKind) Delete(ctx context.Context, env *Env, live *Live) error {
	return remove(ctx, env.Client, ssoPath+"/"+PathEscape(live.Key), "SSO provider", live.Key)
}
